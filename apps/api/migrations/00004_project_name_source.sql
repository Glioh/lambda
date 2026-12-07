-- +goose Up
CREATE TYPE project_name_source AS ENUM ('default', 'generated', 'user');

ALTER TABLE project_workspaces
ADD COLUMN name_source project_name_source NOT NULL DEFAULT 'default';

UPDATE project_workspaces SET name_source = 'generated' WHERE title_finalized;

ALTER TABLE project_workspaces DROP COLUMN title_finalized;

-- +goose Down
ALTER TABLE project_workspaces
ADD COLUMN title_finalized boolean NOT NULL DEFAULT false;

UPDATE project_workspaces SET title_finalized = name_source <> 'default';

ALTER TABLE project_workspaces DROP COLUMN name_source;

DROP TYPE project_name_source;
