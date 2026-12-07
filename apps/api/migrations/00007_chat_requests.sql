-- +goose Up
CREATE TABLE chat_requests (
	user_id uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
	idempotency_key text NOT NULL CHECK (idempotency_key ~ '^[!-~]{1,255}$'),
	fingerprint bytea NOT NULL CHECK (length(fingerprint) = 32),
	chat_id uuid REFERENCES chats (id) ON DELETE CASCADE,
	result jsonb,
	created_at timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (user_id, idempotency_key)
);

CREATE INDEX chat_requests_created_at_idx ON chat_requests (created_at);

CREATE INDEX chat_requests_chat_id_idx ON chat_requests (chat_id);

-- +goose Down
DROP TABLE chat_requests;
