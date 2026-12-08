package chat

import (
	"context"
	"errors"
	"io"
	"iter"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/chat/internal/chatdb"
)

type contextModel func(context.Context, ai.Request) iter.Seq2[string, error]

func (f contextModel) Stream(ctx context.Context, r ai.Request) iter.Seq2[string, error] {
	return f(ctx, r)
}

func TestCompactionPromptEncoding(t *testing.T) {
	if !utf8.ValidString(compactionPrompt) || strings.Contains(compactionPrompt, "â") ||
		!strings.Contains(compactionPrompt, "—") {
		t.Fatal("corrupted embedded prompt")
	}
}

func TestCheckpointReuseAndRepeatedCompaction(t *testing.T) {
	var history []chatdb.CompletionHistoryRow

	calls := 0
	model := contextModel(func(_ context.Context, r ai.Request) iter.Seq2[string, error] {
		return func(yield func(string, error) bool) {
			calls++
			if calls == 2 && !strings.Contains(r.Messages[1].Content, "<previous_summary>checkpoint") {
				t.Error("previous checkpoint omitted")
			}

			yield("checkpoint", nil)
		}
	})
	c := &Completion{model: model}

	for i := range 8 {
		history = append(
			history,
			chatdb.CompletionHistoryRow{
				Position: int32(i + 1),
				Type:     chatdb.MessageTypeResult,
				Role:     chatdb.MessageRoleUser,
				Content:  strings.Repeat("x", 2000),
			},
		)
	}

	first, err := c.context(t.Context(), history, func(Event) bool { return true })
	if err != nil || first.summary == "" {
		t.Fatalf("first: %v", err)
	}

	history = append(
		history,
		chatdb.CompletionHistoryRow{
			Position:               9,
			Type:                   chatdb.MessageTypeSummary,
			Content:                first.summary,
			SummaryThroughPosition: pgtype.Int4{Int32: first.through, Valid: true},
		},
	)
	reused, err := c.context(t.Context(), history, func(Event) bool { return true })
	if err != nil || reused.summary != "" || calls != 1 {
		t.Fatalf("reuse: %v calls=%d", err, calls)
	}

	for _, m := range reused.tail {
		if m.Position <= first.through {
			t.Fatal("covered history replayed")
		}
	}

	for i := range 8 {
		history = append(
			history,
			chatdb.CompletionHistoryRow{
				Position: int32(i + 10),
				Type:     chatdb.MessageTypeResult,
				Role:     chatdb.MessageRoleUser,
				Content:  strings.Repeat("y", 2000),
			},
		)
	}

	second, err := c.context(t.Context(), history, func(Event) bool { return true })
	if err != nil || second.through <= first.through || calls != 2 {
		t.Fatalf("repeat: %v calls=%d", err, calls)
	}
}

func TestCompactionFailureDoesNotSilentlyDropHistory(t *testing.T) {
	c := &Completion{model: contextModel(func(context.Context, ai.Request) iter.Seq2[string, error] {
		return func(yield func(string, error) bool) { yield("", io.ErrUnexpectedEOF) }
	})}

	history := []chatdb.CompletionHistoryRow{
		{
			Position:               1,
			Type:                   chatdb.MessageTypeSummary,
			Content:                "previous",
			SummaryThroughPosition: pgtype.Int4{Int32: 1, Valid: true},
		},
	}
	for i := range 8 {
		history = append(
			history,
			chatdb.CompletionHistoryRow{
				Position: int32(i + 2),
				Type:     chatdb.MessageTypeResult,
				Role:     chatdb.MessageRoleUser,
				Content:  strings.Repeat("x", 2000),
			},
		)
	}

	if _, err := c.context(t.Context(), history, func(Event) bool { return true }); !errors.Is(err, ErrContextBudget) {
		t.Fatalf("unsafe fallback: %v", err)
	}

	small := history[:2]

	prepared, err := c.context(t.Context(), small, func(Event) bool { return true })
	if err != nil || prepared.summary != "" || !strings.Contains(prepared.request.Messages[1].Content, "previous") {
		t.Fatalf("safe fallback: %v", err)
	}
}

func TestProviderIdleDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &Completion{model: contextModel(func(ctx context.Context, _ ai.Request) iter.Seq2[string, error] {
			return func(yield func(string, error) bool) { <-ctx.Done(); yield("", ctx.Err()) }
		})}
		start := time.Now()

		var got error
		for _, err := range c.stream(t.Context(), ai.Request{}) {
			got = err
		}

		if !errors.Is(got, context.DeadlineExceeded) || time.Since(start) != 20*time.Second {
			t.Fatalf("idle: %v %s", got, time.Since(start))
		}
	})
}

func TestTitleTimeoutAndCancellation(t *testing.T) {
	for _, cancelNow := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			var observed error

			model := contextModel(func(ctx context.Context, _ ai.Request) iter.Seq2[string, error] {
				return func(yield func(string, error) bool) { <-ctx.Done(); observed = ctx.Err(); yield("", observed) }
			})
			c := &Completion{title: model}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			if cancelNow {
				cancel()
			}

			start := time.Now()

			c.generateTitle(ctx, uuid.Nil, uuid.Nil, "prompt")

			if cancelNow {
				if !errors.Is(observed, context.Canceled) || time.Since(start) != 0 {
					t.Fatalf("cancel: %v", observed)
				}
			} else if !errors.Is(observed, context.DeadlineExceeded) || time.Since(start) != 10*time.Second {
				t.Fatalf("timeout: %v", observed)
			}
		})
	}
}
