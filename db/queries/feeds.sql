-- Secret-URL ICS feeds (architecture.md §5.6). The URL's token is never
-- stored, only its SHA-256, which is also how the public endpoint finds the
-- feed. Revoking keeps the row (revoked_at) so a leaked URL stays dead and
-- the app can still list what was created.

-- name: CreateFeed :one
INSERT INTO calendar_feeds (user_id, token_hash, include_evaluations, include_slots, include_timetable, include_personal)
VALUES (sqlc.arg(user_id), sqlc.arg(token_hash), sqlc.arg(include_evaluations), sqlc.arg(include_slots),
        sqlc.arg(include_timetable), sqlc.arg(include_personal))
RETURNING *;

-- name: ListFeeds :many
SELECT * FROM calendar_feeds
WHERE user_id = sqlc.arg(user_id) AND revoked_at IS NULL
ORDER BY created_at, id;

-- name: RevokeFeed :execrows
UPDATE calendar_feeds SET revoked_at = now()
WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id) AND revoked_at IS NULL;

-- name: GetFeedByTokenHash :one
-- The public feed endpoint: the token is the credential, so the owner's
-- rendering preferences come along instead of a second lookup.
SELECT f.*, u.timezone, u.locale
FROM calendar_feeds f
JOIN users u ON u.id = f.user_id
WHERE f.token_hash = sqlc.arg(token_hash) AND f.revoked_at IS NULL;

-- name: TouchFeed :exec
-- last_fetched_at moves at most once every five minutes: calendar apps poll
-- often and the column only has to say "still in use".
UPDATE calendar_feeds SET last_fetched_at = now()
WHERE id = sqlc.arg(id)
  AND (last_fetched_at IS NULL OR last_fetched_at < now() - interval '5 minutes');
