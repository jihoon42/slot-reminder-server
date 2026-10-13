-- Queries used by the 42 sync worker. One sync = one user, two API calls
-- (/v2/me/scale_teams?filter[future]=true and /v2/me/slots?range[begin_at])
-- plus, only while an evaluation that began recently has no result yet, a
-- third (/v2/users/{id}/scale_teams?range[begin_at]), plus, once per user,
-- the history read for scale → project pairs, plus, about once an hour when
-- the logtime mirror is on, the month's locations (logtime.sql) —
-- data-model.md §5 — and the upserts below.

-- name: ClaimDueSyncs :many
-- Leases up to max_users users whose sync is due. Safe with several workers
-- (FOR UPDATE SKIP LOCKED); an expired lease is claimable again.
WITH due AS (
    SELECT user_id
    FROM sync_states
    WHERE paused_reason IS NULL
      AND next_sync_at <= now()
      AND (lease_until IS NULL OR lease_until < now())
    ORDER BY next_sync_at
    LIMIT sqlc.arg(max_users)::int
    FOR UPDATE SKIP LOCKED
)
UPDATE sync_states s
SET lease_until = now() + (sqlc.arg(lease_seconds)::int * interval '1 second'),
    last_started_at = now()
FROM due
WHERE s.user_id = due.user_id
RETURNING s.user_id;

-- name: FinishSyncOK :exec
UPDATE sync_states
SET lease_until = NULL,
    last_success_at = now(),
    last_error = NULL,
    consecutive_failures = 0,
    next_sync_at = now() + (sqlc.arg(next_in_seconds)::int * interval '1 second')
WHERE user_id = sqlc.arg(user_id);

-- name: FinishSyncFailed :exec
UPDATE sync_states
SET lease_until = NULL,
    last_error = sqlc.arg(error)::text,
    consecutive_failures = consecutive_failures + 1,
    next_sync_at = now() + (sqlc.arg(retry_in_seconds)::int * interval '1 second'),
    paused_reason = CASE WHEN sqlc.arg(pause)::boolean THEN 'token_invalid' ELSE paused_reason END
WHERE user_id = sqlc.arg(user_id);

-- name: GetSyncState :one
SELECT * FROM sync_states WHERE user_id = sqlc.arg(user_id);

-- name: RequestSyncNow :one
-- App foreground: pull next_sync_at forward unless a sync ran in the last
-- minute. Returns the row plus whether this call actually moved it. The
-- request itself is always recorded: a sync that runs after it may refresh
-- the logtime sooner than the hourly cadence (logtime.sql, data-model.md
-- §5 step E).
UPDATE sync_states s
SET next_sync_at = CASE
        WHEN s.last_started_at IS NOT NULL AND s.last_started_at > now() - interval '60 seconds' THEN s.next_sync_at
        ELSE LEAST(s.next_sync_at, now())
    END,
    sync_requested_at = now()
FROM (SELECT p.user_id AS prev_user_id, p.next_sync_at AS previous FROM sync_states p WHERE p.user_id = sqlc.arg(user_id)) prev
WHERE s.user_id = prev.prev_user_id
RETURNING s.*, (s.next_sync_at < prev.previous)::boolean AS requested;

-- name: UpsertIntraUser :exec
-- Participants of an evaluation arrive as {id, login} only; a NULL keeps
-- whatever richer value an earlier /v2/me gave us.
INSERT INTO intra_users (id, login, display_name, image_url, campus_id, synced_at)
VALUES (sqlc.arg(id), sqlc.arg(login), sqlc.narg(display_name), sqlc.narg(image_url), sqlc.narg(campus_id), now())
ON CONFLICT (id) DO UPDATE
SET login = EXCLUDED.login,
    display_name = COALESCE(EXCLUDED.display_name, intra_users.display_name),
    image_url = COALESCE(EXCLUDED.image_url, intra_users.image_url),
    campus_id = COALESCE(EXCLUDED.campus_id, intra_users.campus_id),
    synced_at = now();

-- name: UpsertCampus :exec
-- /v2/me carries the user's campuses with their time zone and language;
-- the login writes them, and the sync does too when it had to ask /v2/me
-- for an account that predates the table (migration 00009).
INSERT INTO campuses (id, name, time_zone, language, synced_at)
VALUES (sqlc.arg(id), sqlc.arg(name), sqlc.narg(time_zone), sqlc.narg(language), now())
ON CONFLICT (id) DO UPDATE
SET name = EXCLUDED.name,
    time_zone = COALESCE(EXCLUDED.time_zone, campuses.time_zone),
    language = COALESCE(EXCLUDED.language, campuses.language),
    synced_at = now();

