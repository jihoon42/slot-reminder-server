-- Queries used by the 42 sync worker. One sync = one user, two API calls
-- (/v2/users/{id}/scale_teams and /v2/me/slots, both with range[begin_at])
-- and the upserts below.

-- name: ClaimDueSyncs :many
-- Leases up to $1 users whose sync is due. Safe with several workers
-- (FOR UPDATE SKIP LOCKED); an expired lease is claimable again.
WITH due AS (
    SELECT user_id
    FROM sync_states
    WHERE paused_reason IS NULL
      AND next_sync_at <= now()
      AND (lease_until IS NULL OR lease_until < now())
    ORDER BY next_sync_at
    LIMIT $1::int
    FOR UPDATE SKIP LOCKED
)
UPDATE sync_states s
SET lease_until = now() + ($2::int * interval '1 second'),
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
    next_sync_at = now() + ($2::int * interval '1 second')
WHERE user_id = $1::bigint;

-- name: FinishSyncFailed :exec
UPDATE sync_states
SET lease_until = NULL,
    last_error = $2::text,
    consecutive_failures = consecutive_failures + 1,
    next_sync_at = now() + ($3::int * interval '1 second'),
    paused_reason = CASE WHEN $4::boolean THEN 'token_invalid' ELSE paused_reason END
WHERE user_id = $1::bigint;

-- name: UpsertIntraUser :exec
INSERT INTO intra_users (id, login, display_name, image_url, campus_id, synced_at)
VALUES ($1::bigint, $2::text, $3::text, $4::text, $5::int, now())
ON CONFLICT (id) DO UPDATE
SET login = EXCLUDED.login,
    display_name = EXCLUDED.display_name,
    image_url = EXCLUDED.image_url,
    campus_id = COALESCE(EXCLUDED.campus_id, intra_users.campus_id),
    synced_at = now();

-- name: UpsertProject :exec
INSERT INTO projects (id, name, slug, synced_at)
VALUES ($1::bigint, $2::text, $3::text, now())
ON CONFLICT (id) DO UPDATE
SET name = EXCLUDED.name, slug = EXCLUDED.slug, synced_at = now();

-- name: UpsertEvaluation :one
-- Returns the previously stored begin_at (NULL => the row is new), so the
-- caller can emit eval_created / eval_rescheduled notifications. The scalar
-- subquery runs on the statement's snapshot, i.e. it sees the pre-upsert row.
INSERT INTO evaluations (id, team_id, team_name, project_id, scale_id, begin_at, duration_seconds, end_at,
                         filled_at, final_mark, flag_name, intra_created_at, intra_updated_at,
                         first_seen_at, last_seen_at, cancelled_at, raw)
VALUES ($1::bigint, $2::bigint, $3::text, $4::bigint, $5::bigint, $6::timestamptz, $7::int,
        $6::timestamptz + ($7::int * interval '1 second'),
        $8::timestamptz, $9::int, $10::text, $11::timestamptz, $12::timestamptz,
        now(), now(), NULL, $13::jsonb)
ON CONFLICT (id) DO UPDATE
SET team_name = EXCLUDED.team_name,
    project_id = COALESCE(EXCLUDED.project_id, evaluations.project_id),
    scale_id = EXCLUDED.scale_id,
    begin_at = EXCLUDED.begin_at,
    duration_seconds = EXCLUDED.duration_seconds,
    end_at = EXCLUDED.end_at,
    filled_at = EXCLUDED.filled_at,
    final_mark = EXCLUDED.final_mark,
    flag_name = EXCLUDED.flag_name,
    intra_updated_at = EXCLUDED.intra_updated_at,
    last_seen_at = now(),
    cancelled_at = NULL,                       -- it is back => not cancelled after all
    raw = EXCLUDED.raw
RETURNING (SELECT e0.begin_at FROM evaluations e0 WHERE e0.id = $1::bigint)::timestamptz AS previous_begin_at;

-- The participant list is rewritten wholesale (2-4 rows) in the same
-- transaction as UpsertEvaluation: delete, then insert. That sidesteps the
-- ordering problem a role swap would cause under the one-corrector index.

-- name: DeleteEvaluationParticipants :exec
DELETE FROM evaluation_participants WHERE evaluation_id = $1::bigint;

-- name: InsertEvaluationParticipants :exec
-- $2 and $3 are parallel arrays (intra user ids, roles).
INSERT INTO evaluation_participants (evaluation_id, intra_user_id, role)
SELECT $1::bigint, unnest($2::bigint[]), unnest($3::text[]);

-- name: CancelVanishedEvaluations :many
-- After a successful sync for the user: upcoming evaluations they take part in
-- that the API no longer returned are considered cancelled. $2 = sync start
-- time (+ a small margin) so evaluations that began during the sync are spared.
UPDATE evaluations e
SET cancelled_at = now()
FROM evaluation_participants p
WHERE p.evaluation_id = e.id
  AND p.intra_user_id = $1::bigint
  AND e.cancelled_at IS NULL
  AND e.begin_at > $2::timestamptz
  AND e.id <> ALL ($3::bigint[])
RETURNING e.id, p.role, e.begin_at;

-- name: UpsertSlot :exec
INSERT INTO slots (id, user_id, begin_at, end_at, booking, evaluation_id, first_seen_at, last_seen_at, deleted_at)
VALUES ($1::bigint, $2::bigint, $3::timestamptz, $4::timestamptz, $5::text, $6::bigint, now(), now(), NULL)
ON CONFLICT (id) DO UPDATE
SET begin_at = EXCLUDED.begin_at,
    end_at = EXCLUDED.end_at,
    booking = EXCLUDED.booking,
    evaluation_id = EXCLUDED.evaluation_id,
    last_seen_at = now(),
    deleted_at = NULL;

-- name: MarkVanishedSlots :exec
-- Chunks inside the synced window [$2, $3) that the API no longer returned.
UPDATE slots
SET deleted_at = now()
WHERE user_id = $1::bigint
  AND deleted_at IS NULL
  AND begin_at >= $2::timestamptz
  AND begin_at <  $3::timestamptz
  AND id <> ALL ($4::bigint[]);
