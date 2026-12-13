-- name: GetAgentBillExtension :one
SELECT * FROM agent_bill_extensions WHERE run_id = sqlc.arg(run_id) AND extension_id = sqlc.arg(extension_id);

-- name: CountAgentBillExtensions :one
SELECT count(*)::int FROM agent_bill_extensions WHERE run_id = sqlc.arg(run_id);

-- name: CreateAgentBillExtension :one
INSERT INTO agent_bill_extensions (run_id, extension_id, dispatch_by)
VALUES (sqlc.arg(run_id), sqlc.arg(extension_id), sqlc.arg(dispatch_by))
RETURNING dispatch_by;

-- name: ExtendAgentBillReconcile :execrows
UPDATE agent_bills SET reconcile_by = greatest(reconcile_by, sqlc.arg(reconcile_by)::timestamptz)
WHERE run_id = sqlc.arg(run_id) AND user_id = sqlc.arg(user_id) AND charge IS NULL;
