-- +goose Up

-- 42 projects, fetched lazily (from /v2/me projects_users, else /v2/projects/:id)
-- and kept forever: project names never change in practice.
CREATE TABLE projects (
    id         bigint PRIMARY KEY,                       -- 42 project id
    name       text NOT NULL,
    slug       text NOT NULL,
    synced_at  timestamptz NOT NULL DEFAULT now()
);

-- Mirror of 42 "scale teams" (one booked evaluation). Global, not per user:
-- the same row serves every app user taking part in it. Rows are never
-- updated by users, only by the sync.
CREATE TABLE evaluations (
    id                bigint PRIMARY KEY,                -- 42 scale_team id
    team_id           bigint NOT NULL,                   -- 42 team id (team attributes are folded in, see docs)
    team_name         text,
    project_id        bigint REFERENCES projects (id),   -- NULL until the project has been looked up
    scale_id          bigint,
    begin_at          timestamptz NOT NULL,
    duration_seconds  integer NOT NULL CHECK (duration_seconds > 0),   -- scale.duration
    end_at            timestamptz NOT NULL,              -- begin_at + duration_seconds, computed by the sync
    filled_at         timestamptz,                       -- evaluator submitted the form => completed
    final_mark        integer,
    flag_name         text,                              -- e.g. 'Ok', 'Outstanding project', 'Empty work'
    intra_created_at  timestamptz,
    intra_updated_at  timestamptz,
    first_seen_at     timestamptz NOT NULL DEFAULT now(),
    last_seen_at      timestamptz NOT NULL DEFAULT now(),
    cancelled_at      timestamptz,                       -- vanished from a participant's successful sync while still upcoming
    raw               jsonb,                             -- last raw API object (debugging, forward compatibility)
    CONSTRAINT evaluations_time_chk CHECK (end_at > begin_at)
);
CREATE INDEX evaluations_begin_at_idx ON evaluations (begin_at) WHERE cancelled_at IS NULL;
CREATE INDEX evaluations_team_id_idx ON evaluations (team_id);

-- Who takes part in an evaluation. Exactly one corrector; the corrected side is
-- the whole team. A missing corrector row means the API returned "invisible".
CREATE TABLE evaluation_participants (
    evaluation_id  bigint NOT NULL REFERENCES evaluations (id) ON DELETE CASCADE,
    intra_user_id  bigint NOT NULL REFERENCES intra_users (id),
    role           text NOT NULL CHECK (role IN ('corrector', 'corrected')),
    PRIMARY KEY (evaluation_id, intra_user_id)
);
CREATE INDEX evaluation_participants_user_idx ON evaluation_participants (intra_user_id, evaluation_id);
CREATE UNIQUE INDEX evaluation_participants_one_corrector_uq
    ON evaluation_participants (evaluation_id) WHERE role = 'corrector';

-- Mirror of the user's own 42 slots, one row per chunk exactly as /v2/me/slots
-- returns them (the intra splits an opened range into 15-minute chunks).
-- Read-only mirror: opening/closing slots still happens on the intra.
CREATE TABLE slots (
    id             bigint PRIMARY KEY,                   -- 42 slot id
    user_id        bigint NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    begin_at       timestamptz NOT NULL,
    end_at         timestamptz NOT NULL,
    booking        text NOT NULL CHECK (booking IN ('free', 'booked', 'invisible')),   -- scale_team: null / object / "invisible"
    evaluation_id  bigint REFERENCES evaluations (id),   -- set when booking = 'booked' and the evaluation row exists
    first_seen_at  timestamptz NOT NULL DEFAULT now(),
    last_seen_at   timestamptz NOT NULL DEFAULT now(),
    deleted_at     timestamptz,                          -- no longer returned by 42 (closed by the user)
    CONSTRAINT slots_time_chk CHECK (end_at > begin_at),
    CONSTRAINT slots_booking_chk CHECK (booking <> 'free' OR evaluation_id IS NULL)
);
CREATE INDEX slots_user_begin_idx ON slots (user_id, begin_at) WHERE deleted_at IS NULL;
CREATE INDEX slots_evaluation_idx ON slots (evaluation_id) WHERE evaluation_id IS NOT NULL;

-- Contiguous runs of free chunks: the availability windows a user sees on the
-- intra ("open 14:00-16:00"). A booked chunk splits a run; the booked part is
-- shown as an evaluation instead.
CREATE VIEW open_slot_windows AS
WITH ordered AS (
    SELECT user_id, begin_at, end_at,
           CASE WHEN begin_at = lag(end_at) OVER (PARTITION BY user_id ORDER BY begin_at)
                THEN 0 ELSE 1 END AS starts_run
    FROM slots
    WHERE booking = 'free' AND deleted_at IS NULL
), runs AS (
    SELECT user_id, begin_at, end_at,
           sum(starts_run) OVER (PARTITION BY user_id ORDER BY begin_at ROWS UNBOUNDED PRECEDING) AS run_no
    FROM ordered
)
SELECT user_id,
       run_no,
       min(begin_at) AS begin_at,
       max(end_at)   AS end_at,
       count(*)      AS chunk_count
FROM runs
GROUP BY user_id, run_no;

-- Evaluations from an app user's point of view, with the user's role.
CREATE VIEW user_evaluations AS
SELECT u.id AS user_id, p.role, e.*
FROM users u
JOIN evaluation_participants p ON p.intra_user_id = u.id
JOIN evaluations e ON e.id = p.evaluation_id;

-- +goose Down
DROP VIEW IF EXISTS user_evaluations;
DROP VIEW IF EXISTS open_slot_windows;
DROP TABLE IF EXISTS slots;
DROP TABLE IF EXISTS evaluation_participants;
DROP TABLE IF EXISTS evaluations;
DROP TABLE IF EXISTS projects;
