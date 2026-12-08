package chat_test

import (
	"context"
	"errors"
	"iter"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/usage"
)

func TestLastCreditAllowsOnlyOnePaidInference(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "first")

	var calls atomic.Int32

	model := completionModel(func(context.Context, ai.Request) iter.Seq2[string, error] {
		return func(yield func(string, error) bool) { calls.Add(1); yield("answer", nil) }
	})
	c := chat.NewCompletion(f.chats, model, nil, time.Second, time.Second)

	run, err := c.Prepare(t.Context(), u, w.ChatID)
	if err != nil {
		t.Fatal(err)
	}

	if err := run(t.Context(), func(chat.Event) bool { return true }); err != nil {
		t.Fatal(err)
	}

	calls.Store(0)

	if _, err := f.pool.Exec(
		t.Context(),
		`UPDATE credit_usage SET credits_used = 9 WHERE user_id = $1`,
		u.ID,
	); err != nil {
		t.Fatal(err)
	}

	const senders = 8

	gate := make(chan struct{})

	results := make(chan error, senders)

	var wg sync.WaitGroup
	for range senders {
		wg.Go(func() {
			<-gate

			if _, err := f.chats.Send(t.Context(), u, w.ChatID, "last credit", ""); err != nil {
				results <- err
				return
			}

			run, err := c.Prepare(t.Context(), u, w.ChatID)
			if err == nil {
				err = run(t.Context(), func(chat.Event) bool { return true })
			}

			results <- err
		})
	}

	close(gate)
	wg.Wait()
	close(results)

	accepted := 0

	for err := range results {
		switch {
		case err == nil:
			accepted++
		case !errors.Is(err, usage.ErrCreditsExhausted):
			t.Fatal(err)
		}
	}

	if accepted != 1 || calls.Load() != 1 || f.remaining(t, u) != 0 || len(f.history(t, u, w.ChatID)) != 4 {
		t.Fatalf("accepted=%d provider calls=%d", accepted, calls.Load())
	}
}

func TestConcurrentChatsKeepProviderHistoryIsolated(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	first, second := f.start(t, u, "private first"), f.start(t, u, "private second")
	requests := make(chan ai.Request, 2)
	model := completionModel(func(_ context.Context, r ai.Request) iter.Seq2[string, error] {
		return func(yield func(string, error) bool) { requests <- r; yield("answer", nil) }
	})
	c := chat.NewCompletion(f.chats, model, nil, time.Second, time.Second)
	gate := make(chan struct{})
	results := make(chan error, 2)

	var wg sync.WaitGroup
	for _, w := range []project.Workspace{first, second} {
		wg.Go(func() {
			<-gate

			run, err := c.Prepare(t.Context(), u, w.ChatID)
			if err == nil {
				err = run(t.Context(), func(chat.Event) bool { return true })
			}

			results <- err
		})
	}

	close(gate)
	wg.Wait()
	close(results)
	close(requests)

	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}

	seen := make(map[string]bool)

	for r := range requests {
		if len(r.Messages) != 2 || r.Messages[0].Role != ai.RoleSystem || r.Messages[1].Role != ai.RoleUser {
			t.Fatalf("unexpected provider history: %+v", r.Messages)
		}

		seen[r.Messages[1].Content] = true
	}

	if len(seen) != 2 || !seen["private first"] || !seen["private second"] || f.remaining(t, u) != 8 {
		t.Fatal("provider history crossed Chat boundaries or charged twice")
	}
}

func TestSimultaneousCompletionClaims(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "prompt")
	c := chat.NewCompletion(f.chats, nil, nil, time.Second, time.Second)
	gate := make(chan struct{})
	results := make(chan error, 2)

	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() { <-gate; _, err := c.Prepare(t.Context(), u, w.ChatID); results <- err })
	}

	close(gate)
	wg.Wait()
	close(results)

	claimed, conflicts := 0, 0

	for err := range results {
		switch {
		case err == nil:
			claimed++
		case errors.Is(err, chat.ErrNoGeneration):
			conflicts++
		default:
			t.Fatal(err)
		}
	}

	if claimed != 1 || conflicts != 1 || f.remaining(t, u) != 9 {
		t.Fatalf("claimed=%d conflicts=%d", claimed, conflicts)
	}
}

