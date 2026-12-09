package sandbox_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/sandbox/sandboxtest"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

type directory struct{}

func (directory) LinkExternalID(context.Context, string, uuid.UUID) error { return nil }

type fixture struct {
	pool      *pgxpool.Pool
	users     *user.Service
	chats     *chat.Service
	runs      *agent.Service
	fake      *sandboxtest.Fake
	svc       *sandbox.Service
	logs      *bytes.Buffer
	logsMutex *sync.Mutex
}

type lockedWriter struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	return w.buf.Write(p)
}

func newFixture(t *testing.T) *fixture {
	t.Helper()

	return newFixtureWith(t, nil)
}

func newFixtureWith(t *testing.T, tune func(*sandbox.Config)) *fixture {
	t.Helper()

	pool := databasetest.New(t)
	projects, credits := project.NewService(pool), usage.NewService(pool)
	chats := chat.NewService(pool, projects, credits)
	fake := &sandboxtest.Fake{}
	logs, mu := &bytes.Buffer{}, &sync.Mutex{}

	cfg := sandbox.Config{TemplateID: "tmpl_pinned", ConfigVersion: "e2b-restricted-v1", Env: "test"}
	if tune != nil {
		tune(&cfg)
	}

	logger := slog.New(slog.NewJSONHandler(lockedWriter{mu, logs}, &slog.HandlerOptions{Level: slog.LevelDebug}))

	svc, err := sandbox.NewService(pool, fake, cfg, logger)
	if err != nil {
		t.Fatal(err)
	}

	runs := agent.NewService(pool, chats)
	runs.SetRunReleaser(svc)

	return &fixture{
		pool: pool, users: user.NewService(pool, directory{}, slog.New(slog.DiscardHandler)), chats: chats, runs: runs,
		fake: fake, svc: svc, logs: logs, logsMutex: mu,
	}
}

func (f *fixture) logText() string {
	f.logsMutex.Lock()
	defer f.logsMutex.Unlock()

	return f.logs.String()
}

func (f *fixture) newRun(t *testing.T) (user.User, agent.Run) {
	t.Helper()

	u, err := f.users.Provision(t.Context(), "sandbox_"+uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}

	w, err := f.chats.Start(t.Context(), u, "prompt", "")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := f.pool.Exec(
		t.Context(),
		`UPDATE chats SET pending_generation_id = NULL WHERE id = $1`,
		w.ChatID,
	); err != nil {
		t.Fatal(err)
	}

	run, _, err := f.runs.Start(t.Context(), u, w.ChatID, "key-"+uuid.NewString(), "mock-v1", []byte(`{"task":"x"}`))
	if err != nil {
		t.Fatal(err)
	}

	return u, run
}

func exec(command string) sandbox.ExecRequest { return sandbox.ExecRequest{Command: command} }

func TestLazyCreateRecordsAllocationAndReusesWithinRun(t *testing.T) {
	f := newFixture(t)
	u, run := f.newRun(t)

	if _, err := f.svc.Allocation(t.Context(), run.ID); !errors.Is(err, sandbox.ErrSandboxUnavailable) {
		t.Fatalf("no sandbox exists before first use; err = %v", err)
	}

	if len(f.fake.Creates()) != 0 {
		t.Fatal("nothing may be created before the first command")
	}

	res, err := f.svc.Exec(t.Context(), run.ID, exec("echo hi"))
	if err != nil || res.Outcome != sandbox.OutcomeCompleted {
		t.Fatalf("exec = %+v, %v", res, err)
	}

	if _, err := f.svc.Exec(t.Context(), run.ID, exec("echo again")); err != nil {
		t.Fatal(err)
	}

	creates := f.fake.Creates()
	if len(creates) != 1 {
		t.Fatalf("creates = %d, want one sandbox per run", len(creates))
	}

	c := creates[0]
	if c.TemplateID != "tmpl_pinned" || c.CPUCount != 2 || c.MemoryMB != 512 || c.Timeout > 300*time.Second ||
		c.Tags[sandbox.TagRunID] != run.ID.String() || c.Tags[sandbox.TagUser] != u.ID.String() ||
		c.Tags[sandbox.TagEnv] != "test" || len(c.Tags) != 3 || c.IdempotencyKey == "" {
		t.Fatalf("create spec = %+v", c)
	}

	alloc, err := f.svc.Allocation(t.Context(), run.ID)
	if err != nil {
		t.Fatal(err)
	}

	if alloc.State != "active" || alloc.UserID != u.ID || alloc.RunID != run.ID || alloc.Provider != "fake" ||
		alloc.TemplateID != "tmpl_pinned" || alloc.ConfigVersion != "e2b-restricted-v1" ||
		alloc.ProviderSandboxID == "" || !alloc.ExpiresAt.After(alloc.CreatedAt) || alloc.ID.String() != c.IdempotencyKey {
		t.Fatalf("allocation = %+v", alloc)
	}

	alloc2, info, err := f.svc.Inspect(t.Context(), run.ID)
	if err != nil || alloc2.ID != alloc.ID || !info.Running || !info.Restricted {
		t.Fatalf("inspect = %+v %+v %v", alloc2, info, err)
	}
}