-- name: UpsertProject :exec
INSERT INTO projects (id, name, slug, synced_at)
VALUES (sqlc.arg(id), sqlc.arg(name), sqlc.arg(slug), now())
ON CONFLICT (id) DO UPDATE
SET name = EXCLUDED.name, slug = EXCLUDED.slug, synced_at = now();

-- name: ListKnownProjectIDs :many
SELECT id FROM projects WHERE id = ANY(sqlc.arg(ids)::bigint[]);

-- name: ListEvaluationStates :many
-- What the mirror already holds for these scale teams, read before the
-- upserts of one sync: the engine compares begin_at to emit created /
-- rescheduled events and un-cancels rows that came back.
SELECT id, begin_at, cancelled_at
FROM evaluations
WHERE id = ANY(sqlc.arg(ids)::bigint[]);

-- name: UpsertEvaluation :exec
-- The intra shows one evaluation in two shapes (data-model.md §5): the
-- upcoming object from /v2/me/scale_teams has no team (NULL here) and is
-- unfilled, the completed object from /v2/users/:id/scale_teams has both.
-- Whatever one shape knows and the other does not is kept, so an unfilled
-- object arriving after the completed one never blanks the team, the
-- project or the result.
INSERT INTO evaluations (id, team_id, team_name, project_id, scale_id, begin_at, duration_seconds, end_at,
                         filled_at, final_mark, flag_name, intra_created_at, intra_updated_at,
                         first_seen_at, last_seen_at, cancelled_at, raw)
VALUES (sqlc.arg(id), sqlc.narg(team_id), sqlc.narg(team_name), sqlc.narg(project_id), sqlc.narg(scale_id),
        sqlc.arg(begin_at), sqlc.arg(duration_seconds), sqlc.arg(end_at),
        sqlc.narg(filled_at), sqlc.narg(final_mark), sqlc.narg(flag_name),
        sqlc.narg(intra_created_at), sqlc.narg(intra_updated_at),
        now(), now(), NULL, sqlc.narg(raw))
ON CONFLICT (id) DO UPDATE
SET team_id = COALESCE(EXCLUDED.team_id, evaluations.team_id),
    team_name = COALESCE(EXCLUDED.team_name, evaluations.team_name),
    project_id = COALESCE(EXCLUDED.project_id, evaluations.project_id),
    scale_id = EXCLUDED.scale_id,
    begin_at = EXCLUDED.begin_at,
    duration_seconds = EXCLUDED.duration_seconds,
    end_at = EXCLUDED.end_at,
    filled_at = COALESCE(EXCLUDED.filled_at, evaluations.filled_at),
    final_mark = COALESCE(EXCLUDED.final_mark, evaluations.final_mark),
    flag_name = COALESCE(EXCLUDED.flag_name, evaluations.flag_name),
    intra_updated_at = EXCLUDED.intra_updated_at,
    last_seen_at = now(),
    cancelled_at = NULL,                       -- it is back => not cancelled after all
    raw = EXCLUDED.raw;

-- The participant list is rewritten wholesale (2-4 rows) in the same
-- transaction as UpsertEvaluation: delete, then insert. That sidesteps the
-- ordering problem a role swap would cause under the one-corrector index.

-- name: DeleteEvaluationParticipants :exec
DELETE FROM evaluation_participants WHERE evaluation_id = sqlc.arg(evaluation_id);

-- name: InsertEvaluationParticipants :exec
-- user_ids and roles are parallel arrays.
INSERT INTO evaluation_participants (evaluation_id, intra_user_id, role)
SELECT sqlc.arg(evaluation_id)::bigint, unnest(sqlc.arg(user_ids)::bigint[]), unnest(sqlc.arg(roles)::text[]);

-- name: CountUnfilledEvaluations :one
-- Evaluations of the user that began inside [from_ts, to_ts) and have no
-- result yet. While there is one, the sync asks /v2/users/{id}/scale_teams
-- for the completed object (team, mark, flag); otherwise it saves the call.
SELECT count(*)::int
FROM evaluation_participants p
JOIN evaluations e ON e.id = p.evaluation_id
WHERE p.intra_user_id = sqlc.arg(user_id)
  AND e.filled_at IS NULL
  AND e.cancelled_at IS NULL
  AND e.begin_at >= sqlc.arg(from_ts)
  AND e.begin_at <  sqlc.arg(to_ts);

