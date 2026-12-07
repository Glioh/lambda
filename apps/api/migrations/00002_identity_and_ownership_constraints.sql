-- Database-level enforcement of User identity and ownership (ADR 0001, 0005).
-- The ownership chain User → Project Workspace → Chat → Message is fixed once a row
-- exists, and an Attachment may only be linked to a Message its own User owns.

-- +goose Up
ALTER TABLE users
ADD CONSTRAINT users_workos_user_id_not_empty CHECK (workos_user_id <> '');

-- +goose StatementBegin
CREATE FUNCTION reject_immutable_column_update() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
	RAISE EXCEPTION '%.% cannot be changed', TG_TABLE_NAME, TG_ARGV[0]
		USING ERRCODE = 'check_violation', TABLE = TG_TABLE_NAME, COLUMN = TG_ARGV[0];
END
$$;
-- +goose StatementEnd

-- AFTER triggers, so NOT NULL and foreign keys report their own errors first.
CREATE TRIGGER users_id_immutable
AFTER UPDATE OF id ON users
FOR EACH ROW WHEN (OLD.id IS DISTINCT FROM NEW.id)
EXECUTE FUNCTION reject_immutable_column_update('id');

CREATE TRIGGER users_workos_user_id_immutable
AFTER UPDATE OF workos_user_id ON users
FOR EACH ROW WHEN (OLD.workos_user_id IS DISTINCT FROM NEW.workos_user_id)
EXECUTE FUNCTION reject_immutable_column_update('workos_user_id');

CREATE TRIGGER project_workspaces_user_id_immutable
AFTER UPDATE OF user_id ON project_workspaces
FOR EACH ROW WHEN (OLD.user_id IS DISTINCT FROM NEW.user_id)
EXECUTE FUNCTION reject_immutable_column_update('user_id');

CREATE TRIGGER chats_project_workspace_id_immutable
AFTER UPDATE OF project_workspace_id ON chats
FOR EACH ROW WHEN (OLD.project_workspace_id IS DISTINCT FROM NEW.project_workspace_id)
EXECUTE FUNCTION reject_immutable_column_update('project_workspace_id');

CREATE TRIGGER messages_chat_id_immutable
AFTER UPDATE OF chat_id ON messages
FOR EACH ROW WHEN (OLD.chat_id IS DISTINCT FROM NEW.chat_id)
EXECUTE FUNCTION reject_immutable_column_update('chat_id');

CREATE TRIGGER attachments_user_id_immutable
AFTER UPDATE OF user_id ON attachments
FOR EACH ROW WHEN (OLD.user_id IS DISTINCT FROM NEW.user_id)
EXECUTE FUNCTION reject_immutable_column_update('user_id');

-- The owner columns above cannot change, so this check cannot be invalidated later.
-- +goose StatementBegin
CREATE FUNCTION check_attachment_message_owner() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
	IF NOT EXISTS (
		SELECT 1
		FROM messages m
		JOIN chats c ON c.id = m.chat_id
		JOIN project_workspaces p ON p.id = c.project_workspace_id
		WHERE m.id = NEW.message_id AND p.user_id = NEW.user_id
	) THEN
		RAISE EXCEPTION 'attachment % is not owned by the owner of message %', NEW.id, NEW.message_id
			USING ERRCODE = 'check_violation', CONSTRAINT = 'attachments_message_same_owner';
	END IF;
	RETURN NULL;
END
$$;
-- +goose StatementEnd

CREATE CONSTRAINT TRIGGER attachments_message_same_owner
AFTER INSERT OR UPDATE OF message_id, user_id ON attachments
FOR EACH ROW WHEN (NEW.message_id IS NOT NULL)
EXECUTE FUNCTION check_attachment_message_owner();

-- +goose Down
DROP TRIGGER attachments_message_same_owner ON attachments;

DROP FUNCTION check_attachment_message_owner();

DROP TRIGGER attachments_user_id_immutable ON attachments;

DROP TRIGGER messages_chat_id_immutable ON messages;

DROP TRIGGER chats_project_workspace_id_immutable ON chats;

DROP TRIGGER project_workspaces_user_id_immutable ON project_workspaces;

DROP TRIGGER users_workos_user_id_immutable ON users;

DROP TRIGGER users_id_immutable ON users;

DROP FUNCTION reject_immutable_column_update();

ALTER TABLE users
DROP CONSTRAINT users_workos_user_id_not_empty;
