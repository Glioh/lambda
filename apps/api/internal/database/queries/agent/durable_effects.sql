-- name: CreateAgentDurableContinuation :exec
INSERT INTO agent_durable_continuations (run_id, attempt_id, route_provider, route_model, route_version, state)
VALUES (sqlc.arg(run_id), sqlc.arg(attempt_id), sqlc.arg(route_provider), sqlc.arg(route_model),
    sqlc.arg(route_version), sqlc.arg(state))
ON CONFLICT DO NOTHING;

-- name: GetAgentDurableContinuation :one
SELECT * FROM agent_durable_continuations WHERE run_id = sqlc.arg(run_id) AND attempt_id = sqlc.arg(attempt_id);

