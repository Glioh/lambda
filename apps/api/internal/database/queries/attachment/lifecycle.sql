-- name: IssueUpload :execrows
INSERT INTO attachment_upload_limits (user_id,window_started_at,issued)
VALUES ($1,date_trunc('hour',clock_timestamp()),1)
ON CONFLICT (user_id) DO UPDATE SET
 window_started_at = date_trunc('hour',clock_timestamp()),
 issued = CASE WHEN attachment_upload_limits.window_started_at < date_trunc('hour',clock_timestamp()) THEN 1 ELSE attachment_upload_limits.issued + 1 END
WHERE attachment_upload_limits.window_started_at < date_trunc('hour',clock_timestamp()) OR attachment_upload_limits.issued < 30;

-- name: CountPending :one
SELECT count(*) FROM attachments WHERE user_id=$1 AND status='pending';

-- name: GetOwnedAttachment :one
SELECT * FROM attachments WHERE id=$1 AND user_id=$2;

-- name: GetAttachment :one
SELECT * FROM attachments WHERE id=$1;

-- name: ReadyAttachment :one
UPDATE attachments SET status='ready',object_key=$2,width=$3,height=$4,updated_at=clock_timestamp()
WHERE id=$1 AND status='pending' RETURNING *;

-- name: DeletePending :one
DELETE FROM attachments WHERE id=$1 AND status='pending' RETURNING object_key;

-- name: DeleteUnattached :one
DELETE FROM attachments WHERE id=$1 AND user_id=$2 AND message_id IS NULL RETURNING object_key;

-- name: DeleteExpiredAttachments :many
DELETE FROM attachments WHERE message_id IS NULL AND created_at < clock_timestamp()-interval '24 hours' RETURNING object_key;

-- name: ObjectReferenced :one
SELECT EXISTS(SELECT 1 FROM attachments WHERE object_key=$1);

-- name: LockLinkableAttachment :one
SELECT * FROM attachments WHERE id=$1 AND user_id=$2 AND status='ready' AND message_id IS NULL FOR UPDATE;

-- name: MessageAttachments :many
SELECT * FROM attachments WHERE message_id=$1 ORDER BY id;
-- name: ChatAttachmentKeysAfter :many
SELECT a.object_key FROM attachments a JOIN messages m ON m.id=a.message_id
WHERE m.chat_id=$1 AND m.position > sqlc.arg(after_position);

-- name: ProjectAttachmentKeys :many
SELECT a.object_key FROM attachments a JOIN messages m ON m.id=a.message_id
JOIN chats c ON c.id=m.chat_id WHERE c.project_workspace_id=$1;
-- name: ContextAttachments :many
SELECT a.* FROM attachments a JOIN messages m ON m.id=a.message_id
JOIN chats c ON c.id=m.chat_id JOIN project_workspaces p ON p.id=c.project_workspace_id
WHERE p.user_id=sqlc.arg(user_id) AND a.message_id=ANY(sqlc.arg(message_ids)::uuid[]) AND a.status='ready'
ORDER BY m.position DESC,a.id LIMIT 4;

-- name: GetChatAttachment :one
-- A ready Attachment of the User that is linked to a Message of the given Chat.
SELECT a.* FROM attachments a JOIN messages m ON m.id=a.message_id
JOIN chats c ON c.id=m.chat_id JOIN project_workspaces p ON p.id=c.project_workspace_id
WHERE a.id=sqlc.arg(id) AND a.user_id=sqlc.arg(user_id) AND p.user_id=sqlc.arg(user_id)
AND c.id=sqlc.arg(chat_id) AND a.status='ready';
