-- name: CreateChat :one
INSERT INTO chats (project_workspace_id)
VALUES ($1)
RETURNING *;

-- name: GetOwnedChat :one
SELECT c.id, c.project_workspace_id
FROM chats c
JOIN project_workspaces p ON p.id = c.project_workspace_id
WHERE c.id = sqlc.arg(id) AND p.user_id = sqlc.arg(user_id);

-- name: LockOwnedChat :one
SELECT c.id, c.project_workspace_id
FROM chats c
JOIN project_workspaces p ON p.id = c.project_workspace_id
WHERE c.id = sqlc.arg(id) AND p.user_id = sqlc.arg(user_id)
FOR UPDATE OF c;

-- name: StartGeneration :exec
UPDATE chats SET pending_generation_id = gen_random_uuid() WHERE id = $1;
