-- +goose Up
CREATE TABLE agent_tool_executions (
    run_id uuid NOT NULL REFERENCES agent_runs (id) ON DELETE CASCADE,
    invocation_id uuid NOT NULL,
    attempt_id uuid NOT NULL,
    provider_call_id text NOT NULL CHECK (octet_length(provider_call_id) BETWEEN 1 AND 256),
    tool_name text NOT NULL CHECK (octet_length(tool_name) BETWEEN 1 AND 128),
    tool_version text NOT NULL CHECK (octet_length(tool_version) BETWEEN 1 AND 64),
    execution_id uuid NOT NULL,
    argument_digest bytea NOT NULL CHECK (octet_length(argument_digest) = 32),
    state text NOT NULL CHECK (state IN ('reserved', 'completed')),
    result jsonb CHECK (result IS NULL OR octet_length(result::text) <= 32768),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (run_id, invocation_id, provider_call_id, tool_name, tool_version),
    FOREIGN KEY (run_id, invocation_id) REFERENCES agent_steps (run_id, invocation_id) ON DELETE CASCADE,
    FOREIGN KEY (run_id, attempt_id) REFERENCES agent_attempts (run_id, id) ON DELETE CASCADE,
    CHECK ((state = 'reserved' AND result IS NULL) OR (state = 'completed' AND result IS NOT NULL))
);

-- +goose Down
DROP TABLE agent_tool_executions;
