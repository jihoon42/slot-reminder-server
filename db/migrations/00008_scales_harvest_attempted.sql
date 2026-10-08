-- +goose Up

-- When the one-time history read (data-model.md §5 step D) was last tried,
-- whatever came of it. A read that fails — a 5xx, a rate limit — no longer
-- fails the sync; it is tried again a day later, so a history the intra keeps
-- refusing costs one read a day instead of one per sync. scales_harvested_at
-- is still set only by a read that succeeded.
ALTER TABLE sync_states ADD COLUMN scales_harvest_attempted_at timestamptz;

-- +goose Down
ALTER TABLE sync_states DROP COLUMN scales_harvest_attempted_at;
