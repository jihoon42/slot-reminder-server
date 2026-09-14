-- +goose Up

-- A set of weekly recurring blocks with a validity period (Everytime's
-- "semester timetable"). A user may keep several at once, e.g. school and
-- part-time work; all sets whose period covers a date apply on that date.
CREATE TABLE timetables (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id     bigint NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name        text NOT NULL,
    valid_from  date NOT NULL,
    valid_to    date NOT NULL,                            -- inclusive
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT timetables_range_chk CHECK (valid_from <= valid_to)
);
CREATE INDEX timetables_user_idx ON timetables (user_id);
CREATE TRIGGER timetables_set_updated_at
    BEFORE UPDATE ON timetables FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- A course / shift: the thing with a name and a colour. Its weekly occurrences
-- live in timetable_item_times (Everytime: subject -> several day/time cells).
CREATE TABLE timetable_items (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    timetable_id  bigint NOT NULL REFERENCES timetables (id) ON DELETE CASCADE,
    title         text NOT NULL,
    color         text,                                   -- '#RRGGBB'; NULL = client default palette
    location      text,
    memo          text,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    UNIQUE (id, timetable_id)                             -- target of the composite FK below
);
CREATE INDEX timetable_items_timetable_idx ON timetable_items (timetable_id);
CREATE TRIGGER timetable_items_set_updated_at
    BEFORE UPDATE ON timetable_items FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- One weekly cell. Times are minutes after local midnight in users.timezone,
-- so the block stays "Mon 09:00" whatever happens to UTC offsets.
CREATE TABLE timetable_item_times (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    item_id       bigint NOT NULL,
    timetable_id  bigint NOT NULL,                        -- denormalised so the overlap rule can be a constraint
    weekday       smallint NOT NULL CHECK (weekday BETWEEN 1 AND 7),          -- ISO 8601: 1 = Monday ... 7 = Sunday
    start_minute  smallint NOT NULL CHECK (start_minute BETWEEN 0 AND 1439),
    end_minute    smallint NOT NULL CHECK (end_minute BETWEEN 1 AND 1440),
    location      text,                                   -- overrides timetable_items.location
    CONSTRAINT timetable_item_times_order_chk CHECK (start_minute < end_minute),
    CONSTRAINT timetable_item_times_item_fk
        FOREIGN KEY (item_id, timetable_id) REFERENCES timetable_items (id, timetable_id) ON DELETE CASCADE,
    -- Everytime rule: cells of one timetable never overlap. [start, end) ranges,
    -- so 09:00-10:00 and 10:00-11:00 are allowed side by side.
    CONSTRAINT timetable_item_times_no_overlap EXCLUDE USING gist (
        timetable_id WITH =,
        weekday WITH =,
        int4range(start_minute, end_minute) WITH &&
    )
);
CREATE INDEX timetable_item_times_item_idx ON timetable_item_times (item_id);

-- One-off personal events (exam, appointment). Timed events carry exact
-- instants; all-day events use local midnights in users.timezone as bounds.
CREATE TABLE personal_events (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id     bigint NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    title       text NOT NULL,
    starts_at   timestamptz NOT NULL,
    ends_at     timestamptz NOT NULL,
    all_day     boolean NOT NULL DEFAULT false,
    location    text,
    memo        text,
    color       text,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT personal_events_time_chk CHECK (ends_at > starts_at)
);
CREATE INDEX personal_events_user_time_idx ON personal_events (user_id, starts_at);
CREATE TRIGGER personal_events_set_updated_at
    BEFORE UPDATE ON personal_events FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- +goose Down
DROP TABLE IF EXISTS personal_events;
DROP TABLE IF EXISTS timetable_item_times;
DROP TABLE IF EXISTS timetable_items;
DROP TABLE IF EXISTS timetables;
