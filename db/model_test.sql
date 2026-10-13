\set ON_ERROR_STOP on
SET timezone = 'UTC';
BEGIN;

-- ---------- helper: expect a statement to fail with a given SQLSTATE ----------
CREATE FUNCTION pg_temp.expect_fail(stmt text, want_state text) RETURNS void
LANGUAGE plpgsql AS $$
BEGIN
    EXECUTE stmt;
    RAISE EXCEPTION 'expected failure (%) but statement succeeded: %', want_state, stmt;
EXCEPTION
    WHEN others THEN
        IF SQLSTATE = want_state THEN
            RAISE NOTICE 'ok   expected % : %', SQLSTATE, left(SQLERRM, 90);
        ELSIF SQLERRM LIKE 'expected failure%' THEN
            RAISE;
        ELSE
            RAISE EXCEPTION 'wrong failure: got % (%) for %', SQLSTATE, SQLERRM, stmt;
        END IF;
END $$;

-- ---------- identity ----------
INSERT INTO intra_users (id, login, display_name, campus_id) VALUES
    (100001, 'jihoon', 'JiHoon', 69),
    (100002, 'alice',  'Alice',  69),
    (100003, 'bob',    'Bob',    69),
    (-1,     'demo',   'Demo',   NULL);
INSERT INTO users (id) VALUES (100001), (100002);
INSERT INTO users (id, is_demo) VALUES (-1, true);
SELECT pg_temp.expect_fail($q$INSERT INTO users (id, is_demo) VALUES (100003, true)$q$, '23514');   -- real id flagged demo
SELECT pg_temp.expect_fail($q$INSERT INTO users (id, is_demo) VALUES (-2, true)$q$, '23503');        -- no intra_users row
INSERT INTO notification_settings (user_id) SELECT id FROM users;
INSERT INTO sync_states (user_id) SELECT id FROM users WHERE NOT is_demo;
SELECT pg_temp.expect_fail($q$UPDATE notification_settings SET eval_reminder_leads = '{60,0}' WHERE user_id = 100001$q$, '23514');
SELECT pg_temp.expect_fail($q$UPDATE notification_settings SET quiet_hours_start_minute = 1380 WHERE user_id = 100001$q$, '23514'); -- end missing
UPDATE notification_settings SET quiet_hours_start_minute = 1380, quiet_hours_end_minute = 480 WHERE user_id = 100001;

-- ---------- logtime mirror (migration 00009) ----------
INSERT INTO campuses (id, name, time_zone, language) VALUES (69, 'Gyeongsan', 'Asia/Seoul', 'ko');
INSERT INTO logtime_days (user_id, day, seconds) VALUES (100001, '2026-09-13', 10800), (100001, '2026-09-14', 7200);
SELECT pg_temp.expect_fail($q$INSERT INTO logtime_days (user_id, day, seconds) VALUES (100001, '2026-09-15', -1)$q$, '23514');   -- negative total
SELECT pg_temp.expect_fail($q$INSERT INTO logtime_days (user_id, day, seconds) VALUES (100001, '2026-09-13', 1)$q$, '23505');    -- one row per day
SELECT pg_temp.expect_fail($q$INSERT INTO logtime_days (user_id, day, seconds) VALUES (100003, '2026-09-13', 1)$q$, '23503');    -- not an app user
INSERT INTO logtime_days (user_id, day, seconds)
SELECT 100001, unnest('{2026-09-13,2026-09-15}'::date[]), unnest('{3600,600}'::int[])
ON CONFLICT (user_id, day) DO UPDATE SET seconds = EXCLUDED.seconds;
DO $$
DECLARE n int;
BEGIN
    SELECT sum(seconds) INTO n FROM logtime_days WHERE user_id = 100001 AND day >= '2026-09-01' AND day < '2026-10-01';
    ASSERT n = 3600 + 7200 + 600, format('month total %s', n);
    RAISE NOTICE 'ok   logtime days rewrite in place';
END $$;

