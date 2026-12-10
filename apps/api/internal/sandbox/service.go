package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/sandbox/internal/sandboxdb"
)

// UnenforcedQuotas lists quotas this boundary does NOT enforce. CPU time and process count cannot be limited at the
// E2B API (measured in the AH0.3 spike, ADR 0015), and a guest ulimit is not a boundary
// because the guest user can be root. Cost and blast radius are bounded instead by the VM size,
// the wall-clock lifetime, the output cap, the exec concurrency cap and Lambda's run budget.
const UnenforcedQuotas = "cpu_time,process_count"

// Limits of one command request.
const (
	maxCommandBytes = 64 << 10
	teardownTimeout = 15 * time.Second
	recordTimeout   = 5 * time.Second
	minLifetime     = time.Second
)

var (
	// ErrInvalidRequest rejects a malformed or over-limit request.
	ErrInvalidRequest = errors.New("invalid sandbox request")
	// ErrRunNotActive means the persisted run is missing, deleted or no longer running.
	ErrRunNotActive = errors.New("sandbox run is not active")
	// ErrSandboxUnavailable means the run's one sandbox is being created elsewhere, is
	// awaiting cleanup, failed to create or was destroyed. It is never replaced or reused.
	ErrSandboxUnavailable = errors.New("sandbox is unavailable for this run")
	// ErrSandboxExpired means the sandbox lifetime ended.
	ErrSandboxExpired = errors.New("sandbox lifetime ended")
	// ErrBudgetExhausted means the run has no wall time left for a sandbox.
	ErrBudgetExhausted = errors.New("run wall-time budget is exhausted")
	// ErrTooManyExecs means the run already has the maximum concurrent commands.
	ErrTooManyExecs = errors.New("too many concurrent sandbox commands for this run")
	// ErrDestroyFailed means a sandbox may still exist. It stays recorded as cleanup_pending.
	ErrDestroyFailed = errors.New("sandbox destroy failed; cleanup pending")
	// ErrSandboxLost means the run's sandbox disappeared or became unusable mid-run (the provider
	// no longer has it, it stopped, or this process lost its access token after a restart). The
	// command's result is unknown and the sandbox is never replaced or resumed.
	ErrSandboxLost = errors.New("sandbox lost")
	// ErrShuttingDown means the service no longer admits commands.
	ErrShuttingDown = errors.New("sandbox service is shutting down")
)

// Reasons a teardown began, stored in sandbox_allocations.end_reason. They are fixed labels, never
// provider text.
const (
	EndReleased       = "released"
	EndCommandFailed  = "command_failed"
	EndLost           = "sandbox_lost"
	EndNoCredential   = "no_credential" //nolint:gosec // an end-reason label, not a credential
	EndExpired        = "expired"
	EndCreateUnknown  = "create_unknown"
	EndCreateNotSaved = "create_not_recorded"
	EndShutdown       = "shutdown"
)

// Config pins what Lambda asks the provider for. ConfigVersion is recorded on every
// allocation so a later template or profile change is distinguishable.
type Config struct {
	TemplateID    string
	ConfigVersion string
	// Env is the opaque deployment label tagged on every sandbox.
	Env string
	// CPUCount and MemoryMB are the VM size; zero values use the accepted 2 vCPU / 512 MiB.
	CPUCount int
	MemoryMB int
	// MaxLifetime caps one sandbox's lifetime; the default and maximum is 300 s.
	MaxLifetime time.Duration
	// MaxExecsPerRun bounds concurrent commands per run (default 2).
	MaxExecsPerRun int
	// DefaultOutputBytes and MaxOutputBytes bound one command's stdout+stderr
	// (defaults 32 KiB and 64 KiB).
	DefaultOutputBytes int
	MaxOutputBytes     int
	// Sweep tunes the cleanup sweeper; zero values use the defaults in sweep.go.
	Sweep SweepConfig
}

