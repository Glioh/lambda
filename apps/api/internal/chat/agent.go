package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Glioh/lambda/apps/api/internal/chat/internal/chatdb"
	"github.com/Glioh/lambda/apps/api/internal/project"
)

// ErrGenerationInProgress prevents agent admission from overlapping an ordinary answer.
var ErrGenerationInProgress = errors.New("ordinary Chat generation is still pending")

// BeginAgentGenerationTx binds a mock-only run to this Chat without spending Credits,
// changing history or claiming the ordinary completion path. Caller owns tx.
func (s *Service) BeginAgentGenerationTx(
	ctx context.Context,
	tx pgx.Tx,
	userID, chatID, generationID uuid.UUID,
) (uuid.UUID, error) {
	q := s.queries.WithTx(tx)

	owned, err := q.GetOwnedChat(ctx, chatdb.GetOwnedChatParams{ID: chatID, UserID: userID})
	if err != nil {
		return uuid.Nil, notFoundIfNoRows(err)
	}

	if err := s.projects.HoldTx(ctx, tx, owned.ProjectWorkspaceID); err != nil {
		if errors.Is(err, project.ErrNotFound) {
			return uuid.Nil, ErrNotFound
		}

		return uuid.Nil, notFoundIfNoRows(err)
	}

	if _, err := q.LockOwnedChat(ctx, chatdb.LockOwnedChatParams{ID: chatID, UserID: userID}); err != nil {
		return uuid.Nil, notFoundIfNoRows(err)
	}

	n, err := q.StartAgentGeneration(ctx, chatdb.StartAgentGenerationParams{
		ChatID: chatID, GenerationID: uuid.NullUUID{UUID: generationID, Valid: true},
	})
	if err != nil {
		return uuid.Nil, fmt.Errorf("start agent Chat generation: %w", err)
	}

	if n == 0 {
		return uuid.Nil, ErrGenerationInProgress
	}

	return owned.ProjectWorkspaceID, nil
}

// LockAgentPublicationTx authorizes and locks Project Workspace then Chat. Caller must
// lock/update the run only after this succeeds and keep all writes in tx.
func (s *Service) LockAgentPublicationTx(ctx context.Context, tx pgx.Tx, userID, chatID uuid.UUID) (uuid.UUID, error) {
	q := s.queries.WithTx(tx)

	owned, err := q.GetOwnedChat(ctx, chatdb.GetOwnedChatParams{ID: chatID, UserID: userID})
	if err != nil {
		return uuid.Nil, notFoundIfNoRows(err)
	}

	if err := s.projects.HoldTx(ctx, tx, owned.ProjectWorkspaceID); err != nil {
		if errors.Is(err, project.ErrNotFound) {
			return uuid.Nil, ErrNotFound
		}

		return uuid.Nil, notFoundIfNoRows(err)
	}

	if _, err := q.LockOwnedChat(ctx, chatdb.LockOwnedChatParams{ID: chatID, UserID: userID}); err != nil {
		return uuid.Nil, notFoundIfNoRows(err)
	}

	generation, err := q.GetAgentGeneration(ctx, chatID)
	if err != nil {
		return uuid.Nil, fmt.Errorf("read agent Chat generation: %w", err)
	}

	if !generation.Valid {
		return uuid.Nil, nil
	}

	return generation.UUID, nil
}

// PublishAgentResultTx appends one bounded agent result only for the current run
// generation. Caller must hold the Chat lock from LockAgentPublicationTx.
func (s *Service) PublishAgentResultTx(
	ctx context.Context,
	tx pgx.Tx,
	chatID, generationID uuid.UUID,
	content, completionStatus string,
) (bool, error) {
	if !utf8.ValidString(content) || strings.ContainsRune(content, 0) {
		return false, ErrInvalidText
	}

	if completionStatus != "complete" && completionStatus != "cancelled" && completionStatus != "provider_error" {
		return false, errors.New("invalid agent publication status")
	}

	q := s.queries.WithTx(tx)

	n, err := q.FinishAgentGeneration(ctx, chatdb.FinishAgentGenerationParams{
		ChatID: chatID, GenerationID: uuid.NullUUID{UUID: generationID, Valid: true},
	})
	if err != nil || n == 0 {
		return false, err
	}

	if content != "" {
		if err := q.AppendAgentResult(ctx, chatdb.AppendAgentResultParams{
			ChatID: chatID, Content: content, GenerationID: uuid.NullUUID{UUID: generationID, Valid: true},
			CompletionStatus: completionStatus,
		}); err != nil {
			return false, fmt.Errorf("append agent result: %w", err)
		}
	}

	return true, nil
}
