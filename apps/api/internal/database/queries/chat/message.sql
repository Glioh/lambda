-- name: AppendMessage :one
INSERT INTO messages (chat_id, position, role, type, content)
SELECT sqlc.arg(chat_id), coalesce(max(position), 0) + 1, sqlc.arg(role), sqlc.arg(type), sqlc.arg(content)
FROM messages
WHERE chat_id = sqlc.arg(chat_id)
RETURNING *;

-- The User's Chat, oldest Message first, one row per Message and Attachment, read in one
-- statement so it is one snapshot: a separate read of Messages and then Attachments could
-- straddle an edit or a delete. No row: the Chat is missing or another User's. A row with
-- no Message: an empty Chat. Attachments are linked only once ready, so width and height
-- are always set.
-- name: ListOwnedChatHistory :many
SELECT m.id, m.role, m.type, m.content, m.created_at, m.updated_at, m.completion_status,
	a.id AS attachment_id, a.mime_type, a.width, a.height
FROM chats c
JOIN project_workspaces p ON p.id = c.project_workspace_id
LEFT JOIN messages m ON m.chat_id = c.id
LEFT JOIN attachments a ON a.message_id = m.id
WHERE c.id = sqlc.arg(id) AND p.user_id = sqlc.arg(user_id)
ORDER BY m.position, a.created_at, a.id;

-- name: GetMessageInChat :one
SELECT m.id, m.position, m.role, m.type, m.content,
	EXISTS (SELECT 1 FROM attachments a WHERE a.message_id = m.id) AS has_attachments
FROM messages m
WHERE m.id = sqlc.arg(id) AND m.chat_id = sqlc.arg(chat_id);

-- name: GetPromptBefore :one
SELECT m.id, m.content,
	EXISTS (SELECT 1 FROM attachments a WHERE a.message_id = m.id) AS has_attachments
FROM messages m
WHERE m.chat_id = sqlc.arg(chat_id) AND m.role = 'user' AND m.position < sqlc.arg(position)
ORDER BY m.position DESC
LIMIT 1;

-- name: UpdateMessageContent :exec
UPDATE messages
SET content = $2, updated_at = clock_timestamp()
WHERE id = $1;

-- name: TruncateMessages :exec
DELETE FROM messages
WHERE chat_id = sqlc.arg(chat_id) AND (
 (type <> 'summary' AND position > sqlc.arg(after_position))
 OR (type = 'summary' AND (summary_through_position IS NULL OR summary_through_position > sqlc.arg(after_position)))
);

-- name: InvalidateEditedCheckpoints :exec
DELETE FROM messages
WHERE chat_id = $1 AND type = 'summary' AND summary_through_position >= $2;
