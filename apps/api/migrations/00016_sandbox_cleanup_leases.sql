-- +goose Up
-- Cleanup scheduling for the in-process sweeper (no job queue). next_cleanup_at is both the
-- retry backoff and the short lease a sweeper takes on a row, so concurrent API instances never
-- handle the same row at once. expires_at already mirrors the provider timeout (never longer).
-- end_reason records why teardown began, so a lost or expired sandbox stays distinguishable from
-- an ordinary release after the row is destroyed. It holds a fixed label, never provider text.
ALTER TABLE sandbox_allocations
    ADD COLUMN cleanup_attempts integer NOT NULL DEFAULT 0 CHECK (cleanup_attempts >= 0),
    ADD COLUMN next_cleanup_at timestamptz,
    ADD COLUMN end_reason text CHECK (end_reason IS NULL OR end_reason IN (
        'released', 'command_failed', 'sandbox_lost', 'no_credential', 'expired', 'create_unknown',
        'create_not_recorded', 'shutdown'));

DROP INDEX sandbox_allocations_cleanup_idx;
CREATE INDEX sandbox_allocations_cleanup_idx ON sandbox_allocations (state, expires_at)
    WHERE state IN ('allocating', 'active', 'cleanup_pending');

-- +goose Down
DROP INDEX sandbox_allocations_cleanup_idx;
CREATE INDEX sandbox_allocations_cleanup_idx ON sandbox_allocations (expires_at)
    WHERE state IN ('allocating', 'active', 'cleanup_pending');
ALTER TABLE sandbox_allocations DROP COLUMN end_reason, DROP COLUMN next_cleanup_at, DROP COLUMN cleanup_attempts;
