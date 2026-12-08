package chat_test

import (
	"context"
	"iter"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/chat"
)

func TestCheckpointInvalidationAtHistoryBoundaries(t *testing.T) {
	for _, operation := range []string{"edit", "retry"} {
		for _, boundary := range []string{"before", "at", "after"} {
			t.Run(operation+"/"+boundary, func(t *testing.T) {
				f := newFixture(t)
				u := f.user(t)
				w := f.start(t, u, "first")

				rows, err := f.chats.Messages(t.Context(), u, w.ChatID)
				if err != nil {
					t.Fatal(err)
				}

				first := rows[0].ID

				f.answer(t, w.ChatID, chat.TypeResult, "answer")

				middle, err := f.chats.Send(t.Context(), u, w.ChatID, "middle", "")
				if err != nil {
					t.Fatal(err)
				}

				f.answer(t, w.ChatID, chat.TypeResult, "answer")

				last, err := f.chats.Send(t.Context(), u, w.ChatID, "last", "")
				if err != nil {
					t.Fatal(err)
				}

				checkpoint := f.answer(t, w.ChatID, chat.TypeSummary, "checkpoint")
				if _, err := f.pool.Exec(
					t.Context(),
					"UPDATE messages SET summary_through_position=3 WHERE id=$1",
					checkpoint,
				); err != nil {
					t.Fatal(err)
				}

				target := map[string]uuid.UUID{"before": first, "at": middle.ID, "after": last.ID}[boundary]
				if operation == "edit" {
					_, err = f.chats.Edit(t.Context(), u, w.ChatID, target, "edited", "")
				} else {
					_, err = f.chats.Retry(t.Context(), u, w.ChatID, target, "")
				}

				if err != nil {
					t.Fatal(err)
				}

				var exists bool
				if err := f.pool.QueryRow(t.Context(), "SELECT EXISTS(SELECT 1 FROM messages WHERE id=$1)", checkpoint).
					Scan(&exists); err != nil {
					t.Fatal(err)
				}

				want := boundary == "after" || (operation == "retry" && boundary == "at")
				if exists != want {
					t.Fatalf("checkpoint exists=%v want=%v", exists, want)
				}

				if f.remaining(t, u) != 6 {
					t.Fatal("history mutation must spend one Credit")
				}
			})
		}
	}
}

func TestCancellationDuringCompactionPreservesCheckpoint(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)

	w := f.start(t, u, "first")
	checkpoint := f.answer(t, w.ChatID, chat.TypeSummary, "previous")
	if _, err := f.pool.Exec(
		t.Context(),
		"UPDATE messages SET summary_through_position=1 WHERE id=$1",
		checkpoint,
	); err != nil {
		t.Fatal(err)
	}

	for range 8 {
		f.answer(t, w.ChatID, chat.TypeResult, strings.Repeat("x", 2000))
	}

	entered := make(chan struct{})
	calls := 0
	model := completionModel(func(ctx context.Context, _ ai.Request) iter.Seq2[string, error] {
		return func(yield func(string, error) bool) { calls++; close(entered); <-ctx.Done(); yield("", ctx.Err()) }
	})
	c := chat.NewCompletion(f.chats, model, nil, time.Second, time.Second)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	run, err := c.Prepare(ctx, u, w.ChatID)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- run(ctx, func(chat.Event) bool { return true }) }()

	<-entered
	cancel()

	if err := <-done; err != nil {
		t.Fatal(err)
	}

	var count int
	if err := f.pool.QueryRow(t.Context(), "SELECT count(*) FROM messages WHERE chat_id=$1 AND type='summary' AND content='previous'", w.ChatID).
		Scan(&count); err != nil {
		t.Fatal(err)
	}

	if count != 1 || calls != 1 || f.remaining(t, u) != 9 {
		t.Fatalf("checkpoint=%d provider calls=%d", count, calls)
	}

	rows, err := f.chats.Messages(t.Context(), u, w.ChatID)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := f.chats.Retry(t.Context(), u, w.ChatID, rows[0].ID, ""); err != nil {
		t.Fatal(err)
	}

	if _, err := c.Prepare(t.Context(), u, w.ChatID); err != nil {
		t.Fatalf("paid retry locked: %v", err)
	}
}

func TestHistoryMutationDuringCompactionDiscardsStaleCheckpoint(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)

	w := f.start(t, u, "first")
	previous := f.answer(t, w.ChatID, chat.TypeSummary, "previous")
	if _, err := f.pool.Exec(
		t.Context(),
		"UPDATE messages SET summary_through_position=1 WHERE id=$1",
		previous,
	); err != nil {
		t.Fatal(err)
	}

	for range 7 {
		f.answer(t, w.ChatID, chat.TypeResult, strings.Repeat("x", 2000))
	}

	prompt, err := f.chats.Send(t.Context(), u, w.ChatID, "current prompt", "")
	if err != nil {
		t.Fatal(err)
	}

	entered, release := make(chan struct{}), make(chan struct{})
	calls := 0
	model := completionModel(func(_ context.Context, r ai.Request) iter.Seq2[string, error] {
		return func(yield func(string, error) bool) {
			calls++

			if r.MaxTokens == 600 {
				close(entered)
				<-release
				yield("stale checkpoint", nil)
			} else {
				yield("stale answer", nil)
			}
		}
	})
	c := chat.NewCompletion(f.chats, model, nil, time.Second, time.Second)

	run, err := c.Prepare(t.Context(), u, w.ChatID)
	if err != nil {
		t.Fatal(err)
	}

	finished := make(chan error, 1)
	go func() { finished <- run(t.Context(), func(chat.Event) bool { return true }) }()

	<-entered

	if _, err := f.chats.Edit(t.Context(), u, w.ChatID, prompt.ID, "edited prompt", ""); err != nil {
		t.Fatal(err)
	}

	close(release)

	if err := <-finished; err != nil {
		t.Fatal(err)
	}

	var stale int
	if err := f.pool.QueryRow(t.Context(), "SELECT count(*) FROM messages WHERE chat_id=$1 AND content IN ('stale checkpoint','stale answer')", w.ChatID).
		Scan(&stale); err != nil {
		t.Fatal(err)
	}

	if stale != 0 || calls != 2 || f.remaining(t, u) != 7 {
		t.Fatalf("stale=%d model calls=%d", stale, calls)
	}

	var preserved bool
	if err := f.pool.QueryRow(t.Context(), "SELECT EXISTS(SELECT 1 FROM messages WHERE id=$1)", previous).
		Scan(&preserved); err != nil {
		t.Fatal(err)
	}

	if !preserved {
		t.Fatal("concurrent edit removed unaffected checkpoint")
	}
}
