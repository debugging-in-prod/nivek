-- Production apply for "channel points buy coins" (schema only).
-- Safe to re-run: ADD COLUMN IF NOT EXISTS / CREATE UNIQUE INDEX IF NOT EXISTS.
-- Purely additive: two nullable-or-defaulted columns on
-- nivek.channel_currency_settings, one nullable column on
-- nivek.channel_currency_ledger, and one partial unique index. Nothing is
-- altered or dropped, and no existing row changes meaning. The same statements
-- are mirrored into database/init.sql.
--
-- What this does:
--   channel_currency_settings.channel_points_reward_id  TEXT NULL
--     The Twitch custom reward id that buys coins in that channel. NULL or
--     blank (every existing row) = the feature is off. Set by SQL for now;
--     there is no settings UI.
--   channel_currency_settings.channel_points_per_coin  INTEGER NOT NULL
--     DEFAULT 100 CHECK (> 0)
--     Channel points per coin. coins = floor(reward cost / this); the
--     remainder is discarded and a reward cheaper than this credits nothing.
--   channel_currency_ledger.redemption_id  TEXT NULL
--     Set only on 'channel_points_redemption' rows (the Twitch redemption id).
--   channel_currency_ledger_redemption_uniq
--     UNIQUE (channel_twitch_id, redemption_id) WHERE redemption_id IS NOT
--     NULL: a redemption is credited at most once, even when Twitch redelivers
--     it. Existing rows all have redemption_id NULL, so building it cannot
--     fail on existing data.
--
-- Deploy order: either order is safe; applying this first is recommended.
--   * Old binaries never read or write these columns, so applying before the
--     deploy changes nothing for them.
--   * The new core-api reads the new columns ONLY on the redemption path (a
--     separate query; !slots, !balance and !refill select exactly what they
--     did before), so they keep working without this file. If a redemption
--     arrives before this file is applied, core-api logs a warning ("channel
--     points columns missing") and acknowledges it: no channel can have opted
--     in yet, so nothing is lost.
--   1. Apply this file per docs/deploy-runbook.md (backup, ON_ERROR_STOP=1,
--      restart core-api and wait for healthy, restart twitch-bot, check the
--      journal). No bot change ships with this feature.
--   2. Merge/deploy the PR; restart core-api (wait for healthy).
--   3. To opt a channel in (per channel, by hand):
--        INSERT INTO nivek.channel_currency_settings (channel_twitch_id, channel_points_reward_id)
--        VALUES ('<broadcaster id>', '<reward id>')
--        ON CONFLICT (channel_twitch_id) DO UPDATE SET channel_points_reward_id = EXCLUDED.channel_points_reward_id;
--      Redemptions only reach core-api for broadcasters with an active
--      overlay device (that is what creates the EventSub subscription).

ALTER TABLE nivek.channel_currency_settings ADD COLUMN IF NOT EXISTS channel_points_reward_id TEXT NULL;
ALTER TABLE nivek.channel_currency_settings ADD COLUMN IF NOT EXISTS channel_points_per_coin INTEGER NOT NULL DEFAULT 100
    CHECK (channel_points_per_coin > 0);

ALTER TABLE nivek.channel_currency_ledger ADD COLUMN IF NOT EXISTS redemption_id TEXT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS channel_currency_ledger_redemption_uniq
  ON nivek.channel_currency_ledger (channel_twitch_id, redemption_id)
  WHERE redemption_id IS NOT NULL;
