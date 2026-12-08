package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Glioh/lambda/apps/api/internal/attachment"
	"github.com/Glioh/lambda/apps/api/internal/chat/internal/chatdb"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// Role is who wrote a Message.
type Role string

// Roles, as stored in the messages.role column.
const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Type is what kind of Message it is: an answer or prompt, a failed answer, or a context
// checkpoint that summarizes earlier Messages.
type Type string

// Message types, as stored in the messages.type column.
const (
	TypeResult  Type = "result"
	TypeError   Type = "error"
	TypeSummary Type = "summary"
)

// Message is one turn in a Chat.
type Message struct {
	ID               uuid.UUID
	Role             Role
	Type             Type
	Content          string
	CreatedAt        time.Time
	UpdatedAt        time.Time
	CompletionStatus string
	Attachments      []Attachment
}

// Attachment is an image sent with a Message. Only metadata is stored here (ADR 0006).
type Attachment struct {
	ID       uuid.UUID
	MimeType string
	Width    int
	Height   int
}

// Prompt is the user Message an edit or retry will answer next.
type Prompt struct {
	Content        string
	HasAttachments bool
}

// Messages returns the User's Chat in order, oldest first, or ErrNotFound. One statement
// reads it, so it is the Chat as of one moment even while an edit or delete commits.
func (s *Service) Messages(ctx context.Context, u user.User, chatID uuid.UUID) ([]Message, error) {
	rows, err := s.queries.ListOwnedChatHistory(ctx, chatdb.ListOwnedChatHistoryParams{ID: chatID, UserID: u.ID})
	if err != nil {
		return nil, fmt.Errorf("list messages: %w", err)
	}

	if len(rows) == 0 {
		return nil, ErrNotFound
	}

	// Rows come one per Message and Attachment, in order: a Message's rows are adjacent.
	messages := []Message{}

	for _, r := range rows {
		if !r.ID.Valid {
			break // The Chat has no Messages.
		}

		if len(messages) == 0 || messages[len(messages)-1].ID != r.ID.UUID {
			messages = append(messages, Message{
				ID:               r.ID.UUID,
				Role:             Role(r.Role.MessageRole),
				Type:             Type(r.Type.MessageType),
				Content:          r.Content.String,
				CreatedAt:        r.CreatedAt.Time,
				UpdatedAt:        r.UpdatedAt.Time,
				CompletionStatus: r.CompletionStatus.String,
			})
		}

		if r.AttachmentID.Valid {
			last := &messages[len(messages)-1]
			last.Attachments = append(last.Attachments, Attachment{
				ID:       r.AttachmentID.UUID,
				MimeType: r.MimeType.String,
				Width:    int(r.Width.Int32),
				Height:   int(r.Height.Int32),
			})
		}
	}

	return messages, nil
}

// Send adds a user Message to the User's Chat, spending one Credit for the answer it will
// get. A repeat with the same idempotencyKey returns the first Message instead of adding
// another.
func (s *Service) Send(
	ctx context.Context,
	u user.User,
	chatID uuid.UUID,
	content, idempotencyKey string,
	attachmentIDs ...uuid.UUID,
) (Message, error) {
	r := newRequest(idempotencyKey, "send", attachmentRequestArgs([]string{chatID.String(), content}, attachmentIDs)...)

	result, err := s.changeHistory(ctx, u, chatID, r, func(context.Context, chatView) (historyChange, error) {
		if err := validatePrompt(content, attachmentIDs); err != nil {
			return nil, err
		}

		return appendPrompt{content: content, attachmentIDs: attachmentIDs}, nil
	})
	if err != nil {
		return Message{}, fmt.Errorf("send message: %w", err)
	}

	return result.Sent, nil
}

// Edit replaces one of the User's Messages with content, trimmed, and deletes every later
// Message in the Chat so it can be answered again, spending one Credit for that answer.
func (s *Service) Edit(
	ctx context.Context,
	u user.User,
	chatID, messageID uuid.UUID,
	content, idempotencyKey string,
) (Prompt, error) {
	r := newRequest(idempotencyKey, "edit", chatID.String(), messageID.String(), content)

	result, err := s.changeHistory(ctx, u, chatID, r, func(ctx context.Context, v chatView) (historyChange, error) {
		target, err := v.message(ctx, messageID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotEditable
		}

		if err != nil {
			return nil, fmt.Errorf("get message: %w", err)
		}

		if target.Role != chatdb.MessageRoleUser {
			return nil, ErrNotEditable
		}

		trimmed := strings.TrimSpace(content)

		err = validateContent(trimmed)
		if errors.Is(err, ErrEmptyMessage) && target.HasAttachments {
			err = nil
		}

		if err != nil {
			return nil, err
		}

		return editPrompt{
			id:       target.ID,
			position: target.Position,
			prompt:   Prompt{Content: trimmed, HasAttachments: target.HasAttachments},
		}, nil
	})
	if err != nil {
		return Prompt{}, fmt.Errorf("edit message: %w", err)
	}

	return result.Prompt, nil
}

