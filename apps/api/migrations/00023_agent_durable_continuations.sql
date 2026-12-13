-- +goose Up
-- Opaque provider continuation produced by a completed durable model attempt (ADR 0017,
-- amendment 2026-12-12). It is content: it lives only here, keyed by the attempt whose recorded
-- result carries its digest, is written in the same transaction as that result and cascades with
-- the run's Chat. Temporal history never carries it; the next step reloads it from this row.
CREATE TABLE agent_durable_continuations (
    run_id uuid NOT NULL REFERENCES agent_durable_runs (run_id) ON DELETE CASCADE,
    attempt_id uuid NOT NULL,
    route_provider text NOT NULL CHECK (octet_length(route_provider) BETWEEN 1 AND 128),
    route_model text NOT NULL CHECK (octet_length(route_model) BETWEEN 1 AND 128),
    route_version text NOT NULL CHECK (octet_length(route_version) BETWEEN 1 AND 128),
    state bytea NOT NULL CHECK (octet_length(state) <= 65536),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (run_id, attempt_id)
);

-- +goose Down
DROP TABLE agent_durable_continuations;
