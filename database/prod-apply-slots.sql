-- Production apply for the per-channel bonus currency + !slots (tables only).
-- Safe to re-run: CREATE TABLE IF NOT EXISTS / CREATE INDEX IF NOT EXISTS.
-- Purely additive: three new tables and one index; nothing is altered or
-- dropped. The same statements are mirrored into database/init.sql.
--
-- The !slots / !balance seed rows are NOT in this file. They live in
-- database/prod-apply-slots-commands.sql and have their own, later, step.
--
-- Deploy order (important):
--   1. Apply THIS file. Safe at any time: nothing reads these tables until the
--      new core-api is live.
--   2. Merge/deploy the PR so core-api and twitch-bot carry the 'slots' and
--      'balance' handlers and the /bot/slots/spin + /bot/balance endpoints.
--      Restart core-api (wait for healthy), then restart twitch-bot, per
--      docs/deploy-runbook.md (the deploy itself never restarts the bot).
--   3. Only after step 2 is verified (bot running the new binary), apply
--      database/prod-apply-slots-commands.sql, then restart core-api and the
--      bot again per the runbook so the bot loads the new rows.
--   4. The overlay animation ships later in a separate overlay PR. Until then
--      'slots' events are logged by the overlay as an unknown kind and its
--      cursor still advances, which is safe.

-- One balance per (channel, chatter). Balances are never shared across
-- channels. The row is created lazily on a chatter's first !slots / !balance
-- with the channel's starting grant. CHECK (balance >= 0) is the last line of
-- defence; the service never writes a negative balance.
CREATE TABLE IF NOT EXISTS nivek.channel_currency_balance (
    channel_twitch_id VARCHAR(64) NOT NULL,
    chatter_twitch_id VARCHAR(64) NOT NULL,
    chatter_login     VARCHAR(50) NOT NULL DEFAULT '',
    balance           BIGINT NOT NULL CHECK (balance >= 0),
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT channel_currency_balance_pk PRIMARY KEY (channel_twitch_id, chatter_twitch_id)
);

-- Append-only audit trail, written in the same transaction as every balance
-- change. reason is 'start_grant', 'slots_bet', 'slots_win' or 'slots_refill'
-- (added later by !refill; reason has no CHECK, so it needed no migration);
-- spin_id ties a bet and its win together (NULL for the start grant and
-- refills). For any (channel, chatter) the deltas sum to the current balance.
CREATE TABLE IF NOT EXISTS nivek.channel_currency_ledger (
    id                BIGSERIAL PRIMARY KEY,
    channel_twitch_id VARCHAR(64) NOT NULL,
    chatter_twitch_id VARCHAR(64) NOT NULL,
    delta             BIGINT NOT NULL,
    balance_after     BIGINT NOT NULL,
    reason            TEXT NOT NULL,
    spin_id           TEXT NULL,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS channel_currency_ledger_chatter_idx
  ON nivek.channel_currency_ledger (channel_twitch_id, chatter_twitch_id, created_at);

-- Optional per-channel settings. No row means defaults (resolved in Go):
-- 'coins', start 100, bet 10, a win is 1-in-20, payout 200, enabled.
-- slots_odds is N in "a spin wins 1 time in N". The Go service clamps the same
-- ranges again defensively.
CREATE TABLE IF NOT EXISTS nivek.channel_currency_settings (
    channel_twitch_id VARCHAR(64) PRIMARY KEY,
    unit_name         TEXT    NOT NULL DEFAULT 'coins',
    start_balance     BIGINT  NOT NULL DEFAULT 100 CHECK (start_balance >= 0),
    slots_bet         BIGINT  NOT NULL DEFAULT 10  CHECK (slots_bet > 0),
    slots_odds        INTEGER NOT NULL DEFAULT 20  CHECK (slots_odds >= 2),
    slots_payout      BIGINT  NOT NULL DEFAULT 200 CHECK (slots_payout >= 0),
    slots_enabled     BOOLEAN NOT NULL DEFAULT TRUE,
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);