-- name: CancelVanishedEvaluations :many
-- After a successful, complete sync for the user: upcoming evaluations they
-- take part in that the upcoming list (/v2/me/scale_teams) no longer
-- returned are considered cancelled. not_before is the sync's own start time
-- (plus a margin) so evaluations that began during the sync are spared;
-- there is no upper bound because the list has none.
UPDATE evaluations e
SET cancelled_at = now()
FROM evaluation_participants p
WHERE p.evaluation_id = e.id
  AND p.intra_user_id = sqlc.arg(user_id)
  AND e.cancelled_at IS NULL
  AND e.begin_at > sqlc.arg(not_before)
  AND e.id <> ALL (sqlc.arg(seen_ids)::bigint[])
RETURNING e.id, p.role, e.begin_at;

-- name: UpsertSlot :exec
INSERT INTO slots (id, user_id, begin_at, end_at, booking, evaluation_id, first_seen_at, last_seen_at, deleted_at)
VALUES (sqlc.arg(id), sqlc.arg(user_id), sqlc.arg(begin_at), sqlc.arg(end_at), sqlc.arg(booking), sqlc.narg(evaluation_id), now(), now(), NULL)
ON CONFLICT (id) DO UPDATE
SET begin_at = EXCLUDED.begin_at,
    end_at = EXCLUDED.end_at,
    booking = EXCLUDED.booking,
    evaluation_id = EXCLUDED.evaluation_id,
    last_seen_at = now(),
    deleted_at = NULL;

-- name: MarkVanishedSlots :execrows
-- Chunks inside the synced window [from_ts, to_ts) that the API no longer returned.
UPDATE slots
SET deleted_at = now()
WHERE user_id = sqlc.arg(user_id)
  AND deleted_at IS NULL
  AND begin_at >= sqlc.arg(from_ts)
  AND begin_at <  sqlc.arg(to_ts)
  AND id <> ALL (sqlc.arg(seen_ids)::bigint[]);

-- name: ListUpcomingForUser :many
-- Feeds notify.Plan: the user's upcoming, not cancelled evaluations.
SELECT ue.id, ue.role, ue.begin_at, ue.end_at, p.name AS project_name
FROM user_evaluations ue
LEFT JOIN projects p ON p.id = ue.project_id
WHERE ue.user_id = sqlc.arg(user_id)
  AND ue.cancelled_at IS NULL
  AND ue.begin_at >= sqlc.arg(from_ts)
  AND ue.begin_at <  sqlc.arg(to_ts)
ORDER BY ue.begin_at;

-- Scale → project harvest (migration 00007, data-model.md §5 step D). The
-- corrector's upcoming object has no team; the pair (scale.id,
-- team.project_id) seen on any object that has one is 1:1 and is kept here.

-- name: ListScaleProjects :many
SELECT scale_id, project_id FROM scale_projects WHERE scale_id = ANY(sqlc.arg(scale_ids)::bigint[]);

-- name: UpsertScaleProject :exec
-- The first project seen for a scale is kept; a later sighting only
-- refreshes last_seen_at.
INSERT INTO scale_projects (scale_id, project_id, first_seen_at, last_seen_at)
VALUES (sqlc.arg(scale_id), sqlc.arg(project_id), now(), now())
ON CONFLICT (scale_id) DO UPDATE SET last_seen_at = now();

-- name: BackfillEvaluationProjects :execrows
-- A newly learned pair fills the project of every evaluation of that scale
-- still without one — whoever's it is. No event comes out of it.
UPDATE evaluations
SET project_id = sqlc.arg(project_id)::bigint
WHERE scale_id = sqlc.arg(scale_id)::bigint
  AND project_id IS NULL;

-- name: ClaimScalesHarvest :execrows
-- Asked right before the history read (D): records the attempt and says, by
-- the row count, whether to read now — not once a read has succeeded, and
-- not again within retry_seconds of the previous attempt, so a history the
-- intra keeps failing on costs one read a day instead of one per sync
-- (migration 00008). The attempt is recorded whatever comes of the read.
UPDATE sync_states
SET scales_harvest_attempted_at = now()
WHERE user_id = sqlc.arg(user_id)
  AND scales_harvested_at IS NULL
  AND (scales_harvest_attempted_at IS NULL
       OR scales_harvest_attempted_at <= now() - (sqlc.arg(retry_seconds)::int * interval '1 second'));

-- name: MarkScalesHarvested :exec
-- Only a history read that succeeded, in the transaction that wrote its pairs.
UPDATE sync_states SET scales_harvested_at = now() WHERE user_id = sqlc.arg(user_id);
