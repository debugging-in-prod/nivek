-- Production apply for the per-activity On/Off switches: one new table,
-- nivek.channel_activity_settings, holding the switch of activities that have
-- no command of their own (AutoShout today).
-- Safe to re-run: CREATE TABLE IF NOT EXISTS. Purely additive: nothing is
-- altered or dropped, and no rows are written. Mirrored in database/init.sql.
--
-- No row means On, so every existing channel keeps AutoShout until its
-- streamer turns it off. !dad, !fish, !stalk and !goal need no schema change:
-- their switches are the existing nivek.channel_command_settings.enabled.
--
-- Deploy order: apply this file FIRST (no running binary reads the table, so
-- it is harmless early), then deploy core-api, then restart twitch-bot onto
-- the new binary, per docs/deploy-runbook.md. If core-api is deployed before
-- this file, the dashboard switches show an error and the bot treats every
-- activity as on until the file is applied; nothing else is affected.
--
-- Before restarting onto the new binaries, note that the enabled overrides of
-- those four commands were saved but not enforced until now. Channels listed
-- here already chose Off in Command Settings, and it starts to apply:
--   SELECT s.channel_twitch_id, c.trigger
--     FROM nivek.channel_command_settings s
--     JOIN nivek.command c ON c.id = s.command_id
--    WHERE s.enabled = FALSE AND c.scope = 'global'
--      AND c.trigger IN ('!dad', '!fish', '!stalk', '!goal');

CREATE TABLE IF NOT EXISTS nivek.channel_activity_settings (
    channel_twitch_id VARCHAR(64) PRIMARY KEY,
    autoshout_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);
