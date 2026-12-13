-- +goose Up
-- Durable outbox of object-store keys that no row references any more (ADR 0004 amendment,
-- ADR 0017). A trigger records the key in the same transaction that deletes the row or replaces
-- its key, including foreign-key cascades from Users, Project Workspaces, Chats, Messages and
-- agent runs, so a committed deletion can never lose its object cleanup. Keys contain random
-- UUIDs and are never reused, so a recorded key is never referenced again. `storage.Deletions`
-- deletes the objects with bounded, backed-off retries and removes the record on success.
CREATE TABLE object_deletions (
    object_key text PRIMARY KEY CHECK (octet_length(object_key) BETWEEN 1 AND 1024),
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE INDEX object_deletions_due_idx ON object_deletions (next_attempt_at);

-- +goose StatementBegin
CREATE FUNCTION record_object_deletion() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO object_deletions (object_key) VALUES (OLD.object_key) ON CONFLICT (object_key) DO NOTHING;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER attachments_record_object_deletion
AFTER DELETE ON attachments
FOR EACH ROW EXECUTE FUNCTION record_object_deletion();

-- Finalization replaces the staging key with the validated ready key.
CREATE TRIGGER attachments_record_replaced_object
AFTER UPDATE OF object_key ON attachments
FOR EACH ROW WHEN (OLD.object_key IS DISTINCT FROM NEW.object_key)
EXECUTE FUNCTION record_object_deletion();

CREATE TRIGGER artifacts_record_object_deletion
AFTER DELETE ON artifacts
FOR EACH ROW WHEN (OLD.object_key IS NOT NULL)
EXECUTE FUNCTION record_object_deletion();

-- A failed or abandoned publication releases its key when it becomes incomplete.
CREATE TRIGGER artifacts_record_released_object
AFTER UPDATE OF object_key ON artifacts
FOR EACH ROW WHEN (OLD.object_key IS NOT NULL AND OLD.object_key IS DISTINCT FROM NEW.object_key)
EXECUTE FUNCTION record_object_deletion();

-- Incomplete artifacts used to keep their key until the object was confirmed deleted; hand
-- them to the queue (the trigger above records each key).
UPDATE artifacts SET object_key = NULL, updated_at = clock_timestamp()
WHERE status = 'incomplete' AND object_key IS NOT NULL;

DROP INDEX artifacts_cleanup_idx;
CREATE INDEX artifacts_stale_pending_idx ON artifacts (updated_at) WHERE status = 'pending';

-- +goose Down
DROP INDEX artifacts_stale_pending_idx;
CREATE INDEX artifacts_cleanup_idx ON artifacts (updated_at) WHERE status = 'pending' OR object_key IS NOT NULL AND status = 'incomplete';
DROP TRIGGER artifacts_record_released_object ON artifacts;
DROP TRIGGER artifacts_record_object_deletion ON artifacts;
DROP TRIGGER attachments_record_replaced_object ON attachments;
DROP TRIGGER attachments_record_object_deletion ON attachments;
DROP FUNCTION record_object_deletion();
-- Keys still queued become unreferenced orphans; the daily orphan sweeps remove them.
DROP TABLE object_deletions;
