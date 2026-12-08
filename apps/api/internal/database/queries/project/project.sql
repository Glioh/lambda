-- name: CreateProjectWorkspace :one
INSERT INTO project_workspaces (user_id, name)
VALUES ($1, $2)
RETURNING *;

-- name: ListProjectWorkspaces :many
SELECT p.id, p.name, p.name_source, p.created_at, p.updated_at, c.id AS chat_id
FROM project_workspaces p
JOIN LATERAL (
	SELECT id FROM chats WHERE project_workspace_id = p.id ORDER BY created_at, id LIMIT 1
) c ON true
WHERE p.user_id = sqlc.arg(user_id)
	AND (p.updated_at, p.id) < (sqlc.arg(before_updated_at)::timestamptz, sqlc.arg(before_id)::uuid)
ORDER BY p.updated_at DESC, p.id DESC
LIMIT sqlc.arg(page_size);

-- name: GetProjectWorkspace :one
SELECT p.id, p.name, p.name_source, p.created_at, p.updated_at, c.id AS chat_id
FROM project_workspaces p
JOIN LATERAL (
	SELECT id FROM chats WHERE project_workspace_id = p.id ORDER BY created_at, id LIMIT 1
) c ON true
WHERE p.id = $1 AND p.user_id = $2;

-- name: RenameProjectWorkspace :execrows
UPDATE project_workspaces
SET name = sqlc.arg(name), name_source = 'user', updated_at = greatest(updated_at, clock_timestamp())
WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id);

-- name: SetGeneratedProjectWorkspaceName :execrows
UPDATE project_workspaces
SET name = sqlc.arg(name), name_source = 'generated'
WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id) AND name_source = 'default';

-- name: DeleteProjectWorkspace :execrows
DELETE FROM project_workspaces
WHERE id = $1 AND user_id = $2;

-- FOR KEY SHARE conflicts only with a delete (or a key change), not with other history
-- changes or renames, so Chats in one Project Workspace do not wait for each other here.
-- name: HoldProjectWorkspace :execrows
SELECT 1 FROM project_workspaces WHERE id = $1 FOR KEY SHARE;

-- now() is when the transaction began, which can
-- be before a change that committed while this one waited for a lock; clock_timestamp() is
-- when this statement runs, after any such wait. greatest() keeps a clock stepped back, or a
-- value written by a transaction that committed while this one waited for the row, from
-- moving it back: a waiting UPDATE re-evaluates against the newest committed row.
-- name: TouchProjectWorkspace :execrows
UPDATE project_workspaces
SET updated_at = greatest(updated_at, clock_timestamp())
WHERE id = $1;
-- name: LockProjectForDeletion :one
SELECT id FROM project_workspaces WHERE id=$1 AND user_id=$2 FOR UPDATE;
