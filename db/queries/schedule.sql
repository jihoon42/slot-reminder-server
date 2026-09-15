-- Timetables (weekly sets), their items (courses / shifts) and cells, and
-- one-off personal events. Every statement carries the owning user, either
-- directly or through the timetable it belongs to, so a handler cannot
-- reach another user's rows by guessing ids.

-- ---------------------------------------------------------------- timetables

-- name: ListTimetables :many
SELECT * FROM timetables
WHERE user_id = sqlc.arg(user_id)
ORDER BY valid_from, id;

-- name: GetTimetable :one
SELECT * FROM timetables
WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id);

-- name: CreateTimetable :one
INSERT INTO timetables (user_id, name, valid_from, valid_to)
VALUES (sqlc.arg(user_id), sqlc.arg(name), sqlc.arg(valid_from), sqlc.arg(valid_to))
RETURNING *;

-- name: UpdateTimetable :one
UPDATE timetables
SET name = sqlc.arg(name), valid_from = sqlc.arg(valid_from), valid_to = sqlc.arg(valid_to)
WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id)
RETURNING *;

-- name: DeleteTimetable :execrows
DELETE FROM timetables
WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id);

-- ---------------------------------------------------------------- items

-- name: ListTimetableItems :many
-- Every item of every timetable the user owns; the handler groups them.
SELECT ti.*
FROM timetable_items ti
JOIN timetables t ON t.id = ti.timetable_id
WHERE t.user_id = sqlc.arg(user_id)
ORDER BY ti.timetable_id, ti.id;

-- name: ListTimetableCells :many
SELECT tit.*
FROM timetable_item_times tit
JOIN timetables t ON t.id = tit.timetable_id
WHERE t.user_id = sqlc.arg(user_id)
ORDER BY tit.item_id, tit.weekday, tit.start_minute;

-- name: GetTimetableItem :one
SELECT ti.*
FROM timetable_items ti
JOIN timetables t ON t.id = ti.timetable_id
WHERE ti.id = sqlc.arg(id) AND ti.timetable_id = sqlc.arg(timetable_id) AND t.user_id = sqlc.arg(user_id);

-- name: CreateTimetableItem :one
-- The caller has checked that the timetable belongs to the user.
INSERT INTO timetable_items (timetable_id, title, color, location, memo)
VALUES (sqlc.arg(timetable_id), sqlc.arg(title), sqlc.narg(color), sqlc.narg(location), sqlc.narg(memo))
RETURNING *;

-- name: UpdateTimetableItem :one
UPDATE timetable_items ti
SET title = sqlc.arg(title), color = sqlc.narg(color), location = sqlc.narg(location), memo = sqlc.narg(memo)
FROM timetables t
WHERE t.id = ti.timetable_id
  AND ti.id = sqlc.arg(id) AND ti.timetable_id = sqlc.arg(timetable_id) AND t.user_id = sqlc.arg(user_id)
RETURNING ti.*;

-- name: DeleteTimetableItem :execrows
DELETE FROM timetable_items ti
USING timetables t
WHERE t.id = ti.timetable_id
  AND ti.id = sqlc.arg(id) AND ti.timetable_id = sqlc.arg(timetable_id) AND t.user_id = sqlc.arg(user_id);

-- name: DeleteItemCells :exec
DELETE FROM timetable_item_times WHERE item_id = sqlc.arg(item_id);

-- name: InsertItemCell :one
-- Fails with SQLSTATE 23P01 (exclusion_violation) when the cell overlaps
-- another cell of the same timetable; the API turns that into 409 overlap.
INSERT INTO timetable_item_times (item_id, timetable_id, weekday, start_minute, end_minute, location)
VALUES (sqlc.arg(item_id), sqlc.arg(timetable_id), sqlc.arg(weekday), sqlc.arg(start_minute), sqlc.arg(end_minute), sqlc.narg(location))
RETURNING *;

-- name: ListItemCells :many
SELECT * FROM timetable_item_times
WHERE item_id = sqlc.arg(item_id)
ORDER BY weekday, start_minute;

-- ---------------------------------------------------------------- events

-- name: GetPersonalEvent :one
SELECT * FROM personal_events
WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id);

-- name: CreatePersonalEvent :one
INSERT INTO personal_events (user_id, title, starts_at, ends_at, all_day, location, memo, color)
VALUES (sqlc.arg(user_id), sqlc.arg(title), sqlc.arg(starts_at), sqlc.arg(ends_at), sqlc.arg(all_day),
        sqlc.narg(location), sqlc.narg(memo), sqlc.narg(color))
RETURNING *;

-- name: UpdatePersonalEvent :one
UPDATE personal_events
SET title = sqlc.arg(title), starts_at = sqlc.arg(starts_at), ends_at = sqlc.arg(ends_at), all_day = sqlc.arg(all_day),
    location = sqlc.narg(location), memo = sqlc.narg(memo), color = sqlc.narg(color)
WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id)
RETURNING *;

-- name: DeletePersonalEvent :execrows
DELETE FROM personal_events
WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id);
