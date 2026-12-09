-- name: GetSandboxRunScope :one
-- The canonical owner of a run, read from persisted state only.
SELECT r.id AS run_id, r.user_id, r.status
FROM agent_runs r
JOIN chats c ON c.id = r.chat_id
JOIN project_workspaces p ON p.id = r.project_workspace_id
WHERE r.id = sqlc.arg(run_id) AND c.project_workspace_id = r.project_workspace_id AND p.user_id = r.user_id;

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
-- Keeps the row findable for a retry when the sandbox may still exist.
UPDATE sandbox_allocations
SET state = 'cleanup_pending', last_error_class = sqlc.arg(error_class), updated_at = clock_timestamp()
WHERE id = sqlc.arg(id) AND state IN ('allocating', 'active', 'cleanup_pending');

-- name: MarkSandboxDestroyed :execrows
UPDATE sandbox_allocations
SET state = 'destroyed', destroyed_at = clock_timestamp(), last_error_class = NULL, updated_at = clock_timestamp()
WHERE id = sqlc.arg(id) AND state IN ('allocating', 'active', 'cleanup_pending');

-- name: GetSandboxAllocationByProviderID :one
SELECT * FROM sandbox_allocations WHERE provider = sqlc.arg(provider) AND provider_sandbox_id = sqlc.arg(provider_sandbox_id);
