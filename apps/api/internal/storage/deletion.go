package storage

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/storage/internal/storagedb"
)

// DeletionRetry bounds how a recorded object deletion is retried. Zero fields take the defaults.
type DeletionRetry struct {
	// Base is the delay after the first failed attempt; it doubles per attempt (default 30 s).
	Base time.Duration
	// Cap bounds one delay (default 6 h).
	Cap time.Duration
	// MaxAttempts parks a record after this many failed attempts (default 20, roughly three
	// days). A parked record stays in object_deletions for an operator; it is never dropped.
	MaxAttempts int
}

func (r DeletionRetry) withDefaults() DeletionRetry {
	if r.Base <= 0 {
		r.Base = 30 * time.Second
	}

	if r.Cap <= 0 {
		r.Cap = 6 * time.Hour
	}

	if r.MaxAttempts <= 0 {
		r.MaxAttempts = 20
	}

	return r
}

const (
	// drainBatch and drainBatches bound one Drain pass, so a backlog spreads over several
	// scheduled passes instead of exceeding the maintenance activity timeout.
	drainBatch   = 100
	drainBatches = 10
)

// Deletions is the durable queue of object keys that no row references any more
// (object_deletions, migration 00026). Owners never delete an object without a record: a
// PostgreSQL trigger records each key in the transaction that deletes its row or replaces its
// key, and Enqueue records objects that never had a row. Delete is the immediate attempt after
// that transaction commits; Drain is the retrying scheduler (a Temporal maintenance job, or an
// in-process loop without Temporal). Deleting a missing object is success, so every path is
// idempotent and concurrent attempts are harmless.
type Deletions struct {
	queries *storagedb.Queries
	store   Store
	retry   DeletionRetry
	logger  *slog.Logger
}

// NewDeletions binds the queue to its object store.
func NewDeletions(pool *pgxpool.Pool, store Store, retry DeletionRetry, logger *slog.Logger) *Deletions {
	return &Deletions{queries: storagedb.New(pool), store: store, retry: retry.withDefaults(), logger: logger}
}

// Enqueue records objects that no row ever referenced. Callers must be certain no row references
// them: anything uncertain belongs to the orphan sweeps, which re-check references.
func (d *Deletions) Enqueue(ctx context.Context, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}

	return d.queries.EnqueueObjectDeletions(ctx, keys)
}

// Delete attempts recorded keys now. A failure leaves the record due for Drain, so callers only
// log; nothing is lost.
func (d *Deletions) Delete(ctx context.Context, keys ...string) {
	deleted := make([]string, 0, len(keys))

	for _, key := range keys {
		if err := d.store.Delete(ctx, key); err != nil {
			d.logger.WarnContext(ctx, "object deletion deferred to retry queue", "error", err)

			continue
		}

		deleted = append(deleted, key)
	}

	if len(deleted) == 0 {
		return
	}

	if err := d.queries.RemoveObjectDeletions(ctx, deleted); err != nil {
		// The objects are gone; Drain re-deletes them idempotently and removes the records.
		d.logger.WarnContext(ctx, "object deletion record removal deferred", "error", err)
	}
}

// Drain deletes due records, at most drainBatches*drainBatch records per pass. Each claim schedules the
// record's next attempt with exponential backoff before the delete, so a failed or interrupted
// attempt is retried later without holding a transaction across storage I/O. Storage failures
// stay recorded and are not returned; only database failures fail the pass.
func (d *Deletions) Drain(ctx context.Context) error {
	for range drainBatches {
		due, err := d.queries.ClaimDueObjectDeletions(ctx, storagedb.ClaimDueObjectDeletionsParams{
			BaseSeconds: d.retry.Base.Seconds(),
			CapSeconds:  d.retry.Cap.Seconds(),
			MaxAttempts: int32(d.retry.MaxAttempts), //nolint:gosec // bounded by configuration
			MaxRows:     drainBatch,
		})
		if err != nil {
			return err
		}

		if err := d.remove(ctx, d.attempt(ctx, due)); err != nil {
			return err
		}

		if err := ctx.Err(); err != nil {
			return err
		}

		if len(due) < drainBatch {
			return nil
		}
	}

	return nil
}

// attempt deletes claimed objects and returns the keys that are gone. It stops early when ctx
// ends; unattempted records come back after their backoff.
func (d *Deletions) attempt(ctx context.Context, due []storagedb.ClaimDueObjectDeletionsRow) []string {
	deleted := make([]string, 0, len(due))

	for _, r := range due {
		if ctx.Err() != nil {
			break
		}

		if err := d.store.Delete(ctx, r.ObjectKey); err != nil {
			if int(r.Attempts) >= d.retry.MaxAttempts {
				d.logger.ErrorContext(ctx, "object deletion exhausted its retries", "attempts", r.Attempts)
			} else {
				d.logger.WarnContext(ctx, "object deletion failed; retry scheduled", "attempts", r.Attempts)
			}

			continue
		}

		deleted = append(deleted, r.ObjectKey)
	}

	return deleted
}

func (d *Deletions) remove(ctx context.Context, keys []string) error {
	if len(keys) == 0 {
		return nil
	}

	// The objects are already gone; record that even if the pass was cancelled meanwhile.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()

	return d.queries.RemoveObjectDeletions(ctx, keys)
}

// Run drains every interval until ctx is cancelled. It is the in-process scheduler used only when
// Temporal is not configured; the caller owns the goroutine and joins it before closing the pool.
func (d *Deletions) Run(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()

	for {
		passCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		err := d.Drain(passCtx)

		cancel()

		if err != nil && ctx.Err() == nil {
			d.logger.ErrorContext(ctx, "object deletion drain failed", "error", err)
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
