-- name: EnqueueObjectDeletions :exec
-- Records objects that never had a row (for example a finalized copy whose row update lost a
-- race). Rows that release a key are recorded by the migration 00026 triggers instead.
INSERT INTO object_deletions (object_key)
SELECT unnest(sqlc.arg(object_keys)::text[])
ON CONFLICT (object_key) DO NOTHING;

-- name: ClaimDueObjectDeletions :many
-- Leases due records by scheduling their next attempt before any I/O, so a crashed drainer's
-- records come back after the backoff and concurrent drainers never claim the same key.
UPDATE object_deletions d
SET attempts = d.attempts + 1,
    next_attempt_at = clock_timestamp() + make_interval(secs => LEAST(
        sqlc.arg(base_seconds)::float8 * power(2, d.attempts), sqlc.arg(cap_seconds)::float8))
FROM (
    SELECT object_key FROM object_deletions
    WHERE next_attempt_at <= clock_timestamp() AND attempts < sqlc.arg(max_attempts)::integer
    ORDER BY next_attempt_at
    LIMIT sqlc.arg(max_rows)
    FOR UPDATE SKIP LOCKED
) due
WHERE d.object_key = due.object_key
RETURNING d.object_key, d.attempts;

-- name: RemoveObjectDeletions :exec
DELETE FROM object_deletions WHERE object_key = ANY(sqlc.arg(object_keys)::text[]);