func (c Config) withDefaults() (Config, error) {
	sweep, err := c.Sweep.withDefaults()
	if err != nil {
		return c, err
	}

	c.Sweep = sweep

	if c.TemplateID == "" || c.ConfigVersion == "" || c.Env == "" {
		return c, errors.New("sandbox config requires template, config version and environment")
	}

	if c.CPUCount == 0 {
		c.CPUCount = 2
	}

	if c.MemoryMB == 0 {
		c.MemoryMB = 512
	}

	if c.MaxLifetime == 0 {
		c.MaxLifetime = 300 * time.Second
	}

	if c.MaxExecsPerRun == 0 {
		c.MaxExecsPerRun = 2
	}

	if c.DefaultOutputBytes == 0 {
		c.DefaultOutputBytes = 32 << 10
	}

	if c.MaxOutputBytes == 0 {
		c.MaxOutputBytes = 64 << 10
	}

	if c.MaxLifetime < minLifetime || c.MaxLifetime > 300*time.Second || c.CPUCount < 1 || c.MemoryMB < 128 ||
		c.MaxExecsPerRun < 1 || c.DefaultOutputBytes < 1 || c.DefaultOutputBytes > c.MaxOutputBytes {
		return c, errors.New("sandbox config limits are out of range")
	}

	return c, nil
}

// Allocation is the durable record of a run's sandbox. It holds identifiers and an error
// class only; never a credential.
type Allocation struct {
	ID                uuid.UUID
	RunID             uuid.UUID
	UserID            uuid.UUID
	Provider          string
	ProviderSandboxID string
	TemplateID        string
	ConfigVersion     string
	State             string
	CreatedAt         time.Time
	ExpiresAt         time.Time
	DestroyedAt       time.Time
	LastErrorClass    string
	// EndReason says why teardown began (End* constants); empty while the sandbox is in use.
	EndReason       string
	CleanupAttempts int
	NextCleanupAt   time.Time
}

// ExecRequest is one command. The run, User and sandbox come from persisted state, never from
// the request.
type ExecRequest struct {
	Command string
	// Timeout is clamped to the run's remaining wall time and the sandbox lifetime.
	Timeout time.Duration
	// MaxOutputBytes is clamped to Config.MaxOutputBytes; zero uses the default.
	MaxOutputBytes int
	OnOutput       func(OutputStream, []byte)
	Exchange       func(context.Context, OutputStream, []byte) ([]byte, error)
}

// Service owns run-scoped sandbox lifecycles. It is safe for concurrent use; a run's sandbox
// is created on first Exec and destroyed by ReleaseRun, cancellation of a running command, or
// a failed command.
type Service struct {
	admissionDisabled atomic.Bool
	pool              *pgxpool.Pool
	q                 *sandboxdb.Queries
	provider          Provider
	cfg               Config
	logger            *slog.Logger

	mu      sync.Mutex
	runs    map[uuid.UUID]*runState
	owned   map[uuid.UUID]struct{} // runs whose sandbox this process created and has not destroyed
	closing bool
}

type runState struct {
	refs      int
	lifecycle sync.Mutex // serializes create and destroy for one run
	execs     map[string]*inflight
}

type inflight struct{ stopped atomic.Bool }

// NewService builds the lifecycle owner around one provider.
func NewService(pool *pgxpool.Pool, provider Provider, cfg Config, logger *slog.Logger) (*Service, error) {
	cfg, err := cfg.withDefaults()
	if err != nil {
		return nil, err
	}

	if provider == nil || pool == nil || logger == nil {
		return nil, errors.New("sandbox service requires a pool, provider and logger")
	}

	return &Service{
		pool: pool, q: sandboxdb.New(pool), provider: provider, cfg: cfg, logger: logger,
		runs: make(map[uuid.UUID]*runState), owned: make(map[uuid.UUID]struct{}),
	}, nil
}

func (s *Service) acquireState(runID uuid.UUID) *runState {
	s.mu.Lock()
	defer s.mu.Unlock()

	rs := s.runs[runID]
	if rs == nil {
		rs = &runState{execs: make(map[string]*inflight)}
		s.runs[runID] = rs
	}

	rs.refs++

	return rs
}

func (s *Service) releaseState(runID uuid.UUID, rs *runState) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rs.refs--
	if rs.refs == 0 && len(rs.execs) == 0 {
		delete(s.runs, runID)
	}
}

