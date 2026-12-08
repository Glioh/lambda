-- +goose Up
ALTER TABLE chats ADD COLUMN claimed_generation_id uuid;
ALTER TABLE messages ADD COLUMN summary_through_position integer;

-- +goose Down
ALTER TABLE messages DROP COLUMN summary_through_position;
ALTER TABLE chats DROP COLUMN claimed_generation_id;
