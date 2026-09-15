-- Queries behind the login flow, sessions and the /me endpoints
-- (architecture.md §5.1). Every lookup by the caller is scoped by user_id or
-- by a token hash; nothing here trusts a client-supplied id.

-- name: EnsureUser :one
-- Creates the app account on first login; later logins only stamp
-- last_login_at (timezone/locale are the user's to change afterwards).
INSERT INTO users (id, timezone, locale, last_login_at)
VALUES (sqlc.arg(id), sqlc.arg(timezone), sqlc.arg(locale), now())
ON CONFLICT (id) DO UPDATE SET last_login_at = now()
RETURNING *;

-- name: EnsureNotificationSettings :exec
INSERT INTO notification_settings (user_id)
VALUES (sqlc.arg(user_id))
ON CONFLICT (user_id) DO NOTHING;

-- name: EnsureSyncState :exec
-- A (re)login makes the user syncable again immediately.
INSERT INTO sync_states (user_id, next_sync_at)
VALUES (sqlc.arg(user_id), now())
ON CONFLICT (user_id) DO UPDATE
SET next_sync_at = now(),
    paused_reason = NULL,
    consecutive_failures = 0,
    last_error = NULL;

-- name: UpsertIntraToken :exec
-- Encrypted by the caller (AES-256-GCM, key_version picks the key).
INSERT INTO intra_tokens (user_id, access_token_enc, refresh_token_enc, key_version, scope, access_token_expires_at, invalid_since)
VALUES (sqlc.arg(user_id), sqlc.arg(access_token_enc), sqlc.arg(refresh_token_enc), sqlc.arg(key_version),
        sqlc.arg(scope), sqlc.arg(access_token_expires_at), NULL)
ON CONFLICT (user_id) DO UPDATE
SET access_token_enc = EXCLUDED.access_token_enc,
    refresh_token_enc = EXCLUDED.refresh_token_enc,
    key_version = EXCLUDED.key_version,
    scope = EXCLUDED.scope,
    access_token_expires_at = EXCLUDED.access_token_expires_at,
    invalid_since = NULL;

-- name: GetIntraToken :one
SELECT * FROM intra_tokens WHERE user_id = sqlc.arg(user_id);

-- name: MarkIntraTokenInvalid :exec
UPDATE intra_tokens SET invalid_since = now()
WHERE user_id = sqlc.arg(user_id) AND invalid_since IS NULL;

-- name: GetUser :one
SELECT u.id, u.is_demo, u.timezone, u.locale, u.created_at, u.updated_at, u.last_login_at,
       iu.login, iu.display_name, iu.image_url, iu.campus_id
FROM users u
JOIN intra_users iu ON iu.id = u.id
WHERE u.id = sqlc.arg(id);

-- name: UpdateUserPrefs :exec
-- NULL keeps the current value.
UPDATE users
SET timezone = COALESCE(sqlc.narg('timezone')::text, timezone),
    locale   = COALESCE(sqlc.narg('locale')::text, locale)
WHERE id = sqlc.arg(id);

-- name: DeleteUser :execrows
-- Cascades through every user-owned table (sessions, tokens, timetables,
-- notifications...). The intra_users mirror row stays: other users'
-- evaluations may reference it.
DELETE FROM users WHERE id = sqlc.arg(id);

-- name: CreateLoginCode :exec
INSERT INTO login_codes (code_hash, user_id, platform, expires_at)
VALUES (sqlc.arg(code_hash), sqlc.arg(user_id), sqlc.arg(platform), sqlc.arg(expires_at));

-- name: ConsumeLoginCode :one
-- One statement, so a code can only ever be consumed once.
UPDATE login_codes
SET consumed_at = now()
WHERE code_hash = sqlc.arg(code_hash)
  AND consumed_at IS NULL
  AND expires_at > now()
RETURNING user_id, platform;

-- name: DeleteExpiredLoginCodes :execrows
DELETE FROM login_codes WHERE expires_at < now() - interval '1 day';

-- name: CreateSession :one
INSERT INTO sessions (user_id, token_hash, platform, app_version, expires_at)
VALUES (sqlc.arg(user_id), sqlc.arg(token_hash), sqlc.arg(platform), sqlc.narg(app_version), sqlc.arg(expires_at))
RETURNING id, expires_at;

-- name: GetSessionByTokenHash :one
-- The one query behind every authenticated request.
SELECT s.id, s.user_id, s.platform, s.expires_at, s.last_used_at,
       u.is_demo, u.timezone, u.locale
FROM sessions s
JOIN users u ON u.id = s.user_id
WHERE s.token_hash = sqlc.arg(token_hash)
  AND s.revoked_at IS NULL
  AND s.expires_at > now();

-- name: TouchSession :exec
-- last_used_at moves at most once an hour (architecture.md §5.1).
UPDATE sessions
SET last_used_at = now()
WHERE id = sqlc.arg(id)
  AND last_used_at < now() - interval '1 hour';

-- name: RevokeSession :execrows
UPDATE sessions SET revoked_at = now()
WHERE id = sqlc.arg(id) AND revoked_at IS NULL;

-- name: DeleteExpiredSessions :execrows
-- Expired or revoked for a month: nothing can authenticate with them any
-- more, and the grace period keeps last_used_at around for a while.
DELETE FROM sessions
WHERE expires_at < now() - interval '30 days'
   OR revoked_at < now() - interval '30 days';
