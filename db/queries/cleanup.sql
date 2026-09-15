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