// Exec runs one bounded command in the run's sandbox, creating the sandbox on first use. A
// cancelled context signals the process and then destroys the sandbox; if destroying fails the
// error wraps ErrDestroyFailed even though the command outcome is reported.
func (s *Service) Exec(ctx context.Context, runID uuid.UUID, req ExecRequest) (ExecResult, error) {
	if s.admissionDisabled.Load() {
		return ExecResult{}, ErrSandboxUnavailable
	}

	if !s.validExecRequest(runID, req) {
		return ExecResult{}, ErrInvalidRequest
	}

	s.mu.Lock()
	closing := s.closing
	s.mu.Unlock()

	if closing {
		return ExecResult{}, ErrShuttingDown
	}

	rs := s.acquireState(runID)
	defer s.releaseState(runID, rs)

	alloc, err := s.acquire(ctx, runID, rs)
	if errors.Is(err, ErrRunNotActive) {
		// A run that ended must not keep a sandbox; retry a release that failed earlier.
		return ExecResult{}, errors.Join(err, s.destroy(ctx, runID, rs, EndReleased))
	}

	if err != nil {
		return ExecResult{}, err
	}

	remaining := time.Until(alloc.ExpiresAt)
	if remaining < minLifetime {
		return ExecResult{}, s.expired(ctx, runID, rs)
	}

	timeout := req.Timeout
	if timeout == 0 || timeout > remaining {
		timeout = remaining
	}

	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < timeout {
		timeout = time.Until(deadline)
	}

	maxOutput := req.MaxOutputBytes
	if maxOutput == 0 {
		maxOutput = s.cfg.DefaultOutputBytes
	}

	tag := uuid.NewString()
	flight := &inflight{}

	s.mu.Lock()
	if len(rs.execs) >= s.cfg.MaxExecsPerRun {
		s.mu.Unlock()

		return ExecResult{}, ErrTooManyExecs
	}

	rs.execs[tag] = flight
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(rs.execs, tag)
		s.mu.Unlock()
	}()

	res, err := s.provider.Exec(ctx, alloc.ProviderSandboxID, ExecSpec{
		Tag:            tag,
		Command:        req.Command,
		Timeout:        timeout,
		MaxOutputBytes: maxOutput,
		OnOutput:       req.OnOutput,
		Exchange:       req.Exchange,
	})
	if res.Outcome == OutcomeCompleted && flight.stopped.Load() {
		res.Outcome = OutcomeStopped
	}

	if err == nil && res.Outcome != OutcomeCancelled && res.Outcome != OutcomeTimeout && !res.KillFailed {
		return res, nil
	}

	// A cancelled, unconfirmed or failed command leaves unknown process state in a
	// disposable sandbox, so the sandbox goes with it. A provider that no longer has the
	// sandbox, or a process that lost its access token, is a loss, never a command result.
	reason, lost := EndCommandFailed, false

	if err != nil {
		if r, ok := s.classifyLoss(ctx, alloc.ProviderSandboxID, err); ok {
			reason, lost = r, true
		}
	}

	destroyErr := s.destroy(context.WithoutCancel(ctx), runID, rs, reason)

	var errs []error

	switch {
	case lost:
		errs = append(errs, fmt.Errorf("%w: %s: %w", ErrSandboxLost, reason, err))
	case err != nil:
		errs = append(errs, fmt.Errorf("sandbox command failed: %w", err))
	case res.Outcome == OutcomeCancelled:
		errs = append(errs, cmp.Or(ctx.Err(), context.Canceled))
	case res.Outcome == OutcomeTimeout:
		errs = append(errs, context.DeadlineExceeded)
	}

	return res, errors.Join(append(errs, destroyErr)...)
}

func (s *Service) validExecRequest(runID uuid.UUID, req ExecRequest) bool {
	return runID != uuid.Nil && req.Command != "" && len(req.Command) <= maxCommandBytes &&
		utf8.ValidString(req.Command) &&
		req.Timeout >= 0 &&
		req.MaxOutputBytes >= 0 &&
		req.MaxOutputBytes <= s.cfg.MaxOutputBytes
}

// classifyLoss reports whether a failed command means the sandbox is gone or unusable. A caller
// that cancelled is not a loss.
func (s *Service) classifyLoss(ctx context.Context, id string, err error) (string, bool) {
	switch ErrorClass(err) {
	case "no_credential":
		return EndNoCredential, true
	case "not_found":
		return EndLost, true
	}

	if ctx.Err() != nil {
		return "", false
	}

	inspectCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()

	info, ierr := s.provider.Inspect(inspectCtx, id)
	if errors.Is(ierr, ErrNotFound) || (ierr == nil && !info.Running) {
		return EndLost, true
	}

	return "", false
}

// Stop signals every running command of the run to exit (SIGKILL) without destroying the sandbox.
func (s *Service) Stop(ctx context.Context, runID uuid.UUID) error {
	return s.signalAll(ctx, runID)
}

