-- +goose Up
ALTER TABLE messages ADD COLUMN position integer;

UPDATE messages m
SET position = ranked.position
FROM (
	SELECT id, row_number() OVER (PARTITION BY chat_id ORDER BY created_at, id) AS position
	FROM messages
) ranked
WHERE ranked.id = m.id;

ALTER TABLE messages
ALTER COLUMN position SET NOT NULL,
ADD CONSTRAINT messages_position_positive CHECK (position > 0),
ADD CONSTRAINT messages_chat_id_position_key UNIQUE (chat_id, position);

DROP INDEX messages_chat_id_created_at_idx;

-- +goose Down
CREATE INDEX messages_chat_id_created_at_idx ON messages (chat_id, created_at, id);

ALTER TABLE messages DROP COLUMN position;
