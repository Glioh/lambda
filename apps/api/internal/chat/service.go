package chat

import (
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/attachment"
	"github.com/Glioh/lambda/apps/api/internal/chat/internal/chatdb"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/usage"
)

// MaxContentChars is the longest Message a User may send.
const MaxContentChars = 10_000

var (
	// ErrNotFound reports a Chat that does not exist or belongs to another User; callers
	// cannot tell the two apart.
	ErrNotFound = errors.New("chat not found")
	// ErrEmptyMessage rejects a Message with no text.
	ErrEmptyMessage = errors.New("message cannot be empty")
	// ErrInvalidText rejects text PostgreSQL cannot store: invalid UTF-8 or a NUL character.
	ErrInvalidText = errors.New("message must be valid UTF-8 without NUL characters")
	// ErrMessageTooLong rejects a Message over MaxContentChars.
	ErrMessageTooLong = fmt.Errorf("message cannot be longer than %d characters", MaxContentChars)
	// ErrNotEditable reports an edit of a Message that is not one of the User's own in
	// this Chat.
	ErrNotEditable = errors.New("only your own messages can be edited")
	// ErrMessageNotFound reports a retry of a Message that is not in this Chat.
	ErrMessageNotFound = errors.New("message not found")
	// ErrSummaryRetry reports a retry of a compaction checkpoint.
	ErrSummaryRetry = errors.New("compaction checkpoints can't be retried")
	// ErrNothingToRetry reports a retry with no earlier user Message to answer.
	ErrNothingToRetry = errors.New("nothing to retry")
)

// Service runs Chat operations. It is safe for concurrent use.
type Service struct {
	attachments *attachment.Service
	pool        *pgxpool.Pool
	queries     *chatdb.Queries
	projects    *project.Service
	credits     *usage.Service
}

// NewService returns a Service that stores Chats in pool, creates and touches their
// Project Workspaces through projects, and charges Credits through credits.
func NewService(
	pool *pgxpool.Pool,
	projects *project.Service,
	credits *usage.Service,
	attachments ...*attachment.Service,
) *Service {
	s := &Service{pool: pool, queries: chatdb.New(pool), projects: projects, credits: credits}
	if len(attachments) > 0 {
		s.attachments = attachments[0]
	}

	return s
}