func TestSandboxTimeoutIsMinOfRunBudgetAndCap(t *testing.T) {
	f := newFixture(t)
	_, short := f.newRun(t)
	_, long := f.newRun(t)

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	if _, err := f.svc.Exec(ctx, short.ID, exec("a")); err != nil {
		t.Fatal(err)
	}

	if _, err := f.svc.Exec(t.Context(), long.ID, exec("b")); err != nil {
		t.Fatal(err)
	}

	creates := f.fake.Creates()
	if creates[0].Timeout < 18*time.Second || creates[0].Timeout > 20*time.Second {
		t.Fatalf("short-budget timeout = %s, want about 20s", creates[0].Timeout)
	}

	if creates[1].Timeout != 300*time.Second {
		t.Fatalf("long-budget timeout = %s, want the 300s cap", creates[1].Timeout)
	}

	tiny, cancelTiny := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancelTiny()

	_, run := f.newRun(t)
	if _, err := f.svc.Exec(tiny, run.ID, exec("c")); !errors.Is(err, sandbox.ErrBudgetExhausted) {
		t.Fatalf("a run with no budget left must not create a sandbox; err = %v", err)
	}

	if len(f.fake.Creates()) != 2 {
		t.Fatal("no sandbox may be created without budget")
	}
}

func TestScopeComesFromPersistedRunNeverCrossesUsers(t *testing.T) {
	f := newFixture(t)
	a, runA := f.newRun(t)
	b, runB := f.newRun(t)

	if _, err := f.svc.Exec(t.Context(), runA.ID, exec("a")); err != nil {
		t.Fatal(err)
	}

	if _, err := f.svc.Exec(t.Context(), runB.ID, exec("b")); err != nil {
		t.Fatal(err)
	}

	allocA, _ := f.svc.Allocation(t.Context(), runA.ID)
	allocB, _ := f.svc.Allocation(t.Context(), runB.ID)

	if allocA.ProviderSandboxID == allocB.ProviderSandboxID || allocA.UserID != a.ID || allocB.UserID != b.ID {
		t.Fatalf("two Users share a sandbox: %+v %+v", allocA, allocB)
	}

	creates := f.fake.Creates()
	if creates[0].Tags[sandbox.TagUser] != a.ID.String() || creates[1].Tags[sandbox.TagUser] != b.ID.String() {
		t.Fatalf("tags did not come from persisted run owners: %+v", creates)
	}

	// An allocation whose owner no longer matches the run's owner is never served.
	if _, err := f.pool.Exec(
		t.Context(),
		`UPDATE sandbox_allocations SET user_id = $1 WHERE run_id = $2`,
		b.ID,
		runA.ID,
	); err != nil {
		t.Fatal(err)
	}

	if _, err := f.svc.Exec(t.Context(), runA.ID, exec("again")); !errors.Is(err, sandbox.ErrSandboxUnavailable) {
		t.Fatalf("an allocation owned by another User must not be reused; err = %v", err)
	}

	if _, err := f.svc.Exec(t.Context(), uuid.New(), exec("x")); !errors.Is(err, sandbox.ErrRunNotActive) {
		t.Fatalf("an unknown run must be refused; err = %v", err)
	}
}

