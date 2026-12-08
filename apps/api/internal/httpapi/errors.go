package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/attachment"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/usage"
)

// Problem types for failures the web app reacts to by more than their status. They are
// the RFC 9457 "type" member of the error body, so clients match them instead of text.
const (
	ProblemCreditsExhausted    = "urn:lambda:problem:credits-exhausted"
	ProblemIdempotencyMismatch = "urn:lambda:problem:idempotency-key-reused"
	ProblemRequestInProgress   = "urn:lambda:problem:request-in-progress"
)

// failure turns a domain error into its HTTP problem. Any other error is logged and
// answered with a bare 500: huma would otherwise copy its text, which can describe
// queries and connections, into the response.
func (s *Server) failure(ctx context.Context, err error) error {
	for _, known := range []struct {
		err     error
		status  int
		message string
		typ     string
	}{
		{attachment.ErrNotFound, http.StatusNotFound, "Attachment not found.", ""},
		{attachment.ErrInvalid, http.StatusBadRequest, "Invalid image or Attachment association.", ""},
		{attachment.ErrRateLimited, http.StatusTooManyRequests, "Attachment upload limit reached.", ""},
		{project.ErrNotFound, http.StatusNotFound, "Project Workspace not found.", ""},
		{chat.ErrNoGeneration, http.StatusConflict, "This generation was already started or completed. Use the retry action for a new answer.", ""},
		{chat.ErrNotFound, http.StatusNotFound, "Chat not found.", ""},
		{usage.ErrCreditsExhausted, http.StatusTooManyRequests, "No Credits left in this Usage Window.", ProblemCreditsExhausted},
		{chat.ErrRequestKeyReused, http.StatusUnprocessableEntity, "This Idempotency-Key was used for a different request.", ProblemIdempotencyMismatch},
		{chat.ErrRequestInProgress, http.StatusConflict, "A request with this Idempotency-Key is still in progress; retry shortly.", ProblemRequestInProgress},
		{chat.ErrInvalidRequestKey, http.StatusBadRequest, "Idempotency-Key must be 1 to 255 visible ASCII characters.", ""},
		{project.ErrNameEmpty, http.StatusBadRequest, "Name cannot be empty.", ""},
		{project.ErrNameTooLong, http.StatusBadRequest, "Name is too long.", ""},
		{project.ErrNameInvalid, http.StatusBadRequest, "Name must be valid UTF-8 without NUL characters.", ""},
		{chat.ErrEmptyMessage, http.StatusBadRequest, "Message cannot be empty.", ""},
		{chat.ErrMessageTooLong, http.StatusBadRequest, "Message is too long.", ""},
		{chat.ErrInvalidText, http.StatusBadRequest, "Message must be valid UTF-8 without NUL characters.", ""},
		{chat.ErrNotEditable, http.StatusBadRequest, "Only your own messages can be edited.", ""},
		{chat.ErrMessageNotFound, http.StatusBadRequest, "Message not found.", ""},
		{chat.ErrSummaryRetry, http.StatusBadRequest, "Compaction checkpoints can't be retried.", ""},
		{chat.ErrNothingToRetry, http.StatusBadRequest, "Nothing to retry.", ""},
	} {
		if !errors.Is(err, known.err) {
			continue
		}

		if known.typ == "" {
			return huma.NewError(known.status, known.message)
		}

		return &huma.ErrorModel{
			Type: known.typ, Title: http.StatusText(known.status), Status: known.status, Detail: known.message,
		}
	}

	s.logger.ErrorContext(ctx, "Request failed", "error", err)

	return huma.Error500InternalServerError("Internal server error.")
}

func parseID(s string) (uuid.UUID, error) {
	id, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, huma.Error422UnprocessableEntity("Invalid ID.")
	}

	return id, nil
}
