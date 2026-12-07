-- name: CreateUser :one
INSERT INTO users (workos_user_id)
VALUES ($1)
RETURNING *;
