-- The interfaces of the destination host's addresses a link's connections
-- reach, such as wg0, so a link over a VPN shows as such.

-- +goose Up
ALTER TABLE edge_hosts ADD COLUMN interfaces text[] NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE edge_hosts DROP COLUMN interfaces;
