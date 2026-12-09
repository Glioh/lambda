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
UPDATE chats SET pending_generation_id = gen_random_uuid(), pending_agent_generation_id = NULL WHERE id = $1;

-- name: StartAgentGeneration :execrows
UPDATE chats SET pending_agent_generation_id = sqlc.arg(generation_id)
WHERE id = sqlc.arg(chat_id) AND pending_generation_id IS NULL;

-- name: GetAgentGeneration :one
SELECT pending_agent_generation_id FROM chats WHERE id = $1;

-- name: FinishAgentGeneration :execrows
UPDATE chats SET pending_agent_generation_id = NULL
WHERE id = sqlc.arg(chat_id) AND pending_agent_generation_id = sqlc.arg(generation_id);

-- name: AppendAgentResult :exec
INSERT INTO messages (chat_id, position, role, type, content, generation_id, completion_status)
SELECT sqlc.arg(chat_id), coalesce(max(position), 0) + 1, 'assistant', 'result',
    sqlc.arg(content), sqlc.arg(generation_id), sqlc.arg(completion_status)
FROM messages WHERE chat_id = sqlc.arg(chat_id);
