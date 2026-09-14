-- +goose Up

-- Per-user notification preferences. Created together with the user, so
-- queries can INNER JOIN it. Lead times are minutes before the event.
CREATE TABLE notification_settings (
    user_id                   bigint PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    eval_reminder_leads       integer[] NOT NULL DEFAULT '{1440,60,15}',   -- before an evaluation begins
    slot_reminder_leads       integer[] NOT NULL DEFAULT '{30}',           -- before an open (unbooked) slot window begins
    notify_eval_created       boolean NOT NULL DEFAULT true,               -- someone booked me / I booked someone
    notify_eval_cancelled     boolean NOT NULL DEFAULT true,
    notify_conflict           boolean NOT NULL DEFAULT true,               -- evaluation or slot overlaps a class/event
    daily_digest_minute       smallint CHECK (daily_digest_minute BETWEEN 0 AND 1439),        -- local time; NULL = off
    quiet_hours_start_minute  smallint CHECK (quiet_hours_start_minute BETWEEN 0 AND 1439),   -- local time; may wrap past midnight
    quiet_hours_end_minute    smallint CHECK (quiet_hours_end_minute BETWEEN 0 AND 1439),
    updated_at                timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT notification_settings_leads_chk
        CHECK (0 < ALL (eval_reminder_leads) AND 0 < ALL (slot_reminder_leads)),
    CONSTRAINT notification_settings_quiet_chk
        CHECK ((quiet_hours_start_minute IS NULL) = (quiet_hours_end_minute IS NULL))
);
CREATE TRIGGER notification_settings_set_updated_at
    BEFORE UPDATE ON notification_settings FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Outbox + history. A row is one message to one user; dedupe_key makes every
-- (user, event, occasion) at most one row, however many syncs observe it.
CREATE TABLE notifications (
    id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id        bigint NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    kind           text NOT NULL CHECK (kind IN (
                       'eval_created', 'eval_cancelled', 'eval_rescheduled', 'eval_reminder',
                       'slot_reminder', 'conflict', 'daily_digest', 'intra_token_invalid')),
    dedupe_key     text NOT NULL UNIQUE,                  -- format per kind, see docs/data-model.md
    evaluation_id  bigint REFERENCES evaluations (id),
    scheduled_for  timestamptz NOT NULL,                  -- earliest send time
    title          text NOT NULL,                         -- rendered in users.locale at creation
    body           text NOT NULL,
    data           jsonb NOT NULL DEFAULT '{}'::jsonb,    -- deep-link payload handed to the apps
    status         text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'sent', 'failed', 'cancelled')),
    attempts       integer NOT NULL DEFAULT 0,
    last_error     text,
    sent_at        timestamptz,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX notifications_due_idx ON notifications (scheduled_for) WHERE status = 'pending';
CREATE INDEX notifications_user_idx ON notifications (user_id, created_at DESC);
CREATE INDEX notifications_evaluation_idx ON notifications (evaluation_id) WHERE evaluation_id IS NOT NULL;
CREATE TRIGGER notifications_set_updated_at
    BEFORE UPDATE ON notifications FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- One row per push attempt per device, so a rejected token can be invalidated
-- and delivery problems can be traced.
CREATE TABLE notification_deliveries (
    id                   bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    notification_id      bigint NOT NULL REFERENCES notifications (id) ON DELETE CASCADE,
    device_id            bigint NOT NULL REFERENCES devices (id) ON DELETE CASCADE,
    provider             text NOT NULL CHECK (provider IN ('apns', 'fcm')),
    status               text NOT NULL CHECK (status IN ('sent', 'failed')),
    provider_message_id  text,
    error                text,
    attempted_at         timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX notification_deliveries_notification_idx ON notification_deliveries (notification_id);

-- Scheduling state of the 42 sync, one row per non-demo user. The worker
-- picks due rows (next_sync_at <= now) under the shared API rate budget.
CREATE TABLE sync_states (
    user_id               bigint PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    next_sync_at          timestamptz NOT NULL DEFAULT now(),
    lease_until           timestamptz,                    -- held by the worker currently syncing this user
    last_started_at       timestamptz,
    last_success_at       timestamptz,
    last_error            text,
    consecutive_failures  integer NOT NULL DEFAULT 0,
    paused_reason         text CHECK (paused_reason IN ('token_invalid')),
    updated_at            timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX sync_states_due_idx ON sync_states (next_sync_at) WHERE paused_reason IS NULL;
CREATE TRIGGER sync_states_set_updated_at
    BEFORE UPDATE ON sync_states FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Secret-URL ICS feeds for external calendar apps. The URL carries a random
-- token; only its SHA-256 is stored. Rotation = revoke + create.
CREATE TABLE calendar_feeds (
    id                   bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id              bigint NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    token_hash           bytea NOT NULL UNIQUE,
    include_evaluations  boolean NOT NULL DEFAULT true,
    include_slots        boolean NOT NULL DEFAULT true,
    include_timetable    boolean NOT NULL DEFAULT false,
    include_personal     boolean NOT NULL DEFAULT false,
    created_at           timestamptz NOT NULL DEFAULT now(),
    last_fetched_at      timestamptz,
    revoked_at           timestamptz
);
CREATE INDEX calendar_feeds_user_idx ON calendar_feeds (user_id);

-- +goose Down
DROP TABLE IF EXISTS calendar_feeds;
DROP TABLE IF EXISTS sync_states;
DROP TABLE IF EXISTS notification_deliveries;
DROP TABLE IF EXISTS notifications;
DROP TABLE IF EXISTS notification_settings;