-- ---------- exam mirror (migration 00010) ----------
INSERT INTO exams (id, name, begin_at, end_at, location, campus_id) VALUES (20001, 'EXAM', '2026-09-19 06:00Z', '2026-09-19 09:00Z', 'cluster3', 69);
INSERT INTO exam_registrations (user_id, exam_id) VALUES (100001, 20001);
SELECT pg_temp.expect_fail($q$INSERT INTO exams (id, name, begin_at, end_at) VALUES (20002, 'EXAM', '2026-09-19 09:00Z', '2026-09-19 06:00Z')$q$, '23514');  -- end <= begin
SELECT pg_temp.expect_fail($q$INSERT INTO exam_registrations (user_id, exam_id) VALUES (100001, 20001)$q$, '23505');   -- registered once
SELECT pg_temp.expect_fail($q$INSERT INTO exam_registrations (user_id, exam_id) VALUES (100003, 20001)$q$, '23503');   -- not an app user
SELECT pg_temp.expect_fail($q$INSERT INTO exam_registrations (user_id, exam_id) VALUES (100002, 20009)$q$, '23503');   -- unknown exam
-- the exam notification kinds pass the kind check (the row is removed again so the counts below stay)
INSERT INTO notifications (user_id, kind, dedupe_key, scheduled_for, title, body)
    VALUES (100001, 'exam_reminder', 'exam_reminder:u100001:x20001:t1790143200:l60', '2026-09-19 05:00Z', 't', 'b');
DELETE FROM notifications WHERE kind = 'exam_reminder';
DO $$
BEGIN
    ASSERT (SELECT count(*) = 1 FROM exam_registrations r JOIN exams e ON e.id = r.exam_id WHERE r.user_id = 100001 AND e.begin_at < '2026-09-20' AND e.end_at > '2026-09-19'),
        'the registered exam should be in the user''s week';
    RAISE NOTICE 'ok   exam registrations';
END $$;

INSERT INTO devices (user_id, install_id, platform, push_token, push_env)
    VALUES (100001, '11111111-1111-1111-1111-111111111111', 'ios', 'tok-ios-1', 'sandbox');
SELECT pg_temp.expect_fail($q$INSERT INTO devices (user_id, install_id, platform, push_token, push_env)
    VALUES (100001, '22222222-2222-2222-2222-222222222222', 'android', 'tok-and-1', 'production')$q$, '23514'); -- push_env on android
SELECT pg_temp.expect_fail($q$INSERT INTO devices (user_id, install_id, platform, push_token)
    VALUES (100002, '33333333-3333-3333-3333-333333333333', 'ios', 'tok-ios-1')$q$, '23505'); -- same token twice

-- ---------- 42 mirror ----------
INSERT INTO projects (id, name, slug) VALUES (1334, 'cub3d', 'cub3d'), (1314, 'minishell', 'minishell');

-- eval 501: alice evaluates jihoon+bob's cub3d, Wed 2026-09-16 14:00 KST (05:00Z), 1h
INSERT INTO evaluations (id, team_id, team_name, project_id, begin_at, duration_seconds, end_at)
    VALUES (501, 9001, 'jihoon''s group', 1334, '2026-09-16 05:00Z', 3600, '2026-09-16 06:00Z');
INSERT INTO evaluation_participants VALUES (501, 100002, 'corrector'), (501, 100001, 'corrected'), (501, 100003, 'corrected');
SELECT pg_temp.expect_fail($q$INSERT INTO evaluation_participants VALUES (501, 100003, 'corrector')$q$, '23505'); -- pk dup
SELECT pg_temp.expect_fail($q$INSERT INTO evaluation_participants VALUES (501, -1, 'corrector')$q$, '23505');     -- 2nd corrector
SELECT pg_temp.expect_fail($q$INSERT INTO evaluations (id, team_id, begin_at, duration_seconds, end_at)
    VALUES (599, 1, '2026-09-16 05:00Z', 3600, '2026-09-16 05:00Z')$q$, '23514');                           -- end <= begin

-- eval 502: jihoon evaluates alice's minishell, Thu 2026-09-17 14:30 KST (05:30Z), 30 min — booked on jihoon's slot
INSERT INTO evaluations (id, team_id, team_name, project_id, begin_at, duration_seconds, end_at)
    VALUES (502, 9002, 'alice''s group', 1314, '2026-09-17 05:30Z', 1800, '2026-09-17 06:00Z');
INSERT INTO evaluation_participants VALUES (502, 100001, 'corrector'), (502, 100002, 'corrected');