func (s *Service) signalAll(ctx context.Context, runID uuid.UUID) error {
	s.mu.Lock()

	var tags []string

	if rs := s.runs[runID]; rs != nil {
		for tag, f := range rs.execs {
			f.stopped.Store(true)

			tags = append(tags, tag)
		}
	}
	s.mu.Unlock()

	if len(tags) == 0 {
		return nil
	}

	alloc, err := s.q.GetSandboxAllocationForRun(ctx, runID)
	if err != nil {
		return allocationError(err)
	}

	var errs []error

	for _, tag := range tags {
		errs = append(errs, s.provider.Signal(ctx, alloc.ProviderSandboxID.String, tag, SignalKill))
	}

	return errors.Join(errs...)
}

// ReleaseRun destroys the run's sandbox, if any. It is idempotent and safe to call for runs
// that never used a sandbox. A failed destroy is recorded as cleanup_pending and returned.
func (s *Service) ReleaseRun(ctx context.Context, runID uuid.UUID) error {
	rs := s.acquireState(runID)
	defer s.releaseState(runID, rs)

	// Kill running commands first, then destroy; a signal failure does not skip the destroy.
	signalErr := s.signalAll(context.WithoutCancel(ctx), runID)
	if signalErr != nil {
		s.logger.WarnContext(ctx, "sandbox command signal failed during release", "run_id", runID)
	}

	return s.destroy(ctx, runID, rs, EndReleased)
}

// Allocation returns the durable record for a run.
func (s *Service) Allocation(ctx context.Context, runID uuid.UUID) (Allocation, error) {
	row, err := s.q.GetSandboxAllocationForRun(ctx, runID)
	if err != nil {
		return Allocation{}, allocationError(err)
	}

	return fromRow(row), nil
}

// Inspect returns the durable record and, for an active sandbox, the provider's current view.
func (s *Service) Inspect(ctx context.Context, runID uuid.UUID) (Allocation, Info, error) {
	alloc, err := s.Allocation(ctx, runID)
	if err != nil || alloc.State != "active" {
		return alloc, Info{}, err
	}

	info, err := s.provider.Inspect(ctx, alloc.ProviderSandboxID)

	return alloc, info, err
}

func allocationError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrSandboxUnavailable
	}

	return err
}

func (s *Service) acquire(ctx context.Context, runID uuid.UUID, rs *runState) (Allocation, error) {
	rs.lifecycle.Lock()
	defer rs.lifecycle.Unlock()

	s.mu.Lock()
	closing := s.closing
	s.mu.Unlock()

	if closing {
		return Allocation{}, ErrShuttingDown
	}

	scope, err := s.q.GetSandboxRunScope(ctx, runID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Allocation{}, ErrRunNotActive
		}

		return Allocation{}, err
	}

	if scope.Status != "running" {
		return Allocation{}, ErrRunNotActive
	}

	timeout := s.cfg.MaxLifetime
	if deadline, ok := ctx.Deadline(); ok {
		timeout = min(timeout, time.Until(deadline))
	}

	timeout = timeout.Truncate(time.Second)
	if timeout < minLifetime {
		return Allocation{}, ErrBudgetExhausted
	}

	row, err := s.q.CreateSandboxAllocation(ctx, sandboxdb.CreateSandboxAllocationParams{
		ID: uuid.New(), RunID: scope.RunID, UserID: scope.UserID, Provider: s.provider.Name(),
		TemplateID: s.cfg.TemplateID, ConfigVersion: s.cfg.ConfigVersion, ExpiresAt: time.Now().Add(timeout),
	})

	switch {
	case err == nil:
		return s.create(ctx, scope.UserID, row, timeout)
	case !errors.Is(err, pgx.ErrNoRows):
		return Allocation{}, err
	}

	existing, err := s.q.GetSandboxAllocationForRun(ctx, runID)
	if err != nil {
		return Allocation{}, err
	}

	// The persisted owner must match; a mismatch is never served.
	if existing.UserID != scope.UserID {
		return Allocation{}, ErrSandboxUnavailable
	}

	switch existing.State {
	case "active":
		if !existing.ProviderSandboxID.Valid {
			return Allocation{}, ErrSandboxUnavailable
		}
	default:
		// The run is still running but its one sandbox is gone: report why, never replace it.
		switch existing.EndReason.String {
		case EndExpired:
			return Allocation{}, ErrSandboxExpired
		case EndLost, EndNoCredential:
			return Allocation{}, ErrSandboxLost
		}

		return Allocation{}, ErrSandboxUnavailable
	}

	return fromRow(existing), nil
}

