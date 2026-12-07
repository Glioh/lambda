-- name: CreateMessage :one
INSERT INTO messages (chat_id, role, type, content)
VALUES ($1, $2, $3, $4)
RETURNING *;