// Retry asks for a new answer to a Message, spending one Credit. Retrying a user Message
// keeps it and deletes everything after it; retrying an answer deletes that answer and
// everything after it, then answers the user Message before it again. Each call is a new
// request; only a repeat with the same idempotencyKey is answered from the first.
func (s *Service) Retry(
	ctx context.Context,
	u user.User,
	chatID, messageID uuid.UUID,
	idempotencyKey string,
) (Prompt, error) {
	r := newRequest(idempotencyKey, "retry", chatID.String(), messageID.String())

	result, err := s.changeHistory(ctx, u, chatID, r, func(ctx context.Context, v chatView) (historyChange, error) {
		target, err := v.message(ctx, messageID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrMessageNotFound
		}

		if err != nil {
			return nil, fmt.Errorf("get message: %w", err)
		}

		if target.Type == chatdb.MessageTypeSummary {
			return nil, ErrSummaryRetry
		}

		if target.Role == chatdb.MessageRoleUser {
			return answerAgain{
				keepThrough: target.Position,
				prompt:      Prompt{Content: target.Content, HasAttachments: target.HasAttachments},
			}, nil
		}

		before, err := v.promptBefore(ctx, target.Position)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNothingToRetry
		}

		if err != nil {
			return nil, fmt.Errorf("get prompt: %w", err)
		}

		return answerAgain{
			keepThrough: target.Position - 1,
			prompt:      Prompt{Content: before.Content, HasAttachments: before.HasAttachments},
		}, nil
	})
	if err != nil {
		return Prompt{}, fmt.Errorf("retry message: %w", err)
	}

	return result.Prompt, nil
}

// historyChange is the one write a history change makes once its Credit is spent. A plan
// returns it after validating; only commitChange applies it.
type historyChange interface {
	apply(ctx context.Context, q *chatdb.Queries, chatID uuid.UUID) (historyResult, error)
}

type appendPrompt struct {
	attachmentIDs []uuid.UUID
	content       string
}

type editPrompt struct {
	id       uuid.UUID
	position int32
	prompt   Prompt
}

type answerAgain struct {
	keepThrough int32
	prompt      Prompt
}

type historyResult struct {
	Sent   Message
	Prompt Prompt
}

// chatView gives a plan read-only access to the Chat it has locked.
type chatView struct {
	q  *chatdb.Queries
	id uuid.UUID
}

func (v chatView) message(ctx context.Context, id uuid.UUID) (chatdb.GetMessageInChatRow, error) {
	return v.q.GetMessageInChat(ctx, chatdb.GetMessageInChatParams{ID: id, ChatID: v.id})
}

func (v chatView) promptBefore(ctx context.Context, position int32) (chatdb.GetPromptBeforeRow, error) {
	return v.q.GetPromptBefore(ctx, chatdb.GetPromptBeforeParams{ChatID: v.id, Position: position})
}

func (s *Service) changeHistory(
	ctx context.Context,
	u user.User,
	chatID uuid.UUID,
	r request,
	plan func(context.Context, chatView) (historyChange, error),
) (historyResult, error) {
	var deleted []string

	result, err := inTx(ctx, s, u.ID, r, func(tx pgx.Tx) (historyResult, uuid.UUID, error) {
		q := s.queries.WithTx(tx)

		c, err := q.GetOwnedChat(ctx, chatdb.GetOwnedChatParams{ID: chatID, UserID: u.ID})
		if err != nil {
			return historyResult{}, uuid.Nil, notFoundIfNoRows(err)
		}

		if err := s.projects.HoldTx(ctx, tx, c.ProjectWorkspaceID); errors.Is(err, project.ErrNotFound) {
			return historyResult{}, uuid.Nil, ErrNotFound
		} else if err != nil {
			return historyResult{}, uuid.Nil, err
		}

		if _, err := q.LockOwnedChat(ctx, chatdb.LockOwnedChatParams{ID: chatID, UserID: u.ID}); err != nil {
			return historyResult{}, uuid.Nil, notFoundIfNoRows(err)
		}

		change, err := plan(ctx, chatView{q: q, id: chatID})
		if err != nil {
			return historyResult{}, uuid.Nil, err
		}

		deleted, err = s.attachmentKeysBeforeChange(ctx, tx, chatID, change)
		if err != nil {
			return historyResult{}, uuid.Nil, err
		}

		result, err := s.commitChange(ctx, tx, u, chatID, change)
		if err != nil {
			return historyResult{}, uuid.Nil, err
		}

		return result, chatID, s.projects.TouchTx(ctx, tx, c.ProjectWorkspaceID)
	})
	if err == nil && s.attachments != nil {
		s.attachments.DeleteObjects(ctx, deleted)
	}

	return result, err
}

