-- name: GetUserByWorkOSID :one
SELECT * FROM users
WHERE workos_user_id = $1;

-- Returns no row when another request created the User first.
-- name: InsertUser :one
INSERT INTO users (workos_user_id)
VALUES ($1)
ON CONFLICT (workos_user_id) DO NOTHING
RETURNING *;
