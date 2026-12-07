-- Initial schema for the target domain model (ADR 0001, 0004, 0006).
-- Ownership: User → Project Workspace → Chat → Message → Attachment.
-- Deleting a Project Workspace cascades to its Chats, Messages, and Attachment rows.

-- +goose Up
CREATE TYPE plan AS ENUM ('free', 'pro');

CREATE TABLE users (
	id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
	workos_user_id text NOT NULL UNIQUE,
	plan plan NOT NULL DEFAULT 'free',
	created_at timestamptz NOT NULL DEFAULT now(),
	updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE project_workspaces (
	id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
	user_id uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
	name text NOT NULL,
	-- Manual rename is allowed once the automatic title attempt has completed.
	title_finalized boolean NOT NULL DEFAULT false,
	created_at timestamptz NOT NULL DEFAULT now(),
	updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX project_workspaces_user_id_updated_at_idx ON project_workspaces (user_id, updated_at DESC);

CREATE TABLE chats (
	id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
	project_workspace_id uuid NOT NULL REFERENCES project_workspaces (id) ON DELETE CASCADE,
	created_at timestamptz NOT NULL DEFAULT now(),
	updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX chats_project_workspace_id_created_at_idx ON chats (project_workspace_id, created_at);

CREATE TYPE message_role AS ENUM ('user', 'assistant');

CREATE TYPE message_type AS ENUM ('result', 'error', 'summary');

CREATE TABLE messages (
	id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
	chat_id uuid NOT NULL REFERENCES chats (id) ON DELETE CASCADE,
	role message_role NOT NULL,
	type message_type NOT NULL,
	content text NOT NULL,
	-- clock_timestamp(), not now(): Messages inserted in one transaction must still
	-- order by creation. Order by (created_at, id).
	created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
	updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE INDEX messages_chat_id_created_at_idx ON messages (chat_id, created_at, id);

CREATE INDEX messages_chat_id_type_created_at_idx ON messages (chat_id, type, created_at);

CREATE TYPE attachment_status AS ENUM ('pending', 'ready');

-- Attachment bytes live in R2 under object_key (ADR 0006); only metadata is stored here.
-- An Attachment is owned by its User while pending and linked to at most one Message
-- once ready and sent.
CREATE TABLE attachments (
	id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
	user_id uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
	message_id uuid REFERENCES messages (id) ON DELETE CASCADE,
	status attachment_status NOT NULL DEFAULT 'pending',
	object_key text NOT NULL UNIQUE,
	mime_type text NOT NULL CHECK (mime_type IN ('image/webp', 'image/png', 'image/jpeg')),
	byte_size integer NOT NULL CHECK (byte_size > 0),
	-- Known once the uploaded object is decoded.
	width integer CHECK (width > 0),
	height integer CHECK (height > 0),
	created_at timestamptz NOT NULL DEFAULT now(),
	updated_at timestamptz NOT NULL DEFAULT now(),
	CONSTRAINT attachments_ready_has_dimensions CHECK (
		status = 'pending'
		OR (width IS NOT NULL AND height IS NOT NULL)
	),
	CONSTRAINT attachments_only_ready_linked CHECK (status = 'ready' OR message_id IS NULL)
);

CREATE INDEX attachments_message_id_idx ON attachments (message_id);

-- Pending-upload caps and the orphan sweep scan a User's pending Attachments by age.
CREATE INDEX attachments_user_id_status_created_at_idx ON attachments (user_id, status, created_at);

-- One row per User: Credits spent in the current Usage Window. The window starts with the
-- first Credit spent and is renewed by the charge query once it has elapsed.
CREATE TABLE credit_usage (
	user_id uuid PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
	window_started_at timestamptz NOT NULL,
	credits_used integer NOT NULL CHECK (credits_used >= 0)
);

-- +goose Down
DROP TABLE credit_usage;

DROP TABLE attachments;

DROP TYPE attachment_status;

DROP TABLE messages;

DROP TYPE message_type;

DROP TYPE message_role;

DROP TABLE chats;

DROP TABLE project_workspaces;

DROP TABLE users;

DROP TYPE plan;
