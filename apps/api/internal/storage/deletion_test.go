package storage_test

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/storage"
	"github.com/Glioh/lambda/apps/api/internal/storage/storagetest"
)

// flaky fails the next failures deletes and counts every delete per key.
type flaky struct {
	*storagetest.Memory

	mu       sync.Mutex
	failures int
	deletes  map[string]int
}

func newFlaky() *flaky { return &flaky{Memory: storagetest.New(), deletes: map[string]int{}} }

func (f *flaky) Delete(ctx context.Context, key string) error {
	f.mu.Lock()
	f.deletes[key]++

	if f.failures > 0 {
		f.failures--
		f.mu.Unlock()

		return errors.New("transient storage failure")
	}
	f.mu.Unlock()

	return f.Memory.Delete(ctx, key)
}

func (f *flaky) fail(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.failures = n
}

func (f *flaky) count(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.deletes[key]
}

type record struct {
	attempts int
	due      bool
}

func lookup(t *testing.T, pool *pgxpool.Pool, key string) (record, bool) {
	t.Helper()

	var r record

	err := pool.QueryRow(t.Context(),
		`SELECT attempts, next_attempt_at <= clock_timestamp() FROM object_deletions WHERE object_key = $1`, key).
		Scan(&r.attempts, &r.due)
	if err != nil {
		return record{}, false
	}

	return r, true
}

func makeDue(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	if _, err := pool.Exec(t.Context(), `UPDATE object_deletions SET next_attempt_at = clock_timestamp()`); err != nil {
		t.Fatal(err)
	}
}

// attachmentKey inserts a User with one pending Attachment row and its object.
func attachmentKey(t *testing.T, pool *pgxpool.Pool, store storage.Store) (userID uuid.UUID, key string) {
	t.Helper()

	userID = uuid.New()
	key = "u/" + userID.String() + "/" + uuid.NewString()

	if _, err := pool.Exec(t.Context(), `INSERT INTO users (id, workos_user_id) VALUES ($1, $2)`,
		userID, "user_"+userID.String()); err != nil {
		t.Fatal(err)
	}

	if _, err := pool.Exec(t.Context(),
		`INSERT INTO attachments (user_id, object_key, mime_type, byte_size) VALUES ($1, $2, 'image/png', 1)`,
		userID, key); err != nil {
		t.Fatal(err)
	}

	if err := store.Put(t.Context(), key, "image/png", []byte{1}); err != nil {
		t.Fatal(err)
	}

	return userID, key
}

func TestCascadeRecordsDeletionAndDrainRetriesTransientFailures(t *testing.T) {
	pool := databasetest.New(t)
	store := newFlaky()
	queue := storage.NewDeletions(pool, store, storage.DeletionRetry{Base: time.Hour}, slog.New(slog.DiscardHandler))
	userID, key := attachmentKey(t, pool, store)

	// Account deletion cascades to the Attachment; the trigger records the key in that transaction.
	if _, err := pool.Exec(t.Context(), `DELETE FROM users WHERE id = $1`, userID); err != nil {
		t.Fatal(err)
	}

	if r, ok := lookup(t, pool, key); !ok || r.attempts != 0 || !r.due {
		t.Fatalf("cascade did not record a due deletion: %+v %v", r, ok)
	}

	store.fail(1)

	if err := queue.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}

	// The failure is recorded with backoff: the next pass does not retry it early.
	if r, ok := lookup(t, pool, key); !ok || r.attempts != 1 || r.due {
		t.Fatalf("failed attempt not backed off: %+v %v", r, ok)
	}

	if err := queue.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}

	if store.count(key) != 1 {
		t.Fatalf("record retried before its backoff: %d deletes", store.count(key))
	}

	makeDue(t, pool)

	if err := queue.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}

	if _, ok := lookup(t, pool, key); ok || len(store.Keys()) != 0 {
		t.Fatalf("retry did not delete the object: keys %v", store.Keys())
	}
}

func TestDeletionIsIdempotent(t *testing.T) {
	pool := databasetest.New(t)
	store := newFlaky()
	queue := storage.NewDeletions(pool, store, storage.DeletionRetry{}, slog.New(slog.DiscardHandler))
	gone := "u/" + uuid.NewString() + "/" + uuid.NewString()

	// The object is already gone (an earlier attempt deleted it but lost its record removal).
	if err := queue.Enqueue(t.Context(), gone, gone); err != nil {
		t.Fatal(err)
	}

	if err := queue.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}

	if _, ok := lookup(t, pool, gone); ok {
		t.Fatal("missing object was not treated as deleted")
	}

	// A second immediate attempt and a re-enqueue of the same key are harmless.
	queue.Delete(t.Context(), gone)

	if err := queue.Enqueue(t.Context(), gone); err != nil {
		t.Fatal(err)
	}

	queue.Delete(t.Context(), gone)

	if _, ok := lookup(t, pool, gone); ok {
		t.Fatal("re-delete left a record")
	}
}

func TestExhaustedDeletionIsParkedNotDropped(t *testing.T) {
	pool := databasetest.New(t)
	store := newFlaky()
	queue := storage.NewDeletions(pool, store, storage.DeletionRetry{MaxAttempts: 2}, slog.New(slog.DiscardHandler))
	key := "u/" + uuid.NewString() + "/" + uuid.NewString()

	_ = store.Put(t.Context(), key, "image/png", []byte{1})

	if err := queue.Enqueue(t.Context(), key); err != nil {
		t.Fatal(err)
	}

	store.fail(10)

	for range 3 {
		if err := queue.Drain(t.Context()); err != nil {
			t.Fatal(err)
		}

		makeDue(t, pool)
	}

	if r, ok := lookup(t, pool, key); !ok || r.attempts != 2 || store.count(key) != 2 {
		t.Fatalf("exhausted record: %+v %v after %d deletes", r, ok, store.count(key))
	}
}

func TestConcurrentDrainsDeleteEachObjectOnce(t *testing.T) {
	pool := databasetest.New(t)
	store := newFlaky()
	queue := storage.NewDeletions(pool, store, storage.DeletionRetry{}, slog.New(slog.DiscardHandler))

	keys := make([]string, 250)
	for i := range keys {
		keys[i] = "u/" + uuid.NewString() + "/" + uuid.NewString()
		_ = store.Put(t.Context(), keys[i], "image/png", []byte{1})
	}

	if err := queue.Enqueue(t.Context(), keys...); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup

	errs := make(chan error, 4)

	for range 4 {
		wg.Go(func() { errs <- queue.Drain(t.Context()) })
	}

	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}

	for _, key := range keys {
		if n := store.count(key); n != 1 {
			t.Fatalf("key deleted %d times", n)
		}
	}

	if len(store.Keys()) != 0 {
		t.Fatalf("drains left %d objects", len(store.Keys()))
	}
}
