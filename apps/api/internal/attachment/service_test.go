package attachment

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/storage/storagetest"
)

func fixture(t *testing.T) (*Service, *storagetest.Memory, *pgxpool.Pool, uuid.UUID) {
	t.Helper()

	pool := databasetest.New(t)
	userID := uuid.New()
	if _, err := pool.Exec(
		t.Context(),
		"INSERT INTO users(id,workos_user_id) VALUES($1,$2)",
		userID,
		"user_"+userID.String(),
	); err != nil {
		t.Fatal(err)
	}

	store := storagetest.New()

	return NewService(pool, store, slog.New(slog.DiscardHandler)), store, pool, userID
}

func uploaded(t *testing.T, s *Service, store *storagetest.Memory, u uuid.UUID, data []byte) Upload {
	t.Helper()

	a, err := s.Request(t.Context(), u, "image/png", int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}

	key := strings.TrimPrefix(a.URL, "https://objects.invalid/")
	if err := store.Put(t.Context(), key, "image/png", data); err != nil {
		t.Fatal(err)
	}

	return a
}

func TestLifecycleAndOwnerIsolation(t *testing.T) {
	s, store, pool, u := fixture(t)
	data := imageBytes(t, "image/png")

	upload := uploaded(t, s, store, u, data)
	other := uuid.New()
	if _, err := s.Complete(t.Context(), other, upload.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other completed: %v", err)
	}

	if _, err := s.Read(t.Context(), u, upload.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("pending readable: %v", err)
	}

	ready, err := s.Complete(t.Context(), u, upload.ID)
	if err != nil {
		t.Fatal(err)
	}

	if ready.Width != 2 || ready.Height != 3 {
		t.Fatalf("bad dimensions %+v", ready)
	}

	url, err := s.Read(t.Context(), u, upload.ID)
	if err != nil || !strings.Contains(url, "/ready/") {
		t.Fatalf("ready image uses staging URL: %v", err)
	}

	if _, err := s.Read(t.Context(), other, upload.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other read: %v", err)
	}
	// Reusing the still-valid PUT URL cannot change the ready object.
	staging := strings.TrimPrefix(upload.URL, "https://objects.invalid/")

	_ = store.Put(t.Context(), staging, "text/html", []byte("malicious replacement"))

	var key string
	if err := pool.QueryRow(t.Context(), "SELECT object_key FROM attachments WHERE id=$1", upload.ID).
		Scan(&key); err != nil {
		t.Fatal(err)
	}

	contents, err := store.Get(t.Context(), key, MaxBytes)
	if err != nil || string(contents) != string(data) {
		t.Fatal("ready object was replaceable")
	}

	if _, err := s.Complete(t.Context(), u, upload.ID); err != nil {
		t.Fatal("complete is not idempotent", err)
	}

	if err := s.Delete(t.Context(), u, upload.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Read(t.Context(), u, upload.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal("deleted image remains readable")
	}
}

func queued(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()

	var n int
	if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM object_deletions").Scan(&n); err != nil {
		t.Fatal(err)
	}

	return n
}

func TestFailedObjectDeletionIsQueuedAndRetried(t *testing.T) {
	s, store, pool, u := fixture(t)
	a := uploaded(t, s, store, u, []byte("invalid image"))
	if _, err := s.Complete(t.Context(), u, a.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid image: %v", err)
	}

	if len(store.Keys()) != 0 || queued(t, pool) != 0 {
		t.Fatal("invalid object or its deletion record remains")
	}

	a = uploaded(t, s, store, u, imageBytes(t, "image/png"))
	store.DeleteError = errors.New("R2 unavailable")

	if err := s.Delete(t.Context(), u, a.ID); err != nil {
		t.Fatal(err)
	}

	if len(store.Keys()) != 1 || queued(t, pool) != 1 {
		t.Fatalf("failed deletion was not recorded: keys %v", store.Keys())
	}

	store.DeleteError = nil

	if err := s.deleted.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}

	if len(store.Keys()) != 0 || queued(t, pool) != 0 {
		t.Fatalf("drain left keys %v", store.Keys())
	}
}

func TestSweepsExpireRowsAndOnlyOldUnreferencedObjects(t *testing.T) {
	s, store, pool, u := fixture(t)
	old := time.Now().Add(-25 * time.Hour)

	// Expired pending metadata is removed and its object deleted through the queue.
	expired := uploaded(t, s, store, u, imageBytes(t, "image/png"))
	if _, err := pool.Exec(
		t.Context(),
		"UPDATE attachments SET created_at=clock_timestamp()-interval '25 hours' WHERE id=$1",
		expired.ID,
	); err != nil {
		t.Fatal(err)
	}

	live := uploaded(t, s, store, u, imageBytes(t, "image/png"))

	if err := s.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}

	liveKey := strings.TrimPrefix(live.URL, "https://objects.invalid/")
	if keys := store.Keys(); len(keys) != 1 || keys[0] != liveKey || queued(t, pool) != 0 {
		t.Fatalf("expiry sweep keys: %v", keys)
	}

	// An object PUT through a still-valid URL after its row was deleted never gets a record;
	// the orphan sweep removes it once old, and keeps referenced, recent and foreign keys.
	stray := "u/" + u.String() + "/" + uuid.NewString()
	_ = store.Put(t.Context(), stray, "image/png", []byte("late"))
	_ = store.Put(t.Context(), "unrelated", "image/png", []byte("keep"))

	for _, key := range []string{stray, "unrelated", liveKey} {
		store.Age(key, old)
	}

	recent := "u/" + u.String() + "/" + uuid.NewString()
	_ = store.Put(t.Context(), recent, "image/png", []byte("recent"))

	if err := s.SweepOrphans(t.Context()); err != nil {
		t.Fatal(err)
	}

	keys := store.Keys()
	if len(keys) != 3 || slices.Contains(keys, stray) {
		t.Fatalf("orphan sweep keys: %v", keys)
	}
}

func TestPendingCapAndIssuanceRate(t *testing.T) {
	s, _, pool, u := fixture(t)
	for range 20 {
		if _, err := s.Request(t.Context(), u, "image/png", 100); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := s.Request(t.Context(), u, "image/png", 100); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("pending cap: %v", err)
	}

	if _, err := pool.Exec(t.Context(), "DELETE FROM attachments WHERE user_id=$1", u); err != nil {
		t.Fatal(err)
	}

	for range 10 {
		a, err := s.Request(t.Context(), u, "image/png", 100)
		if err != nil {
			t.Fatal(err)
		}

		if err := s.Delete(t.Context(), u, a.ID); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := s.Request(t.Context(), u, "image/png", 100); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("rate limit: %v", err)
	}
}

func TestSweepStops(t *testing.T) {
	s, _, _, _ := fixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s.RunSweep(ctx)
}
