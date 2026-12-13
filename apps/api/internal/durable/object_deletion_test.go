package durable_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/attachment"
	"github.com/Glioh/lambda/apps/api/internal/durable"
	"github.com/Glioh/lambda/apps/api/internal/storage"
	"github.com/Glioh/lambda/apps/api/internal/storage/storagetest"
)

// failingDeletes fails the next n deletes of one key and counts deletes per key.
type failingDeletes struct {
	*storagetest.Memory

	mu      sync.Mutex
	key     string
	n       int
	deletes map[string]int
}

func (f *failingDeletes) Delete(ctx context.Context, key string) error {
	f.mu.Lock()
	f.deletes[key]++

	if key == f.key && f.n > 0 {
		f.n--
		f.mu.Unlock()

		return errors.New("transient R2 failure")
	}
	f.mu.Unlock()

	return f.Memory.Delete(ctx, key)
}

func (f *failingDeletes) count(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.deletes[key]
}

// TestScheduledObjectDeletionRetriesRecordedKeys runs the object_deletions job as a Temporal
// Schedule against real PostgreSQL and a fake object store. It covers a crash between the row
// deletion's commit and the object delete, a transient storage failure that outlasts the
// immediate attempt, and an idempotent delete of an object that is already gone.
func TestScheduledObjectDeletionRetriesRecordedKeys(t *testing.T) {
	e := newEnv(t)
	logger := slog.New(slog.DiscardHandler)
	store := &failingDeletes{Memory: storagetest.New(), deletes: map[string]int{}}
	attachments := attachment.NewService(e.pool, store, logger)

	u, err := e.users.Provision(t.Context(), "deletion_"+uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}

	upload := func() (uuid.UUID, string) {
		t.Helper()

		a, err := attachments.Request(t.Context(), u.ID, "image/png", 4)
		if err != nil {
			t.Fatal(err)
		}

		key := strings.TrimPrefix(a.URL, "https://objects.invalid/")
		if err := store.Put(t.Context(), key, "image/png", []byte("data")); err != nil {
			t.Fatal(err)
		}

		return a.ID, key
	}

	// Crash between commit and delete: the row deletion commits but its process never attempts
	// the object delete.
	crashedID, crashedKey := upload()
	if _, err := e.pool.Exec(t.Context(), `DELETE FROM attachments WHERE id = $1`, crashedID); err != nil {
		t.Fatal(err)
	}

	// Transient failure: the immediate attempt and the first scheduled attempt both fail.
	flakyID, flakyKey := upload()

	store.mu.Lock()
	store.key, store.n = flakyKey, 2
	store.mu.Unlock()

	if err := attachments.Delete(t.Context(), u.ID, flakyID); err != nil {
		t.Fatal(err)
	}

	// Idempotent re-delete: a recorded object that is already gone.
	deletions := storage.NewDeletions(e.pool, store, storage.DeletionRetry{Base: time.Second}, logger)
	goneKey := "u/" + u.ID.String() + "/" + uuid.NewString()

	if err := deletions.Enqueue(t.Context(), goneKey); err != nil {
		t.Fatal(err)
	}

	if n := e.count(t, `SELECT count(*) FROM object_deletions`); n != 3 || len(store.Keys()) != 2 {
		t.Fatalf("setup: %d records, keys %v", n, store.Keys())
	}

	name := "test_deletions_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	job := durable.Job{Name: name, Every: time.Second, Timeout: 10 * time.Second, Run: deletions.Drain}

	e.worker(t, durable.WorkerOptions{}, []durable.Job{job}, nil)

	if err := e.client.EnsureSchedules(t.Context(), []durable.Job{job}); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = e.raw.ScheduleClient().GetHandle(context.WithoutCancel(t.Context()), "maintenance/"+name).
			Delete(context.WithoutCancel(t.Context()))
	})

	deadline := time.Now().Add(45 * time.Second)
	for e.count(t, `SELECT count(*) FROM object_deletions`) != 0 && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
	}

	if n := e.count(t, `SELECT count(*) FROM object_deletions`); n != 0 || len(store.Keys()) != 0 {
		t.Fatalf("scheduled drain left %d records and keys %v", n, store.Keys())
	}

	if store.count(crashedKey) != 1 || store.count(flakyKey) != 3 || store.count(goneKey) != 1 {
		t.Fatalf("delete attempts: crashed %d, flaky %d, gone %d",
			store.count(crashedKey), store.count(flakyKey), store.count(goneKey))
	}
}
