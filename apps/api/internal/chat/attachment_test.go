package chat_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"iter"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/attachment"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/storage/storagetest"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

func readyImage(t *testing.T, s *attachment.Service, store *storagetest.Memory, u user.User) uuid.UUID {
	t.Helper()

	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}

	upload, err := s.Request(t.Context(), u.ID, "image/png", int64(b.Len()))
	if err != nil {
		t.Fatal(err)
	}

	key := "u/" + u.ID.String() + "/" + upload.ID.String()
	if err := store.Put(t.Context(), key, "image/png", b.Bytes()); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Complete(t.Context(), u.ID, upload.ID); err != nil {
		t.Fatal(err)
	}

	return upload.ID
}

func TestAttachmentLinkingIsAtomicAndSingleUse(t *testing.T) {
	f := newFixture(t)
	store := storagetest.New()
	attachments := attachment.NewService(f.pool, store, slog.New(slog.DiscardHandler))
	f.projects = project.NewService(f.pool, attachments)
	f.chats = chat.NewService(f.pool, f.projects, f.credits, attachments)

	u, other := f.user(t), f.user(t)
	id := readyImage(t, attachments, store, u)
	if _, err := f.chats.Start(t.Context(), other, "stolen", "", id); !errors.Is(err, attachment.ErrInvalid) {
		t.Fatalf("foreign image: %v", err)
	}

	if f.remaining(t, other) != 10 {
		t.Fatal("failed association spent a Credit")
	}

	w, err := f.chats.Start(t.Context(), u, "", "image-start", id)
	if err != nil {
		t.Fatal(err)
	}

	again, err := f.chats.Start(t.Context(), u, "", "image-start", id)
	if err != nil || again.ID != w.ID {
		t.Fatalf("idempotency failed: %v", err)
	}

	if f.remaining(t, u) != 9 {
		t.Fatal("replay spent a Credit")
	}

	if _, err := f.chats.Send(t.Context(), u, w.ChatID, "reuse", "", id); !errors.Is(err, attachment.ErrInvalid) {
		t.Fatalf("reused image: %v", err)
	}

	if f.remaining(t, u) != 9 {
		t.Fatal("failed send spent a Credit")
	}

	messages, err := f.chats.Messages(t.Context(), u, w.ChatID)
	if err != nil || len(messages) != 1 || len(messages[0].Attachments) != 1 {
		t.Fatalf("attachment history: %+v %v", messages, err)
	}

	model := completionModel(func(_ context.Context, r ai.Request) iter.Seq2[string, error] {
		return func(yield func(string, error) bool) {
			prompt := r.Messages[len(r.Messages)-1]
			if len(prompt.Images) != 1 || len(prompt.Images[0]) < 22 ||
				prompt.Images[0][:22] != "data:image/png;base64," {
				t.Error("model did not receive inline image")
			}

			yield("image answer", nil)
		}
	})
	completion := chat.NewCompletion(f.chats, model, nil, time.Second, 2*time.Second)

	run, err := completion.Prepare(t.Context(), u, w.ChatID)
	if err != nil {
		t.Fatal(err)
	}

	if err := run(t.Context(), func(chat.Event) bool { return true }); err != nil {
		t.Fatal(err)
	}

	if err := f.projects.Delete(t.Context(), u.ID, w.ID); err != nil {
		t.Fatal(err)
	}

	if len(store.Keys()) != 0 {
		t.Fatal("Workspace deletion left objects behind")
	}
}

func TestConcurrentChatsCannotConsumeTheSameAttachment(t *testing.T) {
	f := newFixture(t)
	store := storagetest.New()
	attachments := attachment.NewService(f.pool, store, slog.New(slog.DiscardHandler))
	f.chats = chat.NewService(f.pool, f.projects, f.credits, attachments)
	u := f.user(t)
	id := readyImage(t, attachments, store, u)

	var wg sync.WaitGroup

	results := make(chan error, 2)

	for range 2 {
		wg.Go(func() { _, err := f.chats.Start(t.Context(), u, "prompt", "", id); results <- err })
	}

	wg.Wait()
	close(results)

	successes := 0

	for err := range results {
		if err == nil {
			successes++
		} else if !errors.Is(err, attachment.ErrInvalid) {
			t.Fatal(err)
		}
	}

	if successes != 1 || f.remaining(t, u) != 9 {
		t.Fatalf("successes=%d remaining=%d", successes, f.remaining(t, u))
	}
}
