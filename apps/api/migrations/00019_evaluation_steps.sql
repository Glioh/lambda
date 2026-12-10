-- +goose Up
ALTER TABLE agent_steps DROP CONSTRAINT agent_steps_step_number_check;
ALTER TABLE agent_steps ADD CONSTRAINT agent_steps_step_number_check CHECK (step_number BETWEEN 1 AND 4);

-- +goose Down
ALTER TABLE agent_steps DROP CONSTRAINT agent_steps_step_number_check;
ALTER TABLE agent_steps ADD CONSTRAINT agent_steps_step_number_check CHECK (step_number BETWEEN 1 AND 2);