-- eval 503: someone booked jihoon's slot for Fri 11:00 KST; until it starts the
-- intra hides the team (and the correcteds), so the row has no team at all
-- (migration 00006) and jihoon is its only participant
INSERT INTO evaluations (id, scale_id, begin_at, duration_seconds, end_at)
    VALUES (503, 67240, '2026-09-18 02:00Z', 900, '2026-09-18 02:15Z');
INSERT INTO evaluation_participants VALUES (503, 100001, 'corrector');

-- scale -> project pairs (migration 00007): a pair needs a projects row, and a
-- newly learned pair fills project_id on every row of that scale that has none
SELECT pg_temp.expect_fail($q$INSERT INTO scale_projects (scale_id, project_id) VALUES (1, 424242)$q$, '23503');   -- unknown project
INSERT INTO scale_projects (scale_id, project_id) VALUES (67240, 1314);
UPDATE evaluations SET project_id = 1314 WHERE scale_id = 67240 AND project_id IS NULL;
DO $$
BEGIN
    ASSERT (SELECT project_id = 1314 FROM evaluations WHERE id = 503), '503 should get its project from the pair';
    ASSERT (SELECT project_id = 1334 FROM evaluations WHERE id = 501), '501 must keep its own project';
    RAISE NOTICE 'ok   scale -> project backfill';
END $$;

-- jihoon opened Thu 14:00-16:00 KST = 05:00-07:00Z => 8 chunks; 05:30-06:00Z booked by eval 502
INSERT INTO slots (id, user_id, begin_at, end_at, booking, evaluation_id)
SELECT 7000 + i, 100001,
       '2026-09-17 05:00Z'::timestamptz + (i * interval '15 min'),
       '2026-09-17 05:00Z'::timestamptz + ((i + 1) * interval '15 min'),
       CASE WHEN i IN (2, 3) THEN 'booked' ELSE 'free' END,
       CASE WHEN i IN (2, 3) THEN 502 END
FROM generate_series(0, 7) AS i;
SELECT pg_temp.expect_fail($q$INSERT INTO slots (id, user_id, begin_at, end_at, booking, evaluation_id)
    VALUES (7999, 100001, '2026-09-18 05:00Z', '2026-09-18 05:15Z', 'free', 502)$q$, '23514');             -- free with eval
-- a closed (deleted) chunk and a chunk on another day must not merge into the run
INSERT INTO slots (id, user_id, begin_at, end_at, booking, deleted_at)
    VALUES (7100, 100001, '2026-09-17 07:00Z', '2026-09-17 07:15Z', 'free', now());
INSERT INTO slots (id, user_id, begin_at, end_at, booking)
    VALUES (7200, 100001, '2026-09-18 05:00Z', '2026-09-18 05:15Z', 'free');

DO $$
DECLARE r record; n int;
BEGIN
    SELECT count(*) INTO n FROM open_slot_windows WHERE user_id = 100001;
    ASSERT n = 3, format('expected 3 windows, got %s', n);
    FOR r IN SELECT * FROM open_slot_windows WHERE user_id = 100001 ORDER BY begin_at LOOP
        RAISE NOTICE 'window % - % (% chunks)', r.begin_at, r.end_at, r.chunk_count;
    END LOOP;
    ASSERT (SELECT (begin_at, end_at, chunk_count) = ('2026-09-17 05:00Z'::timestamptz, '2026-09-17 05:30Z'::timestamptz, 2::bigint)
            FROM open_slot_windows WHERE user_id = 100001 ORDER BY begin_at LIMIT 1), 'first window wrong';
    ASSERT (SELECT (begin_at, end_at, chunk_count) = ('2026-09-17 06:00Z'::timestamptz, '2026-09-17 07:00Z'::timestamptz, 4::bigint)
            FROM open_slot_windows WHERE user_id = 100001 ORDER BY begin_at OFFSET 1 LIMIT 1), 'second window wrong';
    SELECT count(*) INTO n FROM user_evaluations WHERE user_id = 100001 AND role = 'corrected';
    ASSERT n = 1, 'jihoon should be corrected once';
    SELECT count(*) INTO n FROM user_evaluations WHERE user_id = 100001 AND role = 'corrector';
    ASSERT n = 2, 'jihoon should be corrector twice (one with a hidden team)';
    SELECT count(*) INTO n FROM user_evaluations WHERE user_id = 100001 AND team_id IS NULL;
    ASSERT n = 1, 'the hidden-team evaluation should be visible to its corrector';
    RAISE NOTICE 'ok   open_slot_windows / user_evaluations';
