-- name: DeleteExpiredAgentStartRequests :exec
WITH own AS (
    SELECT id FROM agent_start_requests
    WHERE agent_start_requests.user_id = sqlc.arg(user_id) AND agent_start_requests.request_key = sqlc.arg(request_key)
      AND created_at < now() - interval '24 hours'
    FOR UPDATE SKIP LOCKED
), oldest AS (
    SELECT id FROM agent_start_requests
    WHERE created_at < now() - interval '24 hours'
    ORDER BY created_at LIMIT 100 FOR UPDATE SKIP LOCKED
)
DELETE FROM agent_start_requests WHERE id IN (SELECT id FROM own UNION ALL SELECT id FROM oldest);

-- name: ClaimAgentStart :execrows
INSERT INTO agent_start_requests (user_id, request_key, fingerprint)
VALUES (sqlc.arg(user_id), sqlc.arg(request_key), sqlc.arg(fingerprint))
ON CONFLICT (user_id, request_key) DO NOTHING;

-- name: GetAgentStart :one
SELECT fingerprint, chat_id, run_id FROM agent_start_requests
WHERE user_id = sqlc.arg(user_id) AND request_key = sqlc.arg(request_key) FOR UPDATE;

-- name: CompleteAgentStart :exec
UPDATE agent_start_requests SET chat_id = sqlc.arg(chat_id), run_id = sqlc.arg(run_id)
WHERE user_id = sqlc.arg(user_id) AND request_key = sqlc.arg(request_key) AND run_id IS NULL;

-- name: CreateAgentRun :one
INSERT INTO agent_runs (id, user_id, project_workspace_id, chat_id, generation_id, config_version, status)
VALUES (sqlc.arg(id), sqlc.arg(user_id), sqlc.arg(project_workspace_id), sqlc.arg(chat_id), sqlc.arg(generation_id), sqlc.arg(config_version), 'running')
RETURNING *;

-- name: GetAgentRun :one
SELECT r.* FROM agent_runs r
JOIN chats c ON c.id = r.chat_id
JOIN project_workspaces p ON p.id = r.project_workspace_id
WHERE r.id = sqlc.arg(id) AND r.user_id = sqlc.arg(user_id)
  AND c.project_workspace_id = r.project_workspace_id AND p.user_id = sqlc.arg(user_id);

-- name: ClaimAgentExecution :execrows
UPDATE agent_runs SET execution_claimed = true, updated_at = clock_timestamp()
WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id)
  AND status = 'running' AND NOT execution_claimed;

-- name: GetAgentRunForUpdate :one
SELECT r.* FROM agent_runs r
JOIN chats c ON c.id = r.chat_id
JOIN project_workspaces p ON p.id = r.project_workspace_id
WHERE r.id = sqlc.arg(id) AND r.user_id = sqlc.arg(user_id)
  AND c.project_workspace_id = r.project_workspace_id AND p.user_id = sqlc.arg(user_id) FOR UPDATE OF r;

-- name: FinishAgentRun :execrows
UPDATE agent_runs SET status = sqlc.arg(status), terminal_result = sqlc.arg(terminal_result),
    publication_id = sqlc.arg(publication_id), updated_at = clock_timestamp()
WHERE id = sqlc.arg(id) AND status = 'running';

-- name: CreateAgentStep :one
INSERT INTO agent_steps (run_id, step_number, invocation_id, request_fingerprint)
VALUES (sqlc.arg(run_id), sqlc.arg(step_number), sqlc.arg(invocation_id), sqlc.arg(request_fingerprint))
ON CONFLICT DO NOTHING
RETURNING *;

-- name: GetAgentStep :one
SELECT * FROM agent_steps WHERE run_id = sqlc.arg(run_id) AND invocation_id = sqlc.arg(invocation_id);

-- name: GetAgentStepByNumber :one
SELECT * FROM agent_steps WHERE run_id = sqlc.arg(run_id) AND step_number = sqlc.arg(step_number);

-- name: CreateAgentAttempt :execrows
INSERT INTO agent_attempts (id, run_id, generation_id, step_id, outcome, result, failure_code,
    usage_certainty, usage_input, usage_output, usage_detail)
