-- name: CreateAgentDurableContinuation :exec
INSERT INTO agent_durable_continuations (run_id, attempt_id, route_provider, route_model, route_version, state)
VALUES (sqlc.arg(run_id), sqlc.arg(attempt_id), sqlc.arg(route_provider), sqlc.arg(route_model),
    sqlc.arg(route_version), sqlc.arg(state))
ON CONFLICT DO NOTHING;

-- name: GetAgentDurableContinuation :one
SELECT * FROM agent_durable_continuations WHERE run_id = sqlc.arg(run_id) AND attempt_id = sqlc.arg(attempt_id);

-- name: CreateAgentDurableCode :execrows
INSERT INTO agent_durable_code_executions (run_id, invocation_id, provider_call_id, epoch, code_sha256,
    bootstrap_sha256, runtime, seed, clock_ms, state)
VALUES (sqlc.arg(run_id), sqlc.arg(invocation_id), sqlc.arg(provider_call_id), sqlc.arg(epoch),
    sqlc.arg(code_sha256), sqlc.arg(bootstrap_sha256), sqlc.arg(runtime), sqlc.arg(seed), sqlc.arg(clock_ms), 'started')
ON CONFLICT DO NOTHING;

-- name: GetAgentDurableCode :one
SELECT * FROM agent_durable_code_executions
WHERE run_id = sqlc.arg(run_id) AND invocation_id = sqlc.arg(invocation_id) AND provider_call_id = sqlc.arg(provider_call_id);

-- name: RetryAgentDurableCode :execrows
UPDATE agent_durable_code_executions SET attempts = attempts + 1, epoch = sqlc.arg(epoch), updated_at = clock_timestamp()
WHERE run_id = sqlc.arg(run_id) AND invocation_id = sqlc.arg(invocation_id)
  AND provider_call_id = sqlc.arg(provider_call_id) AND state = 'started' AND attempts < 2;

-- name: FinishAgentDurableCode :exec
UPDATE agent_durable_code_executions
SET state = sqlc.arg(state), sandbox_allocation_id = coalesce(sqlc.narg(sandbox_allocation_id), sandbox_allocation_id),
    updated_at = clock_timestamp()
WHERE run_id = sqlc.arg(run_id) AND invocation_id = sqlc.arg(invocation_id)
  AND provider_call_id = sqlc.arg(provider_call_id) AND state = 'started';

-- name: GetAgentToolExecutionState :one
SELECT state, execution_id FROM agent_tool_executions
WHERE run_id = sqlc.arg(run_id) AND invocation_id = sqlc.arg(invocation_id)
  AND provider_call_id = sqlc.arg(provider_call_id) AND tool_name = sqlc.arg(tool_name);

-- name: ListAgentAttemptUsage :many
-- Committed usage facts of a run's model attempts, for settlement.
SELECT id, outcome, usage_certainty, usage_input, usage_output, usage_detail FROM agent_attempts
WHERE run_id = sqlc.arg(run_id) ORDER BY created_at, id;

-- name: CountAgentUnsettledDurableWork :one
-- Durable work whose usage is unknown: attempts that never recorded a result and Code Mode calls
-- that never finished.
SELECT (SELECT count(*) FROM agent_durable_attempts a WHERE a.run_id = sqlc.arg(run_id) AND a.state <> 'recorded')::int AS attempts,
    (SELECT count(*) FROM agent_durable_code_executions c WHERE c.run_id = sqlc.arg(run_id))::int AS code;

-- name: GetAgentApprovalState :one
SELECT id, state FROM agent_approvals
WHERE run_id = sqlc.arg(run_id) AND invocation_id = sqlc.arg(invocation_id) AND provider_call_id = sqlc.arg(provider_call_id);
