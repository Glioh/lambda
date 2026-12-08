package chat

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/chat/internal/chatdb"
)

func (c *Completion) generate(
	ctx context.Context,
	userID uuid.UUID,
	history []chatdb.CompletionHistoryRow,
	emit func(Event) bool,
) (preparedContext, string, string) {
	prepared, err := c.context(ctx, history, emit)
	if err != nil {
		return prepared, "", failureOutcome(ctx, err, "context_error")
	}

	imageCtx, stopImages := context.WithTimeout(ctx, 10*time.Second)
	err = c.attachImages(imageCtx, userID, prepared.tail, &prepared.request)

	stopImages()

	if err != nil {
		return prepared, "", failureOutcome(ctx, err, "attachment_error")
	}

	var text strings.Builder

	for token, err := range c.stream(ctx, prepared.request) {
		if err != nil {
			return prepared, text.String(), failureOutcome(ctx, err, "provider_error")
		}

		text.WriteString(token)

		if !emit(Event{Kind: "token", Text: token}) {
			return prepared, text.String(), "cancelled"
		}
	}

	return prepared, text.String(), failureOutcome(ctx, nil, "complete")
}

func failureOutcome(ctx context.Context, err error, fallback string) string {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}

	if ctx.Err() != nil {
		return "cancelled"
	}

	return fallback
}
