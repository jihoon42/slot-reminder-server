-- name: EnqueueNotification :one
-- At most one row per dedupe_key; returns NULL id when it already existed.
INSERT INTO notifications (user_id, kind, dedupe_key, evaluation_id, scheduled_for, title, body, data)
VALUES (sqlc.arg(user_id), sqlc.arg(kind), sqlc.arg(dedupe_key), sqlc.narg(evaluation_id), sqlc.arg(scheduled_for),
        sqlc.arg(title), sqlc.arg(body), sqlc.narg(data))
ON CONFLICT (dedupe_key) DO NOTHING
RETURNING id;

-- name: CancelPendingForEvaluation :exec
-- When an evaluation is cancelled or moved, its unsent reminders go with it.
UPDATE notifications
SET status = 'cancelled'
WHERE evaluation_id = sqlc.arg(evaluation_id)
  AND status = 'pending'
  AND kind IN ('eval_reminder', 'conflict');

-- name: ListDueNotifications :many
-- Single dispatcher: no lease column; run one dispatcher process.
SELECT n.id, n.user_id, n.kind, n.title, n.body, n.data, n.attempts
FROM notifications n
WHERE n.status = 'pending'
  AND n.scheduled_for <= now()
ORDER BY n.scheduled_for
LIMIT sqlc.arg(max_rows)::int;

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
