package user_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/auth"
	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// fakeDirectory stands in for WorkOS. It records each link request and returns the
// queued results in order, then nil.
type fakeDirectory struct {
	mu      sync.Mutex
	results []error
	calls   []linkCall
}

// linkCall is one LinkExternalID request: which WorkOS user should hold which Lambda ID.
type linkCall struct {
	workosUserID string
	userID       uuid.UUID
}

func (d *fakeDirectory) LinkExternalID(
	ctx context.Context,
	workosUserID string,
	userID uuid.UUID,
) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if _, ok := ctx.Deadline(); !ok {
		return errors.New("LinkExternalID called without a deadline")
	}

	d.calls = append(d.calls, linkCall{workosUserID: workosUserID, userID: userID})
	if len(d.results) == 0 {
		return nil
	}

	err := d.results[0]
	d.results = d.results[1:]

	return err
}

func (d *fakeDirectory) callCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()

	return len(d.calls)
}

type syncState struct {
	synced   bool
	conflict *string
}

func syncStateOf(t *testing.T, pool *pgxpool.Pool, id uuid.UUID) syncState {
	t.Helper()

	var s syncState

	err := pool.QueryRow(t.Context(), `SELECT workos_external_id_synced_at IS NOT NULL, workos_external_id_conflict FROM users WHERE id = $1`, id).
		Scan(&s.synced, &s.conflict)
	if err != nil {
		t.Fatal(err)
	}

	return s
}

