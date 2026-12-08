-- +goose Up
ALTER TABLE messages ADD COLUMN generation_id uuid UNIQUE;
ALTER TABLE messages ADD COLUMN completion_status text NOT NULL DEFAULT 'complete'
    CHECK (completion_status IN ('complete', 'cancelled', 'timeout', 'provider_error', 'context_error', 'attachment_error'));

-- +goose Down
ALTER TABLE messages DROP COLUMN completion_status;
ALTER TABLE messages DROP COLUMN generation_id;