func (s *Service) create(
	ctx context.Context,
	userID uuid.UUID,
	row sandboxdb.SandboxAllocation,
	timeout time.Duration,
) (Allocation, error) {
	s.mu.Lock()
	closing := s.closing
	s.mu.Unlock()

	if closing {
		s.markPending(ctx, row, "shutdown", EndShutdown)

		return Allocation{}, ErrShuttingDown
	}

	inst, err := s.provider.Create(ctx, CreateSpec{
		TemplateID: s.cfg.TemplateID, CPUCount: s.cfg.CPUCount, MemoryMB: s.cfg.MemoryMB, Timeout: timeout,
		IdempotencyKey: row.ID.String(),
		Tags:           map[string]string{TagRunID: row.RunID.String(), TagUser: userID.String(), TagEnv: s.cfg.Env},
	})
	if err != nil {
		return Allocation{}, s.createFailed(ctx, row, err)
	}

	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()

	n, err := s.q.ActivateSandboxAllocation(recordCtx, sandboxdb.ActivateSandboxAllocationParams{
		ID: row.ID, ProviderSandboxID: pgtype.Text{String: inst.ID, Valid: true},
	})
	if err != nil || n == 0 {
		// The sandbox exists but cannot be recorded as active: never leave it behind.
		s.logger.ErrorContext(ctx, "sandbox created but not recorded", "run_id", row.RunID, "allocation_id", row.ID)

		destroyCtx, cancelDestroy := context.WithTimeout(context.WithoutCancel(ctx), teardownTimeout)
		defer cancelDestroy()

		if derr := s.provider.Destroy(destroyCtx, inst.ID); derr != nil {
			s.markPending(destroyCtx, row, ErrorClass(derr), EndCreateNotSaved)

			return Allocation{}, errors.Join(ErrDestroyFailed, ErrSandboxUnavailable)
		}

		_, _ = s.q.MarkSandboxDestroyed(destroyCtx, sandboxdb.MarkSandboxDestroyedParams{
			ID: row.ID, EndReason: pgtype.Text{String: EndCreateNotSaved, Valid: true},
		})

		return Allocation{}, ErrSandboxUnavailable
	}

	s.mu.Lock()
	s.owned[row.RunID] = struct{}{}
	s.mu.Unlock()

	row.State, row.ProviderSandboxID = "active", pgtype.Text{String: inst.ID, Valid: true}

	return fromRow(row), nil
}

func (s *Service) createFailed(ctx context.Context, row sandboxdb.SandboxAllocation, err error) error {
	class := ErrorClass(err)

	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), teardownTimeout)
	defer cancel()

	var pe *ProviderError
	if errors.As(err, &pe) && pe.Definite {
		_, _ = s.q.FailSandboxAllocation(recordCtx, sandboxdb.FailSandboxAllocationParams{
			ID: row.ID, ErrorClass: pgtype.Text{String: class, Valid: true},
		})

		return err
	}

	// The outcome is unknown: the sandbox may exist. Look for it by tag now and keep the row
	// findable for a retry when it cannot be shown to be gone.
	// A clean tag lookup proves nothing about a create still in flight, so the row stays
	// cleanup_pending for the sweeper either way.
	cleanErr := s.destroyByTag(recordCtx, row.RunID)

	s.markPending(recordCtx, row, class, EndCreateUnknown)

	if cleanErr != nil {
		return errors.Join(err, ErrDestroyFailed)
	}

	return err
}

func (s *Service) markPending(ctx context.Context, row sandboxdb.SandboxAllocation, class, reason string) {
	next := s.now().Add(min(jitter(backoff(int(row.CleanupAttempts), s.cfg.Sweep)), s.cfg.Sweep.BackoffCap))

	if _, err := s.q.MarkSandboxCleanupPending(ctx, sandboxdb.MarkSandboxCleanupPendingParams{
		ID: row.ID, ErrorClass: pgtype.Text{String: class, Valid: class != ""},
		NextCleanupAt: pgtype.Timestamptz{Time: next, Valid: true},
		EndReason:     pgtype.Text{String: reason, Valid: reason != ""},
	}); err != nil {
		s.logger.ErrorContext(ctx, "sandbox cleanup record failed", "run_id", row.RunID, "allocation_id", row.ID)
	}
}

