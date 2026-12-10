-- name: LockRunningRun :one
-- Serializes publications of one run and proves, from persisted state, that the run is still
-- running. Held only for the short count-and-insert transaction.
SELECT id, user_id, chat_id FROM agent_runs WHERE id = sqlc.arg(run_id) AND status = 'running' FOR NO KEY UPDATE;

-- name: ArtifactOperations :one
SELECT count(*) FILTER (WHERE status='incomplete')::bigint AS failed,
 count(*) FILTER (WHERE status='pending' AND updated_at<now()-interval '1 hour')::bigint AS overdue
FROM artifacts;

-- name: GetArtifactRunScope :one
SELECT r.id AS run_id, r.user_id, r.chat_id, r.status
FROM agent_runs r
JOIN chats c ON c.id = r.chat_id
JOIN project_workspaces p ON p.id = r.project_workspace_id
WHERE r.id = sqlc.arg(run_id) AND c.project_workspace_id = r.project_workspace_id AND p.user_id = r.user_id;

-- name: RunArtifactTotals :one
SELECT count(*)::bigint AS files, COALESCE(sum(byte_size), 0)::bigint AS bytes
FROM artifacts WHERE run_id = sqlc.arg(run_id) AND status <> 'incomplete';

-- name: CreatePendingArtifact :one
INSERT INTO artifacts (id, user_id, run_id, chat_id, name, status, object_key, mime_type, byte_size, sha256)
VALUES (sqlc.arg(id), sqlc.arg(user_id), sqlc.arg(run_id), sqlc.arg(chat_id), sqlc.arg(name), 'pending',
    sqlc.arg(object_key), sqlc.arg(mime_type), sqlc.arg(byte_size), sqlc.arg(sha256))
ON CONFLICT DO NOTHING
RETURNING *;

-- name: CommitArtifact :one
UPDATE artifacts a
SET status = 'committed', committed_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE a.id = sqlc.arg(id) AND a.status = 'pending'
  AND EXISTS (SELECT 1 FROM agent_runs r WHERE r.id = a.run_id AND r.status = 'running')
RETURNING *;

-- name: FailArtifact :one
UPDATE artifacts
SET status = 'incomplete', error_class = sqlc.arg(error_class), updated_at = clock_timestamp()
WHERE id = sqlc.arg(id) AND status = 'pending'
RETURNING *;

-- name: ClearArtifactObject :execrows
UPDATE artifacts SET object_key = NULL, updated_at = clock_timestamp()
WHERE id = sqlc.arg(id) AND status = 'incomplete' AND object_key = sqlc.arg(object_key);

-- name: ExpireStalePendingArtifacts :many
-- A publication that never finished (crash, lost connection) becomes incomplete.
UPDATE artifacts
SET status = 'incomplete', error_class = 'abandoned', updated_at = clock_timestamp()
WHERE status = 'pending' AND updated_at < clock_timestamp() - sqlc.arg(max_age)::interval
RETURNING id;

-- name: ListIncompleteArtifactObjects :many
SELECT id, object_key FROM artifacts
WHERE status = 'incomplete' AND object_key IS NOT NULL ORDER BY updated_at LIMIT sqlc.arg(max_rows);

-- name: GetOwnedCommittedArtifact :one
SELECT * FROM artifacts WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id) AND status = 'committed';

-- name: ListRunArtifacts :many
SELECT * FROM artifacts
WHERE run_id = sqlc.arg(run_id) AND user_id = sqlc.arg(user_id) AND status = 'committed'
ORDER BY created_at, id;

-- name: ArtifactObjectReferenced :one
SELECT EXISTS(SELECT 1 FROM artifacts WHERE object_key = sqlc.arg(object_key));

-- name: RunInputTotals :one
SELECT count(*)::bigint AS files, COALESCE(sum(byte_size), 0)::bigint AS bytes
FROM artifact_inputs WHERE run_id = sqlc.arg(run_id);

-- name: GetRunInput :one
SELECT byte_size, sha256 FROM artifact_inputs WHERE run_id = sqlc.arg(run_id) AND attachment_id = sqlc.arg(attachment_id);

-- name: RecordRunInput :exec
INSERT INTO artifact_inputs (run_id, user_id, attachment_id, byte_size, sha256)
VALUES (sqlc.arg(run_id), sqlc.arg(user_id), sqlc.arg(attachment_id), sqlc.arg(byte_size), sqlc.arg(sha256));
