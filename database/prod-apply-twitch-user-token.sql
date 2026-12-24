-- Production apply for the overlay's outbound Twitch calls
-- (/api/overlay/twitch/*, docs/OVERLAY_API.md).
-- Safe to re-run: CREATE TABLE IF NOT EXISTS.
-- Purely additive: one new table; nothing existing is altered or dropped. The
-- same statement is mirrored into database/init.sql.
--
-- Deploy order: apply this BEFORE deploying the core-api that serves
-- /api/overlay/twitch/*. Until the table exists sign-in still works but logs an
-- error and stores no token, and those routes answer 500; nothing else reads
-- the table. Anyone who signed in before it existed must sign in again. Apply
-- per docs/deploy-runbook.md (back up first, ON_ERROR_STOP=1), then restart
-- core-api and wait for healthy. No twitch-bot restart is needed (the bot never
-- touches this table).

-- The Twitch user token each broadcaster granted at sign-in, used by core-api
-- for the overlay's outbound Twitch calls (/api/overlay/twitch/*,
-- docs/OVERLAY_API.md). access_token and refresh_token are sealed with
-- AES-256-GCM under a key derived from TWITCH_CLIENT_SECRET, never plaintext.
-- scopes is what the broadcaster granted, space-separated. The row goes with
-- the user.
CREATE TABLE IF NOT EXISTS nivek.twitch_user_token (
    user_id        INTEGER PRIMARY KEY REFERENCES nivek.users(id) ON DELETE CASCADE,
    twitch_user_id VARCHAR(64) NOT NULL,
    access_token   TEXT NOT NULL,
    refresh_token  TEXT NOT NULL,
    scopes         TEXT NOT NULL DEFAULT '',
    expires_at     TIMESTAMPTZ NOT NULL,
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
