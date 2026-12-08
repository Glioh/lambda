package chat

import (
	"context"
	"iter"
	"time"

	"github.com/Glioh/lambda/apps/api/internal/ai"
)

// stream bounds provider silence, including the wait for the first token.
func (c *Completion) stream(ctx context.Context, request ai.Request) iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		streamCtx, cancel := context.WithCancelCause(ctx)

		timer := time.AfterFunc(20*time.Second, func() { cancel(context.DeadlineExceeded) })
		defer timer.Stop()
		defer cancel(nil)

		for token, err := range c.model.Stream(streamCtx, request) {
			if cause := context.Cause(streamCtx); cause != nil {
				yield("", cause)
				return
			}

			if token != "" {
				timer.Reset(20 * time.Second)
			}

			if !yield(token, err) {
				return
			}
		}

		if cause := context.Cause(streamCtx); cause != nil {
			yield("", cause)
		}
	}
}
