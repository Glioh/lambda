-- +goose Up
CREATE INDEX project_workspaces_user_id_updated_at_id_idx ON project_workspaces (user_id, updated_at DESC, id DESC);

DROP INDEX project_workspaces_user_id_updated_at_idx;

-- +goose Down
CREATE INDEX project_workspaces_user_id_updated_at_idx ON project_workspaces (user_id, updated_at DESC);

DROP INDEX project_workspaces_user_id_updated_at_id_idx;
