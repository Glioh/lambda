-- +goose Up
ALTER TABLE agent_runs ADD COLUMN execution_claimed boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE agent_runs DROP COLUMN execution_claimed;
