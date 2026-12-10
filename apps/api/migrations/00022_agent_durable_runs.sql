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

-- AH7.2: a reservation without a result may be re-executed only for a safe_read tool, at most
-- once per logical call. The row is the single-use reclamation token.
CREATE TABLE agent_durable_tool_reclaims (
    run_id uuid NOT NULL REFERENCES agent_durable_runs (run_id) ON DELETE CASCADE,
    invocation_id uuid NOT NULL,
    provider_call_id text NOT NULL CHECK (octet_length(provider_call_id) BETWEEN 1 AND 256),
    epoch bigint NOT NULL,
    previous_execution_id uuid NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (run_id, invocation_id, provider_call_id)
);

-- AH7.3: an approval binds one exact pending tool call (run, invocation, call, tool version,
-- canonical argument digest) to one owner decision, consumed at most once before execution.
CREATE TABLE agent_approvals (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id uuid NOT NULL REFERENCES agent_durable_runs (run_id) ON DELETE CASCADE,
    invocation_id uuid NOT NULL,
    provider_call_id text NOT NULL CHECK (octet_length(provider_call_id) BETWEEN 1 AND 256),
    tool_name text NOT NULL CHECK (octet_length(tool_name) BETWEEN 1 AND 128),
    tool_version text NOT NULL CHECK (octet_length(tool_version) BETWEEN 1 AND 64),
    argument_digest bytea NOT NULL CHECK (octet_length(argument_digest) = 32),
    action text NOT NULL CHECK (octet_length(action) BETWEEN 1 AND 256),
    target text NOT NULL CHECK (octet_length(target) BETWEEN 1 AND 256),
    impact text NOT NULL CHECK (octet_length(impact) BETWEEN 1 AND 256),
    state text NOT NULL CHECK (state IN ('pending', 'approved', 'denied', 'expired', 'consumed')),
    decided_by uuid,
    expires_at timestamptz NOT NULL,
    decided_at timestamptz,
    consumed_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (run_id, invocation_id, provider_call_id)
);

-- +goose Down
DROP TABLE agent_approvals;
DROP TABLE agent_durable_tool_reclaims;
DROP TABLE agent_durable_attempts;
DROP TABLE agent_durable_runs;
