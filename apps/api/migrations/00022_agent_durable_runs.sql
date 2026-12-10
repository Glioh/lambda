-- +goose Up
-- Durable (Temporal) agent runs, ADR 0017. The run row stays authoritative; this table adds the
-- committed task, the fencing epoch and the execution deadline. Content lives only here, so Chat
-- deletion erases it by cascade; Temporal history carries identifiers only.
CREATE TABLE agent_durable_runs (
    run_id uuid PRIMARY KEY REFERENCES agent_runs (id) ON DELETE CASCADE,
    user_id uuid NOT NULL,
    request jsonb NOT NULL CHECK (octet_length(request::text) <= 65536),
    epoch bigint NOT NULL DEFAULT 0 CHECK (epoch >= 0),
    workflow_run_id text CHECK (workflow_run_id IS NULL OR octet_length(workflow_run_id) BETWEEN 1 AND 128),
    deadline timestamptz NOT NULL,
    cancel_requested_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

-- One row per activity attempt of a model step, committed before the provider call. A started row
-- without a recorded agent_attempts result after a crash is the "provider may have answered,
-- record lost" gap: it becomes unknown and is never silently treated as success.
CREATE TABLE agent_durable_attempts (
    run_id uuid NOT NULL REFERENCES agent_durable_runs (run_id) ON DELETE CASCADE,
    attempt_id uuid NOT NULL,
    step_number smallint NOT NULL CHECK (step_number BETWEEN 1 AND 8),
    epoch bigint NOT NULL CHECK (epoch >= 1),
    state text NOT NULL CHECK (state IN ('started', 'recorded', 'unknown')),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (run_id, attempt_id)
);

CREATE INDEX agent_durable_attempts_step ON agent_durable_attempts (run_id, step_number);

-- +goose Down
DROP TABLE agent_durable_attempts;
DROP TABLE agent_durable_runs;
