-- +goose Up
ALTER TABLE users
ADD COLUMN workos_external_id_synced_at timestamptz,
ADD COLUMN workos_external_id_conflict text,
ADD CONSTRAINT users_workos_external_id_conflict_not_empty CHECK (workos_external_id_conflict <> ''),
ADD CONSTRAINT users_workos_external_id_synced_or_conflict CHECK (
	workos_external_id_synced_at IS NULL OR workos_external_id_conflict IS NULL
);

-- +goose Down
ALTER TABLE users
DROP CONSTRAINT users_workos_external_id_synced_or_conflict,
DROP CONSTRAINT users_workos_external_id_conflict_not_empty,
DROP COLUMN workos_external_id_conflict,
DROP COLUMN workos_external_id_synced_at;
