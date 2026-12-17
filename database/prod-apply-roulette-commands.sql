-- Production apply for the !roulette global builtin (seed row only).
-- Safe to re-run: INSERT ... ON CONFLICT (trigger) WHERE scope = 'global'
-- DO NOTHING. Purely additive: one new command row; nothing is altered or
-- dropped. No schema change: roulette uses the existing currency tables from
-- database/prod-apply-slots.sql, and its ledger reasons ('roulette_bet',
-- 'roulette_win') fit the unconstrained reason column.
--
-- !!! APPLY ONLY AFTER the new binary is deployed AND twitch-bot has been
-- !!! restarted onto it. A command row whose handler_key ('roulette') is not
-- !!! in the running binary's builtinRegistry must never exist in prod:
-- !!! binaries from before #174 fail boot on an unknown handler_key, and the
-- !!! current binary logs "skipping invalid command row" and leaves the command
-- !!! dead until the next restart. See docs/deploy-runbook.md step 0.
--
-- Deploy order (important):
--   1. Merge/deploy the PR (core-api gets POST /bot/roulette/spin; the bot
--      gets the 'roulette' handler). Restart core-api (wait for healthy), then
--      restart twitch-bot, per docs/deploy-runbook.md. Verify the bot is
--      running the new binary (clean boot in journalctl).
--   2. THEN apply this file, restart core-api (wait for healthy), and restart
--      twitch-bot so it loads the row (global commands load only at boot).
--   3. The overlay wheel ships in a separate overlay PR; until then
--      'roulette' overlay events are ignored as an unknown kind, which is safe.
--
-- Before step 2, check no channel has a custom !roulette (a global builtin
-- wins the trigger, so it would shadow it):
--   SELECT channel_twitch_id, trigger FROM nivek.command
--    WHERE scope = 'channel' AND trigger = '!roulette';
--
-- !roulette uses cooldown_secs 0, i.e. the bot's defaults (5s global and 15s
-- per user per channel), like !slots.

INSERT INTO nivek.command (trigger, kind, handler_key, min_role, cooldown_secs, description) VALUES
    ('!roulette', 'builtin', 'roulette', 'everyone', 0, 'Bet this channel''s bonus currency on a roulette wheel (0-36, single zero). "!roulette <amount> <bet>" where <bet> is red, black, even, odd (pays 2x) or a number 0-36 (pays 36x), e.g. "!roulette 100 red". 0 loses red/black/even/odd. Balances are per channel.')
ON CONFLICT (trigger) WHERE scope = 'global' DO NOTHING;
