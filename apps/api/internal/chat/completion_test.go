package chat_test

import (
	"context"
	"errors"
	"iter"
	"testing"
	"time"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/chat"
)

type completionModel func(context.Context, ai.Request) iter.Seq2[string, error]

func (f completionModel) Stream(ctx context.Context, r ai.Request) iter.Seq2[string, error] {
	return f(ctx, r)
}

func TestCompletionLifecycle(t *testing.T) {
	for _, outcome := range []string{"success", "error", "partial error", "disconnect", "timeout", "partial timeout"} {
		t.Run(outcome, func(t *testing.T) {
			f := newFixture(t)
			u := f.user(t)
			w := f.start(t, u, "private prompt")

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			model := completionModel(func(ctx context.Context, r ai.Request) iter.Seq2[string, error] {
				return func(yield func(string, error) bool) {
					if r.Messages[len(r.Messages)-1].Content != "private prompt" {
						t.Error("wrong history")
					}

					switch outcome {
					case "success":
						yield("answer", nil)
					case "partial error":
						yield("partial", nil)
						yield("", errors.New("provider secret"))
					case "error":
						yield("", errors.New("provider secret"))
					case "disconnect":
						yield("partial", nil)
						cancel()
						yield("", ctx.Err())
					case "timeout":
						<-ctx.Done()
						yield("", ctx.Err())
					case "partial timeout":
						yield("partial", nil)
						<-ctx.Done()
						yield("", ctx.Err())
					}
				}
			})
			c := chat.NewCompletion(f.chats, model, nil, 10*time.Millisecond, 20*time.Millisecond)

			run, err := c.Prepare(ctx, u, w.ChatID)
			if err != nil {
				t.Fatal(err)
			}

			if _, err := c.Prepare(ctx, u, w.ChatID); !errors.Is(err, chat.ErrNoGeneration) {
				t.Fatalf("duplicate: %v", err)
			}

			if err := run(ctx, func(chat.Event) bool { return true }); err != nil {
				t.Fatal(err)
			}

			messages, err := f.chats.Messages(t.Context(), u, w.ChatID)
			if err != nil {
				t.Fatal(err)
			}

			if len(messages) != 2 {
				t.Fatalf("got %d messages", len(messages))
			}

			expected := "partial"
			if outcome == "success" {
				expected = "answer"
			}

			if outcome == "error" || outcome == "timeout" {
				if messages[1].Type != chat.TypeError {
					t.Fatalf("expected error: %+v", messages[1])
				}
			} else if messages[1].Content != expected {
				t.Fatalf("got %q", messages[1].Content)
			}

			expectedStatus := map[string]string{"success": "complete", "error": "provider_error", "partial error": "provider_error", "disconnect": "cancelled", "timeout": "timeout", "partial timeout": "timeout"}[outcome]
			if messages[1].CompletionStatus != expectedStatus {
				t.Fatalf("status=%s want=%s", messages[1].CompletionStatus, expectedStatus)
			}

			if f.remaining(t, u) != 9 {
				t.Fatal("completion charged or refunded")
			}

			if _, err := c.Prepare(t.Context(), u, w.ChatID); !errors.Is(err, chat.ErrNoGeneration) {
				t.Fatalf("completed replay: %v", err)
			}
		})
	}
}

func TestCompletionSupersededAndOwnership(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	other := f.user(t)
	w := f.start(t, u, "first")
	calls := 0
	model := completionModel(func(_ context.Context, _ ai.Request) iter.Seq2[string, error] {
		return func(yield func(string, error) bool) { calls++; yield("stale answer", nil) }
	})

	c := chat.NewCompletion(f.chats, model, nil, time.Second, time.Second)
	if _, err := c.Prepare(t.Context(), other, w.ChatID); !errors.Is(err, chat.ErrNotFound) {
		t.Fatalf("ownership: %v", err)
	}

	run, err := c.Prepare(t.Context(), u, w.ChatID)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := f.chats.Send(t.Context(), u, w.ChatID, "new prompt", ""); err != nil {
		t.Fatal(err)
	}

	if err := run(t.Context(), func(chat.Event) bool { return true }); err != nil {
		t.Fatal(err)
	}

	messages, err := f.chats.Messages(t.Context(), u, w.ChatID)
	if err != nil {
		t.Fatal(err)
	}

	if len(messages) != 2 || messages[1].Content != "new prompt" || calls != 1 {
		t.Fatalf("stale save: %+v", messages)
	}
}
