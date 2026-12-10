package sandbox_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/sandbox/sandboxtest"
)

// clock is a settable time source shared with the service under test.
type clock struct{ nanos atomic.Int64 }

func newClock() *clock {
	c := &clock{}
	c.nanos.Store(time.Now().UnixNano())

	return c
}

func (c *clock) Now() time.Time          { return time.Unix(0, c.nanos.Load()) }
func (c *clock) Advance(d time.Duration) { c.nanos.Add(int64(d)) }

func sweepFixture(t *testing.T) (*fixture, *clock) {
	t.Helper()

	clk := newClock()

	return newFixtureWith(t, func(c *sandbox.Config) {
		c.Sweep = sandbox.SweepConfig{
			Now: clk.Now, BackoffBase: 5 * time.Second, BackoffCap: 40 * time.Second, AlertAfterAttempts: 3,
			Interval: 10 * time.Millisecond,
		}
	}), clk
}

func (f *fixture) sweep(t *testing.T) sandbox.SweepResult {
	t.Helper()

	res, err := f.svc.SweepOnce(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	return res
}

func (f *fixture) expire(t *testing.T, runID uuid.UUID) {
	t.Helper()

	if _, err := f.pool.Exec(
		t.Context(), `UPDATE sandbox_allocations SET expires_at = now() - interval '1 second' WHERE run_id = $1`, runID,
	); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) allocation(t *testing.T, runID uuid.UUID) sandbox.Allocation {
	t.Helper()

	a, err := f.svc.Allocation(t.Context(), runID)
	if err != nil {
		t.Fatal(err)
	}

	return a
}

func unavailable() error {
	return &sandbox.ProviderError{Op: "destroy", Class: "unavailable", Status: 503}
}

func TestFailedDestroyIsRetriedWithBoundedBackoffUntilConfirmed(t *testing.T) {
	f, clk := sweepFixture(t)
	_, run := f.newRun(t)

	if _, err := f.svc.Exec(t.Context(), run.ID, exec("x")); err != nil {
		t.Fatal(err)
	}

	f.fake.DestroyErr = func(string) error { return unavailable() }

	if err := f.svc.ReleaseRun(t.Context(), run.ID); !errors.Is(err, sandbox.ErrDestroyFailed) {
		t.Fatalf("release = %v", err)
	}

	a := f.allocation(t, run.ID)
	if a.State != "cleanup_pending" || a.CleanupAttempts != 1 || a.EndReason != sandbox.EndReleased {
		t.Fatalf("after the first failure: %+v", a)
	}

	// Backoff: not due yet, so the sweeper leaves it alone.
	if res := f.sweep(t); res.Claimed != 0 {
		t.Fatalf("a row inside its backoff was claimed: %+v", res)
	}

	var prevDelay time.Duration

	for attempt := 2; attempt <= 9; attempt++ {
		clk.Advance(a.NextCleanupAt.Sub(clk.Now()) + time.Second)

		res := f.sweep(t)
		if res.Claimed != 1 || res.Failed != 1 || res.Destroyed != 0 {
			t.Fatalf("attempt %d: %+v", attempt, res)
		}

		a = f.allocation(t, run.ID)
		if a.State != "cleanup_pending" || a.CleanupAttempts != attempt || a.LastErrorClass != "unavailable" {
			t.Fatalf("attempt %d: %+v", attempt, a)
		}

		delay := a.NextCleanupAt.Sub(clk.Now())
		if delay > 40*time.Second {
			t.Fatalf("attempt %d: backoff %s exceeds the cap", attempt, delay)
		}

		if attempt <= 3 && delay < prevDelay/2 {
			t.Fatalf("attempt %d: backoff did not grow: %s after %s", attempt, delay, prevDelay)
		}

		prevDelay = delay
	}

	if !strings.Contains(f.logText(), "sandbox cleanup alert") {
		t.Fatal("repeated teardown failure must raise an alert-level log")
	}

	if len(f.fake.Live()) != 1 || a.State == "destroyed" {
		t.Fatal("a failed destroy must never be recorded as destroyed")
	}

	f.fake.DestroyErr = nil

	clk.Advance(a.NextCleanupAt.Sub(clk.Now()) + time.Second)

	if res := f.sweep(t); res.Destroyed != 1 {
		t.Fatalf("recovered provider: %+v", res)
	}

	a = f.allocation(t, run.ID)
	if a.State != "destroyed" || a.LastErrorClass != "" || len(f.fake.Live()) != 0 ||
		a.EndReason != sandbox.EndReleased {
		t.Fatalf("retry did not clean up: %+v", a)
	}
}

type listingProvider struct {
	sandbox.Provider
	list func(context.Context, map[string]string) ([]sandbox.Info, error)
}

func (p listingProvider) List(ctx context.Context, tags map[string]string) ([]sandbox.Info, error) {
	return p.list(ctx, tags)
}

func TestTwoSweepersNeverHandleTheSameRow(t *testing.T) {
	f := newFixture(t)
	// Isolate row leases: an orphan pass may retry an idempotent destroy from a stale listing.
	provider := listingProvider{
		Provider: f.fake,
		list: func(context.Context, map[string]string) ([]sandbox.Info, error) {
			return nil, nil
		},
	}

	var err error

	f.svc, err = sandbox.NewService(f.pool, provider, sandbox.Config{
		TemplateID: "tmpl_pinned", ConfigVersion: "e2b-restricted-v1", Env: "test",
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	const n = 12

	for range n {
		_, run := f.newRun(t)
		if _, err := f.svc.Exec(t.Context(), run.ID, exec("x")); err != nil {
			t.Fatal(err)
		}

		f.expire(t, run.ID)
	}

	other, err := sandbox.NewService(f.pool, provider, sandbox.Config{
		TemplateID: "tmpl_pinned", ConfigVersion: "e2b-restricted-v1", Env: "test",
		Sweep: sandbox.SweepConfig{Batch: 3, Concurrency: 2},
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	var (
		wg      sync.WaitGroup
		claimed atomic.Int64
	)

	for _, svc := range []*sandbox.Service{f.svc, other, f.svc, other} {
		wg.Go(func() {
			for {
				res, err := svc.SweepOnce(t.Context())
				if err != nil {
					t.Error(err)

					return
				}

				claimed.Add(int64(res.Claimed))

				if res.Claimed == 0 {
					return
				}
			}
		})
	}

	wg.Wait()

	seen := map[string]int{}
	for _, id := range f.fake.Destroys() {
		seen[id]++
	}

	if len(seen) != n || claimed.Load() != n {
		t.Fatalf("destroyed %d distinct sandboxes, claimed %d rows, want %d each", len(seen), claimed.Load(), n)
	}

	for id, c := range seen {
		if c != 1 {
			t.Fatalf("sandbox %s was destroyed %d times: two sweepers handled one row", id, c)
		}
	}

	if len(f.fake.Live()) != 0 {
		t.Fatal("expired sandboxes remain")
	}
}

func TestOrphanSweepAcceptsAStaleListingAfterConfirmedDestroy(t *testing.T) {
	f := newFixture(t)
	_, run := f.newRun(t)
	if _, err := f.svc.Exec(t.Context(), run.ID, exec("x")); err != nil {
		t.Fatal(err)
	}

	stale, err := f.fake.List(t.Context(), map[string]string{sandbox.TagEnv: "test"})
	if err != nil || len(stale) != 1 {
		t.Fatalf("listing = %v, %v", stale, err)
	}

	if err := f.svc.ReleaseRun(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}

	provider := listingProvider{
		Provider: f.fake,
		list: func(context.Context, map[string]string) ([]sandbox.Info, error) {
			return stale, nil
		},
	}

	other, err := sandbox.NewService(f.pool, provider, sandbox.Config{
		TemplateID: "tmpl_pinned", ConfigVersion: "e2b-restricted-v1", Env: "test",
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	res, err := other.SweepOnce(t.Context())
	if err != nil || res.Claimed != 0 || res.OrphansDestroyed != 1 || len(f.fake.Destroys()) != 2 {
		t.Fatalf("stale-list retry = %+v, %v", res, err)
	}

	if a := f.allocation(t, run.ID); a.State != "destroyed" || len(f.fake.Live()) != 0 {
		t.Fatal("idempotent orphan retry changed confirmed cleanup")
	}
}

func TestRemoteCleanupReleasesLocalOwnership(t *testing.T) {
	for _, method := range []string{"sweep", "release", "missing allocation"} {
		t.Run(method, func(t *testing.T) {
			f := newFixture(t)
			_, run := f.newRun(t)
			if _, err := f.svc.Exec(t.Context(), run.ID, exec("x")); err != nil {
				t.Fatal(err)
			}

			f.expire(t, run.ID)

			other, err := sandbox.NewService(f.pool, f.fake, sandbox.Config{
				TemplateID: "tmpl_pinned", ConfigVersion: "e2b-restricted-v1", Env: "test",
			}, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}

			if res, err := other.SweepOnce(t.Context()); err != nil || res.Destroyed != 1 {
				t.Fatalf("remote cleanup: %+v, %v", res, err)
			}

			switch method {
			case "sweep":
				f.sweep(t)
			case "missing allocation":
				if _, err := f.pool.Exec(
					t.Context(),
					`DELETE FROM sandbox_allocations WHERE run_id=$1`,
					run.ID,
				); err != nil {
					t.Fatal(err)
				}

				fallthrough
			case "release":
				if err := f.svc.ReleaseRun(t.Context(), run.ID); err != nil {
					t.Fatal(err)
				}
			}

			// With no locally owned sandboxes left, shutdown needs no database work.
			f.pool.Close()

			if err := f.svc.Shutdown(t.Context()); err != nil {
				t.Fatalf("shutdown revisited an allocation already cleaned by another instance: %v", err)
			}
		})
	}
}

func TestSweeperDestroysOrphansByTagAndKeepsLiveAllocations(t *testing.T) {
	f := newFixture(t)
	_, live := f.newRun(t)
	_, released := f.newRun(t)

	for _, r := range []uuid.UUID{live.ID, released.ID} {
		if _, err := f.svc.Exec(t.Context(), r, exec("x")); err != nil {
			t.Fatal(err)
		}
	}

	liveBox := f.allocation(t, live.ID).ProviderSandboxID

	if err := f.svc.ReleaseRun(t.Context(), released.ID); err != nil {
		t.Fatal(err)
	}

	tags := func(run uuid.UUID, env string) map[string]string {
		return map[string]string{sandbox.TagRunID: run.String(), sandbox.TagUser: uuid.NewString(), sandbox.TagEnv: env}
	}
	create := func(tags map[string]string) string {
		inst, err := f.fake.Create(
			t.Context(),
			sandbox.CreateSpec{TemplateID: "tmpl_pinned", Timeout: time.Minute, Tags: tags},
		)
		if err != nil {
			t.Fatal(err)
		}

		return inst.ID
	}

	noRow := create(tags(uuid.New(), "test"))                     // a create whose row is unknown
	afterDestroy := create(tags(released.ID, "test"))             // a late create for a destroyed allocation
	otherEnv := create(tags(uuid.New(), "other"))                 // another deployment's sandbox
	noRunTag := create(map[string]string{sandbox.TagEnv: "test"}) // malformed: left alone, logged

	res := f.sweep(t)
	if res.Orphans != 2 || res.OrphansDestroyed != 2 {
		t.Fatalf("sweep = %+v", res)
	}

	liveIDs := map[string]bool{}
	for _, id := range f.fake.Live() {
		liveIDs[id] = true
	}

	if liveIDs[noRow] || liveIDs[afterDestroy] {
		t.Fatalf("orphans survived: %v", liveIDs)
	}

	if !liveIDs[liveBox] || !liveIDs[otherEnv] || !liveIDs[noRunTag] || len(liveIDs) != 3 {
		t.Fatalf("a live allocation, another environment or an untagged sandbox was destroyed: %v", liveIDs)
	}

	if a := f.allocation(t, live.ID); a.State != "active" {
		t.Fatalf("live allocation touched: %+v", a)
	}
}

func TestStaleAllocatingRowIsSweptByTagButFreshOneIsNot(t *testing.T) {
	f, clk := sweepFixture(t)
	_, stale := f.newRun(t)
	_, fresh := f.newRun(t)

	insert := func(run, owner uuid.UUID, age time.Duration) {
		if _, err := f.pool.Exec(t.Context(), `
			INSERT INTO sandbox_allocations (run_id, user_id, provider, template_id, config_version, state, created_at, expires_at)
			VALUES ($1, $2, 'fake', 'tmpl_pinned', 'v', 'allocating', now() - $3::interval, now() + interval '5 minutes')`,
			run, owner, age.String()); err != nil {
			t.Fatal(err)
		}
	}

	owner := func(run uuid.UUID) uuid.UUID {
		var u uuid.UUID
		if err := f.pool.QueryRow(t.Context(), `SELECT user_id FROM agent_runs WHERE id = $1`, run).
			Scan(&u); err != nil {
			t.Fatal(err)
		}

		return u
	}

	insert(stale.ID, owner(stale.ID), 10*time.Minute)
	insert(fresh.ID, owner(fresh.ID), time.Second)

	for _, r := range []uuid.UUID{stale.ID, fresh.ID} {
		if _, err := f.fake.Create(t.Context(), sandbox.CreateSpec{
			TemplateID: "tmpl_pinned", Timeout: time.Minute,
			Tags: map[string]string{sandbox.TagRunID: r.String(), sandbox.TagEnv: "test"},
		}); err != nil {
			t.Fatal(err)
		}
	}

	clk.Advance(0)

	res := f.sweep(t)
	if res.Claimed != 1 || res.Destroyed != 1 {
		t.Fatalf("sweep = %+v", res)
	}

	if a := f.allocation(t, stale.ID); a.State != "destroyed" || a.EndReason != sandbox.EndCreateUnknown {
		t.Fatalf("stale allocation = %+v", a)
	}

	if a := f.allocation(t, fresh.ID); a.State != "allocating" {
		t.Fatalf("a create that may still be running was swept: %+v", a)
	}

	if len(f.fake.Live()) != 1 {
		t.Fatalf("live = %v, want only the fresh run's sandbox", f.fake.Live())
	}
}

func TestExpiredSandboxIsDestroyedAndRunSeesExplicitExpiry(t *testing.T) {
	f := newFixture(t)
	_, run := f.newRun(t)

	if _, err := f.svc.Exec(t.Context(), run.ID, exec("x")); err != nil {
		t.Fatal(err)
	}

	if res := f.sweep(t); res.Claimed != 0 {
		t.Fatalf("a live, unexpired sandbox was claimed: %+v", res)
	}

	f.expire(t, run.ID)

	if res := f.sweep(t); res.Destroyed != 1 {
		t.Fatalf("sweep = %+v", res)
	}

	if a := f.allocation(t, run.ID); a.State != "destroyed" || a.EndReason != sandbox.EndExpired {
		t.Fatalf("allocation = %+v", a)
	}

	// The run is still running: it is told its sandbox expired and never silently gets a new one.
	_, err := f.svc.Exec(t.Context(), run.ID, exec("again"))
	if !errors.Is(err, sandbox.ErrSandboxExpired) {
		t.Fatalf("exec = %v", err)
	}

	if status, reason, ok := sandbox.RunOutcome(err); !ok || status != "incomplete" || reason != "sandbox_lost" {
		t.Fatalf("outcome = %q %q %v", status, reason, ok)
	}

	if len(f.fake.Creates()) != 1 {
		t.Fatal("an expired sandbox must not be replaced")
	}
}

func TestMissedReleaseOfATerminalRunIsSweptAfterAGrace(t *testing.T) {
	f := newFixture(t)
	f.runs.SetRunReleaser(nil) // simulate a crash between the terminal write and the release

	u, run := f.newRun(t)

	if _, err := f.svc.Exec(t.Context(), run.ID, exec("x")); err != nil {
		t.Fatal(err)
	}

	if _, err := f.runs.Cancel(t.Context(), u, run.ID); err != nil {
		t.Fatal(err)
	}

	if a := f.allocation(t, run.ID); a.State != "active" {
		t.Fatalf("release should have been missed: %+v", a)
	}

	if res := f.sweep(t); res.Destroyed != 1 {
		t.Fatalf("sweep = %+v", res)
	}

	if a := f.allocation(
		t,
		run.ID,
	); a.State != "destroyed" || a.EndReason != sandbox.EndReleased ||
		len(f.fake.Live()) != 0 {
		t.Fatalf("allocation = %+v", a)
	}
}

func TestSandboxLostMidExecIsExplicitIncompleteNotSuccess(t *testing.T) {
	f := newFixture(t)
	_, run := f.newRun(t)

	if _, err := f.svc.Exec(t.Context(), run.ID, exec("x")); err != nil {
		t.Fatal(err)
	}

	// The provider reports the sandbox not running (killed by the host) while a command is in flight.
	f.fake.OnExec = func(ctx context.Context, id string, _ sandbox.ExecSpec) (sandbox.ExecResult, error) {
		_ = f.fake.Destroy(ctx, id) // the VM disappears under the command

		return sandbox.ExecResult{}, &sandbox.ProviderError{Op: "exec", Class: "unavailable", Status: 502}
	}

	res, err := f.svc.Exec(t.Context(), run.ID, exec("long"))
	if !errors.Is(err, sandbox.ErrSandboxLost) || res.Outcome == sandbox.OutcomeCompleted {
		t.Fatalf("res = %+v err = %v", res, err)
	}

	if status, reason, ok := sandbox.RunOutcome(err); !ok || status != "incomplete" || reason != "sandbox_lost" {
		t.Fatalf("outcome = %q %q %v", status, reason, ok)
	}

	if a := f.allocation(t, run.ID); a.State != "destroyed" || a.EndReason != sandbox.EndLost {
		t.Fatalf("allocation = %+v", a)
	}

	// A later command on the same run reports the loss again; nothing is recreated or resumed.
	if _, err := f.svc.Exec(t.Context(), run.ID, exec("next")); !errors.Is(err, sandbox.ErrSandboxLost) {
		t.Fatalf("second exec = %v", err)
	}

	if len(f.fake.Creates()) != 1 {
		t.Fatal("a lost sandbox must not be replaced")
	}
}

func TestRestartLosesTokenSoNextUseIsLossAndSandboxIsDestroyed(t *testing.T) {
	f := newFixture(t)
	_, run := f.newRun(t)

	if _, err := f.svc.Exec(t.Context(), run.ID, exec("x")); err != nil {
		t.Fatal(err)
	}

	// A new process shares the database and provider but not the adapter's in-memory token.
	restarted, err := sandbox.NewService(f.pool, f.fake, sandbox.Config{
		TemplateID: "tmpl_pinned", ConfigVersion: "e2b-restricted-v1", Env: "test",
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	f.fake.OnExec = func(context.Context, string, sandbox.ExecSpec) (sandbox.ExecResult, error) {
		return sandbox.ExecResult{}, &sandbox.ProviderError{Op: "exec", Class: "no_credential"}
	}

	_, err = restarted.Exec(t.Context(), run.ID, exec("y"))
	if !errors.Is(err, sandbox.ErrSandboxLost) {
		t.Fatalf("exec after restart = %v", err)
	}

	if status, reason, ok := sandbox.RunOutcome(err); !ok || status != "incomplete" || reason != "sandbox_lost" {
		t.Fatalf("outcome = %q %q %v", status, reason, ok)
	}

	if a := f.allocation(
		t,
		run.ID,
	); a.State != "destroyed" || a.EndReason != sandbox.EndNoCredential ||
		len(f.fake.Live()) != 0 {
		t.Fatalf("allocation = %+v live=%v", a, f.fake.Live())
	}
}

func TestCancelledRunNeverReportsAnInFlightCommandAsSuccess(t *testing.T) {
	f := newFixture(t)
	u, run := f.newRun(t)

	started, release := make(chan struct{}), make(chan struct{})
	f.fake.OnExec = func(context.Context, string, sandbox.ExecSpec) (sandbox.ExecResult, error) {
		close(started)
		<-release

		// Even a provider that reports a normal finish after the kill must not be believed.
		return sandbox.ExecResult{Outcome: sandbox.OutcomeCompleted, Stdout: []byte("done")}, nil
	}

	type result struct {
		res sandbox.ExecResult
		err error
	}

	done := make(chan result, 1)

	go func() { r, err := f.svc.Exec(t.Context(), run.ID, exec("work")); done <- result{r, err} }()

	<-started

	if _, err := f.runs.Cancel(t.Context(), u, run.ID); err != nil {
		t.Fatal(err)
	}

	close(release)

	got := <-done
	if got.res.Outcome == sandbox.OutcomeCompleted || got.res.Outcome != sandbox.OutcomeStopped {
		t.Fatalf("a cancelled run's command was reported as %q (err %v)", got.res.Outcome, got.err)
	}

	if a := f.allocation(t, run.ID); a.State != "destroyed" {
		t.Fatalf("allocation = %+v", a)
	}

	if status, reason, ok := sandbox.RunOutcome(
		context.Canceled,
	); !ok || status != "cancelled" ||
		reason != "cancelled" {
		t.Fatalf("outcome = %q %q %v", status, reason, ok)
	}
}

func TestRunOutcomeMapsEveryFailureToAnExplicitNonSuccess(t *testing.T) {
	cases := []struct {
		err            error
		status, reason string
		ok             bool
	}{
		{nil, "", "", false},
		{context.Canceled, "cancelled", "cancelled", true},
		{context.DeadlineExceeded, "failed", "deadline", true},
		{sandbox.ErrBudgetExhausted, "failed", "deadline", true},
		{sandbox.ErrSandboxLost, "incomplete", "sandbox_lost", true},
		{sandbox.ErrSandboxExpired, "incomplete", "sandbox_lost", true},
		{errors.Join(errors.New("x"), sandbox.ErrDestroyFailed), "incomplete", "sandbox_cleanup_failed", true},
		{sandbox.ErrSandboxUnavailable, "incomplete", "sandbox_unavailable", true},
		{errors.Join(context.Canceled, sandbox.ErrDestroyFailed), "cancelled", "cancelled", true},
		{sandbox.ErrInvalidRequest, "", "", false},
	}

	for _, c := range cases {
		status, reason, ok := sandbox.RunOutcome(c.err)
		if status != c.status || reason != c.reason || ok != c.ok {
			t.Errorf("RunOutcome(%v) = %q %q %v, want %q %q %v", c.err, status, reason, ok, c.status, c.reason, c.ok)
		}

		if ok && status == "succeeded" {
			t.Errorf("RunOutcome(%v) reported success", c.err)
		}
	}
}

func TestSweeperAndShutdownAreCancelledAndJoined(t *testing.T) {
	f := newFixtureWith(t, func(c *sandbox.Config) {
		c.Sweep = sandbox.SweepConfig{Interval: 5 * time.Millisecond}
	})
	u, run := f.newRun(t)
	_ = u

	if _, err := f.svc.Exec(t.Context(), run.ID, exec("x")); err != nil {
		t.Fatal(err)
	}

	// A running command is in flight when the server shuts down.
	started, release := make(chan struct{}), make(chan struct{})
	f.fake.OnExec = func(context.Context, string, sandbox.ExecSpec) (sandbox.ExecResult, error) {
		close(started)
		<-release

		return sandbox.ExecResult{Outcome: sandbox.OutcomeStopped}, nil
	}

	execDone := make(chan error, 1)

	go func() { _, err := f.svc.Exec(t.Context(), run.ID, exec("work")); execDone <- err }()

	<-started

	sweepCtx, stop := context.WithCancel(t.Context())
	sweeperDone := make(chan struct{})

	go func() { defer close(sweeperDone); f.svc.RunSweeper(sweepCtx) }()

	time.Sleep(30 * time.Millisecond) // let it run a few passes
	stop()
	<-sweeperDone // joined: goleak fails the package if it leaks

	shutdownCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	if err := f.svc.Shutdown(shutdownCtx); err != nil {
		t.Fatal(err)
	}

	if sigs := f.fake.Signals(); len(sigs) == 0 || sigs[0].Signal != sandbox.SignalKill {
		t.Fatalf("shutdown must kill in-flight commands: %+v", sigs)
	}

	close(release)

	if err := <-execDone; err != nil {
		t.Fatalf("in-flight exec = %v", err)
	}

	if a := f.allocation(
		t,
		run.ID,
	); a.State != "destroyed" || a.EndReason != sandbox.EndShutdown ||
		len(f.fake.Live()) != 0 {
		t.Fatalf("allocation = %+v", a)
	}

	if _, err := f.svc.Exec(t.Context(), run.ID, exec("late")); !errors.Is(err, sandbox.ErrShuttingDown) {
		t.Fatalf("exec after shutdown = %v", err)
	}
}

func TestUnfinishedShutdownLeavesRowDueForNextStartSweeper(t *testing.T) {
	f, clk := sweepFixture(t)
	_, run := f.newRun(t)

	if _, err := f.svc.Exec(t.Context(), run.ID, exec("x")); err != nil {
		t.Fatal(err)
	}

	f.fake.DestroyErr = func(string) error { return sandboxtest.ErrInjected }

	if err := f.svc.Shutdown(t.Context()); !errors.Is(err, sandbox.ErrDestroyFailed) {
		t.Fatalf("shutdown = %v", err)
	}

	a := f.allocation(t, run.ID)
	if a.State != "cleanup_pending" || len(f.fake.Live()) != 1 {
		t.Fatalf("allocation = %+v", a)
	}

	// The next process starts, the provider works again, and its sweeper finishes the job.
	f.fake.DestroyErr = nil

	next, err := sandbox.NewService(f.pool, f.fake, sandbox.Config{
		TemplateID: "tmpl_pinned", ConfigVersion: "e2b-restricted-v1", Env: "test",
		Sweep: sandbox.SweepConfig{Now: func() time.Time { return clk.Now().Add(time.Minute) }},
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	if res, err := next.SweepOnce(t.Context()); err != nil || res.Destroyed != 1 {
		t.Fatalf("sweep = %+v, %v", res, err)
	}

	if a := f.allocation(t, run.ID); a.State != "destroyed" || len(f.fake.Live()) != 0 {
		t.Fatalf("allocation = %+v", a)
	}
}

func TestUnknownCreateOutcomeIsCleanedBySweeper(t *testing.T) {
	f, clk := sweepFixture(t)
	_, run := f.newRun(t)

	// The create outcome is unknown: the sandbox exists, and the immediate tag cleanup also fails.
	f.fake.CreateErr = func() error { return sandboxtest.ErrInjected }
	f.fake.CreateAnyway = true
	f.fake.DestroyErr = func(string) error { return unavailable() }

	if _, err := f.svc.Exec(t.Context(), run.ID, exec("x")); err == nil {
		t.Fatal("exec must fail")
	}

	a := f.allocation(t, run.ID)
	if a.State != "cleanup_pending" || a.ProviderSandboxID != "" || len(f.fake.Live()) != 1 {
		t.Fatalf("allocation = %+v", a)
	}

	f.fake.DestroyErr = nil

	// Too young: the create might still be in flight, so the sweeper must not conclude anything.
	clk.Advance(30 * time.Second)

	if res := f.sweep(t); res.Destroyed != 0 {
		t.Fatalf("a young unknown create was settled early: %+v", res)
	}

	clk.Advance(5 * time.Minute)

	if res := f.sweep(t); res.Destroyed != 1 {
		t.Fatalf("sweep = %+v", res)
	}

	if a := f.allocation(t, run.ID); a.State != "destroyed" || len(f.fake.Live()) != 0 {
		t.Fatalf("allocation = %+v live=%v", a, f.fake.Live())
	}
}

func TestCommandTimeoutDestroysSandboxAndReportsDeadline(t *testing.T) {
	f := newFixture(t)
	_, run := f.newRun(t)
	f.fake.OnExec = func(context.Context, string, sandbox.ExecSpec) (sandbox.ExecResult, error) {
		return sandbox.ExecResult{Outcome: sandbox.OutcomeTimeout, Stdout: []byte("partial")}, nil
	}

	res, err := f.svc.Exec(t.Context(), run.ID, exec("slow"))
	if res.Outcome != sandbox.OutcomeTimeout || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout = %+v, %v", res, err)
	}

	if status, reason, ok := sandbox.RunOutcome(err); !ok || status != "failed" || reason != "deadline" {
		t.Fatalf("outcome = %q %q %v", status, reason, ok)
	}

	if a := f.allocation(t, run.ID); a.State != "destroyed" || len(f.fake.Live()) != 0 {
		t.Fatalf("timed-out command left a sandbox: %+v", a)
	}
}

type blockedCreateProvider struct {
	sandbox.Provider
	started chan struct{}
	release chan struct{}
}

func (p *blockedCreateProvider) Create(ctx context.Context, spec sandbox.CreateSpec) (sandbox.Instance, error) {
	close(p.started)
	<-p.release

	return p.Provider.Create(ctx, spec)
}

func TestShutdownFencesAnInProgressCreateWithoutWaiting(t *testing.T) {
	f := newFixture(t)
	_, run := f.newRun(t)
	p := &blockedCreateProvider{Provider: f.fake, started: make(chan struct{}), release: make(chan struct{})}

	svc, err := sandbox.NewService(f.pool, p, sandbox.Config{
		TemplateID: "tmpl_pinned", ConfigVersion: "e2b-restricted-v1", Env: "test",
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	f.svc = svc

	var releaseOnce sync.Once

	release := func() { releaseOnce.Do(func() { close(p.release) }) }
	defer release()

	execDone := make(chan error, 1)

	go func() { _, err := svc.Exec(t.Context(), run.ID, exec("work")); execDone <- err }()

	<-p.started

	shutdownCtx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	if err := svc.Shutdown(shutdownCtx); !errors.Is(err, sandbox.ErrDestroyFailed) {
		t.Fatalf("shutdown must leave the in-progress create explicitly pending: %v", err)
	}

	if a := f.allocation(t, run.ID); a.State != "cleanup_pending" || a.EndReason != sandbox.EndShutdown {
		t.Fatalf("create was not fenced: %+v", a)
	}

	release()

	if err := <-execDone; !errors.Is(err, sandbox.ErrSandboxUnavailable) {
		t.Fatalf("a late create must never become usable: %v", err)
	}

	if a := f.allocation(t, run.ID); a.State != "destroyed" || len(f.fake.Live()) != 0 {
		t.Fatalf("a create that finished after shutdown leaked: %+v", a)
	}
}

func TestCleanupLeaseIncludesRecordingTime(t *testing.T) {
	f := newFixture(t)

	_, err := sandbox.NewService(f.pool, f.fake, sandbox.Config{
		TemplateID: "tmpl_pinned", ConfigVersion: "e2b-restricted-v1", Env: "test",
		Sweep: sandbox.SweepConfig{Batch: 10, Concurrency: 5, CallTimeout: 10 * time.Second, Lease: 25 * time.Second},
	}, slog.New(slog.DiscardHandler))
	if err == nil {
		t.Fatal("lease must cover provider calls plus recording for every batch")
	}
}
