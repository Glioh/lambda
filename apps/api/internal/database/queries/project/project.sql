-- name: CreateProjectWorkspace :one
INSERT INTO project_workspaces (user_id, name)
VALUES ($1, $2)
RETURNING *;

-- name: DeleteProjectWorkspace :execrows
DELETE FROM project_workspaces
WHERE id = $1 AND user_id = $2;
