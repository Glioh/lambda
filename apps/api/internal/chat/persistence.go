package chat

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Glioh/lambda/apps/api/internal/chat/internal/chatdb"
)

// persist retries whole transactions, never inference. All attempts share ctx's budget.
func (c *Completion) persist(ctx context.Context, userID, id uuid.UUID, generation uuid.NullUUID,
	text string, typ chatdb.MessageType, outcome, summary string, through int32,
) (bool, error) {
	for delay := 25 * time.Millisecond; ; delay = min(delay*2, 400*time.Millisecond) {
		saved, err := c.save(ctx, userID, id, generation, text, typ, outcome, summary, through)
		if err == nil || !transientPersistenceError(err) {
			return saved, err
		}

		var jitter [1]byte
		if _, err := rand.Read(jitter[:]); err != nil {
			return false, err
		}

		timer := time.NewTimer(delay/2 + delay*time.Duration(jitter[0])/512)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false, fmt.Errorf("save completion: %w", ctx.Err())
		case <-timer.C:
		}
	}
}

func transientPersistenceError(err error) bool {
	if server, ok := errors.AsType[*pgconn.PgError](err); ok {
		return server.Code == "40001" || server.Code == "40P01" || server.Code == "57P01" ||
			server.Code == "57P02" || server.Code == "57P03" || strings.HasPrefix(server.Code, "08")
	}

	if _, ok := errors.AsType[*commitFailure](err); ok {
		return true
	}

	var network net.Error

	return pgconn.SafeToRetry(err) || errors.As(err, &network) || errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF)
}

func (c *Completion) save(ctx context.Context, userID, id uuid.UUID, generation uuid.NullUUID,
	text string, typ chatdb.MessageType, outcome, summary string, through int32,
) (bool, error) {
	tx, err := c.chats.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := c.chats.queries.WithTx(tx)
	// Reauthorize under the Chat lock on every attempt, including commit reconciliation.
	if _, err := q.LockOwnedChat(ctx, chatdb.LockOwnedChatParams{ID: id, UserID: userID}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}

		return false, err
	}

	saved, err := q.HasCompletion(ctx, chatdb.HasCompletionParams{ChatID: id, GenerationID: generation})
	if err != nil || saved {
		return saved, err
	}

	n, err := q.FinishGeneration(ctx, chatdb.FinishGenerationParams{ID: id, PendingGenerationID: generation})
	if err != nil || n == 0 {
		return false, err
	}

	if summary != "" {
		m, err := q.AppendMessage(
			ctx,
			chatdb.AppendMessageParams{
				ChatID:  id,
				Role:    chatdb.MessageRoleAssistant,
				Type:    chatdb.MessageTypeSummary,
				Content: summary,
			},
		)
		if err != nil {
			return false, err
		}

		if err := q.SetSummaryCoverage(
			ctx,
			chatdb.SetSummaryCoverageParams{ID: m.ID, SummaryThroughPosition: pgtype.Int4{Int32: through, Valid: true}},
		); err != nil {
			return false, err
		}
	}

	if err := q.AppendCompletion(
		ctx,
		chatdb.AppendCompletionParams{
			ChatID:           id,
			GenerationID:     generation,
			Type:             typ,
			Content:          text,
			CompletionStatus: outcome,
		},
	); err != nil {
		return false, err
	}

	if err := tx.Commit(ctx); err != nil {
		return false, &commitFailure{err: err}
	}

	return true, nil
}

type commitFailure struct{ err error }

func (e *commitFailure) Error() string { return "commit completion: " + e.err.Error() }
func (e *commitFailure) Unwrap() error { return e.err }
