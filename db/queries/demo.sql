-- The App Store review account (architecture.md §5.7). Everything the seed
-- writes for it has a negative id; the deletes below are guarded by that so
-- a bug can never reach a real user's rows.

-- name: EnsureDemoUser :exec
-- users_demo_id_chk makes EnsureUser unusable here (is_demo must be true).
-- Re-running the seed puts the preferences back to what the reviewers were
-- told to expect.
INSERT INTO users (id, is_demo, timezone, locale, last_login_at)
VALUES (sqlc.arg(id), true, sqlc.arg(timezone), sqlc.arg(locale), now())
ON CONFLICT (id) DO UPDATE
SET timezone = EXCLUDED.timezone, locale = EXCLUDED.locale;

-- name: DeleteDemoTimetables :exec
DELETE FROM timetables WHERE user_id = sqlc.arg(user_id) AND user_id < 0;

-- name: DeleteDemoPersonalEvents :exec
DELETE FROM personal_events WHERE user_id = sqlc.arg(user_id) AND user_id < 0;

-- name: DeleteDemoSlots :exec
DELETE FROM slots WHERE user_id = sqlc.arg(user_id) AND user_id < 0;

-- name: DeleteDemoNotifications :exec
DELETE FROM notifications WHERE user_id = sqlc.arg(user_id) AND user_id < 0;

-- name: DeleteDemoLogtimeDays :exec
DELETE FROM logtime_days WHERE user_id = sqlc.arg(user_id) AND user_id < 0;

-- name: DeleteDemoEvaluations :exec
-- Synthetic evaluations only (participants cascade); slots pointing at them
-- are deleted first by the seed.
DELETE FROM evaluations WHERE id < 0;

-- name: CancelDemoEvaluation :exec
-- UpsertEvaluation always clears cancelled_at (a row that is back is not
-- cancelled), so the seed's cancelled example is stamped afterwards.
UPDATE evaluations SET cancelled_at = now() WHERE id = sqlc.arg(id) AND id < 0;

-- name: DeleteDemoExams :exec
-- Synthetic exams only (registrations cascade).
DELETE FROM exams WHERE id < 0;