END $$;

-- ---------- schedule ----------
INSERT INTO timetables (user_id, name, valid_from, valid_to) VALUES (100001, '2026-2학기', '2026-09-01', '2026-12-20');
INSERT INTO timetables (user_id, name, valid_from, valid_to) VALUES (100001, '알바',      '2026-09-01', '2027-02-28');
SELECT pg_temp.expect_fail($q$INSERT INTO timetables (user_id, name, valid_from, valid_to) VALUES (100001, 'x', '2026-12-31', '2026-01-01')$q$, '23514');

-- resolve identity ids by name (sequences survive rollbacks, so never hardcode them)
CREATE TEMP TABLE ids AS
SELECT (SELECT id FROM timetables WHERE name = '2026-2학기') AS school,
       (SELECT id FROM timetables WHERE name = '알바')      AS work;
INSERT INTO timetable_items (timetable_id, title, color, location)
    SELECT school, '운영체제', '#4C8BF5', 'T동 301' FROM ids UNION ALL
    SELECT school, '알고리즘', '#F5A623', 'T동 402' FROM ids UNION ALL
    SELECT work,   '카페 근무', NULL, NULL FROM ids;
CREATE TEMP TABLE item AS
SELECT (SELECT id FROM timetable_items WHERE title = '운영체제')  AS os,
       (SELECT id FROM timetable_items WHERE title = '알고리즘')  AS algo,
       (SELECT id FROM timetable_items WHERE title = '카페 근무') AS cafe;
INSERT INTO timetable_item_times (item_id, timetable_id, weekday, start_minute, end_minute)
    SELECT os,   school, 1, 540, 630 FROM ids, item UNION ALL   -- 운영체제 Mon 09:00-10:30
    SELECT os,   school, 3, 540, 630 FROM ids, item UNION ALL   -- 운영체제 Wed 09:00-10:30
    SELECT algo, school, 1, 630, 720 FROM ids, item UNION ALL   -- 알고리즘 Mon 10:30-12:00 (adjacent, allowed)
    SELECT cafe, work,   1, 600, 900 FROM ids, item;            -- 카페 근무 Mon 10:00-15:00, other set (overlap across sets allowed)
SELECT pg_temp.expect_fail(format($q$INSERT INTO timetable_item_times (item_id, timetable_id, weekday, start_minute, end_minute) VALUES (%s, %s, 1, 600, 660)$q$, item.algo, ids.school), '23P01') FROM ids, item; -- overlap in same set
SELECT pg_temp.expect_fail(format($q$INSERT INTO timetable_item_times (item_id, timetable_id, weekday, start_minute, end_minute) VALUES (%s, %s, 5, 540, 630)$q$, item.os, ids.work), '23503') FROM ids, item;     -- item not in that timetable
SELECT pg_temp.expect_fail(format($q$INSERT INTO timetable_item_times (item_id, timetable_id, weekday, start_minute, end_minute) VALUES (%s, %s, 8, 540, 630)$q$, item.os, ids.school), '23514') FROM ids, item;   -- weekday 8
SELECT pg_temp.expect_fail(format($q$INSERT INTO timetable_item_times (item_id, timetable_id, weekday, start_minute, end_minute) VALUES (%s, %s, 5, 630, 630)$q$, item.os, ids.school), '23514') FROM ids, item;   -- zero length

INSERT INTO personal_events (user_id, title, starts_at, ends_at)
    VALUES (100001, '치과', '2026-09-16 04:30Z', '2026-09-16 06:00Z');   -- Wed 13:30-15:00 KST, overlaps eval 501
INSERT INTO personal_events (user_id, title, starts_at, ends_at, all_day)
    VALUES (100001, '추석', '2026-09-24 15:00Z', '2026-09-27 15:00Z', true);   -- 2026-09-25..27 KST all-day

-- expansion of weekly cells into instants (the sqlc query in db/queries/agenda.sql, with $n bound)
PREPARE occurrences (bigint, date, date) AS
SELECT ti.id AS item_id, ti.title, COALESCE(tit.location, ti.location) AS location,
       (d.day + (tit.start_minute * interval '1 minute')) AT TIME ZONE u.timezone AS starts_at,
       (d.day + (tit.end_minute * interval '1 minute'))   AT TIME ZONE u.timezone AS ends_at
