-- +goose Up

-- 42 campuses the server has seen through /v2/me (login) or, for accounts
-- that predate this table, through the sync's own /v2/me read. The campus
-- time zone is what the logtime mirror cuts days in: the intra's logtime
-- calendar counts a day in the campus zone, and users.timezone is the
-- user's to change (data-model.md §5 step E). time_zone is NULL when the
-- intra gave none; the sync then falls back to users.timezone.
CREATE TABLE campuses (
    id         integer PRIMARY KEY,                     -- 42 campus id
    name       text NOT NULL,
    time_zone  text,                                    -- IANA zone name, e.g. Asia/Seoul
    language   text,                                    -- language.identifier, e.g. ko
    synced_at  timestamptz NOT NULL DEFAULT now()
);

-- Per-user daily logtime totals, the home tab's "study time this month":
-- the sessions of /v2/users/:id/locations split at campus midnight and
-- summed. Nothing else of a session is kept, on purpose (privacy policy
-- §1): not the host (the seat), not when each session began or ended.
CREATE TABLE logtime_days (
    user_id  bigint NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    day      date NOT NULL,                             -- calendar day in the campus time zone
    seconds  integer NOT NULL CHECK (seconds >= 0),
    PRIMARY KEY (user_id, day)
);

ALTER TABLE sync_states
    ADD COLUMN sync_requested_at    timestamptz,  -- the app last asked for a sync (POST /me/sync): a sync after that may refresh the logtime sooner
    ADD COLUMN logtime_attempted_at timestamptz,  -- the locations were last read, whatever came of it (the refresh gate)
    ADD COLUMN logtime_synced_at    timestamptz;  -- the instant the stored totals count up to (a read that succeeded; the API's as_of)

-- +goose Down
ALTER TABLE sync_states
    DROP COLUMN logtime_synced_at,
    DROP COLUMN logtime_attempted_at,
    DROP COLUMN sync_requested_at;
DROP TABLE logtime_days;
DROP TABLE campuses;
