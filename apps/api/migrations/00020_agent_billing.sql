-- +goose Up
ALTER TABLE agent_attempts ADD COLUMN usage_detail jsonb CHECK (usage_detail IS NULL OR octet_length(usage_detail::text)<=16384);
-- Content-free financial records intentionally survive Chat/run deletion.
CREATE TABLE agent_balances (
    user_id uuid PRIMARY KEY REFERENCES users(id),
    balance_micro_usd bigint NOT NULL DEFAULT 0 CHECK (balance_micro_usd BETWEEN 0 AND 20000000)
);
CREATE TABLE agent_funding (
    payment_id text PRIMARY KEY CHECK (octet_length(payment_id) BETWEEN 1 AND 128),
    user_id uuid NOT NULL REFERENCES agent_balances(user_id),
    amount bigint NOT NULL CHECK (amount BETWEEN 5000000 AND 20000000),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE TABLE agent_bills (
    run_id uuid PRIMARY KEY,
    user_id uuid NOT NULL REFERENCES agent_balances(user_id),
    fingerprint bytea NOT NULL CHECK (octet_length(fingerprint) = 32),
    rate_version text NOT NULL CHECK (octet_length(rate_version) BETWEEN 1 AND 128),
    rate_card jsonb NOT NULL CHECK (octet_length(rate_card::text)<=4096),
    ceiling bigint NOT NULL CHECK (ceiling BETWEEN 1 AND 1000000),
    supplier_ceiling bigint NOT NULL CHECK (supplier_ceiling BETWEEN 0 AND 1000000),
    charge bigint CHECK (charge BETWEEN 0 AND ceiling),
    settlement_digest bytea CHECK (octet_length(settlement_digest) = 32),
    settlement_facts jsonb CHECK (settlement_facts IS NULL OR octet_length(settlement_facts::text)<=4096),
    certainty text NOT NULL DEFAULT 'unknown' CHECK (certainty IN ('final','partial','unknown')),
    waived boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    reconcile_by timestamptz NOT NULL,
    settled_at timestamptz,
    CHECK ((charge IS NULL) = (settled_at IS NULL)),
    CHECK ((charge IS NULL) = (settlement_digest IS NULL))
);
CREATE INDEX agent_bills_user ON agent_bills(user_id,created_at);
CREATE INDEX agent_bills_pending ON agent_bills(reconcile_by) WHERE charge IS NULL;
CREATE TABLE agent_cost_operations (
    run_id uuid NOT NULL REFERENCES agent_bills(run_id),
    operation_id uuid NOT NULL,
    digest bytea NOT NULL CHECK (octet_length(digest)=32),
    customer_max bigint NOT NULL CHECK (customer_max BETWEEN 0 AND 1000000),
    supplier_max bigint NOT NULL CHECK (supplier_max BETWEEN 0 AND 1000000),
    PRIMARY KEY(run_id,operation_id)
);
-- Serializes operator-budget admission independently of any User/Chat lock.
CREATE TABLE agent_billing_control (id boolean PRIMARY KEY DEFAULT true CHECK (id));
INSERT INTO agent_billing_control VALUES (true);

-- +goose Down
DROP TABLE agent_billing_control;
DROP TABLE agent_cost_operations;
DROP TABLE agent_bills;
DROP TABLE agent_funding;
DROP TABLE agent_balances;
ALTER TABLE agent_attempts DROP COLUMN usage_detail;
