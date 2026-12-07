-- name: GetUserByWorkOSID :one
SELECT * FROM users
WHERE workos_user_id = $1;

-- name: InsertUser :one
INSERT INTO users (workos_user_id)
VALUES ($1)
ON CONFLICT (workos_user_id) DO NOTHING
RETURNING *;

-- name: MarkWorkOSExternalIDSynced :exec
UPDATE users
SET workos_external_id_synced_at = now(), updated_at = now()
WHERE id = $1
  AND workos_external_id_synced_at IS NULL
  AND workos_external_id_conflict IS NULL;

-- name: RecordWorkOSExternalIDConflict :exec
UPDATE users
SET workos_external_id_conflict = sqlc.arg(external_id)::text, updated_at = now()
WHERE id = sqlc.arg(id)
  AND workos_external_id_synced_at IS NULL
  AND workos_external_id_conflict IS NULL;