func countUsers(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()

	var n int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM users`).Scan(&n); err != nil {
		t.Fatal(err)
	}

	return n
}

// discardLogs is the logger for tests that don't check what the Service logs.
func discardLogs() *slog.Logger { return slog.New(slog.DiscardHandler) }

// captureLogs returns a logger that writes to the returned buffer.
func captureLogs() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer

	return slog.New(slog.NewTextHandler(&buf, nil)), &buf
}

func TestProvisionCreatesAFreeUserOnceAndReturnsItAfterwards(t *testing.T) {
	users := user.NewService(databasetest.New(t), &fakeDirectory{}, discardLogs())
	ctx := t.Context()

	first, err := users.Provision(ctx, "user_01")
	if err != nil {
		t.Fatal(err)
	}

	if first.ID == uuid.Nil || first.WorkOSUserID != "user_01" || first.Plan != user.PlanFree {
		t.Fatalf("provisioned %+v, want a new Free User for user_01", first)
	}

	again, err := users.Provision(ctx, "user_01")
	if err != nil {
		t.Fatal(err)
	}

	if again != first {
		t.Fatalf("second Provision returned %+v, want %+v", again, first)
	}

	other, err := users.Provision(ctx, "user_02")
	if err != nil {
		t.Fatal(err)
	}

	if other.ID == first.ID {
		t.Fatal("different WorkOS users share a Lambda User")
	}
}

func TestConcurrentFirstProvisionCreatesExactlyOneUserAndSyncsIt(t *testing.T) {
	pool := databasetest.New(t)
	directory := &fakeDirectory{}
	users := user.NewService(pool, directory, discardLogs())

	const callers = 32

	results := make([]user.User, callers)
	errs := make([]error, callers)
	start := make(chan struct{})

	var wg sync.WaitGroup
	for i := range callers {
		wg.Go(func() {
			<-start

			results[i], errs[i] = users.Provision(t.Context(), "user_concurrent")
		})
	}

	close(start)
	wg.Wait()

	for i := range callers {
		if errs[i] != nil {
			t.Fatalf("caller %d: %v", i, errs[i])
		}

		if results[i] != results[0] {
			t.Fatalf("caller %d got %+v, caller 0 got %+v", i, results[i], results[0])
		}
	}

	if n := countUsers(t, pool); n != 1 {
		t.Fatalf("%d Users created, want 1", n)
	}

	if n := directory.callCount(); n < 1 || n > callers {
		t.Fatalf("%d directory calls, want between 1 and %d", n, callers)
	}

	want := linkCall{workosUserID: "user_concurrent", userID: results[0].ID}
	for _, call := range directory.calls {
		if call != want {
			t.Fatalf("directory call %+v, want %+v", call, want)
		}
	}

	if s := syncStateOf(t, pool, results[0].ID); !s.synced || s.conflict != nil {
		t.Fatalf("sync state %+v, want synced", s)
	}

	before := directory.callCount()

	if _, err := users.Provision(t.Context(), "user_concurrent"); err != nil {
		t.Fatal(err)
	}

	if n := directory.callCount(); n != before {
		t.Fatalf("synced User made %d more directory calls", n-before)
	}
}

func TestProvisionSyncsTheExternalIDOnceThenMakesNoDirectoryCalls(t *testing.T) {
	pool := databasetest.New(t)
	directory := &fakeDirectory{}
	users := user.NewService(pool, directory, discardLogs())

	created, err := users.Provision(t.Context(), "user_sync")
	if err != nil {
		t.Fatal(err)
	}

	want := linkCall{workosUserID: "user_sync", userID: created.ID}
	if directory.callCount() != 1 || directory.calls[0] != want {
		t.Fatalf("directory calls %+v, want one: %+v", directory.calls, want)
	}

	if s := syncStateOf(t, pool, created.ID); !s.synced || s.conflict != nil {
		t.Fatalf("sync state %+v, want synced", s)
	}

	for range 3 {
		if _, err := users.Provision(t.Context(), "user_sync"); err != nil {
			t.Fatal(err)
		}
	}

	if n := directory.callCount(); n != 1 {
		t.Fatalf("%d directory calls, want 1", n)
	}
}

func TestProvisionSucceedsWhenTheSyncFailsAndRetriesItNextTime(t *testing.T) {
	pool := databasetest.New(t)
	directory := &fakeDirectory{results: []error{errors.New("WorkOS unavailable")}}
	logger, logs := captureLogs()
	users := user.NewService(pool, directory, logger)

	created, err := users.Provision(t.Context(), "user_retry")
	if err != nil {
		t.Fatalf("Provision failed with the sync: %v", err)
	}

	if n := countUsers(t, pool); n != 1 {
		t.Fatalf("%d Users, want 1", n)
	}

	if s := syncStateOf(t, pool, created.ID); s.synced || s.conflict != nil {
		t.Fatalf("sync state %+v after a transient failure, want pending", s)
	}

	if !strings.Contains(logs.String(), "level=WARN") {
		t.Fatalf("transient failure not logged at WARN: %s", logs)
	}

	again, err := users.Provision(t.Context(), "user_retry")
	if err != nil {
		t.Fatal(err)
	}

	if again != created {
		t.Fatalf("retry returned %+v, want %+v", again, created)
	}

	if n := directory.callCount(); n != 2 {
		t.Fatalf("%d directory calls, want 2", n)
	}

	if s := syncStateOf(t, pool, created.ID); !s.synced || s.conflict != nil {
		t.Fatalf("sync state %+v after the retry, want synced", s)
	}

	if n := countUsers(t, pool); n != 1 {
		t.Fatalf("%d Users, want 1", n)
	}
}

func TestProvisionRecordsAnExternalIDConflictAndNeverRetriesIt(t *testing.T) {
	pool := databasetest.New(t)
	directory := &fakeDirectory{results: []error{
		&auth.ExternalIDConflictError{WorkOSUserID: "user_conflict", ExternalID: "legacy-id"},
	}}
	logger, logs := captureLogs()
	users := user.NewService(pool, directory, logger)

	created, err := users.Provision(t.Context(), "user_conflict")
	if err != nil {
		t.Fatalf("Provision failed with the conflict: %v", err)
	}

	s := syncStateOf(t, pool, created.ID)
	if s.synced || s.conflict == nil || *s.conflict != "legacy-id" {
		t.Fatalf("sync state %+v, want conflict legacy-id", s)
	}

	logged := logs.String()
	for _, want := range []string{"level=ERROR", created.ID.String(), "user_conflict", "legacy-id"} {
		if !strings.Contains(logged, want) {
			t.Fatalf("conflict log missing %q: %s", want, logged)
		}
	}

	for range 3 {
		if _, err := users.Provision(t.Context(), "user_conflict"); err != nil {
			t.Fatal(err)
		}
	}

	if n := directory.callCount(); n != 1 {
		t.Fatalf("%d directory calls, want 1", n)
	}
}

func TestProvisionReturnsTheStoredPlan(t *testing.T) {
	pool := databasetest.New(t)
	users := user.NewService(pool, &fakeDirectory{}, discardLogs())

	created, err := users.Provision(t.Context(), "user_pro")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := pool.Exec(
		t.Context(),
		`UPDATE users SET plan = 'pro' WHERE id = $1`,
		created.ID,
	); err != nil {
		t.Fatal(err)
	}

	got, err := users.Provision(t.Context(), "user_pro")
	if err != nil {
		t.Fatal(err)
	}

	if got.Plan != user.PlanPro {
		t.Fatalf("Plan = %q, want pro", got.Plan)
	}
}

func TestProvisionRejectsAnEmptyWorkOSUserID(t *testing.T) {
	if _, err := user.NewService(databasetest.New(t), &fakeDirectory{}, discardLogs()).
		Provision(t.Context(), ""); err == nil {
		t.Fatal("want an error for an empty WorkOS user ID")
	}
}