func TestOnlyRunningRunsMayUseASandbox(t *testing.T) {
	f := newFixture(t)
	u, run := f.newRun(t)

	if _, err := f.svc.Exec(t.Context(), run.ID, exec("one")); err != nil {
		t.Fatal(err)
	}

	if _, err := f.runs.Cancel(t.Context(), u, run.ID); err != nil {
		t.Fatal(err)
	}

	alloc, _ := f.svc.Allocation(t.Context(), run.ID)
	if alloc.State != "destroyed" || alloc.DestroyedAt.IsZero() || len(f.fake.Live()) != 0 {
		t.Fatalf("cancelling the run must destroy its sandbox: %+v live=%v", alloc, f.fake.Live())
	}

	if _, err := f.svc.Exec(t.Context(), run.ID, exec("two")); !errors.Is(err, sandbox.ErrRunNotActive) {
		t.Fatalf("a terminal run must not run commands; err = %v", err)
	}

	_, never := f.newRun(t)
	if err := f.svc.ReleaseRun(t.Context(), never.ID); err != nil {
		t.Fatalf("releasing a run that never used a sandbox must succeed: %v", err)
	}

	if len(f.fake.Creates()) != 1 {
		t.Fatalf("creates = %d", len(f.fake.Creates()))
	}
}

func TestAllocationIsRecordedBeforeProviderCreate(t *testing.T) {
	f := newFixture(t)
	_, run := f.newRun(t)

	var stateDuringCreate string

	f.fake.CreateErr = func() error {
		_ = f.pool.QueryRow(context.Background(), `SELECT state FROM sandbox_allocations WHERE run_id = $1`, run.ID).
			Scan(&stateDuringCreate)

		return nil
	}

	if _, err := f.svc.Exec(t.Context(), run.ID, exec("x")); err != nil {
		t.Fatal(err)
	}

	if stateDuringCreate != "allocating" {
		t.Fatalf("allocation state during provider create = %q, want allocating", stateDuringCreate)
	}
}

func TestCreateFailureIsRecordedAndNeverRetriedAsReuse(t *testing.T) {
	f := newFixture(t)
	_, run := f.newRun(t)

	f.fake.CreateErr = func() error {
		return &sandbox.ProviderError{Op: "create", Class: "rate_limited", Status: 429, Definite: true}
	}

	_, err := f.svc.Exec(t.Context(), run.ID, exec("x"))

	var pe *sandbox.ProviderError
	if !errors.As(err, &pe) || pe.Class != "rate_limited" {
		t.Fatalf("err = %v", err)
	}

	alloc, _ := f.svc.Allocation(t.Context(), run.ID)
	if alloc.State != "create_failed" || alloc.LastErrorClass != "rate_limited" || alloc.ProviderSandboxID != "" {
		t.Fatalf("allocation = %+v", alloc)
	}

	f.fake.CreateErr = nil

	if _, err := f.svc.Exec(t.Context(), run.ID, exec("y")); !errors.Is(err, sandbox.ErrSandboxUnavailable) {
		t.Fatalf("a failed allocation is not silently replaced; err = %v", err)
	}
}

func TestUnknownCreateOutcomeLeavesFindableRowAndCleansByTag(t *testing.T) {
	f := newFixture(t)
	_, run := f.newRun(t)

	f.fake.CreateAnyway = true
	f.fake.CreateErr = func() error { return errors.New("connection reset after request was sent") }

	if _, err := f.svc.Exec(t.Context(), run.ID, exec("x")); err == nil {
		t.Fatal("create failure must be reported")
	}

	alloc, _ := f.svc.Allocation(t.Context(), run.ID)
	if alloc.State != "cleanup_pending" || alloc.LastErrorClass == "" {
		t.Fatalf("an unknown create outcome must stay recorded for the sweeper: %+v", alloc)
	}

	if len(f.fake.Live()) != 0 {
		t.Fatalf("the sandbox that may have been created must be found by tag and destroyed: %v", f.fake.Live())
	}
}

