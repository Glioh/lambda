-- +goose Up
ALTER TABLE chats ADD COLUMN pending_agent_generation_id uuid;
ALTER TABLE chats ADD CONSTRAINT chats_id_workspace_unique UNIQUE (id, project_workspace_id);
ALTER TABLE project_workspaces ADD CONSTRAINT project_workspaces_id_user_unique UNIQUE (id, user_id);

CREATE TABLE agent_runs (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    project_workspace_id uuid NOT NULL,
    chat_id uuid NOT NULL,
    generation_id uuid NOT NULL,
    config_version text NOT NULL CHECK (octet_length(config_version) BETWEEN 1 AND 128),
    status text NOT NULL CHECK (status IN ('running', 'succeeded', 'failed', 'budget_exhausted', 'cancelled', 'incomplete', 'superseded')),
    terminal_result jsonb CHECK (terminal_result IS NULL OR octet_length(terminal_result::text) <= 65536),
    publication_id uuid UNIQUE,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (id, generation_id),
    UNIQUE (id, user_id),
    UNIQUE (id, chat_id),
    UNIQUE (chat_id, generation_id),
    FOREIGN KEY (project_workspace_id, user_id) REFERENCES project_workspaces (id, user_id) ON DELETE CASCADE,
    FOREIGN KEY (chat_id, project_workspace_id) REFERENCES chats (id, project_workspace_id) ON DELETE CASCADE,
    CHECK ((status = 'running' AND terminal_result IS NULL AND publication_id IS NULL)
        OR (status <> 'running' AND terminal_result IS NOT NULL AND publication_id IS NOT NULL))
);

CREATE TABLE agent_start_requests (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    request_key text NOT NULL CHECK (request_key ~ '^[!-~]{1,255}$'),
    fingerprint bytea NOT NULL CHECK (octet_length(fingerprint) = 32),
    chat_id uuid REFERENCES chats (id) ON DELETE CASCADE,
    run_id uuid REFERENCES agent_runs (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (user_id, request_key),
    FOREIGN KEY (run_id, user_id) REFERENCES agent_runs (id, user_id) ON DELETE CASCADE,
    FOREIGN KEY (run_id, chat_id) REFERENCES agent_runs (id, chat_id) ON DELETE CASCADE,
    CHECK ((chat_id IS NULL) = (run_id IS NULL))
);

CREATE INDEX agent_start_requests_created_at_idx ON agent_start_requests (created_at);

CREATE INDEX agent_runs_chat_generation_idx ON agent_runs (chat_id, generation_id);

CREATE TABLE agent_steps (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id uuid NOT NULL REFERENCES agent_runs (id) ON DELETE CASCADE,
    step_number smallint NOT NULL CHECK (step_number BETWEEN 1 AND 2),
    invocation_id uuid NOT NULL,
    request_fingerprint bytea NOT NULL CHECK (octet_length(request_fingerprint) = 32),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (run_id, step_number),
    UNIQUE (run_id, invocation_id),
    UNIQUE (id, run_id)
);

CREATE TABLE agent_attempts (
    id uuid PRIMARY KEY,
    run_id uuid NOT NULL,
    generation_id uuid NOT NULL,
    step_id uuid NOT NULL,
    outcome text NOT NULL CHECK (outcome IN ('completed', 'failed', 'cancelled', 'unknown')),
    result jsonb CHECK (result IS NULL OR octet_length(result::text) <= 65536),
    failure_code text CHECK (failure_code IS NULL OR failure_code IN ('cancelled', 'deadline', 'incomplete', 'provider_error', 'unknown_stop')),
    usage_certainty text NOT NULL CHECK (usage_certainty IN ('final', 'partial', 'unknown')),
    usage_input bigint NOT NULL CHECK (usage_input >= 0),
    usage_output bigint NOT NULL CHECK (usage_output >= 0),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY (run_id, generation_id) REFERENCES agent_runs (id, generation_id) ON DELETE CASCADE,
    FOREIGN KEY (step_id, run_id) REFERENCES agent_steps (id, run_id) ON DELETE CASCADE,
    UNIQUE (run_id, id),
    CHECK ((outcome = 'completed' AND result IS NOT NULL AND failure_code IS NULL)
        OR (outcome <> 'completed' AND result IS NULL AND failure_code IS NOT NULL))
);

-- +goose Down
DROP TABLE agent_attempts;
DROP TABLE agent_steps;
DROP TABLE agent_start_requests;
DROP TABLE agent_runs;
ALTER TABLE project_workspaces DROP CONSTRAINT project_workspaces_id_user_unique;
ALTER TABLE chats DROP CONSTRAINT chats_id_workspace_unique;
ALTER TABLE chats DROP COLUMN pending_agent_generation_id;
