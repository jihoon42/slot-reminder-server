-- +goose Up

-- An upcoming evaluation as seen by its corrector has no team at all (probe
-- 2026-10-08: /v2/me/scale_teams omits the whole `team` key while the
-- correcteds are "invisible"). The row still has to exist so the evaluation
-- shows up in the agenda and the reminders; the team arrives with the
-- completed object from /v2/users/:id/scale_teams and is kept from then on
-- (UpsertEvaluation COALESCEs it).
ALTER TABLE evaluations ALTER COLUMN team_id DROP NOT NULL;

-- +goose Down
-- The API spells a hidden team as id 0 (api/openapi.yaml, Evaluation.team),
-- so rows mirrored while hidden take that value when the column is made
-- NOT NULL again.
UPDATE evaluations SET team_id = 0 WHERE team_id IS NULL;
ALTER TABLE evaluations ALTER COLUMN team_id SET NOT NULL;