// commitChange spends exactly one Credit, applies change and starts the generation it pays
// for. The Chat must be locked by the caller or not yet committed.
func (s *Service) commitChange(
	ctx context.Context,
	tx pgx.Tx,
	u user.User,
	chatID uuid.UUID,
	change historyChange,
) (historyResult, error) {
	if err := s.credits.ChargeTx(ctx, tx, u); err != nil {
		return historyResult{}, err
	}

	q := s.queries.WithTx(tx)

	result, err := change.apply(ctx, q, chatID)
	if err != nil {
		return historyResult{}, err
	}

	if prompt, ok := change.(appendPrompt); ok && len(prompt.attachmentIDs) > 0 {
		if s.attachments == nil {
			return historyResult{}, attachment.ErrInvalid
		}

		linked, err := s.attachments.LinkTx(ctx, tx, u.ID, result.Sent.ID, prompt.attachmentIDs)
		if err != nil {
			return historyResult{}, err
		}

		for _, a := range linked {
			result.Sent.Attachments = append(
				result.Sent.Attachments,
				Attachment{ID: a.ID, MimeType: a.MimeType, Width: int(a.Width), Height: int(a.Height)},
			)
		}

		result.Prompt.HasAttachments = true
	}

	if err := q.StartGeneration(ctx, chatID); err != nil {
		return historyResult{}, fmt.Errorf("start generation: %w", err)
	}

	return result, nil
}

func (c appendPrompt) apply(ctx context.Context, q *chatdb.Queries, chatID uuid.UUID) (historyResult, error) {
	sent, err := q.AppendMessage(ctx, chatdb.AppendMessageParams{
		ChatID: chatID, Role: chatdb.MessageRoleUser, Type: chatdb.MessageTypeResult, Content: c.content,
	})
	if err != nil {
		return historyResult{}, fmt.Errorf("create message: %w", err)
	}

	return historyResult{
		Sent: Message{
			ID: sent.ID, Role: RoleUser, Type: TypeResult, Content: sent.Content,
			CreatedAt: sent.CreatedAt, UpdatedAt: sent.UpdatedAt,
		},
		Prompt: Prompt{Content: sent.Content},
	}, nil
}

func (c editPrompt) apply(ctx context.Context, q *chatdb.Queries, chatID uuid.UUID) (historyResult, error) {
	if err := q.InvalidateEditedCheckpoints(
		ctx,
		chatdb.InvalidateEditedCheckpointsParams{
			ChatID:                 chatID,
			SummaryThroughPosition: pgtype.Int4{Int32: c.position, Valid: true},
		},
	); err != nil {
		return historyResult{}, err
	}

	if err := q.UpdateMessageContent(
		ctx,
		chatdb.UpdateMessageContentParams{ID: c.id, Content: c.prompt.Content},
	); err != nil {
		return historyResult{}, fmt.Errorf("edit message: %w", err)
	}

	if err := q.TruncateMessages(
		ctx,
		chatdb.TruncateMessagesParams{ChatID: chatID, AfterPosition: c.position},
	); err != nil {
		return historyResult{}, fmt.Errorf("delete later messages: %w", err)
	}

	return historyResult{Prompt: c.prompt}, nil
}

func (c answerAgain) apply(ctx context.Context, q *chatdb.Queries, chatID uuid.UUID) (historyResult, error) {
	if err := q.TruncateMessages(
		ctx,
		chatdb.TruncateMessagesParams{ChatID: chatID, AfterPosition: c.keepThrough},
	); err != nil {
		return historyResult{}, fmt.Errorf("delete later messages: %w", err)
	}

	return historyResult{Prompt: c.prompt}, nil
}

func validateContent(content string) error {
	switch {
	case strings.TrimSpace(content) == "":
		return ErrEmptyMessage
	case !utf8.ValidString(content) || strings.ContainsRune(content, 0):
		return ErrInvalidText
	case utf8.RuneCountInString(content) > MaxContentChars:
		return ErrMessageTooLong
	}

	return nil
}

func notFoundIfNoRows(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}

	return fmt.Errorf("get chat: %w", err)
}

func validatePrompt(content string, ids []uuid.UUID) error {
	if len(ids) > attachment.MaxPerMessage {
		return attachment.ErrInvalid
	}

	err := validateContent(content)
	if errors.Is(err, ErrEmptyMessage) && len(ids) > 0 {
		return nil
	}

	return err
}

func attachmentRequestArgs(args []string, ids []uuid.UUID) []string {
	for _, id := range ids {
		args = append(args, id.String())
	}

	return args
}

func (s *Service) attachmentKeysBeforeChange(
	ctx context.Context,
	tx pgx.Tx,
	chatID uuid.UUID,
	change historyChange,
) ([]string, error) {
	if s.attachments == nil {
		return nil, nil
	}

	switch p := change.(type) {
	case editPrompt:
		return s.attachments.KeysAfterTx(ctx, tx, chatID, p.position)
	case answerAgain:
		return s.attachments.KeysAfterTx(ctx, tx, chatID, p.keepThrough)
	default:
		return nil, nil
	}
}
