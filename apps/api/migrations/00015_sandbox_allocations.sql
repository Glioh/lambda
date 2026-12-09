-- +goose Up
-- One row per sandbox Lambda asks a provider to create for an agent run. The row is written
-- before the provider call so a sandbox that outlives a crash is always findable. run_id and
-- user_id deliberately have no foreign keys: deleting a Chat must not erase the only record of
-- a sandbox that may still be running. Rows hold opaque IDs and error classes, never tokens.
CREATE TABLE sandbox_allocations (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id uuid NOT NULL,
    user_id uuid NOT NULL,
    provider text NOT NULL CHECK (provider IN ('e2b', 'fake')),
    provider_sandbox_id text CHECK (provider_sandbox_id IS NULL OR provider_sandbox_id ~ '^[A-Za-z0-9_-]{1,128}$'),
    template_id text NOT NULL CHECK (octet_length(template_id) BETWEEN 1 AND 128),
    config_version text NOT NULL CHECK (octet_length(config_version) BETWEEN 1 AND 128),
    state text NOT NULL CHECK (state IN ('allocating', 'active', 'cleanup_pending', 'destroyed', 'create_failed')),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at timestamptz NOT NULL,
    destroyed_at timestamptz,
    last_error_class text CHECK (last_error_class IS NULL OR last_error_class ~ '^[a-z_]{1,64}$'),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CHECK ((state = 'destroyed') = (destroyed_at IS NOT NULL)),
    CHECK (state <> 'active' OR provider_sandbox_id IS NOT NULL)
);

-- A run is allocated at most one sandbox in its lifetime: no replacement and no reuse after
-- destruction. Terminal rows are kept for audit and cleanup.
CREATE UNIQUE INDEX sandbox_allocations_run_idx ON sandbox_allocations (run_id);
CREATE UNIQUE INDEX sandbox_allocations_provider_sandbox_idx ON sandbox_allocations (provider, provider_sandbox_id)
    WHERE provider_sandbox_id IS NOT NULL;
CREATE INDEX sandbox_allocations_cleanup_idx ON sandbox_allocations (expires_at)
    WHERE state IN ('allocating', 'active', 'cleanup_pending');

-- +goose Down
DROP TABLE sandbox_allocations;