FROM users u
JOIN timetables t            ON t.user_id = u.id
JOIN timetable_items ti      ON ti.timetable_id = t.id
JOIN timetable_item_times tit ON tit.item_id = ti.id
JOIN LATERAL generate_series(GREATEST(t.valid_from, $2)::timestamp,
                             LEAST(t.valid_to, $3)::timestamp,
                             interval '1 day') AS d(day)
     ON extract(isodow FROM d.day) = tit.weekday
WHERE u.id = $1
ORDER BY starts_at, item_id;

EXECUTE occurrences(100001, '2026-09-14', '2026-09-20');

CREATE TEMP TABLE occ AS
SELECT ti.id AS item_id, ti.title,
       (d.day + (tit.start_minute * interval '1 minute')) AT TIME ZONE u.timezone AS starts_at,
       (d.day + (tit.end_minute * interval '1 minute'))   AT TIME ZONE u.timezone AS ends_at
FROM users u
JOIN timetables t             ON t.user_id = u.id
JOIN timetable_items ti       ON ti.timetable_id = t.id
JOIN timetable_item_times tit ON tit.item_id = ti.id
JOIN LATERAL generate_series(GREATEST(t.valid_from, '2026-09-14'::date)::timestamp,
                             LEAST(t.valid_to, '2026-09-20'::date)::timestamp,
                             interval '1 day') AS d(day)
     ON extract(isodow FROM d.day) = tit.weekday
WHERE u.id = 100001;

DO $$
DECLARE n int;
BEGIN
    SELECT count(*) INTO n FROM occ;
    ASSERT n = 4, format('expected 4 occurrences in the week, got %s', n);   -- OS Mon, OS Wed, Algo Mon, cafe Mon
    ASSERT EXISTS (SELECT 1 FROM occ WHERE title = '운영체제' AND starts_at = '2026-09-14 00:00Z' AND ends_at = '2026-09-14 01:30Z'),
        'Mon 09:00 KST must be 2026-09-14T00:00Z';
    ASSERT EXISTS (SELECT 1 FROM occ WHERE title = '운영체제' AND starts_at = '2026-09-16 00:00Z'), 'Wed occurrence missing';
    RAISE NOTICE 'ok   timetable expansion';
END $$;

-- conflict detection: evaluations of the user vs. classes and personal events (same week);
-- all-day events never conflict (data-model.md §6)
CREATE TEMP TABLE conflicts AS
SELECT ue.id AS evaluation_id, ue.role, src.kind, src.title
FROM user_evaluations ue
JOIN LATERAL (
    SELECT 'class'::text AS kind, o.title, tstzrange(o.starts_at, o.ends_at) AS r FROM occ o
    UNION ALL
    SELECT 'event', pe.title, tstzrange(pe.starts_at, pe.ends_at) FROM personal_events pe WHERE pe.user_id = ue.user_id AND NOT pe.all_day
) src ON src.r && tstzrange(ue.begin_at, ue.end_at)
WHERE ue.user_id = 100001 AND ue.cancelled_at IS NULL;

DO $$
DECLARE n int;
BEGIN
    SELECT count(*) INTO n FROM conflicts;
    ASSERT n = 1, format('expected exactly 1 conflict, got %s', n);
    ASSERT EXISTS (SELECT 1 FROM conflicts WHERE evaluation_id = 501 AND kind = 'event' AND title = '치과'), 'dentist conflict missing';
    RAISE NOTICE 'ok   conflict detection';
END $$;

-- ---------- notifications ----------
INSERT INTO notifications (user_id, kind, dedupe_key, evaluation_id, scheduled_for, title, body)
    VALUES (100001, 'eval_reminder', 'eval_reminder:u100001:e501:t1789880400:l60', 501, '2026-09-16 04:00Z', '평가 1시간 전', 'cub3d 평가 (alice)')
    ON CONFLICT (dedupe_key) DO NOTHING;
INSERT INTO notifications (user_id, kind, dedupe_key, evaluation_id, scheduled_for, title, body)
    VALUES (100001, 'eval_reminder', 'eval_reminder:u100001:e501:t1789880400:l60', 501, '2026-09-16 04:00Z', '평가 1시간 전', 'dup')
    ON CONFLICT (dedupe_key) DO NOTHING;
