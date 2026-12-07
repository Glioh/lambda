-- name: DeleteExpiredChatRequests :exec
WITH own AS (
	SELECT r.user_id, r.idempotency_key FROM chat_requests r
	WHERE r.user_id = sqlc.arg(user_id)::uuid AND r.idempotency_key = sqlc.arg(idempotency_key)::text
		AND r.created_at < now() - make_interval(hours => sqlc.arg(retention_hours)::int)
	FOR UPDATE SKIP LOCKED
), oldest AS (
	SELECT user_id, idempotency_key FROM chat_requests
	WHERE created_at < now() - make_interval(hours => sqlc.arg(retention_hours)::int)
	ORDER BY created_at
	LIMIT sqlc.arg(batch_size)::int
	FOR UPDATE SKIP LOCKED
)
DELETE FROM chat_requests
WHERE (user_id, idempotency_key) IN (SELECT * FROM own UNION ALL SELECT * FROM oldest);

-- name: GetLockTimeout :one
SELECT current_setting('lock_timeout')::text;

-- name: SetLockTimeout :exec
SELECT set_config('lock_timeout', sqlc.arg(timeout)::text, true);

-- name: ClaimChatRequest :execrows
INSERT INTO chat_requests (user_id, idempotency_key, fingerprint)
VALUES (sqlc.arg(user_id), sqlc.arg(idempotency_key), sqlc.arg(fingerprint))
ON CONFLICT (user_id, idempotency_key) DO UPDATE SET fingerprint = chat_requests.fingerprint
WHERE false;

-- name: GetChatRequest :one
SELECT fingerprint, result FROM chat_requests
WHERE user_id = $1 AND idempotency_key = $2;

-- name: SetChatRequestResult :exec
UPDATE chat_requests SET result = sqlc.arg(result), chat_id = sqlc.arg(chat_id)
WHERE user_id = sqlc.arg(user_id) AND idempotency_key = sqlc.arg(idempotency_key);
