-- +goose Up
ALTER TABLE chats ADD COLUMN pending_generation_id uuid;

-- +goose Down
ALTER TABLE chats DROP COLUMN pending_generation_id;
