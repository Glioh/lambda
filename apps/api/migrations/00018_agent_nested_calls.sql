-- +goose Up
CREATE TABLE agent_nested_calls (
    run_id uuid NOT NULL,
    invocation_id uuid NOT NULL,
    attempt_id uuid NOT NULL,
    parent_call_id text NOT NULL,
    parent_tool text NOT NULL DEFAULT 'codemode' CHECK (parent_tool = 'codemode'),
    parent_version text NOT NULL DEFAULT '1' CHECK (parent_version = '1'),
    sequence integer NOT NULL CHECK (sequence BETWEEN 1 AND 3),
    provider_call_id text NOT NULL,
    tool_name text NOT NULL CHECK (tool_name <> 'codemode'),
    argument_digest bytea NOT NULL CHECK (octet_length(argument_digest) = 32),
    PRIMARY KEY (run_id, invocation_id, provider_call_id),
    UNIQUE (run_id, invocation_id, parent_call_id, sequence),
    FOREIGN KEY (run_id, invocation_id, parent_call_id, parent_tool, parent_version)
        REFERENCES agent_tool_executions (run_id, invocation_id, provider_call_id, tool_name, tool_version) ON DELETE CASCADE,
    FOREIGN KEY (run_id, attempt_id) REFERENCES agent_attempts (run_id, id) ON DELETE CASCADE
);

-- +goose Down
DROP TABLE agent_nested_calls;
