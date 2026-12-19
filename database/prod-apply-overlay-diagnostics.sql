-- Production apply for overlay diagnostics uploads (POST /api/overlay/diagnostics).
-- Safe to re-run: CREATE TABLE IF NOT EXISTS / ADD COLUMN IF NOT EXISTS /
-- CREATE INDEX IF NOT EXISTS.
-- Purely additive: one new table (plus an ADD COLUMN for a copy of it created
-- before upload_trigger existed) and two indexes; nothing existing is altered
-- or dropped. The same statements are mirrored into database/overlay-relay.sql
-- (the base-schema file that holds nivek.overlay_device, which this table
-- references, so it is not in init.sql).
--
-- Deploy order: apply this BEFORE (or right after) deploying the core-api
-- that serves /api/overlay/diagnostics. Until the table exists that endpoint
-- answers 500 and the boot prune logs one warning; nothing else is affected
-- and no other route reads the table. Apply per docs/deploy-runbook.md (back
-- up first, ON_ERROR_STOP=1), then restart core-api and wait for healthy.
-- No twitch-bot restart is needed (the bot never touches this table).

-- Sanitized diagnostics logs uploaded by the overlay app ("Send diagnostics",
-- POST /api/overlay/diagnostics, docs/OVERLAY_DIAGNOSTICS.md). Only the device
-- id ties an upload to its sender (the owner is reachable through
-- overlay_device); the device token is never stored. Retention is enforced by
-- core-api: rows older than 30 days are deleted on every accepted upload and
-- at boot, and each device keeps only its newest 20 uploads. Rows also go with
-- their device (and so with the user).
CREATE TABLE IF NOT EXISTS nivek.overlay_diagnostic (
    id              BIGSERIAL PRIMARY KEY,
    device_id       INTEGER NOT NULL REFERENCES nivek.overlay_device(id) ON DELETE CASCADE,
    overlay_version VARCHAR(64) NOT NULL DEFAULT '',
    os              VARCHAR(128) NOT NULL DEFAULT '',
    godot_version   VARCHAR(64) NOT NULL DEFAULT '',
    upload_trigger  VARCHAR(32) NOT NULL DEFAULT '',
    client_sent_at  TIMESTAMPTZ NULL,
    logs            TEXT NOT NULL,
    received_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- What sent the upload ("manual" button or "startup" report). Also added by
-- ALTER for a table created before the column existed.
ALTER TABLE nivek.overlay_diagnostic ADD COLUMN IF NOT EXISTS upload_trigger VARCHAR(32) NOT NULL DEFAULT '';

-- Serves the age-based prune.
CREATE INDEX IF NOT EXISTS overlay_diagnostic_received_idx ON nivek.overlay_diagnostic (received_at);
-- Serves the per-device rate-limit count and the per-device row cap.
CREATE INDEX IF NOT EXISTS overlay_diagnostic_device_received_idx ON nivek.overlay_diagnostic (device_id, received_at DESC);