func TestDeleteDuringInferenceDiscardsAnswer(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "prompt")
	entered, release := make(chan struct{}), make(chan struct{})
	model := completionModel(func(context.Context, ai.Request) iter.Seq2[string, error] {
		return func(yield func(string, error) bool) { close(entered); <-release; yield("answer", nil) }
	})
	c := chat.NewCompletion(f.chats, model, nil, time.Second, time.Second)

	run, err := c.Prepare(t.Context(), u, w.ChatID)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- run(t.Context(), func(chat.Event) bool { return true }) }()

	<-entered

	if err := f.projects.Delete(t.Context(), u.ID, w.ID); err != nil {
		t.Fatal(err)
	}

	close(release)

	if err := <-done; err != nil {
		t.Fatal(err)
	}

	if _, err := f.chats.Messages(t.Context(), u, w.ChatID); !errors.Is(err, chat.ErrNotFound) {
		t.Fatalf("resurrected: %v", err)
	}

	if f.remaining(t, u) != 9 {
		t.Fatal("refunded deletion")
	}
}

func TestTitleJoinsBeforeDoneAndKeepsManualRename(t *testing.T) {
	for _, failure := range []bool{false, true} {
		t.Run(map[bool]string{false: "rename", true: "provider failure"}[failure], func(t *testing.T) {
			f := newFixture(t)
			u := f.user(t)
			w := f.start(t, u, "prompt")
			entered, release := make(chan struct{}), make(chan struct{})
			title := completionModel(func(context.Context, ai.Request) iter.Seq2[string, error] {
				return func(yield func(string, error) bool) {
					close(entered)
					<-release

					if failure {
						yield("", errors.New("title failed"))
						return
					}

					yield("automatic", nil)
				}
			})
			model := completionModel(func(context.Context, ai.Request) iter.Seq2[string, error] {
				return func(yield func(string, error) bool) { <-entered; yield("answer", nil) }
			})
			c := chat.NewCompletion(f.chats, model, title, time.Second, time.Second)

			run, err := c.Prepare(t.Context(), u, w.ChatID)
			if err != nil {
				t.Fatal(err)
			}

			doneSeen := false
			err = run(t.Context(), func(e chat.Event) bool {
				if e.Kind == "token" {
					if _, err := f.projects.Rename(t.Context(), u.ID, w.ID, "manual"); err != nil {
						t.Error(err)
					}

					close(release)
				}

				if e.Kind == "done" {
					doneSeen = true

					saved, err := f.projects.Get(t.Context(), u.ID, w.ID)
					if err != nil || saved.Name != "manual" {
						t.Errorf("title overwrote rename: %+v %v", saved, err)
					}
				}

				return true
			})
			if err != nil || !doneSeen || f.remaining(t, u) != 9 {
				t.Fatalf("completion: %v done=%v", err, doneSeen)
			}
		})
	}
}

func TestTitleFinishesBeforeDone(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	w := f.start(t, u, "prompt")
	release := make(chan struct{})
	title := completionModel(func(context.Context, ai.Request) iter.Seq2[string, error] {
		return func(yield func(string, error) bool) { <-release; yield("automatic", nil) }
	})
	model := completionModel(func(context.Context, ai.Request) iter.Seq2[string, error] {
		return func(yield func(string, error) bool) { yield("answer", nil) }
	})
	c := chat.NewCompletion(f.chats, model, title, time.Second, time.Second)

	run, err := c.Prepare(t.Context(), u, w.ChatID)
	if err != nil {
		t.Fatal(err)
	}

	completion := make(chan struct{})
	doneEvent := make(chan struct{})

	finished := make(chan error, 1)
	go func() {
		finished <- run(t.Context(), func(e chat.Event) bool {
			if e.Kind == "completion" {
				close(completion)
			}

			if e.Kind == "done" {
				close(doneEvent)
			}

			return true
		})
	}()

	<-completion

	select {
	case <-doneEvent:
		t.Error("DONE preceded title completion")
	default:
	}

	close(release)

	if err := <-finished; err != nil {
		t.Fatal(err)
	}

	workspace, err := f.projects.Get(t.Context(), u.ID, w.ID)
	if err != nil || workspace.Name != "automatic" {
		t.Fatalf("title missing at DONE: %+v %v", workspace, err)
	}
}