SELECT pg_temp.expect_fail($q$INSERT INTO notifications (user_id, kind, dedupe_key, scheduled_for, title, body)
    VALUES (100001, 'bogus', 'k', now(), 't', 'b')$q$, '23514');
INSERT INTO notification_deliveries (notification_id, device_id, provider, status)
    SELECT n.id, d.id, 'apns', 'sent' FROM notifications n, devices d WHERE n.user_id = 100001 AND d.user_id = 100001;

DO $$
DECLARE n int;
BEGIN
    SELECT count(*) INTO n FROM notifications; ASSERT n = 1, 'dedupe failed';
    -- updated_at trigger: an explicit stale value must be overridden by the trigger
    UPDATE notifications SET status = 'sent', sent_at = now(), updated_at = '2000-01-01' WHERE user_id = 100001;
    ASSERT (SELECT bool_and(updated_at = now()) FROM notifications WHERE user_id = 100001), 'updated_at trigger did not fire';
    RAISE NOTICE 'ok   notifications';
END $$;

-- ---------- sync claim query (FOR UPDATE SKIP LOCKED) ----------
WITH due AS (
    SELECT user_id FROM sync_states
    WHERE paused_reason IS NULL AND next_sync_at <= now() AND (lease_until IS NULL OR lease_until < now())
    ORDER BY next_sync_at LIMIT 10 FOR UPDATE SKIP LOCKED)
UPDATE sync_states s SET lease_until = now() + (120 * interval '1 second'), last_started_at = now()
FROM due WHERE s.user_id = due.user_id
RETURNING s.user_id;

-- cancellation detection: eval 501 not returned by jihoon's sync (ids seen = {502, 503}) => cancelled
UPDATE evaluations e SET cancelled_at = now()
FROM evaluation_participants p
WHERE p.evaluation_id = e.id AND p.intra_user_id = 100001
  AND e.cancelled_at IS NULL AND e.begin_at > '2026-09-14 00:00Z'
  AND e.id <> ALL ('{502,503}'::bigint[]);
DO $$
BEGIN
    ASSERT (SELECT cancelled_at IS NOT NULL FROM evaluations WHERE id = 501), '501 should be cancelled';
    ASSERT (SELECT cancelled_at IS NULL FROM evaluations WHERE id = 502), '502 must stay';
    ASSERT (SELECT cancelled_at IS NULL FROM evaluations WHERE id = 503), '503 must stay';
    RAISE NOTICE 'ok   vanished-evaluation detection';
END $$;

-- ---------- account deletion cascades, shared mirror survives ----------
DELETE FROM users WHERE id = 100001;
DO $$
DECLARE n int;
BEGIN
    SELECT count(*) INTO n FROM slots WHERE user_id = 100001;              ASSERT n = 0, 'slots not cascaded';
    SELECT count(*) INTO n FROM timetables WHERE user_id = 100001;         ASSERT n = 0, 'timetables not cascaded';
    SELECT count(*) INTO n FROM timetable_item_times;                      ASSERT n = 0, 'item_times not cascaded';
    SELECT count(*) INTO n FROM notifications WHERE user_id = 100001;      ASSERT n = 0, 'notifications not cascaded';
    SELECT count(*) INTO n FROM exam_registrations WHERE user_id = 100001; ASSERT n = 0, 'exam_registrations not cascaded';
    SELECT count(*) INTO n FROM exams;                                     ASSERT n = 1, 'shared exam row must survive';
    SELECT count(*) INTO n FROM devices WHERE user_id = 100001;            ASSERT n = 0, 'devices not cascaded';
    SELECT count(*) INTO n FROM sync_states WHERE user_id = 100001;        ASSERT n = 0, 'sync_states not cascaded';
    SELECT count(*) INTO n FROM logtime_days WHERE user_id = 100001;       ASSERT n = 0, 'logtime_days not cascaded';
    SELECT count(*) INTO n FROM campuses WHERE id = 69;                    ASSERT n = 1, 'campus row must survive';
    SELECT count(*) INTO n FROM evaluations;                               ASSERT n = 3, 'shared evaluations must survive';
    SELECT count(*) INTO n FROM evaluation_participants;                   ASSERT n = 6, 'participants must survive';
    SELECT count(*) INTO n FROM intra_users WHERE id = 100001;             ASSERT n = 1, 'intra_users row must survive';
    RAISE NOTICE 'ok   cascade on account deletion';
END $$;

ROLLBACK;
