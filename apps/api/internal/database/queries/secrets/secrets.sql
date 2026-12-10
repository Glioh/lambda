-- name: LockSecret :one
SELECT id, version, kek_id
FROM user_secrets
WHERE user_id = $1 AND purpose = $2
FOR UPDATE;

-- name: InsertSecret :one
INSERT INTO user_secrets (id, user_id, purpose, version, kek_id, envelope)
VALUES ($1, $2, $3, 1, $4, $5)
ON CONFLICT (user_id, purpose) DO NOTHING
RETURNING id, purpose, version, kek_id, revoked_at, created_at, updated_at;

-- name: ReplaceSecret :one
UPDATE user_secrets
SET version = sqlc.arg(new_version), kek_id = sqlc.arg(kek_id), envelope = sqlc.arg(envelope),
    revoked_at = NULL, updated_at = clock_timestamp()
WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id) AND version = sqlc.arg(old_version)
RETURNING id, purpose, version, kek_id, revoked_at, created_at, updated_at;

-- name: ListSecrets :many
SELECT s.id, s.purpose, s.version, s.revoked_at, s.created_at, s.updated_at,
    (l.created_at IS NOT NULL)::boolean AS resolved, coalesce(l.created_at, s.created_at)::timestamptz AS last_resolved_at
FROM user_secrets s
LEFT JOIN LATERAL (
    SELECT e.created_at FROM secret_access_events e
    WHERE e.secret_id = s.id AND e.action = 'resolve' AND e.outcome = 'allowed'
    ORDER BY e.created_at DESC LIMIT 1
) l ON true
WHERE s.user_id = $1
ORDER BY s.purpose;

-- name: RevokeSecret :one
UPDATE user_secrets
SET revoked_at = coalesce(revoked_at, clock_timestamp()), updated_at = clock_timestamp()
WHERE user_id = $1 AND purpose = $2
RETURNING id, purpose, version, kek_id, revoked_at, created_at, updated_at;

-- name: DeleteSecret :one
DELETE FROM user_secrets
WHERE user_id = $1 AND purpose = $2
RETURNING id, version, kek_id;

-- name: ShareSecret :one
SELECT id, version, kek_id, envelope, revoked_at
FROM user_secrets
WHERE user_id = $1 AND purpose = $2
FOR SHARE;

-- name: RunIsLive :one
SELECT EXISTS (
    SELECT 1 FROM agent_runs WHERE id = $1 AND user_id = $2 AND status = 'running'
);

-- name: RecordAccess :exec
INSERT INTO secret_access_events (user_id, secret_id, purpose, action, outcome, version, kek_id, run_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: ListRetiredEnvelopes :many
SELECT id, user_id, purpose, version, kek_id, envelope
FROM user_secrets
WHERE kek_id <> sqlc.arg(active_kek) AND id > sqlc.arg(after)
ORDER BY id
LIMIT sqlc.arg(batch);

-- name: RewrapSecret :execrows
UPDATE user_secrets
SET kek_id = sqlc.arg(new_kek), envelope = sqlc.arg(envelope)
WHERE id = sqlc.arg(id) AND version = sqlc.arg(version) AND kek_id = sqlc.arg(old_kek);

-- name: CountRetiredEnvelopes :one
SELECT count(*) FROM user_secrets WHERE kek_id <> $1;
