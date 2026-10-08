-- +goose Up

-- scale → project, harvested from completed evaluations. An upcoming
-- evaluation seen by its corrector has no team (and so no project), only
-- scale.id; a student token cannot ask the intra what a scale belongs to
-- (/v2/scales/:id, /v2/evaluations/:id and /v2/projects/:id/scales are all
-- 403, probe 2026-10-08). But every object that carries a team carries the
-- pair (scale.id, team.project_id), and the pair is 1:1, so the sync keeps
-- the pairs it sees — from any user — and fills project_id from here.
-- A scale nobody has completed yet stays unknown (data-model.md §9-12).
CREATE TABLE scale_projects (
    scale_id       bigint PRIMARY KEY,                       -- 42 scale id
    project_id     bigint NOT NULL REFERENCES projects (id),
    first_seen_at  timestamptz NOT NULL DEFAULT now(),
    last_seen_at   timestamptz NOT NULL DEFAULT now()
);

-- Set once the user's whole completed history (/v2/users/:id/scale_teams
-- without a range) has been read for its pairs; NULL makes the next sync do
-- it, for new and existing users alike.
ALTER TABLE sync_states ADD COLUMN scales_harvested_at timestamptz;

-- +goose Down
ALTER TABLE sync_states DROP COLUMN scales_harvested_at;
DROP TABLE scale_projects;
