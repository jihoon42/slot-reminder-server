-- name: EnqueueNotification :one
-- At most one row per dedupe_key; returns NULL id when it already existed.
INSERT INTO notifications (user_id, kind, dedupe_key, evaluation_id, scheduled_for, title, body, data)
VALUES ($1::bigint, $2::text, $3::text, $4::bigint, $5::timestamptz, $6::text, $7::text, $8::jsonb)
ON CONFLICT (dedupe_key) DO NOTHING
RETURNING id;

-- name: CancelPendingForEvaluation :exec
-- When an evaluation is cancelled or moved, its unsent reminders go with it.
UPDATE notifications
SET status = 'cancelled'
WHERE evaluation_id = $1::bigint
  AND status = 'pending'
  AND kind IN ('eval_reminder', 'conflict');

-- name: ListDueNotifications :many
-- Single dispatcher: no lease column; run one dispatcher process.
SELECT n.id, n.user_id, n.kind, n.title, n.body, n.data, n.attempts
FROM notifications n
WHERE n.status = 'pending'
  AND n.scheduled_for <= now()
ORDER BY n.scheduled_for
LIMIT $1::int;

-- name: ListPushTargets :many
SELECT id, platform, push_token, push_env
FROM devices
WHERE user_id = $1::bigint
  AND push_token IS NOT NULL
  AND push_enabled
  AND invalidated_at IS NULL;

-- name: RecordDelivery :exec
INSERT INTO notification_deliveries (notification_id, device_id, provider, status, provider_message_id, error)
VALUES ($1::bigint, $2::bigint, $3::text, $4::text, $5::text, $6::text);

-- name: MarkNotificationSent :exec
UPDATE notifications
SET status = 'sent', sent_at = now(), attempts = attempts + 1, last_error = NULL
WHERE id = $1::bigint;

-- name: MarkNotificationFailed :exec
-- Retries stay 'pending' with a later scheduled_for; give up after $3 attempts.
UPDATE notifications
SET attempts = attempts + 1,
    last_error = $2::text,
    status = CASE WHEN attempts + 1 >= $3::int THEN 'failed' ELSE 'pending' END,
    scheduled_for = CASE WHEN attempts + 1 >= $3::int THEN scheduled_for
                         ELSE now() + ($4::int * interval '1 second') END
WHERE id = $1::bigint;

-- name: InvalidateDeviceToken :exec
UPDATE devices SET invalidated_at = now() WHERE id = $1::bigint;

-- name: ListNotificationHistory :many
SELECT id, kind, title, body, data, status, scheduled_for, sent_at, created_at
FROM notifications
WHERE user_id = $1::bigint
ORDER BY created_at DESC
LIMIT $2::int OFFSET $3::int;
