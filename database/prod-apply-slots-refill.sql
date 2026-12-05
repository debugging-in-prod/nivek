-- Production apply for the !refill global builtin (seed row only).
-- Safe to re-run: INSERT ... ON CONFLICT (trigger) WHERE scope = 'global'
-- DO NOTHING. Purely additive: one new command row; nothing is altered or
-- dropped. No schema change: !refill writes ledger rows with the new reason
-- 'slots_refill', and channel_currency_ledger.reason is unconstrained TEXT.
--
-- !!! APPLY ONLY AFTER the new binary is deployed AND twitch-bot has been
-- !!! restarted onto it. A command row whose handler_key ('refill') is not in
-- !!! the running binary's builtinRegistry must never exist in prod: binaries
-- !!! from before #174 fail boot on an unknown handler_key, and the current
-- !!! binary logs "skipping invalid command row" and leaves the command dead
-- !!! until the next restart. See docs/deploy-runbook.md step 0.
--
-- Deploy order (important):
--   1. Merge/deploy the PR (core-api gets POST /bot/slots/refill and custom
--      !slots bets; the bot gets the 'refill' handler). Restart core-api (wait
--      for healthy), then restart twitch-bot, per docs/deploy-runbook.md.
--      Verify the bot is running the new binary (clean boot in journalctl).
--   2. THEN apply this file, restart core-api (wait for healthy), and restart
--      twitch-bot so it loads the row (global commands load only at boot).
--
-- Before step 2, check no channel has a custom !refill (a global builtin wins
-- the trigger, so it would shadow it):
--   SELECT channel_twitch_id, trigger FROM nivek.command
--    WHERE scope = 'channel' AND trigger = '!refill';
--
-- !refill uses an explicit 10s cooldown, like !balance.

INSERT INTO nivek.command (trigger, kind, handler_key, min_role, cooldown_secs, description) VALUES
    ('!refill', 'builtin', 'refill', 'everyone', 10, 'Out of this channel''s bonus currency? !refill gives you 100 more, but only when your balance is exactly 0. Balances are per channel.')
ON CONFLICT (trigger) WHERE scope = 'global' DO NOTHING;
