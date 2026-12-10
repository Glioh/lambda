-- name: EnsureAgentBalance :exec
INSERT INTO agent_balances(user_id) VALUES ($1) ON CONFLICT DO NOTHING;

-- name: LockAgentBalance :one
SELECT balance_micro_usd FROM agent_balances WHERE user_id=$1 FOR UPDATE;

-- name: SetAgentBalance :exec
UPDATE agent_balances SET balance_micro_usd=$2 WHERE user_id=$1;

-- name: GetAgentFunding :one
SELECT * FROM agent_funding WHERE payment_id=$1;

-- name: CreateAgentFunding :exec
INSERT INTO agent_funding(payment_id,user_id,amount) VALUES ($1,$2,$3);

-- name: LockAgentBillingControl :one
SELECT id FROM agent_billing_control WHERE id=true FOR UPDATE;

-- name: GetAgentBill :one
SELECT * FROM agent_bills WHERE run_id=$1 AND user_id=$2;

-- name: AgentUserExposure :one
SELECT coalesce(sum(ceiling) FILTER (WHERE charge IS NULL),0)::bigint AS held,
    count(*) FILTER (WHERE charge IS NULL)::bigint AS active,
    coalesce(sum(coalesce(charge,ceiling)) FILTER (WHERE charge IS NULL OR created_at >= date_trunc('day',now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'),0)::bigint AS daily,
    coalesce(sum(coalesce(charge,ceiling)) FILTER (WHERE charge IS NULL OR created_at >= date_trunc('month',now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'),0)::bigint AS monthly
FROM agent_bills WHERE user_id=$1;

-- name: AgentSupplierExposure :one
-- Keep uncertain supplier exposure even after User waiver; an operator must reconcile it.
SELECT coalesce(sum(supplier_ceiling) FILTER (WHERE certainty <> 'final' OR created_at >= date_trunc('day',now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'),0)::bigint AS daily,
    coalesce(sum(supplier_ceiling) FILTER (WHERE certainty <> 'final' OR created_at >= date_trunc('month',now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'),0)::bigint AS monthly
FROM agent_bills;

-- name: CreateAgentBill :one
INSERT INTO agent_bills(run_id,user_id,fingerprint,rate_version,ceiling,supplier_ceiling,reconcile_by,rate_card)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING *;

-- name: SettleAgentBill :one
UPDATE agent_bills SET charge=$3, settlement_digest=$4, certainty=$5, waived=$6, settled_at=clock_timestamp(),settlement_facts=$7
WHERE run_id=$1 AND user_id=$2 AND charge IS NULL RETURNING *;

-- name: ListExpiredAgentBills :many
SELECT run_id,user_id FROM agent_bills WHERE charge IS NULL AND reconcile_by <= now()
ORDER BY reconcile_by LIMIT 100;

-- name: GetAgentCostOperation :one
SELECT * FROM agent_cost_operations WHERE run_id=$1 AND operation_id=$2;

-- name: AgentOperationExposure :one
SELECT coalesce(sum(customer_max),0)::bigint AS customer,coalesce(sum(supplier_max),0)::bigint AS supplier
FROM agent_cost_operations WHERE run_id=$1;

-- name: CreateAgentCostOperation :exec
INSERT INTO agent_cost_operations(run_id,operation_id,digest,customer_max,supplier_max) VALUES ($1,$2,$3,$4,$5);

-- name: AgentBillingHealth :one
SELECT count(*) FILTER (WHERE charge IS NULL)::bigint AS pending,
 count(*) FILTER (WHERE charge IS NULL AND created_at<now()-interval '1 hour')::bigint AS alert,
 count(*) FILTER (WHERE charge IS NULL AND reconcile_by<=now())::bigint AS overdue
FROM agent_bills;
