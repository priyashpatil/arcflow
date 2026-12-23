-- Label matchers a datasource adds to its ALERTS queries, and the base URL
-- of the alerts API that carries their annotations. NULL is unset: every
-- alert but severity="none", from the datasource URL.

-- +goose Up
ALTER TABLE datasources ADD COLUMN alert_selector text, ADD COLUMN alerts_url text;

-- +goose Down
ALTER TABLE datasources DROP COLUMN alert_selector, DROP COLUMN alerts_url;
