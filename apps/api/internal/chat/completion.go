package chat

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/chat/internal/chatdb"
	"github.com/Glioh/lambda/apps/api/internal/telemetry"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// ErrNoGeneration means the paid generation was already claimed or completed.
var ErrNoGeneration = errors.New("no unclaimed generation")

// Completion runs inference in the calling goroutine, outside database transactions.
type Completion struct {
	chats         *Service
	model         ai.Model
	title         ai.Model
	timeout       time.Duration
	visionTimeout time.Duration
}

// NewCompletion binds the Chat service to its inference model.
func NewCompletion(chats *Service, model, title ai.Model, timeout, visionTimeout time.Duration) *Completion {
	return &Completion{chats: chats, model: model, title: title, timeout: timeout, visionTimeout: visionTimeout}
}

// Event is one provider-independent completion event.
type Event struct {
	Kind    string
	Text    string
	Code    string
	Outcome string
}

// Prepare authorizes and claims a paid generation and snapshots its history under the
// Chat lock. A claimed generation is never inferred twice, even across API replicas.
// After a process crash the User must retry (a new paid generation).
func (c *Completion) Prepare(
	ctx context.Context,
	u user.User,
	id uuid.UUID,
) (func(context.Context, func(Event) bool) error, error) {
	tx, err := c.chats.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := c.chats.queries.WithTx(tx)

	workspace, err := q.LockOwnedChat(ctx, chatdb.LockOwnedChatParams{ID: id, UserID: u.ID})
	if err != nil {
		return nil, notFoundIfNoRows(err)
	}

	generation, err := q.ClaimGeneration(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNoGeneration
	}

	if err != nil {
		return nil, err
	}

	history, err := q.CompletionHistory(ctx, id)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return func(ctx context.Context, emit func(Event) bool) error {
		ctx = telemetry.WithLogger(
			ctx,
			telemetry.Logger(ctx).With("user_id", u.ID, "project_id", workspace.ProjectWorkspaceID, "chat_id", id),
		)

		workCtx, cancel := context.WithCancel(ctx)
		defer cancel()

		titleDone := make(chan struct{})

		if len(history) == 1 && c.title != nil {
			go func() {
				defer close(titleDone)

				c.generateTitle(workCtx, u.ID, workspace.ProjectWorkspaceID, history[0].Content)
			}()
		} else {
			close(titleDone)
		}

		err := c.run(workCtx, u.ID, id, generation, history, func(e Event) bool {
			if !emit(e) {
				cancel()
				return false
			}

			return true
		})
		if err != nil {
			cancel()
		}

		<-titleDone

		if err == nil {
			emit(Event{Kind: "done"})
		}

		return err
	}, nil
}

func (c *Completion) run(
	ctx context.Context,
	userID uuid.UUID,
	id uuid.UUID,
	generation uuid.NullUUID,
	history []chatdb.CompletionHistoryRow,
	emit func(Event) bool,
) error {
	modelCtx, cancel := context.WithTimeout(ctx, c.deadline(history))
	defer cancel()

	started := time.Now()
	first := true

	complete := false
	defer func() { telemetry.ChatFinished(time.Since(started), !complete) }()

	clientGone := false

	send := func(e Event) bool {
		if clientGone {
			return false
		}

		if !emit(e) {
			clientGone = true

			cancel()

			return false
		}

		if first && e.Kind == "token" && e.Text != "" {
			telemetry.FirstToken(time.Since(started))

			first = false
		}

		return true
	}
	if !send(Event{Kind: "thinking"}) {
		return nil
	}

	prepared, text, outcome := c.generate(modelCtx, userID, history, send)
	if ctx.Err() != nil || clientGone {
		outcome = "cancelled"
	}

	typ := chatdb.MessageTypeResult

	if text == "" {
		if outcome == "cancelled" {
			return nil
		}

		typ = chatdb.MessageTypeError

		if outcome == "complete" {
			outcome = "provider_error"
		}

		text = completionError(outcome)
	}
	// Cancellation must not discard an answer already delivered to the User.
	saveCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()

	saved, err := c.persist(saveCtx, userID, id, generation, text, typ, outcome, prepared.summary, prepared.through)
	if err != nil {
		return err
	}

	if !saved {
		send(Event{Kind: "error", Code: "superseded", Text: "This generation was superseded or its Chat was deleted."})
		return nil
	}

	if outcome != "complete" {
		send(Event{Kind: "error", Code: outcome, Text: completionError(outcome), Outcome: outcome})
	}

	complete = send(Event{Kind: "completion", Outcome: outcome}) && outcome == "complete"

	return nil
}

func completionError(outcome string) string {
	switch outcome {
	case "timeout":
		return "Chat response timed out. The answer is incomplete."
	case "cancelled":
		return "Generation stopped. The answer is incomplete."
	case "context_error":
		return "Unable to prepare Chat context. Please retry."
	case "attachment_error":
		return "Unable to load attached images. Please retry."
	default:
		return "Generation failed. The answer may be incomplete."
	}
}

func (c *Completion) deadline(history []chatdb.CompletionHistoryRow) time.Duration {
	for _, m := range history {
		if m.HasAttachments {
			return max(c.timeout, c.visionTimeout)
		}
	}

	return c.timeout
}
