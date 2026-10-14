-- The daily cleanup (architecture.md §10). Retention is fixed here rather
-- than passed in: the numbers are policy, and the tests seed rows on either
-- side of each line.

-- name: DeleteOldSlots :execrows
-- Chunks closed on the intra more than 90 days ago, or that ended that
-- long ago (a booked chunk's evaluation row stays; nothing references slots).
DELETE FROM slots
WHERE deleted_at < now() - interval '90 days'
   OR end_at < now() - interval '90 days';

-- name: DeleteOldNotifications :execrows
-- History older than 180 days, whatever its status (deliveries cascade). A
-- pending row that old would only be noise if it ever went out.
DELETE FROM notifications WHERE created_at < now() - interval '180 days';

-- name: DeleteOldRevokedFeeds :execrows
-- Rotation is revoke + create, so revoked rows only pile up.
DELETE FROM calendar_feeds WHERE revoked_at < now() - interval '90 days';

-- name: DeleteOrphanEvaluations :execrows
-- Mirror rows no app user is behind any more (privacy policy §4): every
-- participant is a deleted account or a peer, no user's booked chunk points
-- at it and no user's notification refers to it. Rows a sync touched in the
-- last hour are left for the next pass: the sync upserts the evaluation
-- (bumping last_seen_at) before it writes the participants, and that fresh
-- stamp is what this statement re-checks after waiting on the sync's row
-- lock, so a row being re-attached to a user is never pulled from under it.
DELETE FROM evaluations e
WHERE e.last_seen_at < now() - interval '1 hour'
  AND NOT EXISTS (SELECT 1 FROM evaluation_participants p JOIN users u ON u.id = p.intra_user_id WHERE p.evaluation_id = e.id)
  AND NOT EXISTS (SELECT 1 FROM slots s WHERE s.evaluation_id = e.id)
  AND NOT EXISTS (SELECT 1 FROM notifications n WHERE n.evaluation_id = e.id);

-- name: DeleteUnreferencedIntraUsers :execrows
-- 42 profiles that are neither an account nor a participant of a kept
-- evaluation (privacy policy §4). The same one-hour grace, on synced_at,
-- which the sync bumps before it inserts the participant row.
DELETE FROM intra_users iu
WHERE iu.synced_at < now() - interval '1 hour'
  AND NOT EXISTS (SELECT 1 FROM users u WHERE u.id = iu.id)
  AND NOT EXISTS (SELECT 1 FROM evaluation_participants p WHERE p.intra_user_id = iu.id);

-- name: DeleteOldExams :execrows
-- Exam sessions over for a week (registrations cascade). The notification
-- rows about them carry no reference and stay as history.
DELETE FROM exams WHERE end_at < now() - interval '7 days';