func TestExecOutcomesPassThroughAndKeepSandbox(t *testing.T) {
	f := newFixture(t)
	_, run := f.newRun(t)

	for _, outcome := range []sandbox.ExecOutcome{sandbox.OutcomeTimeout, sandbox.OutcomeTooLarge} {
		f.fake.OnExec = func(_ context.Context, _ string, spec sandbox.ExecSpec) (sandbox.ExecResult, error) {
			if spec.MaxOutputBytes != 32<<10 || spec.Timeout <= 0 || spec.Timeout > 300*time.Second {
				t.Errorf("exec spec = %+v", spec)
			}

			return sandbox.ExecResult{Outcome: outcome, Stdout: []byte("partial")}, nil
		}

		res, err := f.svc.Exec(t.Context(), run.ID, exec("slow"))
		if err != nil || res.Outcome != outcome {
			t.Fatalf("%s: %+v %v", outcome, res, err)
		}
	}

	if alloc, _ := f.svc.Allocation(t.Context(), run.ID); alloc.State != "active" {
		t.Fatalf("a timeout or cap leaves the sandbox usable: %+v", alloc)
	}

	big := sandbox.ExecRequest{Command: "x", MaxOutputBytes: 1 << 30}
	if _, err := f.svc.Exec(t.Context(), run.ID, big); !errors.Is(err, sandbox.ErrInvalidRequest) {
		t.Fatalf("a cap above the configured maximum is rejected; err = %v", err)
	}
}

func TestCancelledExecSignalsAndDestroysSandbox(t *testing.T) {
	f := newFixture(t)
	_, run := f.newRun(t)

	started := make(chan struct{})
	f.fake.OnExec = func(ctx context.Context, _ string, _ sandbox.ExecSpec) (sandbox.ExecResult, error) {
		close(started)
		<-ctx.Done()

		return sandbox.ExecResult{Outcome: sandbox.OutcomeCancelled}, nil
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	go func() { <-started; cancel() }()

	res, err := f.svc.Exec(ctx, run.ID, exec("sleep 1000"))
	if !errors.Is(err, context.Canceled) || res.Outcome != sandbox.OutcomeCancelled {
		t.Fatalf("exec = %+v, %v", res, err)
	}

	alloc, _ := f.svc.Allocation(t.Context(), run.ID)
	if alloc.State != "destroyed" || len(f.fake.Live()) != 0 {
		t.Fatalf("cancellation must destroy the sandbox: %+v live=%v", alloc, f.fake.Live())
	}
}

func TestReleaseKillsRunningCommandsBeforeDestroy(t *testing.T) {
	f := newFixture(t)
	_, run := f.newRun(t)

	started := make(chan struct{})
	release := make(chan struct{})
	f.fake.OnExec = func(_ context.Context, _ string, _ sandbox.ExecSpec) (sandbox.ExecResult, error) {
		close(started)
		<-release

		return sandbox.ExecResult{Outcome: sandbox.OutcomeStopped}, nil
	}

	done := make(chan error, 1)

	go func() { _, err := f.svc.Exec(t.Context(), run.ID, exec("sleep 1000")); done <- err }()

	<-started

	if err := f.svc.ReleaseRun(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}

	signals := f.fake.Signals()
	if len(signals) != 1 || signals[0].Signal != sandbox.SignalKill {
		t.Fatalf("release must kill the running command first; signals = %+v", signals)
	}

	close(release)

	if err := <-done; err != nil {
		t.Fatalf("exec after release = %v", err)
	}

	if alloc, _ := f.svc.Allocation(t.Context(), run.ID); alloc.State != "destroyed" {
		t.Fatalf("allocation = %+v", alloc)
	}
}

func TestDestroyFailureStaysRecordedAndIsNeverSuccess(t *testing.T) {
	f := newFixture(t)
	_, run := f.newRun(t)

	if _, err := f.svc.Exec(t.Context(), run.ID, exec("x")); err != nil {
		t.Fatal(err)
	}

	f.fake.DestroyErr = func(string) error {
		return &sandbox.ProviderError{Op: "destroy", Class: "unavailable", Status: 503}
	}

	err := f.svc.ReleaseRun(t.Context(), run.ID)
	if !errors.Is(err, sandbox.ErrDestroyFailed) {
		t.Fatalf("a failed destroy must be reported: %v", err)
	}

	alloc, _ := f.svc.Allocation(t.Context(), run.ID)
	if alloc.State != "cleanup_pending" || alloc.LastErrorClass != "unavailable" || !alloc.DestroyedAt.IsZero() {
		t.Fatalf("a failed destroy must never be recorded as destroyed: %+v", alloc)
	}

	if len(f.fake.Live()) != 1 {
		t.Fatal("the sandbox still exists")
	}

	// The retry path needs no queue: releasing again after the provider recovers cleans it.
	f.fake.DestroyErr = nil

	if err := f.svc.ReleaseRun(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}

	alloc, _ = f.svc.Allocation(t.Context(), run.ID)
	if alloc.State != "destroyed" || alloc.LastErrorClass != "" || len(f.fake.Live()) != 0 {
		t.Fatalf("retry did not clean up: %+v", alloc)
	}
}

func TestCancelledCommandWithFailedDestroyReportsBoth(t *testing.T) {
	f := newFixture(t)
	_, run := f.newRun(t)

	started := make(chan struct{})
	f.fake.OnExec = func(ctx context.Context, _ string, _ sandbox.ExecSpec) (sandbox.ExecResult, error) {
		close(started)
		<-ctx.Done()

		return sandbox.ExecResult{Outcome: sandbox.OutcomeCancelled}, nil
	}
	f.fake.DestroyErr = func(string) error { return sandboxtest.ErrInjected }

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	go func() { <-started; cancel() }()

	_, err := f.svc.Exec(ctx, run.ID, exec("sleep 1000"))
	if !errors.Is(err, sandbox.ErrDestroyFailed) {
		t.Fatalf("err = %v, want ErrDestroyFailed", err)
	}

	if alloc, _ := f.svc.Allocation(t.Context(), run.ID); alloc.State != "cleanup_pending" {
		t.Fatalf("allocation = %+v", alloc)
	}
}

func TestConcurrentCommandCapAndSingleCreate(t *testing.T) {
	f := newFixture(t)
	_, run := f.newRun(t)

	block := make(chan struct{})
	entered := make(chan struct{}, 8)
	f.fake.OnExec = func(_ context.Context, _ string, _ sandbox.ExecSpec) (sandbox.ExecResult, error) {
		entered <- struct{}{}

		<-block

		return sandbox.ExecResult{Outcome: sandbox.OutcomeCompleted}, nil
	}

	var wg sync.WaitGroup

	errs := make(chan error, 8)

	for range 2 {
		wg.Go(func() { _, err := f.svc.Exec(t.Context(), run.ID, exec("hold")); errs <- err })
	}

	<-entered
	<-entered

	if _, err := f.svc.Exec(t.Context(), run.ID, exec("third")); !errors.Is(err, sandbox.ErrTooManyExecs) {
		t.Fatalf("third concurrent command: %v", err)
	}

	close(block)
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}

	if len(f.fake.Creates()) != 1 {
		t.Fatalf("concurrent first use created %d sandboxes, want 1", len(f.fake.Creates()))
	}
}

