package sandbox

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Glioh/lambda/apps/api/internal/sandbox/internal/sandboxdb"
)

// SweepConfig bounds the in-process cleanup sweeper. There is no job queue: every API instance
// may run a sweeper, and rows are leased in PostgreSQL so instances never handle the same row at
// once. Zero values use the defaults noted on each field.
type SweepConfig struct {
	// Interval is the base time between passes (30 s); each wait is jittered by +-20 %.
	Interval time.Duration
	// Batch is the most rows leased per pass (10). OrphanBatch is the most provider-only orphans
	// destroyed per pass (10).
	Batch       int
	OrphanBatch int
	// Concurrency is the most teardowns in flight (5).
	Concurrency int
	// CallTimeout bounds one row's provider calls (10 s).
	CallTimeout time.Duration
	// Lease is how long a leased row is hidden from other sweepers (40 s). It must cover one
	// pass's worst case, ceil(Batch/Concurrency) * (CallTimeout + recordTimeout), so a live sweeper keeps its rows.
	Lease time.Duration
	// StaleAllocating is how old an allocating row (or a pending row without a provider ID)
	// must be before its create is presumed dead and swept by tag (2 min).
	StaleAllocating time.Duration
	// BackoffBase and BackoffCap bound the exponential retry delay after a failed teardown
	// (5 s, 5 min).
	BackoffBase time.Duration
	BackoffCap  time.Duration
	// AlertAfterAttempts logs an alert-level line once a row's teardown has failed this many times
	// in a row (5).
	AlertAfterAttempts int
	// Now is the clock; tests replace it. Default time.Now.
	Now func() time.Time
}

func (c SweepConfig) withDefaults() (SweepConfig, error) {
	def := func(v *time.Duration, d time.Duration) {
		if *v == 0 {
			*v = d
		}
	}
	defInt := func(v *int, d int) {
		if *v == 0 {
			*v = d
		}
	}

	def(&c.Interval, 30*time.Second)
	def(&c.CallTimeout, 10*time.Second)
	def(&c.StaleAllocating, 2*time.Minute)
	def(&c.BackoffBase, 5*time.Second)
	def(&c.BackoffCap, 5*time.Minute)
	defInt(&c.Batch, 10)
	defInt(&c.OrphanBatch, 10)
	defInt(&c.Concurrency, 5)
	defInt(&c.AlertAfterAttempts, 5)

	if c.Now == nil {
		c.Now = time.Now
	}

	if c.Batch < 1 || c.OrphanBatch < 1 || c.Concurrency < 1 || c.Interval < 0 || c.CallTimeout < 0 ||
		c.StaleAllocating < 0 || c.BackoffBase < 0 || c.BackoffCap < c.BackoffBase || c.AlertAfterAttempts < 1 {
		return c, errors.New("sandbox sweep config is out of range")
	}

	worst := time.Duration((c.Batch+c.Concurrency-1)/c.Concurrency) * (c.CallTimeout + recordTimeout)
	if c.Lease == 0 {
		c.Lease = worst + c.CallTimeout
	}

	if c.Lease < worst {
		return c, errors.New("sandbox sweep lease is shorter than one pass")
	}

	return c, nil
}

// backoff is the delay before retrying a teardown that has already failed attempts times:
// BackoffBase doubling each time, capped at BackoffCap.
func backoff(attempts int, cfg SweepConfig) time.Duration {
	d := cfg.BackoffBase
	for range min(max(attempts, 0), 30) {
		d *= 2
		if d >= cfg.BackoffCap {
			return cfg.BackoffCap
		}
	}

	return min(d, cfg.BackoffCap)
}

// SweepResult counts what one pass did, for logs and tests.
type SweepResult struct {
	// Claimed rows were leased; Destroyed were confirmed gone; Failed stay cleanup_pending with a
	// later retry time; Skipped were busy in this process and retry after their lease.
	Claimed, Destroyed, Failed, Skipped int
	// Orphans are provider sandboxes tagged for this environment with no live allocation;
	// OrphansDestroyed were confirmed gone.
	Orphans, OrphansDestroyed int
}

// RunSweeper sweeps until ctx is cancelled and then returns; the caller owns the goroutine and
// must wait for it before closing the database pool. Passes are separated by a jittered interval.
func (s *Service) RunSweeper(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}

		res, err := s.SweepOnce(ctx)

		switch {
		case err != nil && ctx.Err() == nil:
			s.logger.ErrorContext(ctx, "sandbox sweep failed", "error_class", ErrorClass(err))
		case res.Claimed+res.Orphans > 0:
			s.logger.InfoContext(ctx, "sandbox sweep", "claimed", res.Claimed, "destroyed", res.Destroyed,
				"failed", res.Failed, "skipped", res.Skipped, "orphans", res.Orphans,
				"orphans_destroyed", res.OrphansDestroyed)
		}

		timer.Reset(jitter(s.cfg.Sweep.Interval))
	}
}

