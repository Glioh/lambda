package chat

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// Start creates a Project Workspace with its first Chat and that Chat's first Message,
// spending one Credit. All of it happens in one transaction: nothing is created when the
// Credit cannot be spent, and no Credit is spent when creation fails. The Chat starts
// waiting for its first answer's generation. A repeat with the same idempotencyKey returns
// the first result instead of starting another Chat.
func (s *Service) Start(
	ctx context.Context,
	u user.User,
	content, idempotencyKey string,
	attachmentIDs ...uuid.UUID,
) (project.Workspace, error) {
	if err := validatePrompt(content, attachmentIDs); err != nil {
		return project.Workspace{}, err
	}

	r := newRequest(idempotencyKey, "start", attachmentRequestArgs([]string{content}, attachmentIDs)...)

	w, err := inTx(ctx, s, u.ID, r, func(tx pgx.Tx) (project.Workspace, uuid.UUID, error) {
		w, err := s.projects.CreateTx(ctx, tx, u.ID, project.DefaultName(content))
		if err != nil {
			return project.Workspace{}, uuid.Nil, err
		}

		c, err := s.queries.WithTx(tx).CreateChat(ctx, w.ID)
		if err != nil {
			return project.Workspace{}, uuid.Nil, fmt.Errorf("create chat: %w", err)
		}

		if _, err := s.commitChange(
			ctx,
			tx,
			u,
			c.ID,
			appendPrompt{content: content, attachmentIDs: attachmentIDs},
		); err != nil {
			return project.Workspace{}, uuid.Nil, err
		}

		w.ChatID = c.ID

		return w, c.ID, nil
	})
	if err != nil {
		return project.Workspace{}, fmt.Errorf("start chat: %w", err)
	}

	return w, nil
}
