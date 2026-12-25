-- =============================================================================
-- 08_google_oauth_sessions.sql
-- Google OAuth 2.0 identity mapping on staff + PostgreSQL-backed sessions.
-- Additive, idempotent migration (no Firebase).
-- =============================================================================

-- 1. Ensure email & google_sub exist on staff (nullable for shop-floor operators without login)
ALTER TABLE staff
    ADD COLUMN IF NOT EXISTS email TEXT;

ALTER TABLE staff
    ADD COLUMN IF NOT EXISTS google_sub TEXT;

CREATE UNIQUE INDEX IF NOT EXISTS uq_staff_google_sub
    ON staff(google_sub);

CREATE INDEX IF NOT EXISTS idx_staff_email_lower
    ON staff (LOWER(TRIM(email)))
    WHERE email IS NOT NULL AND TRIM(email) <> '';

-- 2. Cryptographically random PostgreSQL-backed sessions
CREATE TABLE IF NOT EXISTS sessions (
    id          TEXT PRIMARY KEY,
    staff_id    BIGINT NOT NULL REFERENCES staff(id) ON DELETE CASCADE,
    expires_at  TIMESTAMPTZ NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_sessions_staff_id
    ON sessions(staff_id);

CREATE INDEX IF NOT EXISTS idx_sessions_expires_at
    ON sessions(expires_at);
