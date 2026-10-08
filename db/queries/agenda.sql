-- The four sources that make up a user's agenda for a date range.
-- Merge and sort them in Go; each source keeps its own shape.

-- name: ListTimetableOccurrences :many
-- Expands weekly cells into concrete instants for the local dates
-- [from_date, to_date] (inclusive), in the user's own time zone.
SELECT ti.id                                AS item_id,
       t.id                                 AS timetable_id,
       ti.title,
       ti.color,
       COALESCE(tit.location, ti.location)  AS location,
       tit.weekday,
       ((d.day + (tit.start_minute * interval '1 minute')) AT TIME ZONE u.timezone)::timestamptz AS starts_at,
       ((d.day + (tit.end_minute * interval '1 minute'))   AT TIME ZONE u.timezone)::timestamptz AS ends_at
FROM users u
JOIN timetables t             ON t.user_id = u.id
JOIN timetable_items ti       ON ti.timetable_id = t.id
JOIN timetable_item_times tit ON tit.item_id = ti.id
JOIN LATERAL generate_series(GREATEST(t.valid_from, sqlc.arg(from_date)::date)::timestamp,
                             LEAST(t.valid_to, sqlc.arg(to_date)::date)::timestamp,
                             interval '1 day') AS d(day)
     ON extract(isodow FROM d.day) = tit.weekday
WHERE u.id = sqlc.arg(user_id)
ORDER BY starts_at, ti.id;

-- name: ListPersonalEvents :many
SELECT id, title, starts_at, ends_at, all_day, location, memo, color
FROM personal_events
WHERE user_id = sqlc.arg(user_id)
  AND starts_at < sqlc.arg(to_ts)
  AND ends_at   > sqlc.arg(from_ts)
ORDER BY starts_at, id;

-- name: ListUserEvaluations :many
-- Upcoming (or any) evaluations of the user with project name and counterparts.
SELECT ue.id,
       ue.role,
       ue.begin_at,
       ue.end_at,
       ue.duration_seconds,
       -- 0 while the intra hides the team (an upcoming evaluation seen by its
       -- corrector): the API spells it that way until the spec makes team nullable
       COALESCE(ue.team_id, 0)::bigint AS team_id,
       ue.team_name,
       ue.filled_at,
       ue.final_mark,
       ue.flag_name,
       ue.cancelled_at,
       ue.project_id,
       p.name AS project_name,
       p.slug AS project_slug,
       -- '' when the intra hides the corrector (or none is assigned yet)
       COALESCE((SELECT iu.login
                   FROM evaluation_participants ep JOIN intra_users iu ON iu.id = ep.intra_user_id
                  WHERE ep.evaluation_id = ue.id AND ep.role = 'corrector'), '')::text AS corrector_login,
       (SELECT array_agg(iu.login ORDER BY iu.login)
          FROM evaluation_participants ep JOIN intra_users iu ON iu.id = ep.intra_user_id
         WHERE ep.evaluation_id = ue.id AND ep.role = 'corrected')::text[]        AS corrected_logins
FROM user_evaluations ue
LEFT JOIN projects p ON p.id = ue.project_id
WHERE ue.user_id = sqlc.arg(user_id)
  AND ue.begin_at < sqlc.arg(to_ts)
  AND ue.end_at   > sqlc.arg(from_ts)
  AND (sqlc.arg(include_cancelled)::boolean OR ue.cancelled_at IS NULL)
ORDER BY ue.begin_at, ue.id;

-- name: ListOpenSlotWindows :many
SELECT begin_at::timestamptz AS begin_at, end_at::timestamptz AS end_at, chunk_count::int AS chunk_count
FROM open_slot_windows
WHERE user_id = sqlc.arg(user_id)
  AND begin_at < sqlc.arg(to_ts)
  AND end_at   > sqlc.arg(from_ts)
ORDER BY begin_at;
