package chat_test

import (
	"context"
	"errors"
	"iter"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/attachment"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/storage/storagetest"
)

type blockedImageStore struct {
	*storagetest.Memory
	entered chan struct{}
	once    sync.Once
}

func (s *blockedImageStore) Get(ctx context.Context, _ string, _ int64) ([]byte, error) {
	s.once.Do(func() { close(s.entered) })
	<-ctx.Done()

	return nil, ctx.Err()
}

func TestImageRetrievalTimeoutAndCancellation(t *testing.T) {
	for _, cancelRequest := range []bool{false, true} {
		t.Run(map[bool]string{false: "timeout", true: "cancel"}[cancelRequest], func(t *testing.T) {
			f := newFixture(t)
			u := f.user(t)
			memory := storagetest.New()
			uploads := attachment.NewService(f.pool, memory, slog.New(slog.DiscardHandler))
			image := readyImage(t, uploads, memory, u)
			blocked := &blockedImageStore{Memory: memory, entered: make(chan struct{})}
			images := attachment.NewService(f.pool, blocked, slog.New(slog.DiscardHandler))
			f.chats = chat.NewService(f.pool, f.projects, f.credits, images)

			w, err := f.chats.Start(t.Context(), u, "image question", "", image)
			if err != nil {
				t.Fatal(err)
			}

			calls := 0
			model := completionModel(func(context.Context, ai.Request) iter.Seq2[string, error] {
				calls++
				return func(func(string, error) bool) {}
			})
			c := chat.NewCompletion(f.chats, model, nil, time.Millisecond, 100*time.Millisecond)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			run, err := c.Prepare(ctx, u, w.ChatID)
			if err != nil {
				t.Fatal(err)
			}

			done := make(chan error, 1)
			go func() { done <- run(ctx, func(chat.Event) bool { return true }) }()

			<-blocked.entered

			if cancelRequest {
				cancel()
			}

			if err := <-done; err != nil {
				t.Fatal(err)
			}

			rows, err := f.chats.Messages(t.Context(), u, w.ChatID)
			if err != nil {
				t.Fatal(err)
			}

			if calls != 0 || f.remaining(t, u) != 9 {
				t.Fatal("image failure inferred or changed Credits")
			}

			if cancelRequest && len(rows) != 1 {
				t.Fatal("empty cancelled answer saved")
			}

			if !cancelRequest && (len(rows) != 2 || rows[1].CompletionStatus != "timeout") {
				t.Fatalf("timeout not explicit: %+v", rows)
			}

			if _, err := c.Prepare(t.Context(), u, w.ChatID); !errors.Is(err, chat.ErrNoGeneration) {
				t.Fatal("consumed claim released")
			}

			if _, err := f.chats.Retry(t.Context(), u, w.ChatID, rows[0].ID, ""); err != nil {
				t.Fatal(err)
			}

			if _, err := c.Prepare(t.Context(), u, w.ChatID); err != nil {
				t.Fatal("paid retry locked", err)
			}
		})
	}
}

func TestVisionProviderTimeoutSavesIncompletePartial(t *testing.T) {
	f := newFixture(t)
	u := f.user(t)
	store := storagetest.New()
	images := attachment.NewService(f.pool, store, slog.New(slog.DiscardHandler))
	id := readyImage(t, images, store, u)
	f.chats = chat.NewService(f.pool, f.projects, f.credits, images)

	w, err := f.chats.Start(t.Context(), u, "describe", "", id)
	if err != nil {
		t.Fatal(err)
	}

	calls := 0
	model := completionModel(func(ctx context.Context, r ai.Request) iter.Seq2[string, error] {
		return func(yield func(string, error) bool) {
			calls++

			if len(r.Messages[len(r.Messages)-1].Images) != 1 {
				t.Error("missing image")
			}

			yield("partial", nil)
			<-ctx.Done()
			yield("", ctx.Err())
		}
	})
	c := chat.NewCompletion(f.chats, model, nil, time.Millisecond, 100*time.Millisecond)

	run, err := c.Prepare(t.Context(), u, w.ChatID)
	if err != nil {
		t.Fatal(err)
	}

	if err := run(t.Context(), func(chat.Event) bool { return true }); err != nil {
		t.Fatal(err)
	}

	rows, err := f.chats.Messages(t.Context(), u, w.ChatID)
	if err != nil {
		t.Fatal(err)
	}

	if len(rows) != 2 || rows[1].Content != "partial" || rows[1].CompletionStatus != "timeout" || calls != 1 ||
		f.remaining(t, u) != 9 {
		t.Fatalf("vision outcome: %+v calls=%d", rows, calls)
	}
}
