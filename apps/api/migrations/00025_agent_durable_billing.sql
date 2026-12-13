-- +goose Up
-- AH5 billing inside durable runs (ADR 0017, amendment 2026-12-12). The confirmed quote is frozen
-- on the durable run at detach; it is content-free (rate card, ceilings, windows, fingerprint).
ALTER TABLE agent_durable_runs ADD COLUMN quote jsonb
    CHECK (quote IS NULL OR octet_length(quote::text) <= 4096);

-- A bounded extension of a pending bill's dispatch window, keyed by the owner decision that
-- resumed the run (an approval ID). It never changes the ceiling or prices; it only moves the
-- last-dispatch deadline (and with it reconcile_by) forward, at most four times and never past
-- 30 minutes after the hold was created. Financial records survive run deletion.
CREATE TABLE agent_bill_extensions (
    run_id uuid NOT NULL REFERENCES agent_bills (run_id),
    extension_id uuid NOT NULL,
    dispatch_by timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (run_id, extension_id)
);

-- +goose Down
DROP TABLE agent_bill_extensions;
ALTER TABLE agent_durable_runs DROP COLUMN quote;