func jitter(d time.Duration) time.Duration {
	return d - d/5 + time.Duration(rand.Int64N(int64(d)*2/5+1)) //nolint:gosec // scheduling jitter only
}

// SweepOnce runs one bounded pass: it leases due rows (failed teardowns whose backoff elapsed,
// expired or run-less active sandboxes, stale allocations) and destroys them, then destroys
// tagged provider sandboxes that no live allocation owns. A row becomes destroyed only after the
// provider confirms; provider calls never run inside a database transaction.
func (s *Service) SweepOnce(ctx context.Context) (SweepResult, error) {
	cfg, now := s.cfg.Sweep, s.now()

	rows, err := s.q.ClaimDueSandboxAllocations(ctx, sandboxdb.ClaimDueSandboxAllocationsParams{
		Now: now, StaleBefore: now.Add(-cfg.StaleAllocating), LeaseUntil: now.Add(cfg.Lease),
		Batch: int32(min(cfg.Batch, 1000)), //nolint:gosec // clamped above
	})
	if err != nil {
		return SweepResult{}, fmt.Errorf("claim sandbox cleanups: %w", err)
	}

	res := SweepResult{Claimed: len(rows)}

	var (
		mu sync.Mutex
		wg sync.WaitGroup
	)

	slots := make(chan struct{}, cfg.Concurrency)

	for _, row := range rows {
		slots <- struct{}{}

		wg.Go(func() {
			defer func() { <-slots }()

			outcome := s.sweepRow(ctx, row)

			mu.Lock()
			defer mu.Unlock()

			switch outcome {
			case sweepDestroyed:
				res.Destroyed++
			case sweepFailed:
				res.Failed++
			case sweepSkipped:
				res.Skipped++
			}
		})
	}

	wg.Wait()

	if ctx.Err() != nil {
		return res, ctx.Err()
	}

	if err := s.pruneOwned(ctx); err != nil {
		return res, fmt.Errorf("reconcile local sandbox ownership: %w", err)
	}

	orphans, destroyed, err := s.sweepOrphans(ctx)
	res.Orphans, res.OrphansDestroyed = orphans, destroyed

	return res, err
}

// Another API instance can finish cleanup or a Chat deletion can remove the allocation.
func (s *Service) pruneOwned(ctx context.Context) error {
	s.mu.Lock()

	runs := make([]uuid.UUID, 0, len(s.owned))
	for runID := range s.owned {
		runs = append(runs, runID)
	}
	s.mu.Unlock()

	if len(runs) == 0 {
		return nil
	}

	rows, err := s.q.ListSandboxAllocationsForRuns(ctx, runs)
	if err != nil {
		return err
	}

	live := make(map[uuid.UUID]bool, len(rows))
	for _, row := range rows {
		live[row.RunID] = row.State != "destroyed" && row.State != "create_failed"
	}

	for _, runID := range runs {
		if !live[runID] {
			s.forgetOwned(runID)
		}
	}

	return nil
}

type sweepOutcome int

const (
	sweepDestroyed sweepOutcome = iota
	sweepFailed
	sweepSkipped
)

func (s *Service) sweepRow(ctx context.Context, row sandboxdb.SandboxAllocation) sweepOutcome {
	if ctx.Err() != nil {
		return sweepSkipped
	}

	rs := s.acquireState(row.RunID)
	defer s.releaseState(row.RunID, rs)

	// A create or destroy in progress in this process owns the run; its lease will expire and the
	// next pass retries.
	if !rs.lifecycle.TryLock() {
		return sweepSkipped
	}
	defer rs.lifecycle.Unlock()

	reason := EndReleased

	switch row.State {
	case "active":
		if !row.ExpiresAt.After(s.now()) {
			reason = EndExpired
		}
	case "allocating":
		reason = EndCreateUnknown
	}

	callCtx, cancel := context.WithTimeout(ctx, s.cfg.Sweep.CallTimeout)
	defer cancel()

	if err := s.teardown(callCtx, row, reason); err != nil {
		return sweepFailed
	}

	return sweepDestroyed
}

