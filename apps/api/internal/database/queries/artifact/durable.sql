-- name: GetRunArtifact :one
-- Any-status lookup of one run-owned Artifact by its caller-derived identity, for idempotent
-- durable publication.
SELECT * FROM artifacts WHERE id = sqlc.arg(id) AND run_id = sqlc.arg(run_id) AND user_id = sqlc.arg(user_id);
