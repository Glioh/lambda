-- name: CreateChat :one
INSERT INTO chats (project_workspace_id)
VALUES ($1)
RETURNING *;