// sweepOrphans destroys provider sandboxes tagged for this environment whose run has no live
// allocation: either no row at all (a crash cannot cause this, because the row is committed
// before create, but a lost row or another process's leftovers can) or a terminal row
// (destroyed or create_failed, e.g. an unknown create outcome that completed later).
// Sandboxes without a parseable run tag are left alone and logged.
func (s *Service) sweepOrphans(ctx context.Context) (found, destroyed int, err error) {
	cfg := s.cfg.Sweep

	listCtx, cancel := context.WithTimeout(ctx, cfg.CallTimeout)
	defer cancel()

	infos, err := s.provider.List(listCtx, map[string]string{TagEnv: s.cfg.Env})
	if err != nil {
		return 0, 0, fmt.Errorf("list sandboxes: %w", err)
	}

	runs := make([]uuid.UUID, 0, len(infos))
	byInfo := make(map[string]uuid.UUID, len(infos))

	for _, info := range infos {
		runID, perr := uuid.Parse(info.Tags[TagRunID])
		if perr != nil {
			s.logger.WarnContext(ctx, "sandbox without a run tag left alone", "provider_sandbox_id", info.ID)

			continue
		}

		runs = append(runs, runID)
		byInfo[info.ID] = runID
	}

	if len(runs) == 0 {
		return 0, 0, nil
	}

	rows, err := s.q.ListSandboxAllocationsForRuns(ctx, runs)
	if err != nil {
		return 0, 0, fmt.Errorf("list allocations: %w", err)
	}

	allocs := make(map[uuid.UUID]sandboxdb.SandboxAllocation, len(rows))
	for _, r := range rows {
		allocs[r.RunID] = r
	}

	var orphans []string

	for _, info := range infos {
		runID, ok := byInfo[info.ID]
		if !ok {
			continue
		}

		a, has := allocs[runID]

		switch {
		case !has, a.State == "destroyed", a.State == "create_failed":
		case a.ProviderSandboxID.Valid && a.ProviderSandboxID.String != info.ID:
		default:
			continue
		}

		orphans = append(orphans, info.ID)
	}

	found = len(orphans)
	orphans = orphans[:min(len(orphans), cfg.OrphanBatch)]

	var (
		mu sync.Mutex
		wg sync.WaitGroup
	)

	slots := make(chan struct{}, cfg.Concurrency)

	for _, id := range orphans {
		slots <- struct{}{}

		wg.Go(func() {
			defer func() { <-slots }()

			callCtx, cancelCall := context.WithTimeout(ctx, cfg.CallTimeout)
			defer cancelCall()

			derr := s.provider.Destroy(callCtx, id)
			if derr != nil {
				s.logger.ErrorContext(ctx, "orphan sandbox destroy failed", "provider_sandbox_id", id,
					"error_class", ErrorClass(derr))

				return
			}

			s.logger.WarnContext(ctx, "orphan sandbox destroyed", "provider_sandbox_id", id, "run_id", byInfo[id])

			mu.Lock()
			destroyed++
			mu.Unlock()
		})
	}

	wg.Wait()

	return found, destroyed, nil
}

// Shutdown stops admitting commands, kills running ones and destroys every sandbox this process
// created and still owns, within ctx. Anything not confirmed destroyed stays cleanup_pending and
// due immediately, so the next start's sweeper finishes it; at worst the provider timeout does.
// Call it after the HTTP server has drained and the sweeper has been joined.
func (s *Service) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.closing = true

	runSet := make(map[uuid.UUID]struct{}, len(s.owned)+len(s.runs))
	for id := range s.owned {
		runSet[id] = struct{}{}
	}

	// An allocating run is not in owned yet; shutdown must also fence its create.
	for id := range s.runs {
		runSet[id] = struct{}{}
	}

	runIDs := make([]uuid.UUID, 0, len(runSet))
	for id := range runSet {
		runIDs = append(runIDs, id)
	}
	s.mu.Unlock()

	var (
		mu   sync.Mutex
		errs []error
		wg   sync.WaitGroup
	)

	slots := make(chan struct{}, s.cfg.Sweep.Concurrency)

	for _, runID := range runIDs {
		slots <- struct{}{}

		wg.Go(func() {
			defer func() { <-slots }()

			rs := s.acquireState(runID)
			defer s.releaseState(runID, rs)

			_ = s.signalAll(ctx, runID) // best effort; destroy kills the VM anyway

			var err error

			if rs.lifecycle.TryLock() {
				callCtx, cancel := context.WithTimeout(ctx, teardownTimeout)

				row, getErr := s.q.GetSandboxAllocationForRun(callCtx, runID)
				if getErr == nil {
					err = s.teardown(callCtx, row, EndShutdown)
				} else if !errors.Is(getErr, pgx.ErrNoRows) {
					err = getErr
				}

				cancel()
				rs.lifecycle.Unlock()
			} else {
				// Never wait on a provider create while shutting down. Marking its row pending
				// prevents activation; a late create destroys itself when activation fails.
				err = ErrDestroyFailed
			}

			if err != nil {
				s.leaveForSweeper(ctx, runID)

				mu.Lock()
				defer mu.Unlock()

				errs = append(errs, err)
			}
		})
	}

	wg.Wait()

	return errors.Join(errs...)
}

// leaveForSweeper makes a row that shutdown could not finish due immediately for the next start.
func (s *Service) leaveForSweeper(ctx context.Context, runID uuid.UUID) {
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()

	row, err := s.q.GetSandboxAllocationForRun(recordCtx, runID)
	if err != nil || row.State != "active" && row.State != "allocating" {
		return
	}

	_, _ = s.q.MarkSandboxCleanupPending(recordCtx, sandboxdb.MarkSandboxCleanupPendingParams{
		ID: row.ID, ErrorClass: pgtype.Text{String: "shutdown", Valid: true},
		NextCleanupAt: pgtype.Timestamptz{Time: s.now(), Valid: true},
		EndReason:     pgtype.Text{String: EndShutdown, Valid: true},
	})
}
