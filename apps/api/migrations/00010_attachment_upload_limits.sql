-- +goose Up
CREATE TABLE attachment_upload_limits (
 user_id uuid PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
 window_started_at timestamptz NOT NULL,
 issued integer NOT NULL CHECK (issued > 0)
);

-- +goose Down
DROP TABLE attachment_upload_limits;
