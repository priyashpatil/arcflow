-- When a timer that starts a workload was last reported, so a scheduled job
-- stays on the map between runs while its timer exists.

-- +goose Up
ALTER TABLE nodes ADD COLUMN scheduled_seen_at timestamptz;

-- +goose Down
ALTER TABLE nodes DROP COLUMN scheduled_seen_at;
