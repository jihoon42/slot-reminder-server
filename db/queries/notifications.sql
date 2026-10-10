-- name: EnqueueNotification :one
-- At most one row per dedupe_key. A row that was cancelled (its evaluation
-- vanished, then came back with the same time) is revived instead of being
-- lost; any other existing row is left alone and no id comes back (ErrNoRows).
INSERT INTO notifications (user_id, kind, dedupe_key, evaluation_id, scheduled_for, title, body, data)
VALUES (sqlc.arg(user_id), sqlc.arg(kind), sqlc.arg(dedupe_key), sqlc.narg(evaluation_id), sqlc.arg(scheduled_for),
        sqlc.arg(title), sqlc.arg(body), sqlc.narg(data))
ON CONFLICT (dedupe_key) DO UPDATE
SET status = 'pending', scheduled_for = EXCLUDED.scheduled_for, title = EXCLUDED.title, body = EXCLUDED.body,
    data = EXCLUDED.data, attempts = 0, last_error = NULL
WHERE notifications.status = 'cancelled'
RETURNING id;

-- name: CancelPendingForEvaluation :exec
-- When an evaluation is cancelled or moved, its unsent reminders go with it.
UPDATE notifications
SET status = 'cancelled'
WHERE evaluation_id = sqlc.arg(evaluation_id)::bigint
  AND status = 'pending'
  AND kind IN ('eval_reminder', 'conflict');

-- name: ListDueNotifications :many
-- Single dispatcher: no lease column; run one dispatcher process.
SELECT n.id, n.user_id, n.kind, n.dedupe_key, n.evaluation_id, n.scheduled_for, n.title, n.body, n.data, n.attempts
FROM notifications n
WHERE n.status = 'pending'
  AND n.scheduled_for <= now()
ORDER BY n.scheduled_for
LIMIT sqlc.arg(max_rows)::int;

-- name: GetNotificationSettings :one
SELECT * FROM notification_settings WHERE user_id = sqlc.arg(user_id);

-- name: UpdateNotificationSettings :one
-- Full replacement (PUT /me/settings).
UPDATE notification_settings
SET eval_reminder_leads      = sqlc.arg(eval_reminder_leads)::int[],
    slot_reminder_leads      = sqlc.arg(slot_reminder_leads)::int[],
    notify_eval_created      = sqlc.arg(notify_eval_created),
    notify_eval_cancelled    = sqlc.arg(notify_eval_cancelled),
    notify_conflict          = sqlc.arg(notify_conflict),
    daily_digest_minute      = sqlc.narg(daily_digest_minute)::smallint,
    quiet_hours_start_minute = sqlc.narg(quiet_hours_start_minute)::smallint,
    quiet_hours_end_minute   = sqlc.narg(quiet_hours_end_minute)::smallint
WHERE user_id = sqlc.arg(user_id)
RETURNING *;

-- name: ReleasePushToken :exec
-- A push token belongs to one install; if another install still holds it
-- (reinstall that kept the token), take it away before the upsert below.
UPDATE devices
SET push_token = NULL
WHERE platform = sqlc.arg(platform)
  AND push_token = sqlc.arg(push_token)::text
  AND install_id <> sqlc.arg(install_id);

-- name: UpsertDevice :one
-- PUT /me/devices/{installId}: idempotent registration. A changed token
-- clears an earlier invalidation; the install follows whoever is logged in.
INSERT INTO devices (user_id, install_id, platform, push_token, push_env, push_enabled, app_version, os_version, timezone)
VALUES (sqlc.arg(user_id), sqlc.arg(install_id), sqlc.arg(platform), sqlc.narg(push_token), sqlc.narg(push_env),
        sqlc.arg(push_enabled), sqlc.narg(app_version), sqlc.narg(os_version), sqlc.narg(timezone))
ON CONFLICT (install_id) DO UPDATE
SET user_id        = EXCLUDED.user_id,
    platform       = EXCLUDED.platform,
    push_token     = EXCLUDED.push_token,
    push_env       = EXCLUDED.push_env,
    push_enabled   = EXCLUDED.push_enabled,
    app_version    = EXCLUDED.app_version,
    os_version     = EXCLUDED.os_version,
    timezone       = EXCLUDED.timezone,
    last_seen_at   = now(),
    invalidated_at = CASE WHEN devices.push_token IS DISTINCT FROM EXCLUDED.push_token THEN NULL
                          ELSE devices.invalidated_at END
RETURNING *;

-- name: DeleteDevice :execrows
DELETE FROM devices
WHERE user_id = sqlc.arg(user_id)
  AND install_id = sqlc.arg(install_id);

