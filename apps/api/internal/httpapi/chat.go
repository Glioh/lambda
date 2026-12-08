package httpapi

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// Message is a Message in API responses. Huma names its OpenAPI schema after this type,
// so renaming it changes the public contract and the generated client.
type Message struct {
	ID               string              `json:"id" format:"uuid"`
	Role             string              `json:"role" enum:"user,assistant"`
	Type             string              `json:"type" enum:"result,error,summary"`
	Content          string              `json:"content"`
	CreatedAt        time.Time           `json:"createdAt"`
	UpdatedAt        time.Time           `json:"updatedAt"`
	CompletionStatus string              `json:"completionStatus" enum:"complete,cancelled,timeout,provider_error,context_error,attachment_error"`
	Attachments      []MessageAttachment `json:"attachments"`
}

// MessageAttachment is an image's metadata in a Message response; its bytes are fetched
// separately.
type MessageAttachment struct {
	ID       string `json:"id" format:"uuid"`
	MimeType string `json:"mimeType" enum:"image/webp,image/png,image/jpeg"`
	Width    int    `json:"width" minimum:"1"`
	Height   int    `json:"height" minimum:"1"`
}

func message(m chat.Message) Message {
	out := Message{
		ID:               m.ID.String(),
		Role:             string(m.Role),
		Type:             string(m.Type),
		Content:          m.Content,
		CompletionStatus: m.CompletionStatus,
		CreatedAt:        m.CreatedAt,
		UpdatedAt:        m.UpdatedAt,
		Attachments:      make([]MessageAttachment, len(m.Attachments)),
	}
	if out.CompletionStatus == "" {
		out.CompletionStatus = "complete"
	}

	for i, a := range m.Attachments {
		out.Attachments[i] = MessageAttachment{
			ID:       a.ID.String(),
			MimeType: a.MimeType,
			Width:    a.Width,
			Height:   a.Height,
		}
	}

	return out
}

// MessageOutput is the Huma output for one Message.
type MessageOutput struct {
	Body Message
}

// MessagesOutput is the Huma output for a Chat's Messages, oldest first.
type MessagesOutput struct {
	Body []Message
}

// Prompt is the user Message an edit or retry leaves the Chat to answer next.
type Prompt struct {
	Content        string `json:"content"`
	HasAttachments bool   `json:"hasAttachments"`
}

// PromptOutput is the Huma output for an edit or retry.
type PromptOutput struct {
	Body Prompt
}

type chatPath struct {
	ChatID string `path:"chatId" format:"uuid"`
}

type chatMessagePath struct {
	ChatID    string `path:"chatId" format:"uuid"`
	MessageID string `path:"messageId" format:"uuid"`
}

// MessageRequest is a Message's content as the User sends or edits it.
type MessageRequest struct {
	AttachmentIDs []uuid.UUID `json:"attachmentIds,omitempty" maxItems:"4"`
	Content       string      `json:"content" maxLength:"10000"`
}

type sendMessageInput struct {
	ChatID         string `path:"chatId" format:"uuid"`
	IdempotencyKey string `header:"Idempotency-Key" maxLength:"255" pattern:"^[!-~]+$" doc:"Repeat a lost request without spending another Credit"`
	Body           MessageRequest
}

type editMessageInput struct {
	ChatID         string `path:"chatId" format:"uuid"`
	MessageID      string `path:"messageId" format:"uuid"`
	IdempotencyKey string `header:"Idempotency-Key" maxLength:"255" pattern:"^[!-~]+$" doc:"Repeat a lost request without spending another Credit"`
	Body           struct {
		Content string `json:"content" maxLength:"10000"`
	}
}

type retryMessageInput struct {
	ChatID         string `path:"chatId" format:"uuid"`
	MessageID      string `path:"messageId" format:"uuid"`
	IdempotencyKey string `header:"Idempotency-Key" maxLength:"255" pattern:"^[!-~]+$" doc:"Repeat a lost request without spending another Credit; omit it to ask again"`
}

func (s *Server) listMessages(ctx context.Context, in *chatPath) (*MessagesOutput, error) {
	u, err := requestUser(ctx)
	if err != nil {
		return nil, err
	}

	chatID, err := parseID(in.ChatID)
	if err != nil {
		return nil, err
	}

	messages, err := s.chats.Messages(ctx, u, chatID)
	if err != nil {
		return nil, s.failure(ctx, err)
	}

	out := &MessagesOutput{Body: make([]Message, len(messages))}
	for i, m := range messages {
		out.Body[i] = message(m)
	}

	return out, nil
}

func (s *Server) sendMessage(ctx context.Context, in *sendMessageInput) (*MessageOutput, error) {
	u, err := requestUser(ctx)
	if err != nil {
		return nil, err
	}

	chatID, err := parseID(in.ChatID)
	if err != nil {
		return nil, err
	}

	m, err := s.chats.Send(ctx, u, chatID, in.Body.Content, in.IdempotencyKey, in.Body.AttachmentIDs...)
	if err != nil {
		return nil, s.failure(ctx, err)
	}

	return &MessageOutput{Body: message(m)}, nil
}

func (s *Server) editMessage(ctx context.Context, in *editMessageInput) (*PromptOutput, error) {
	u, chatID, messageID, err := s.chatMessage(ctx, chatMessagePath{ChatID: in.ChatID, MessageID: in.MessageID})
	if err != nil {
		return nil, err
	}

	prompt, err := s.chats.Edit(ctx, u, chatID, messageID, in.Body.Content, in.IdempotencyKey)
	if err != nil {
		return nil, s.failure(ctx, err)
	}

	return promptOutput(prompt), nil
}

func (s *Server) retryMessage(ctx context.Context, in *retryMessageInput) (*PromptOutput, error) {
	u, chatID, messageID, err := s.chatMessage(ctx, chatMessagePath{ChatID: in.ChatID, MessageID: in.MessageID})
	if err != nil {
		return nil, err
	}

	prompt, err := s.chats.Retry(ctx, u, chatID, messageID, in.IdempotencyKey)
	if err != nil {
		return nil, s.failure(ctx, err)
	}

	return promptOutput(prompt), nil
}

func (*Server) chatMessage(
	ctx context.Context,
	in chatMessagePath,
) (u user.User, chatID, messageID uuid.UUID, err error) {
	if u, err = requestUser(ctx); err != nil {
		return user.User{}, uuid.Nil, uuid.Nil, err
	}

	if chatID, err = parseID(in.ChatID); err != nil {
		return user.User{}, uuid.Nil, uuid.Nil, err
	}

	if messageID, err = parseID(in.MessageID); err != nil {
		return user.User{}, uuid.Nil, uuid.Nil, err
	}

	return u, chatID, messageID, nil
}

func promptOutput(p chat.Prompt) *PromptOutput {
	return &PromptOutput{Body: Prompt{Content: p.Content, HasAttachments: p.HasAttachments}}
}
