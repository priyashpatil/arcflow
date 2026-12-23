-- Datasources set from ARCFLOW_DATASOURCES_FILE: the file owns them, so the
-- API refuses to change or delete them.

-- +goose Up
ALTER TABLE datasources ADD COLUMN provisioned boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE datasources DROP COLUMN provisioned;