func (s *Service) destroyByTag(ctx context.Context, runID uuid.UUID) error {
	found, err := s.provider.List(ctx, map[string]string{TagRunID: runID.String(), TagEnv: s.cfg.Env})
	if err != nil {
		return err
	}

	var errs []error
	for _, info := range found {
		errs = append(errs, s.provider.Destroy(ctx, info.ID))
	}

	return errors.Join(errs...)
}

func (s *Service) expired(ctx context.Context, runID uuid.UUID, rs *runState) error {
	if err := s.destroy(context.WithoutCancel(ctx), runID, rs, EndExpired); err != nil {
		return errors.Join(ErrSandboxExpired, err)
	}

	return ErrSandboxExpired
}

// destroy tears down the run's sandbox and records the outcome. Success is recorded only after
// the provider confirms the sandbox is gone.
func (s *Service) destroy(ctx context.Context, runID uuid.UUID, rs *runState, reason string) error {
	return s.destroyWithin(ctx, runID, rs, reason, teardownTimeout)
}

func (s *Service) destroyWithin(
	ctx context.Context,
	runID uuid.UUID,
	rs *runState,
	reason string,
	limit time.Duration,
) error {
	rs.lifecycle.Lock()
	defer rs.lifecycle.Unlock()

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer cancel()

	row, err := s.q.GetSandboxAllocationForRun(ctx, runID)
	if errors.Is(err, pgx.ErrNoRows) {
		s.forgetOwned(runID)

		return nil
	}

	if err != nil {
		return err
	}

	return s.teardown(ctx, row, reason)
}

// teardown destroys one allocation's sandbox at the provider and records the result. The caller
// holds the run's lifecycle lock. The row is marked destroyed only after the provider confirms
// (204/404); a failure keeps it cleanup_pending with a backed-off retry time.
func (s *Service) teardown(ctx context.Context, row sandboxdb.SandboxAllocation, reason string) error {
	switch row.State {
	case "destroyed", "create_failed":
		s.forgetOwned(row.RunID)

		return nil
	}

	var err error
	if row.ProviderSandboxID.Valid {
		err = s.provider.Destroy(ctx, row.ProviderSandboxID.String)
	} else {
		err = s.destroyByTag(ctx, row.RunID)
	}

	// Recording must survive the caller's cancellation, or a cancelled sweep would lose the
	// outcome of a destroy it already made.
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()

	if err != nil {
		class := ErrorClass(err)
		attempts := int(row.CleanupAttempts) + 1

		s.markPending(recordCtx, row, class, reason)
		s.logger.ErrorContext(recordCtx, "sandbox destroy failed", "run_id", row.RunID, "allocation_id", row.ID,
			"error_class", class, "cleanup_attempts", attempts)

		if attempts >= s.cfg.Sweep.AlertAfterAttempts {
			s.logger.ErrorContext(recordCtx, "sandbox cleanup alert: teardown keeps failing", "alert", true,
				"run_id", row.RunID, "allocation_id", row.ID, "error_class", class, "cleanup_attempts", attempts)
		}

		return fmt.Errorf("%w: %s", ErrDestroyFailed, class)
	}

	if _, err := s.q.MarkSandboxDestroyed(recordCtx, sandboxdb.MarkSandboxDestroyedParams{
		ID: row.ID, EndReason: pgtype.Text{String: reason, Valid: reason != ""},
	}); err != nil {
		s.logger.ErrorContext(recordCtx, "sandbox destroy record failed", "run_id", row.RunID, "allocation_id", row.ID)

		return fmt.Errorf("%w: record", ErrDestroyFailed)
	}

	s.forgetOwned(row.RunID)

	return nil
}

func (s *Service) forgetOwned(runID uuid.UUID) {
	s.mu.Lock()
	delete(s.owned, runID)
	s.mu.Unlock()
}

func fromRow(r sandboxdb.SandboxAllocation) Allocation {
	return Allocation{
		ID: r.ID, RunID: r.RunID, UserID: r.UserID, Provider: r.Provider, ProviderSandboxID: r.ProviderSandboxID.String,
		TemplateID: r.TemplateID, ConfigVersion: r.ConfigVersion, State: r.State, CreatedAt: r.CreatedAt,
		ExpiresAt: r.ExpiresAt, DestroyedAt: r.DestroyedAt.Time, LastErrorClass: r.LastErrorClass.String,
		EndReason: r.EndReason.String, CleanupAttempts: int(r.CleanupAttempts), NextCleanupAt: r.NextCleanupAt.Time,
	}
}

func (s *Service) now() time.Time { return s.cfg.Sweep.Now() }
