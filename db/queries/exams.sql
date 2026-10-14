-- The exam mirror (data-model.md §5 step F): the sync writes the exam
-- sessions the user is registered for, as /v2/users/:id/exams lists them
-- for the application token; the API reads them back; the notification
-- planner judges its exam rows by them.

-- name: ClaimExamsRead :execrows
-- Asked right before the exams read (F): records the attempt and says, by
-- the row count, whether to read now. Not again within refresh_seconds of
-- the previous attempt, whatever came of it. Once in six hours in the
-- background, once a quarter hour after the app asked for a sync.
UPDATE sync_states
SET exams_attempted_at = now()
WHERE user_id = sqlc.arg(user_id)
  AND (exams_attempted_at IS NULL
       OR exams_attempted_at <= now() - (sqlc.arg(refresh_seconds)::int * interval '1 second'));

-- name: MarkExamsSynced :exec
-- Only a read that succeeded, in the transaction that wrote its rows.
UPDATE sync_states SET exams_synced_at = sqlc.arg(as_of)::timestamptz WHERE user_id = sqlc.arg(user_id);

-- name: UpsertExam :exec
-- The global row: what the intra says now, except that a campus it stopped
-- naming is kept.
INSERT INTO exams (id, name, begin_at, end_at, location, campus_id, first_seen_at, last_seen_at)
VALUES (sqlc.arg(id), sqlc.arg(name), sqlc.arg(begin_at), sqlc.arg(end_at), sqlc.narg(location), sqlc.narg(campus_id), now(), now())
ON CONFLICT (id) DO UPDATE
SET name = EXCLUDED.name,
    begin_at = EXCLUDED.begin_at,
    end_at = EXCLUDED.end_at,
    location = EXCLUDED.location,
    campus_id = COALESCE(EXCLUDED.campus_id, exams.campus_id),
    last_seen_at = now();

-- name: UpsertExamRegistration :exec
INSERT INTO exam_registrations (user_id, exam_id, first_seen_at, last_seen_at)
VALUES (sqlc.arg(user_id), sqlc.arg(exam_id), now(), now())
ON CONFLICT (user_id, exam_id) DO UPDATE SET last_seen_at = now();

-- name: DeleteVanishedExamRegistrations :many
-- After a complete read: the user's registrations for exams beginning
-- inside the read's range [from_ts, to_ts) that the list no longer had
-- were withdrawn. Exams before the range are history, kept as they were.
DELETE FROM exam_registrations r
USING exams e
WHERE r.user_id = sqlc.arg(user_id)
  AND e.id = r.exam_id
  AND e.begin_at >= sqlc.arg(from_ts)
  AND e.begin_at <  sqlc.arg(to_ts)
  AND r.exam_id <> ALL (sqlc.arg(seen_ids)::bigint[])
RETURNING r.exam_id;

-- name: ListUserExams :many
-- The user's registered exams overlapping [from_ts, to_ts), in time order:
-- the API's list and the notification planner's input.
SELECT e.id, e.name, e.begin_at, e.end_at, e.location, e.campus_id
FROM exam_registrations r
JOIN exams e ON e.id = r.exam_id
WHERE r.user_id = sqlc.arg(user_id)
  AND e.begin_at < sqlc.arg(to_ts)
  AND e.end_at   > sqlc.arg(from_ts)
ORDER BY e.begin_at, e.id;

-- name: GetUserExam :one
-- One exam the user is registered for, for the dispatcher's send-time
-- refresh. No row when the registration was withdrawn.
SELECT e.id, e.name, e.begin_at, e.end_at, e.location
FROM exam_registrations r
JOIN exams e ON e.id = r.exam_id
WHERE r.user_id = sqlc.arg(user_id)
  AND e.id = sqlc.arg(exam_id);

-- name: ListPendingExamNotifications :many
-- The exam rows (data-model.md §6) still to be sent. After a sync the hook
-- cancels the ones whose subject is gone: the registration withdrawn, the
-- exam moved, the window closed.
SELECT id, kind, dedupe_key
FROM notifications
WHERE user_id = sqlc.arg(user_id)
  AND status = 'pending'
  AND kind IN ('exam_reminder', 'exam_conflict', 'exam_slot_open')
ORDER BY id;

-- name: ListDeviceAppVersions :many
-- Every install of the user with the app version it last reported, when
-- it was last seen and whether its push token was invalidated. The exam
-- notification kinds are planned only when the recent installs (seen
-- within fourteen days, not invalidated) all run app 1.1.0 or later and
-- there is at least one of them (notify/versions.go: the 1.0 history
-- screen cannot decode them).
SELECT app_version, last_seen_at, invalidated_at FROM devices WHERE user_id = sqlc.arg(user_id) ORDER BY id;