-- name: ListPushTargets :many
SELECT id, platform, push_token, push_env
FROM devices
WHERE user_id = sqlc.arg(user_id)
  AND push_token IS NOT NULL
  AND push_enabled
  AND invalidated_at IS NULL;

-- name: RecordDelivery :exec
INSERT INTO notification_deliveries (notification_id, device_id, provider, status, provider_message_id, error)
VALUES (sqlc.arg(notification_id), sqlc.arg(device_id), sqlc.arg(provider), sqlc.arg(status),
        sqlc.narg(provider_message_id), sqlc.narg(error));

-- name: MarkNotificationSent :exec
UPDATE notifications
SET status = 'sent', sent_at = now(), attempts = attempts + 1, last_error = NULL
WHERE id = sqlc.arg(id);

-- name: MarkNotificationFailed :exec
-- Retries stay 'pending' with a later scheduled_for; give up after max_attempts.
UPDATE notifications
SET attempts = attempts + 1,
    last_error = sqlc.arg(error)::text,
    status = CASE WHEN attempts + 1 >= sqlc.arg(max_attempts)::int THEN 'failed' ELSE 'pending' END,
    scheduled_for = CASE WHEN attempts + 1 >= sqlc.arg(max_attempts)::int THEN scheduled_for
                         ELSE now() + (sqlc.arg(retry_in_seconds)::int * interval '1 second') END
WHERE id = sqlc.arg(id);

-- name: InvalidateDeviceToken :exec
UPDATE devices SET invalidated_at = now() WHERE id = sqlc.arg(id);

-- name: ListNotificationHistory :many
SELECT id, kind, title, body, data, status, scheduled_for, sent_at, created_at
FROM notifications
WHERE user_id = sqlc.arg(user_id)
ORDER BY created_at DESC
LIMIT sqlc.arg(max_rows)::int OFFSET sqlc.arg(skip)::int;

-- Window rows (data-model.md §6): a slot reminder or a window conflict
-- notice is keyed on the window's begin time. After a sync, the hook cancels
-- the pending ones whose window is no longer open under that time.

-- name: ListPendingWindowNotifications :many
SELECT id, dedupe_key
FROM notifications
WHERE user_id = sqlc.arg(user_id)
  AND status = 'pending'
  AND (kind = 'slot_reminder' OR (kind = 'conflict' AND evaluation_id IS NULL))
ORDER BY id;

-- name: CancelNotifications :execrows
-- Pending rows only: a sent or failed row is history.
UPDATE notifications
SET status = 'cancelled'
WHERE id = ANY(sqlc.arg(ids)::bigint[])
  AND status = 'pending';

-- Send-time rendering (architecture.md §5.4): just before a row goes out,
-- the dispatcher renders it again from the mirror as it is now and keeps
-- the words it sent.

-- name: UpdateNotificationText :exec
UPDATE notifications
SET title = sqlc.arg(title), body = sqlc.arg(body)
WHERE id = sqlc.arg(id);

-- name: GetUserEvaluation :one
-- One evaluation the user takes part in, with what its text is made of
-- (the same pieces ListUserEvaluations gives the planner). No row when the
-- user is no longer a participant.
SELECT ue.id,
       ue.role,
       ue.begin_at,
       ue.end_at,
       ue.cancelled_at,
       p.name AS project_name,
       COALESCE((SELECT iu.login
                   FROM evaluation_participants ep JOIN intra_users iu ON iu.id = ep.intra_user_id
                  WHERE ep.evaluation_id = ue.id AND ep.role = 'corrector'), '')::text AS corrector_login,
       (SELECT array_agg(iu.login ORDER BY iu.login)
          FROM evaluation_participants ep JOIN intra_users iu ON iu.id = ep.intra_user_id
         WHERE ep.evaluation_id = ue.id AND ep.role = 'corrected')::text[]        AS corrected_logins
FROM user_evaluations ue
LEFT JOIN projects p ON p.id = ue.project_id
WHERE ue.user_id = sqlc.arg(user_id)
  AND ue.id = sqlc.arg(evaluation_id);

-- name: GetOpenSlotWindow :one
-- The open window that begins exactly at begin_at, if the user still has one.
SELECT begin_at::timestamptz AS begin_at, end_at::timestamptz AS end_at, chunk_count::int AS chunk_count
FROM open_slot_windows
WHERE user_id = sqlc.arg(user_id)
  AND begin_at = sqlc.arg(begin_at)::timestamptz;