VALUES (sqlc.arg(id), sqlc.arg(run_id), sqlc.arg(generation_id), sqlc.arg(step_id),
    sqlc.arg(outcome), sqlc.arg(result), sqlc.arg(failure_code), sqlc.arg(usage_certainty), sqlc.arg(usage_input), sqlc.arg(usage_output), sqlc.arg(usage_detail))
ON CONFLICT DO NOTHING;

-- name: GetAgentAttempt :one
SELECT * FROM agent_attempts WHERE run_id = sqlc.arg(run_id) AND id = sqlc.arg(id);

-- name: CountAgentAttempts :one
SELECT count(*)::int FROM agent_attempts WHERE run_id = sqlc.arg(run_id);

-- name: ListAgentAttempts :many
SELECT * FROM agent_attempts WHERE run_id=$1 ORDER BY created_at,id LIMIT 4;

-- name: ListAgentExecutions :many
SELECT tool_name,state,result FROM agent_tool_executions WHERE run_id=$1 ORDER BY created_at LIMIT 4;

-- name: CountStuckAgentRuns :one
SELECT count(*)::bigint FROM agent_runs WHERE status='running' AND execution_claimed AND updated_at<now()-interval '70 seconds';

-- name: CountAgentToolCalls :one
SELECT coalesce(sum(CASE WHEN jsonb_typeof(result->'tool_calls') = 'array'
    THEN jsonb_array_length(result->'tool_calls') ELSE 0 END), 0)::int
FROM agent_attempts WHERE run_id = sqlc.arg(run_id) AND result IS NOT NULL;

-- name: CountAgentToolExecutions :one
SELECT count(*)::int FROM agent_tool_executions WHERE run_id = sqlc.arg(run_id);

-- name: CountAgentCodeExecutions :one
SELECT count(*)::int FROM agent_tool_executions WHERE run_id = sqlc.arg(run_id) AND tool_name = 'codemode';

-- name: CreateAgentToolExecution :execrows
INSERT INTO agent_tool_executions (run_id, invocation_id, attempt_id, provider_call_id, tool_name,
    tool_version, execution_id, argument_digest, state)
VALUES (sqlc.arg(run_id), sqlc.arg(invocation_id), sqlc.arg(attempt_id), sqlc.arg(provider_call_id),
    sqlc.arg(tool_name), sqlc.arg(tool_version), sqlc.arg(execution_id), sqlc.arg(argument_digest), 'reserved')
ON CONFLICT DO NOTHING;

-- name: GetAgentToolExecution :one
SELECT * FROM agent_tool_executions
WHERE run_id = sqlc.arg(run_id) AND invocation_id = sqlc.arg(invocation_id)
  AND provider_call_id = sqlc.arg(provider_call_id) AND tool_name = sqlc.arg(tool_name)
  AND tool_version = sqlc.arg(tool_version);

-- name: CompleteAgentToolExecution :execrows
UPDATE agent_tool_executions SET state = 'completed', result = sqlc.arg(result)
WHERE run_id = sqlc.arg(run_id) AND invocation_id = sqlc.arg(invocation_id)
  AND provider_call_id = sqlc.arg(provider_call_id) AND tool_name = sqlc.arg(tool_name)
  AND tool_version = sqlc.arg(tool_version) AND argument_digest = sqlc.arg(argument_digest)
  AND state = 'reserved';

-- name: CreateAgentNestedCall :exec
INSERT INTO agent_nested_calls (run_id, invocation_id, attempt_id, parent_call_id, sequence, provider_call_id, tool_name, argument_digest)
VALUES (sqlc.arg(run_id), sqlc.arg(invocation_id), sqlc.arg(attempt_id), sqlc.arg(parent_call_id), sqlc.arg(sequence), sqlc.arg(provider_call_id), sqlc.arg(tool_name), sqlc.arg(argument_digest));

-- name: GetAgentNestedCall :one
SELECT n.* FROM agent_nested_calls n
JOIN agent_tool_executions p ON p.run_id=n.run_id AND p.invocation_id=n.invocation_id
    AND p.provider_call_id=n.parent_call_id AND p.tool_name=n.parent_tool AND p.tool_version=n.parent_version
WHERE n.run_id=sqlc.arg(run_id) AND n.invocation_id=sqlc.arg(invocation_id) AND n.provider_call_id=sqlc.arg(provider_call_id)
    AND p.attempt_id=n.attempt_id AND p.state='reserved';
