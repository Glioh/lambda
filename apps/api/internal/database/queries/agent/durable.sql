-- name: CreateAgentDurableRun :execrows
INSERT INTO agent_durable_runs (run_id, user_id, request, deadline, quote)
VALUES (sqlc.arg(run_id), sqlc.arg(user_id), sqlc.arg(request), sqlc.arg(deadline), sqlc.narg(quote))
ON CONFLICT DO NOTHING;

-- name: GetAgentDurableRun :one
SELECT * FROM agent_durable_runs WHERE run_id = sqlc.arg(run_id);

-- name: GetAgentDurableRunForUpdate :one
SELECT * FROM agent_durable_runs WHERE run_id = sqlc.arg(run_id) FOR UPDATE;

-- name: AdvanceAgentDurableEpoch :one
UPDATE agent_durable_runs SET epoch = epoch + 1, workflow_run_id = sqlc.arg(workflow_run_id),
    updated_at = clock_timestamp()
WHERE run_id = sqlc.arg(run_id)
RETURNING epoch;

-- name: RequestAgentDurableCancel :exec
UPDATE agent_durable_runs SET cancel_requested_at = coalesce(cancel_requested_at, clock_timestamp()),
    updated_at = clock_timestamp()
WHERE run_id = sqlc.arg(run_id);

-- name: CreateAgentDurableAttempt :exec
INSERT INTO agent_durable_attempts (run_id, attempt_id, step_number, epoch, state)
VALUES (sqlc.arg(run_id), sqlc.arg(attempt_id), sqlc.arg(step_number), sqlc.arg(epoch), 'started');

-- name: ListAgentDurableAttempts :many
SELECT * FROM agent_durable_attempts
WHERE run_id = sqlc.arg(run_id) AND step_number = sqlc.arg(step_number)
ORDER BY created_at, attempt_id;

-- name: MarkAgentDurableAttempt :exec
UPDATE agent_durable_attempts SET state = sqlc.arg(state), updated_at = clock_timestamp()
WHERE run_id = sqlc.arg(run_id) AND attempt_id = sqlc.arg(attempt_id) AND state = 'started';

-- name: GetAgentRunByID :one
SELECT * FROM agent_runs WHERE id = sqlc.arg(id);

-- name: ListAgentStepAttempts :many
SELECT s.step_number, s.invocation_id, a.id AS attempt_id, a.outcome, a.result
FROM agent_steps s JOIN agent_attempts a ON a.step_id = s.id
WHERE s.run_id = sqlc.arg(run_id)
ORDER BY s.step_number, a.created_at, a.id;

-- name: ListAgentCompletedToolResults :many
SELECT invocation_id, provider_call_id, result FROM agent_tool_executions
WHERE run_id = sqlc.arg(run_id) AND state = 'completed';

-- name: ListOrphanedAgentDurableRuns :many
-- Durable runs still running whose last update is older than the cutoff; the reconciler asks
-- Temporal about each and finalizes runs whose workflow no longer exists.
SELECT d.run_id, d.user_id, d.deadline, d.workflow_run_id FROM agent_durable_runs d
JOIN agent_runs r ON r.id = d.run_id
WHERE r.status = 'running'
  AND d.updated_at < clock_timestamp() - make_interval(secs => sqlc.arg(stale_seconds)::float8)
ORDER BY d.updated_at
LIMIT sqlc.arg(batch);

-- name: ListAgentRunFacts :many
-- Committed facts in commit order for the replayable event projection. Tool dispatch within a run
-- is sequential, so a reservation's completion is the next fact after it.
SELECT kind, ref, name, state, at FROM (
    SELECT 'model'::text AS kind, a.id AS ref, a.outcome AS name, coalesce(a.failure_code, '')::text AS state,
        a.created_at AS at
    FROM agent_attempts a WHERE a.run_id = sqlc.arg(run_id)
    UNION ALL
    SELECT 'tool'::text, t.execution_id, t.tool_name, t.state, t.created_at
    FROM agent_tool_executions t WHERE t.run_id = sqlc.arg(run_id)
    UNION ALL
    SELECT 'approval'::text, p.id, p.tool_name, p.state, p.created_at
    FROM agent_approvals p WHERE p.run_id = sqlc.arg(run_id)
) facts
ORDER BY at, ref
LIMIT 64;

-- name: CreateAgentDurableToolReclaim :execrows
INSERT INTO agent_durable_tool_reclaims (run_id, invocation_id, provider_call_id, epoch, previous_execution_id)
VALUES (sqlc.arg(run_id), sqlc.arg(invocation_id), sqlc.arg(provider_call_id), sqlc.arg(epoch),
    sqlc.arg(previous_execution_id))
ON CONFLICT DO NOTHING;

-- name: DeleteReservedAgentToolExecution :execrows
DELETE FROM agent_tool_executions
WHERE run_id = sqlc.arg(run_id) AND invocation_id = sqlc.arg(invocation_id)
  AND provider_call_id = sqlc.arg(provider_call_id) AND execution_id = sqlc.arg(execution_id)
  AND state = 'reserved';

-- name: ListReservedAgentToolExecutions :many
SELECT provider_call_id, tool_name, tool_version, execution_id FROM agent_tool_executions
WHERE run_id = sqlc.arg(run_id) AND invocation_id = sqlc.arg(invocation_id) AND state = 'reserved';

-- name: CreateAgentApproval :execrows
INSERT INTO agent_approvals (run_id, invocation_id, provider_call_id, tool_name, tool_version, argument_digest,
    action, target, impact, state, expires_at)
VALUES (sqlc.arg(run_id), sqlc.arg(invocation_id), sqlc.arg(provider_call_id), sqlc.arg(tool_name),
    sqlc.arg(tool_version), sqlc.arg(argument_digest), sqlc.arg(action), sqlc.arg(target), sqlc.arg(impact),
    'pending', sqlc.arg(expires_at))
ON CONFLICT DO NOTHING;

-- name: GetAgentApprovalForCall :one
SELECT * FROM agent_approvals
WHERE run_id = sqlc.arg(run_id) AND invocation_id = sqlc.arg(invocation_id) AND provider_call_id = sqlc.arg(provider_call_id);

-- name: GetAgentApprovalForUpdate :one
SELECT * FROM agent_approvals WHERE id = sqlc.arg(id) AND run_id = sqlc.arg(run_id) FOR UPDATE;

-- name: ListAgentApprovals :many
SELECT * FROM agent_approvals WHERE run_id = sqlc.arg(run_id) ORDER BY created_at, id LIMIT 16;

-- name: DecideAgentApproval :execrows
UPDATE agent_approvals SET state = sqlc.arg(state), decided_by = sqlc.arg(decided_by), decided_at = clock_timestamp()
WHERE id = sqlc.arg(id) AND state = 'pending' AND expires_at > clock_timestamp();

-- name: ExpireAgentApproval :execrows
UPDATE agent_approvals SET state = 'expired', decided_at = clock_timestamp()
WHERE id = sqlc.arg(id) AND state = 'pending' AND expires_at <= clock_timestamp();

-- name: ConsumeAgentApproval :execrows
UPDATE agent_approvals SET state = 'consumed', consumed_at = clock_timestamp()
WHERE id = sqlc.arg(id) AND state = 'approved';
