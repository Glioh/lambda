-- name: CreatePendingAttachment :one
INSERT INTO attachments (id, user_id, object_key, mime_type, byte_size)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: MarkAttachmentReady :one
UPDATE attachments
SET status = 'ready', width = $2, height = $3, updated_at = now()
WHERE id = $1 AND status = 'pending'
RETURNING *;

-- name: LinkAttachmentToMessage :execrows
UPDATE attachments
SET message_id = $3, updated_at = now()
WHERE id = $1 AND user_id = $2 AND status = 'ready' AND message_id IS NULL;
