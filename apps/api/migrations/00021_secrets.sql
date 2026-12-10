-- +goose Up
-- Per-User credential envelopes (ADR 0018). The envelope is opaque to SQL; kek_id is
-- duplicated from it so rotation can find envelopes under retired keys.
CREATE TABLE user_secrets (
    id uuid PRIMARY KEY,
    user_id uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    purpose text NOT NULL CHECK (purpose IN ('github_mcp')),
    version integer NOT NULL CHECK (version >= 1),
    kek_id text NOT NULL CHECK (kek_id ~ '^[a-z0-9_-]{1,32}$'),
    envelope bytea NOT NULL CHECK (octet_length(envelope) BETWEEN 1 AND 8192),
    revoked_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (user_id, purpose)
);

CREATE INDEX user_secrets_kek ON user_secrets (kek_id);

-- Content-free access audit. No foreign key to the secret, so history survives deletion;
-- removed with the User; the run link is cleared when the run's Chat is deleted.
CREATE TABLE secret_access_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    secret_id uuid NOT NULL,
    purpose text NOT NULL CHECK (purpose IN ('github_mcp')),
    action text NOT NULL CHECK (action IN ('put', 'revoke', 'delete', 'resolve', 'rotate')),
    outcome text NOT NULL CHECK (outcome IN ('allowed', 'denied')),
    version integer NOT NULL CHECK (version >= 1),
    kek_id text NOT NULL CHECK (kek_id ~ '^[a-z0-9_-]{1,32}$'),
    run_id uuid REFERENCES agent_runs (id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE INDEX secret_access_events_secret ON secret_access_events (secret_id, created_at);
CREATE INDEX secret_access_events_user ON secret_access_events (user_id, created_at);
CREATE INDEX secret_access_events_run ON secret_access_events (run_id) WHERE run_id IS NOT NULL;

-- +goose Down
DROP TABLE secret_access_events;
DROP TABLE user_secrets;
