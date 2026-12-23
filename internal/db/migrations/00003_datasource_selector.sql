-- Label matchers a datasource adds to every query for ArcFlow's metrics, so
-- only the chosen scrape targets can shape the map. Empty matches all.

-- +goose Up
ALTER TABLE datasources ADD COLUMN selector text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE datasources DROP COLUMN selector;
