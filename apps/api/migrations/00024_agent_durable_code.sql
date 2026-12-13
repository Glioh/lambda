-- +goose Up
-- One row per durable Code Mode call (ADR 0017, amendment 2026-12-12), committed under the
-- durable row lock before any sandbox work. It records the inputs that make an execution
-- reproducible (code and bootstrap digests, runtime, PRNG seed, frozen clock) and its outcome.
-- A retry reuses the recorded seed and clock; a row left 'started' is classified by the next
-- attempt: no sandbox allocated means no guest ran (safe retry, at most twice), otherwise the
-- effect is unknown and the run ends incomplete. Content-free; cascades with the run.
CREATE TABLE agent_durable_code_executions (
    run_id uuid NOT NULL REFERENCES agent_durable_runs (run_id) ON DELETE CASCADE,
    invocation_id uuid NOT NULL,
    provider_call_id text NOT NULL CHECK (octet_length(provider_call_id) BETWEEN 1 AND 256),
    epoch bigint NOT NULL CHECK (epoch >= 1),
    attempts smallint NOT NULL DEFAULT 1 CHECK (attempts BETWEEN 1 AND 2),
    code_sha256 bytea NOT NULL CHECK (octet_length(code_sha256) = 32),
    bootstrap_sha256 bytea NOT NULL CHECK (octet_length(bootstrap_sha256) = 32),
    runtime text NOT NULL CHECK (octet_length(runtime) BETWEEN 1 AND 32),
    seed bigint NOT NULL CHECK (seed BETWEEN 0 AND 4294967295),
    clock_ms bigint NOT NULL CHECK (clock_ms > 0),
    state text NOT NULL CHECK (state IN ('started', 'completed', 'failed', 'unknown')),
    sandbox_allocation_id uuid,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (run_id, invocation_id, provider_call_id)
);

-- +goose Down
DROP TABLE agent_durable_code_executions;
