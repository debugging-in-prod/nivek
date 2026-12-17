-- Production apply for group Bits goals, storage only (B1).
-- Safe to re-run: CREATE TABLE IF NOT EXISTS / CREATE [UNIQUE] INDEX IF NOT
-- EXISTS. Purely additive: two new tables and three indexes; nothing is
-- altered or dropped, and no existing table is touched. The same statements
-- are mirrored into database/init.sql.
--
-- What this does:
--   nivek.bits_goal
--     One row per goal. status is 'active' -> 'unlocked' (current reached
--     target; terminal, no re-arm) or 'active' -> 'cancelled' (terminal).
--     current only ever grows (the Go store adds positive amounts and never
--     writes it otherwise). The partial unique index bits_goal_one_active_uniq
--     allows at most one 'active' goal per channel; unlocked and cancelled
--     goals are kept as history.
--   nivek.bits_goal_contribution
--     One row per counted Bits event. source_event_id is UNIQUE so a Twitch
--     redelivery (or any replay) counts at most once. Indexed on goal_id for
--     the top-contributors query.
--
-- Deploy order: none required. No binary reads or writes these tables yet
-- (B1 ships the storage layer only; B2 wires counting). Apply per
-- docs/deploy-runbook.md (back up first, ON_ERROR_STOP=1). No restart is
-- needed for B1 itself, because nothing uses these tables, but still restart
-- core-api and wait for healthy (runbook step 3, the standing rule after every
-- apply). Restarting twitch-bot is harmless but not needed.

CREATE TABLE IF NOT EXISTS nivek.bits_goal (
    id                BIGSERIAL PRIMARY KEY,
    channel_twitch_id VARCHAR(64) NOT NULL,
    title             TEXT NOT NULL CHECK (title <> ''),
    target            BIGINT NOT NULL CHECK (target > 0),
    effect_key        TEXT NOT NULL DEFAULT '',
    status            TEXT NOT NULL DEFAULT 'active'
                      CHECK (status IN ('active', 'unlocked', 'cancelled')),
    current           BIGINT NOT NULL DEFAULT 0 CHECK (current >= 0),
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    unlocked_at       TIMESTAMPTZ NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS bits_goal_one_active_uniq
  ON nivek.bits_goal (channel_twitch_id)
  WHERE status = 'active';

-- source: manual "!goal add" test adds are stored as source = 'cheer' under
-- the reserved chatter_twitch_id 'manual' (source_event_id 'manual:<msg id>').
-- Any per-source count or sum must exclude chatter_twitch_id = 'manual', or
-- test Bits are counted as cheers. See bitsgoals/manual.go.
CREATE TABLE IF NOT EXISTS nivek.bits_goal_contribution (
    id                BIGSERIAL PRIMARY KEY,
    goal_id           BIGINT NOT NULL REFERENCES nivek.bits_goal (id),
    source_event_id   TEXT NOT NULL,
    chatter_twitch_id VARCHAR(64) NOT NULL,
    chatter_login     VARCHAR(50) NOT NULL DEFAULT '',
    bits              BIGINT NOT NULL CHECK (bits > 0),
    source            TEXT NOT NULL CHECK (source IN ('cheer', 'power_up', 'extension')),
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT bits_goal_contribution_source_event_uniq UNIQUE (source_event_id)
);

CREATE INDEX IF NOT EXISTS bits_goal_contribution_goal_idx
  ON nivek.bits_goal_contribution (goal_id);
