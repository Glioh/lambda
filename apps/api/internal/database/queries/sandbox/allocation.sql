-- name: GetSandboxRunScope :one
-- The canonical owner of a run, read from persisted state only.
SELECT r.id AS run_id, r.user_id, r.status
FROM agent_runs r
JOIN chats c ON c.id = r.chat_id
JOIN project_workspaces p ON p.id = r.project_workspace_id
WHERE r.id = sqlc.arg(run_id) AND c.project_workspace_id = r.project_workspace_id AND p.user_id = r.user_id;

-- name: SandboxOperations :one
SELECT count(*) FILTER (WHERE state='cleanup_pending')::bigint AS cleanup_pending,
 count(*) FILTER (WHERE state='create_failed')::bigint AS provisioning_failed,
 count(*) FILTER (WHERE state='active' AND expires_at<now())::bigint AS overdue
FROM sandbox_allocations;

-- name: CreateSandboxAllocation :one
INSERT INTO sandbox_allocations (id, run_id, user_id, provider, template_id, config_version, state, expires_at)
VALUES (sqlc.arg(id), sqlc.arg(run_id), sqlc.arg(user_id), sqlc.arg(provider), sqlc.arg(template_id),
    sqlc.arg(config_version), 'allocating', sqlc.arg(expires_at))
ON CONFLICT DO NOTHING
RETURNING *;

-- name: GetSandboxAllocationForRun :one
SELECT * FROM sandbox_allocations WHERE run_id = sqlc.arg(run_id);

-- name: ActivateSandboxAllocation :execrows
UPDATE sandbox_allocations
SET state = 'active', provider_sandbox_id = sqlc.arg(provider_sandbox_id), updated_at = clock_timestamp()
WHERE id = sqlc.arg(id) AND state = 'allocating';

-- name: FailSandboxAllocation :execrows
-- A create the provider definitively refused: nothing exists to clean up.
UPDATE sandbox_allocations
SET state = 'create_failed', last_error_class = sqlc.arg(error_class), updated_at = clock_timestamp()
WHERE id = sqlc.arg(id) AND state = 'allocating';

-- name: MarkSandboxCleanupPending :execrows
-- Keeps the row findable for a retry when the sandbox may still exist. Each call counts one
-- failed attempt and schedules the next one; the first end_reason is kept.
UPDATE sandbox_allocations
SET state = 'cleanup_pending', last_error_class = sqlc.arg(error_class),
    cleanup_attempts = cleanup_attempts + 1, next_cleanup_at = sqlc.arg(next_cleanup_at),
    end_reason = COALESCE(end_reason, sqlc.narg(end_reason)), updated_at = clock_timestamp()
WHERE id = sqlc.arg(id) AND state IN ('allocating', 'active', 'cleanup_pending');

-- name: MarkSandboxDestroyed :execrows
UPDATE sandbox_allocations
SET state = 'destroyed', destroyed_at = clock_timestamp(), last_error_class = NULL, next_cleanup_at = NULL,
    end_reason = COALESCE(end_reason, sqlc.narg(end_reason)), updated_at = clock_timestamp()
WHERE id = sqlc.arg(id) AND state IN ('allocating', 'active', 'cleanup_pending');

-- name: ClaimDueSandboxAllocations :many
-- Leases at most batch rows that need teardown: pending retries whose backoff elapsed, active
-- rows past their expiry or whose run is no longer running (a missed release), and allocating
-- rows too old to still be creating. SKIP LOCKED plus the lease in next_cleanup_at keeps
-- concurrent sweepers on different rows; the statement is the whole transaction, so no lock is
-- held across a provider call.
WITH due AS (
    SELECT a.id
    FROM sandbox_allocations a
    WHERE (a.next_cleanup_at IS NULL OR a.next_cleanup_at <= sqlc.arg(now)::timestamptz)
      AND ((a.state = 'cleanup_pending'
            AND (a.provider_sandbox_id IS NOT NULL OR a.created_at <= sqlc.arg(stale_before)::timestamptz))
        OR (a.state = 'active' AND (a.expires_at <= sqlc.arg(now)::timestamptz
            OR NOT EXISTS (SELECT 1 FROM agent_runs r WHERE r.id = a.run_id AND r.status = 'running')))
        OR (a.state = 'allocating' AND a.created_at <= sqlc.arg(stale_before)::timestamptz))
    ORDER BY a.expires_at, a.id
    LIMIT sqlc.arg(batch)::int
    FOR UPDATE OF a SKIP LOCKED
)
UPDATE sandbox_allocations s
SET next_cleanup_at = sqlc.arg(lease_until)::timestamptz, updated_at = clock_timestamp()
FROM due
WHERE s.id = due.id
RETURNING s.*;

-- name: ListSandboxAllocationsForRuns :many
SELECT * FROM sandbox_allocations WHERE run_id = ANY(sqlc.arg(run_ids)::uuid[]);

-- name: GetSandboxAllocationByProviderID :one
SELECT * FROM sandbox_allocations WHERE provider = sqlc.arg(provider) AND provider_sandbox_id = sqlc.arg(provider_sandbox_id);
