-- The logtime mirror (data-model.md §5 step E): the sync writes the daily
-- totals of the current campus month, the API reads a month of them.

-- name: ClaimLogtimeRead :execrows
-- Asked right before the locations read (E): records the attempt and says,
-- by the row count, whether to read now — not again within refresh_seconds
-- of the previous attempt, whatever came of it. One read an hour in the
-- background, one per quarter hour after the app asked for a sync.
UPDATE sync_states
SET logtime_attempted_at = now()
WHERE user_id = sqlc.arg(user_id)
  AND (logtime_attempted_at IS NULL
       OR logtime_attempted_at <= now() - (sqlc.arg(refresh_seconds)::int * interval '1 second'));

-- name: MarkLogtimeSynced :exec
-- Only a read that succeeded, in the transaction that wrote its days. as_of
-- is the instant the totals count up to (the session still open was cut
-- there), which the API hands to the app.
UPDATE sync_states SET logtime_synced_at = sqlc.arg(as_of)::timestamptz WHERE user_id = sqlc.arg(user_id);

-- name: GetUserCampusZone :one
-- The zone the user's days are cut in: the campus's when known, else the
-- user's own. campus_known tells a missing campuses row (the sync then asks
-- /v2/me once) from a campus the intra gave no zone for. The login is what
-- the pilot list (LOGTIME_PILOT_LOGINS) is matched against.
SELECT iu.login, u.timezone AS user_timezone, iu.campus_id,
       (c.id IS NOT NULL)::boolean AS campus_known, c.time_zone AS campus_time_zone
FROM users u
JOIN intra_users iu ON iu.id = u.id
LEFT JOIN campuses c ON c.id = iu.campus_id
WHERE u.id = sqlc.arg(user_id);

-- name: DeleteLogtimeDays :execrows
-- The days one read covers are rewritten wholesale: a day that lost every
-- session must not keep an old total.
DELETE FROM logtime_days
WHERE user_id = sqlc.arg(user_id)
  AND day >= sqlc.arg(from_day)::date
  AND day <= sqlc.arg(to_day)::date;

-- name: InsertLogtimeDays :exec
-- days and seconds are parallel arrays.
INSERT INTO logtime_days (user_id, day, seconds)
SELECT sqlc.arg(user_id)::bigint, unnest(sqlc.arg(days)::date[]), unnest(sqlc.arg(seconds)::int[])
ON CONFLICT (user_id, day) DO UPDATE SET seconds = EXCLUDED.seconds;

-- name: ListLogtimeDays :many
-- One month for the API: [from_day, to_day), days with a total only.
SELECT day, seconds
FROM logtime_days
WHERE user_id = sqlc.arg(user_id)
  AND day >= sqlc.arg(from_day)::date
  AND day <  sqlc.arg(to_day)::date
ORDER BY day;
