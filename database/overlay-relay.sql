-- Overlay relay: durable per-broadcaster event log plus the device tokens that
-- authorize an overlay client to stream it.
--
-- Safe to re-run. Nothing reads these tables until the new core-api is live, so
-- this can be applied before or after the deploy.

-- A registered overlay client (one per machine the streamer runs the overlay on).
-- The token itself is never stored: we keep sha256(token) and compare hashes, so
-- a database disclosure does not hand out working credentials.
CREATE TABLE IF NOT EXISTS nivek.overlay_device (
    id SERIAL PRIMARY KEY,
    user_id      INTEGER NOT NULL REFERENCES nivek.users(id) ON DELETE CASCADE,
    token_hash   CHAR(64) NOT NULL UNIQUE,
    label        VARCHAR(100) NOT NULL DEFAULT '',
    -- The per-user event seq the device begins at: replay never reaches below
    -- this. Set to the user's current MAX(seq) when the token is minted, so a
    -- freshly paired overlay (which connects with since=0) does NOT re-execute
    -- the entire durable history -- only events that land after it was created.
    start_seq    BIGINT NOT NULL DEFAULT 0,
    created_at   TIMESTAMP NOT NULL DEFAULT NOW(),
    last_seen_at TIMESTAMP,
    revoked_at   TIMESTAMP
);

-- Backfill for deployments created before start_seq existed. Existing devices
-- default to 0, which preserves their prior behaviour (they rely on their own
-- persisted cursor); only devices minted after this deploy get a real floor.
ALTER TABLE nivek.overlay_device ADD COLUMN IF NOT EXISTS start_seq BIGINT NOT NULL DEFAULT 0;

CREATE INDEX IF NOT EXISTS overlay_device_user_idx ON nivek.overlay_device (user_id);

-- The event log. This is the source of truth; the websocket is only a delivery
-- optimisation. An overlay that was closed when a cheer landed replays it from
-- its cursor on the next connect.
--
-- seq is a per-user cursor assigned inside the insert rather than a BIGSERIAL.
-- Sequence values are allocated before commit, so under concurrent inserts a
-- lower id can become visible AFTER a higher one -- a cursor reader can step
-- past an event that had not committed yet and never see it again. Assigning
-- seq as MAX(seq)+1 under the UNIQUE (user_id, seq) constraint turns that race
-- into a loud unique violation the writer retries, instead of a silently
-- dropped event.
CREATE TABLE IF NOT EXISTS nivek.overlay_event (
    id BIGSERIAL PRIMARY KEY,
    user_id           INTEGER NOT NULL REFERENCES nivek.users(id) ON DELETE CASCADE,
    seq               BIGINT NOT NULL,
    twitch_message_id VARCHAR(64) NOT NULL,
    kind              VARCHAR(32) NOT NULL,
    payload           JSONB NOT NULL,
    created_at        TIMESTAMP NOT NULL DEFAULT NOW(),
    CONSTRAINT overlay_event_message_uniq UNIQUE (user_id, twitch_message_id),
    -- Doubles as the cursor index for EventsAfter's (user_id, seq > $2 ORDER BY
    -- seq); no separate index needed.
    CONSTRAINT overlay_event_seq_uniq     UNIQUE (user_id, seq)
);

CREATE INDEX IF NOT EXISTS overlay_event_created_idx ON nivek.overlay_event (created_at);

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
