-- name: ClaimGeneration :one
UPDATE chats SET claimed_generation_id = pending_generation_id
WHERE id = $1 AND pending_generation_id IS NOT NULL
AND claimed_generation_id IS DISTINCT FROM pending_generation_id
RETURNING pending_generation_id;

-- name: FinishGeneration :execrows
UPDATE chats SET pending_generation_id = NULL
WHERE id = $1 AND pending_generation_id = $2 AND claimed_generation_id = $2;

-- name: HasCompletion :one
SELECT EXISTS (SELECT 1 FROM messages WHERE chat_id = $1 AND generation_id = $2);

-- name: AppendCompletion :exec
INSERT INTO messages (chat_id, position, role, type, content, generation_id, completion_status)
SELECT sqlc.arg(chat_id), coalesce(max(position), 0) + 1, 'assistant', sqlc.arg(type),
    sqlc.arg(content), sqlc.arg(generation_id), sqlc.arg(completion_status)
FROM messages WHERE chat_id = sqlc.arg(chat_id);

-- name: CompletionHistory :many
SELECT id, position, role, type, content, summary_through_position,
 ARRAY(SELECT a.width FROM attachments a WHERE a.message_id=messages.id ORDER BY a.id)::int[] AS image_widths,
 ARRAY(SELECT a.height FROM attachments a WHERE a.message_id=messages.id ORDER BY a.id)::int[] AS image_heights,
 EXISTS (SELECT 1 FROM attachments a WHERE a.message_id = messages.id) AS has_attachments
FROM messages WHERE chat_id = $1 ORDER BY position;

-- name: SetSummaryCoverage :exec
UPDATE messages SET summary_through_position = $2 WHERE id = $1;
