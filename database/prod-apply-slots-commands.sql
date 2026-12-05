-- Production apply for the !slots and !balance global builtins (seed rows only).
-- Safe to re-run: INSERT ... ON CONFLICT (trigger) WHERE scope = 'global'
-- DO NOTHING. Purely additive: two new command rows; nothing is altered or
-- dropped. The currency tables are in database/prod-apply-slots.sql.
--
-- !!! APPLY ONLY AFTER the new binary is deployed AND twitch-bot has been
-- !!! restarted onto it. A command row whose handler_key ('slots', 'balance')
-- !!! is not in the running binary's builtinRegistry must never exist in prod:
-- !!! binaries from before #174 fail boot on an unknown handler_key, and the
-- !!! current binary logs "skipping invalid command row" and leaves the command
-- !!! dead until the next restart. See docs/deploy-runbook.md step 0.
--
-- Deploy order (important):
--   1. database/prod-apply-slots.sql (tables) -- any time.
--   2. Merge/deploy the PR; restart core-api (wait for healthy), then restart
--      twitch-bot, per docs/deploy-runbook.md. Verify the bot is running the
--      new binary (clean boot in journalctl).
--   3. THEN apply this file, restart core-api (wait for healthy), and restart
--      twitch-bot so it loads the rows (global commands load only at boot).
--   4. The overlay animation ships later in a separate overlay PR; until then
--      'slots' overlay events are ignored as an unknown kind, which is safe.
--
-- Before step 3, check no channel has a custom command of the same name (a
-- global builtin wins the trigger, so it would shadow it):
--   SELECT channel_twitch_id, trigger FROM nivek.command
--    WHERE scope = 'channel' AND trigger IN ('!slots', '!balance');
--
-- !slots uses cooldown_secs 0, i.e. the bot's defaults (5s global and 15s
-- per user per channel). !balance uses an explicit 10s.

INSERT INTO nivek.command (trigger, kind, handler_key, min_role, cooldown_secs, description) VALUES
    ('!slots',   'builtin', 'slots',   'everyone', 0,  'Spin the slot machine with this channel''s bonus currency (coins by default). By default every chatter starts with 100, a spin costs 10, and 1 in 20 spins pays 200. Wins are announced in chat; other spins only show on the streamer''s overlay. Balances are per channel.'),
    ('!balance', 'builtin', 'balance', 'everyone', 10, 'Shows how much of this channel''s bonus currency you have. Your first !balance or !slots gives you the starting amount.')
ON CONFLICT (trigger) WHERE scope = 'global' DO NOTHING;
