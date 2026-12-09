-- +goose Up
-- One row per file a run publishes from its disposable sandbox. A row is created `pending`
-- before any bytes reach object storage and becomes `committed` only after the object is
-- stored and verified; retrieval reads committed rows only, so an uploaded-but-uncommitted
-- object is never reachable. `incomplete` records a failed publication; its object_key is kept
-- until the object is confirmed deleted so cleanup can find it. Deleting the run (through its
-- Chat) deletes the rows; the objects are removed by artifact cleanup.
CREATE TABLE artifacts (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id uuid NOT NULL,
    run_id uuid NOT NULL,
    chat_id uuid NOT NULL,
    name text NOT NULL CHECK (octet_length(name) BETWEEN 1 AND 512),
    status text NOT NULL CHECK (status IN ('pending', 'committed', 'incomplete')),
    object_key text UNIQUE CHECK (object_key IS NULL OR octet_length(object_key) BETWEEN 1 AND 256),
    mime_type text NOT NULL CHECK (mime_type ~ '^[a-z]+/[a-z0-9.+-]+$' AND octet_length(mime_type) <= 100),
    byte_size bigint NOT NULL CHECK (byte_size > 0),
    sha256 bytea NOT NULL CHECK (octet_length(sha256) = 32),
    error_class text CHECK (error_class IS NULL OR error_class ~ '^[a-z_]{1,64}$'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    committed_at timestamptz,
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY (run_id, user_id) REFERENCES agent_runs (id, user_id) ON DELETE CASCADE,
    FOREIGN KEY (run_id, chat_id) REFERENCES agent_runs (id, chat_id) ON DELETE CASCADE,
    CHECK (status <> 'committed' OR (object_key IS NOT NULL AND committed_at IS NOT NULL AND error_class IS NULL)),
    CHECK (status <> 'pending' OR (object_key IS NOT NULL AND committed_at IS NULL AND error_class IS NULL)),
    CHECK (status <> 'incomplete' OR (committed_at IS NULL AND error_class IS NOT NULL))
);

-- One live publication per run and path; a failed attempt does not block a retry.
CREATE UNIQUE INDEX artifacts_run_name_idx ON artifacts (run_id, name) WHERE status <> 'incomplete';
CREATE INDEX artifacts_user_run_idx ON artifacts (user_id, run_id);
CREATE INDEX artifacts_cleanup_idx ON artifacts (updated_at) WHERE status = 'pending' OR object_key IS NOT NULL AND status = 'incomplete';

CREATE TRIGGER artifacts_user_id_immutable
AFTER UPDATE OF user_id ON artifacts
FOR EACH ROW WHEN (OLD.user_id IS DISTINCT FROM NEW.user_id)
EXECUTE FUNCTION reject_immutable_column_update('user_id');

CREATE TRIGGER artifacts_run_id_immutable
AFTER UPDATE OF run_id ON artifacts
FOR EACH ROW WHEN (OLD.run_id IS DISTINCT FROM NEW.run_id)
EXECUTE FUNCTION reject_immutable_column_update('run_id');

-- Explicit owner-selected inputs, recorded before transfer. Failed transfers consume their
-- admission so retries cannot bypass the per-run file and byte caps.
CREATE TABLE artifact_inputs (
    run_id uuid NOT NULL,
    user_id uuid NOT NULL,
    attachment_id uuid NOT NULL,
    byte_size bigint NOT NULL CHECK (byte_size > 0),
    sha256 bytea NOT NULL CHECK (octet_length(sha256) = 32),
    PRIMARY KEY (run_id, attachment_id),
    FOREIGN KEY (run_id, user_id) REFERENCES agent_runs(id, user_id) ON DELETE CASCADE
);

-- +goose Down
DROP TABLE artifact_inputs;
DROP TABLE artifacts;
