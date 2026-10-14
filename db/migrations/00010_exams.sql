-- +goose Up

-- Mirror of the intra's exam sessions the users are registered for
-- (data-model.md §3.2). Global like evaluations: one row per 42 exam id,
-- shared by every registered app user. Only what the app shows is kept:
-- when and where it is, its name and campus. The IP range, the capacity,
-- the subscriber count, the cursus and the projects are dropped at the
-- client boundary. Rows go seven days after the exam ends (cleanup).
CREATE TABLE exams (
    id             bigint PRIMARY KEY,                  -- 42 exam id
    name           text NOT NULL,
    begin_at       timestamptz NOT NULL,
    end_at         timestamptz NOT NULL,
    location       text,                                -- "cluster3"; NULL when the intra gives none
    campus_id      integer,                             -- campus.id; NULL when absent
    first_seen_at  timestamptz NOT NULL DEFAULT now(),
    last_seen_at   timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT exams_time_chk CHECK (end_at > begin_at)
);
CREATE INDEX exams_end_at_idx ON exams (end_at);

-- Who is registered for which exam, as /v2/users/:id/exams lists it for
-- the user (the application token's view, probe 2026-10-14). A
-- registration the next read no longer returns was withdrawn: the row is
-- deleted and the pending notifications about it are cancelled.
CREATE TABLE exam_registrations (
    user_id        bigint NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    exam_id        bigint NOT NULL REFERENCES exams (id) ON DELETE CASCADE,
    first_seen_at  timestamptz NOT NULL DEFAULT now(),
    last_seen_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, exam_id)
);
CREATE INDEX exam_registrations_exam_idx ON exam_registrations (exam_id);

ALTER TABLE sync_states
    ADD COLUMN exams_attempted_at timestamptz,   -- the exams were last read, whatever came of it (the refresh gate, data-model.md §5 step F)
    ADD COLUMN exams_synced_at    timestamptz;   -- a read that succeeded (the API's as_of)

-- Three notification kinds about exams. They are planned only for accounts
-- with a device on app 1.1.0 or later: the 1.0 app decodes the history with
-- a closed enum and would fail on a kind it does not know.
ALTER TABLE notifications DROP CONSTRAINT notifications_kind_check;
ALTER TABLE notifications ADD CONSTRAINT notifications_kind_check CHECK (kind IN (
    'eval_created', 'eval_cancelled', 'eval_rescheduled', 'eval_reminder',
    'slot_reminder', 'conflict', 'daily_digest', 'intra_token_invalid',
    'exam_reminder', 'exam_conflict', 'exam_slot_open'));

-- +goose Down
DELETE FROM notifications WHERE kind IN ('exam_reminder', 'exam_conflict', 'exam_slot_open');
ALTER TABLE notifications DROP CONSTRAINT notifications_kind_check;
ALTER TABLE notifications ADD CONSTRAINT notifications_kind_check CHECK (kind IN (
    'eval_created', 'eval_cancelled', 'eval_rescheduled', 'eval_reminder',
    'slot_reminder', 'conflict', 'daily_digest', 'intra_token_invalid'));
ALTER TABLE sync_states
    DROP COLUMN exams_synced_at,
    DROP COLUMN exams_attempted_at;
DROP TABLE exam_registrations;
DROP TABLE exams;
