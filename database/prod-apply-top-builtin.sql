-- Production apply for the !top global builtin: one index and one seed row.
-- Safe to re-run: CREATE INDEX IF NOT EXISTS, and INSERT ... ON CONFLICT
-- (trigger) WHERE scope = 'global' DO NOTHING. Purely additive: nothing is
-- altered or dropped. !top only reads nivek.channel_currency_balance (it never
-- creates balance rows); the index serves its
--   WHERE channel_twitch_id = $1 AND balance > 0 ORDER BY balance DESC ...
-- query. The balance table is small, so a plain (non-CONCURRENT) build is a
-- brief write lock; it also keeps this file runnable inside a transaction.
--
-- !!! APPLY ONLY AFTER the new binary is deployed AND twitch-bot has been
-- !!! restarted onto it. A command row whose handler_key ('top') is not in the
-- !!! running binary's builtinRegistry must never exist in prod: binaries from
-- !!! before #174 fail boot on an unknown handler_key, and the current binary
-- !!! logs "skipping invalid command row" and leaves the command dead until the
-- !!! next restart. See docs/deploy-runbook.md step 0.
--
-- Deploy order (important):
--   1. Merge/deploy the PR (core-api gets GET /bot/balance/top; the bot gets
--      the 'top' handler). Restart core-api (wait for healthy), then restart
--      twitch-bot, per docs/deploy-runbook.md. Verify the bot is running the
--      new binary (clean boot in journalctl).
--   2. THEN apply this file, restart core-api (wait for healthy), and restart
--      twitch-bot so it loads the row (global commands load only at boot).
--
-- Before step 2, check no channel has a custom !top (a global builtin wins the
-- trigger, so it would shadow it):
--   SELECT channel_twitch_id, trigger FROM nivek.command
--    WHERE scope = 'channel' AND trigger = '!top';
--
-- !top uses an explicit 30s cooldown: a leaderboard changes slowly, and the
-- reply is the longest of the currency commands.

CREATE INDEX IF NOT EXISTS channel_currency_balance_top_idx
  ON nivek.channel_currency_balance (channel_twitch_id, balance DESC);

INSERT INTO nivek.command (trigger, kind, handler_key, min_role, cooldown_secs, description) VALUES
    ('!top', 'builtin', 'top', 'everyone', 30, 'Shows the top 5 balances of this channel''s bonus currency (coins by default). Balances are per channel.')
ON CONFLICT (trigger) WHERE scope = 'global' DO NOTHING;