func TestLostSandboxIsReportedAndDestroyed(t *testing.T) {
	f := newFixture(t)
	_, run := f.newRun(t)

	if _, err := f.svc.Exec(t.Context(), run.ID, exec("x")); err != nil {
		t.Fatal(err)
	}

	f.fake.OnExec = func(context.Context, string, sandbox.ExecSpec) (sandbox.ExecResult, error) {
		return sandbox.ExecResult{}, &sandbox.ProviderError{Op: "exec", Class: "not_found"}
	}

	_, err := f.svc.Exec(t.Context(), run.ID, exec("y"))
	if !errors.Is(err, sandbox.ErrSandboxLost) || !errors.Is(err, sandbox.ErrNotFound) {
		t.Fatalf("a vanished sandbox must be an explicit loss: %v", err)
	}

	if alloc, _ := f.svc.Allocation(
		t.Context(),
		run.ID,
	); alloc.State != "destroyed" ||
		alloc.EndReason != sandbox.EndLost {
		t.Fatalf("allocation = %+v", alloc)
	}
}

func TestLogsAndErrorsCarryNoCommandOrSecret(t *testing.T) {
	f := newFixture(t)
	_, run := f.newRun(t)

	const canary = "CANARY-SECRET-COMMAND-TEXT"

	f.fake.DestroyErr = func(string) error {
		return &sandbox.ProviderError{Op: "destroy", Class: "unavailable", Status: 503}
	}

	if _, err := f.svc.Exec(t.Context(), run.ID, exec("echo "+canary)); err != nil {
		t.Fatal(err)
	}

	err := f.svc.ReleaseRun(t.Context(), run.ID)
	if err == nil {
		t.Fatal("expected destroy failure")
	}

	if strings.Contains(err.Error(), canary) || strings.Contains(f.logText(), canary) {
		t.Fatalf("command text leaked: err=%v logs=%s", err, f.logText())
	}

	if !strings.Contains(f.logText(), "sandbox destroy failed") {
		t.Fatalf("a failed destroy must be logged: %s", f.logText())
	}
}
