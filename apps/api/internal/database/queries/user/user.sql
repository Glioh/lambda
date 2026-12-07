-- name: GetUserByWorkOSID :one
SELECT * FROM users
WHERE workos_user_id = $1;

-- Returns no row when another request created the User first.
-- name: InsertUser :one
INSERT INTO users (workos_user_id)
VALUES ($1)
ON CONFLICT (workos_user_id) DO NOTHING
RETURNING *;

-- Records that WorkOS confirmed the User's UUID as its external_id. A User already
-- synced or in conflict is left unchanged, so concurrent syncs are harmless.
-- name: MarkWorkOSExternalIDSynced :exec
UPDATE users
SET workos_external_id_synced_at = now(), updated_at = now()
WHERE id = $1
  AND workos_external_id_synced_at IS NULL
  AND workos_external_id_conflict IS NULL;

-- Records the conflicting external_id WorkOS reported, which stops further syncs.
-- name: RecordWorkOSExternalIDConflict :exec
UPDATE users
SET workos_external_id_conflict = sqlc.arg(external_id)::text, updated_at = now()
WHERE id = sqlc.arg(id)
  AND workos_external_id_synced_at IS NULL
  AND workos_external_id_conflict IS NULL;
