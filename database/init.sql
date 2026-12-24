-- Create a schema for the project
create SCHEMA IF NOT EXISTS nivek;

-- Application-level table
-- contains information unique to the bot itself
create TABLE IF NOT EXISTS nivek.app (
    id SERIAL PRIMARY KEY,
    last_wiped_at TIMESTAMP
);

-- Create users table
-- this table will represent every channel the twitch bot should join. The "users" of the twitch bot.
-- New rows are created via Twitch OAuth (twitch_id is canonical). The legacy
-- email/password columns are kept nullable so pre-OAuth rows continue to load,
-- but no new flow writes to them.
CREATE TABLE IF NOT EXISTS nivek.users (
    id SERIAL PRIMARY KEY,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    twitch_id VARCHAR(64) UNIQUE,
    twitch_login VARCHAR(50),
    twitch_display_name VARCHAR(100),
    bot_opt_in BOOLEAN NOT NULL DEFAULT FALSE,
    is_live BOOLEAN NOT NULL DEFAULT FALSE,
    -- Per-stream key (our own UUID), minted on each go-live. Used to tell which
    -- broadcast is currently live so auto-shout de-dup survives a bot restart.
    stream_key TEXT
);

CREATE TABLE IF NOT EXISTS nivek.command (
    id SERIAL PRIMARY KEY,

    -- identity / dispatch
    trigger       TEXT NOT NULL,
    kind          TEXT NOT NULL DEFAULT 'builtin'
                    CHECK (kind in ('builtin', 'custom')),
    handler_key   TEXT, -- require iff kind='builtin'
    response_tmpl TEXT, -- template - required iff kind='custom'
    description   TEXT NOT NULL DEFAULT '', -- description for the /commands page on the website

    -- scope (hook for per-channel CUSTOM commands later; every row is 'global' for now)
    scope             TEXT NOT NULL DEFAULT 'global'
                        CHECK (scope IN ('global', 'channel')),
    channel_twitch_id VARCHAR(64), -- NULL for global; set for channel-custom

    -- DEFAULT behavior - will be used for per-channel-command settings (future table: channel_command_settings)
    enabled       BOOLEAN NOT NULL DEFAULT TRUE,
    min_role      TEXT    NOT NULL DEFAULT 'everyone'
                    CHECK (min_role IN ('everyone', 'sub', 'vip', 'mod', 'broadcaster')),
    cooldown_secs INTEGER NOT NULL DEFAULT 0 CHECK (cooldown_secs >= 0),
    -- per-channel use counter for channel custom commands (the ${count} response variable)
    use_count     INTEGER NOT NULL DEFAULT 0,

    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),

    -- builtins carry a handler key; customs carry a template
    CONSTRAINT commands_kind_payload CHECK (
        (kind = 'builtin' AND handler_key IS NOT NULL AND response_tmpl IS NULL) OR
        (kind = 'custom'  AND response_tmpl IS NOT NULL AND handler_key IS NULL)
    ),
    -- global rows are channel-less; channel rows name a channel
    CONSTRAINT commands_scope_channel CHECK (
        (scope = 'global'  AND channel_twitch_id IS NULL) OR
        (scope = 'channel' AND channel_twitch_id IS NOT NULL)
    )
);

CREATE UNIQUE INDEX IF NOT EXISTS command_global_trigger_uk
  ON nivek.command (trigger) WHERE scope = 'global';
CREATE UNIQUE INDEX IF NOT EXISTS command_channel_trigger_uk
  ON nivek.command (channel_twitch_id, trigger) WHERE scope = 'channel';
-- Additive: older databases predate use_count.
ALTER TABLE nivek.command ADD COLUMN IF NOT EXISTS use_count INTEGER NOT NULL DEFAULT 0;

-- Seed the global built-ins. handler_key MUST match a key in the bot's
-- builtinRegistry (internal/libraries/twitchbot/bot.go) — the bot links each
-- trigger to its Go handler via this string, and an unknown key fails the bot
-- at boot. ON CONFLICT keeps this idempotent against the unique trigger index.
INSERT INTO nivek.command (trigger, kind, handler_key, min_role, description) VALUES
    ('!dad',        'builtin', 'dad_roll',    'everyone', 'Rolls a random dad joke. Rate-limited per stream so it stays fun, not spammy.'),
    ('!fish',       'builtin', 'fish',        'everyone', 'Cast a line and reel in a random catch — builds up your fishing score over time.'),
    ('!bread',      'builtin', 'bread',       'everyone', 'Bump the channels communal bread counter. 🍞'),
    ('!lurk',       'builtin', 'lurk',        'everyone', 'Let the streamer know youre sticking around in the background.'),
    ('!joinme',     'builtin', 'join_me',     'everyone', 'Have the bot join YOUR channel. In channels other than the bots home chats, mention the bot: @peanutbudderbot !joinme'),
    ('!banish',     'builtin', 'banish',      'mod',      'Remove the bot from your channel (kept your data — just opts out). Broadcaster or moderator only.'),
    ('!pbcommands', 'builtin', 'pb_commands', 'everyone', 'Drops a link to this very page in chat.'),
    ('!newpromo',   'builtin', 'new_promo',   'mod',      'Set a recurring message the bot re-posts while youre live (broadcaster/mods only). Create one with "!newpromo 30m <message>". Replace your most recent message with "!newpromo edit-last <interval> <new message>" (e.g. !newpromo edit-last 20m New text here), or remove it with "!newpromo delete-last". Full management is on the dashboard.'),
    ('!stalk',      'builtin', 'stalk',       'everyone', 'Quotes the last chat message from the chatter this channel is stalking. Anyone can run it; mods/broadcaster pick the target with "!stalk set <username>" (or from the dashboard) and clear it with "!stalk clear".'),
    ('!hangman',    'builtin', 'hangman',     'everyone', 'Starts a new game of Hangman. The game will be printed out in text line by line, and make a guess by typing the command followed by the letter you are guessing (ie: "!hangman H")'),
    ('!so',         'builtin', 'so',          'mod',      'Shout out another channel (broadcaster/mods only). Usage: "!so <username>". Posts the same Twitch announcement the auto-shout system sends.'),
    ('!translate',  'builtin', 'translate',   'mod',      'Translate a message between English and Japanese (mods only). Usage: "!translate <message>". Auto-detects EN vs JA and translates to the other.')
ON CONFLICT (trigger) WHERE scope = 'global' DO NOTHING;

-- Info commands (Helix reads, ~60s cached). Seeded with a 10s cooldown each.
INSERT INTO nivek.command (trigger, kind, handler_key, min_role, cooldown_secs, description) VALUES
    ('!uptime',     'builtin', 'uptime',     'everyone', 10, 'Shows how long the stream has been live, or that the channel is offline.'),
    ('!followage',  'builtin', 'followage',  'everyone', 10, 'Shows how long you (or "!followage <user>") have followed this channel. Needs the bot to be a mod here.'),
    ('!accountage', 'builtin', 'accountage', 'everyone', 10, 'Shows how old your Twitch account (or "!accountage <user>") is.'),
    ('!game',       'builtin', 'game',       'everyone', 10, 'Shows the category the channel is currently streaming.'),
    ('!title',      'builtin', 'title',      'everyone', 10, 'Shows the channel''s current stream title.')
ON CONFLICT (trigger) WHERE scope = 'global' DO NOTHING;

-- !quote ships with an explicit 5s cooldown (global and per-user windows).
INSERT INTO nivek.command (trigger, kind, handler_key, min_role, cooldown_secs, description) VALUES
    ('!quote',      'builtin', 'quote',       'everyone', 5, 'Channel quotes. "!quote" for a random one, "!quote <n>" for a specific one. Mods/broadcaster add with "!quote add <text>" (max 300 chars) and remove with "!quote del <n>".')
ON CONFLICT (trigger) WHERE scope = 'global' DO NOTHING;

-- !cmd: mods/broadcaster manage the channel's custom commands from chat
-- ("!cmd add|edit|del"). Separate INSERT so it can carry its own cooldown_secs.
INSERT INTO nivek.command (trigger, kind, handler_key, min_role, cooldown_secs, description) VALUES
    ('!cmd', 'builtin', 'cmd', 'mod', 3, 'Manage this channel''s custom commands from chat (broadcaster/mods only). "!cmd add !trigger <response>", "!cmd edit !trigger <response>", "!cmd del !trigger".')
ON CONFLICT (trigger) WHERE scope = 'global' DO NOTHING;

-- !slots / !balance (per-channel bonus currency). Seeded here for FRESH
-- databases only: init.sql runs once, when a database is created, so the
-- binary reading these rows is always one that has the 'slots' and 'balance'
-- handlers. Production gets the rows from
-- database/prod-apply-slots-commands.sql, applied only after the new binary is
-- deployed and the bot restarted. !slots uses the default cooldowns (0 = 5s
-- global / 15s per user); !balance has an explicit 10s.
INSERT INTO nivek.command (trigger, kind, handler_key, min_role, cooldown_secs, description) VALUES
    ('!slots',   'builtin', 'slots',   'everyone', 0,  'Spin the slot machine with this channel''s bonus currency (coins by default). By default every chatter starts with 100, a spin costs 10, and 1 in 20 spins pays 200. Wins are announced in chat; other spins only show on the streamer''s overlay. Balances are per channel.'),
    ('!balance', 'builtin', 'balance', 'everyone', 10, 'Shows how much of this channel''s bonus currency you have. Your first !balance or !slots gives you the starting amount.')
ON CONFLICT (trigger) WHERE scope = 'global' DO NOTHING;

-- !refill: grants 1000 of the channel's currency only at a balance of exactly
-- 0. Same fresh-database-only reasoning as above; production gets the row from
-- database/prod-apply-slots-refill.sql, applied only after the new binary is
-- deployed and the bot restarted. The 100 -> 1000 description change reached
-- production through database/prod-apply-refill-1000.sql.
INSERT INTO nivek.command (trigger, kind, handler_key, min_role, cooldown_secs, description) VALUES
    ('!refill', 'builtin', 'refill', 'everyone', 10, 'Out of this channel''s bonus currency? !refill gives you 1000 more, but only when your balance is exactly 0. Balances are per channel.')
ON CONFLICT (trigger) WHERE scope = 'global' DO NOTHING;

-- !top: one chat line with the channel's top 5 balances. Same
-- fresh-database-only reasoning as above; production gets the row from
-- database/prod-apply-top-builtin.sql, applied only after the new binary is
-- deployed and the bot restarted. 30s cooldown: a leaderboard changes slowly.
INSERT INTO nivek.command (trigger, kind, handler_key, min_role, cooldown_secs, description) VALUES
    ('!top', 'builtin', 'top', 'everyone', 30, 'Shows the top 5 balances of this channel''s bonus currency (coins by default). Balances are per channel.')
ON CONFLICT (trigger) WHERE scope = 'global' DO NOTHING;

-- !roulette: one bet on a single-zero roulette wheel with the same per-channel
-- currency as !slots. Same fresh-database-only reasoning as above; production
-- gets the row from database/prod-apply-roulette-commands.sql, applied only
-- after the new binary is deployed and the bot restarted. cooldown_secs 0 =
-- the bot's defaults (5s global / 15s per user), like !slots.
INSERT INTO nivek.command (trigger, kind, handler_key, min_role, cooldown_secs, description) VALUES
    ('!roulette', 'builtin', 'roulette', 'everyone', 0, 'Bet this channel''s bonus currency on a roulette wheel (0-36, single zero). "!roulette <amount> <bet>" where <bet> is red, black, even, odd (pays 2x) or a number 0-36 (pays 36x), e.g. "!roulette 100 red". 0 loses red/black/even/odd. Balances are per channel.')
ON CONFLICT (trigger) WHERE scope = 'global' DO NOTHING;

-- !goal: mods/broadcaster create, show and cancel the channel's group Bits
-- goal from chat. Same fresh-database-only reasoning as above; production
-- gets the row from database/prod-apply-goal-command.sql, applied only after
-- the new binary is deployed and the bot restarted. min_role 'mod' is shown
-- on the commands page; the bot enforces it in the handler. 5s cooldown.
INSERT INTO nivek.command (trigger, kind, handler_key, min_role, cooldown_secs, description) VALUES
    ('!goal', 'builtin', 'goal', 'mod', 5, 'Group Bits goal (broadcaster/mods only). "!goal" shows progress and top contributors, "!goal <bits> <effect> <title>" starts one (e.g. "!goal 500 chaos Chaos Mode"), "!goal cancel" cancels it. Every cheer, power-up and Bits extension purchase counts; the goal unlocks once at its target.')
ON CONFLICT (trigger) WHERE scope = 'global' DO NOTHING;

CREATE TABLE IF NOT EXISTS nivek.channel_command_settings (
    channel_twitch_id VARCHAR(64) NOT NULL,
    command_id        INTEGER NOT NULL REFERENCES nivek.command(id) ON DELETE CASCADE,
    enabled           BOOLEAN, -- NULL = inherit command.enabled
    min_role          TEXT,    -- NULL = inherit command.min_role
    cooldown_secs     INTEGER, -- NULL = inherit command.cooldown_secs
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (channel_twitch_id, command_id)
);

CREATE INDEX IF NOT EXISTS channel_command_settings_command_id_idx
  ON nivek.channel_command_settings (command_id);

-- Per-channel On/Off switches for bot activities that have no command of their
-- own (mirrors database/prod-apply-activity-settings.sql). No row = on.
-- !dad, !fish, !stalk and !goal use channel_command_settings.enabled instead.
CREATE TABLE IF NOT EXISTS nivek.channel_activity_settings (
    channel_twitch_id VARCHAR(64) PRIMARY KEY,
    autoshout_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Recurring custom messages ("promos" / timers). One promo per channel
-- (broadcaster_id is UNIQUE). The bot re-posts `message` in `channelname`
-- (a lowercased Twitch login) every `interval_seconds` while that channel is
-- live. Broadcasters/mods create them from chat with `!newpromo <interval>
-- <message>`, or manage them from the dashboard.
CREATE TABLE IF NOT EXISTS nivek.promo (
    id SERIAL PRIMARY KEY,
    channelname      VARCHAR(50) NOT NULL,
    broadcaster_id   VARCHAR(64) NOT NULL UNIQUE,
    message          TEXT NOT NULL,
    interval_seconds INTEGER NOT NULL DEFAULT 1800
                       CHECK (interval_seconds >= 60 AND interval_seconds <= 86400),
    enabled          BOOLEAN NOT NULL DEFAULT TRUE,
    -- Chat-activity gate: the promo only posts once this many non-bot chat
    -- lines have been seen in the channel since its last post (0 = no
    -- activity requirement; the channel must still be live).
    min_chat_lines   INTEGER NOT NULL DEFAULT 5
                       CHECK (min_chat_lines >= 0 AND min_chat_lines <= 1000),
    created_at TIMESTAMP NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMP NOT NULL DEFAULT NOW()
);
ALTER TABLE nivek.promo ADD COLUMN IF NOT EXISTS min_chat_lines INTEGER NOT NULL DEFAULT 5
    CHECK (min_chat_lines >= 0 AND min_chat_lines <= 1000);
CREATE INDEX IF NOT EXISTS promo_channelname_idx ON nivek.promo (channelname);

-- Per-channel !stalk target. One row per channel (the chatter currently being
-- stalked). Mods/broadcaster set it from chat with `!stalk set <username>` or
-- from the dashboard; anyone can then run `!stalk` to quote that chatter's last
-- message. last_message is persisted so a bot restart can still quote it. The
-- bot loads this row on go-live and only records that chatter in memory.
CREATE TABLE IF NOT EXISTS nivek.stalk (
    id SERIAL PRIMARY KEY,
    channelname   VARCHAR(50) NOT NULL,
    target_login  VARCHAR(50) NOT NULL,
    set_by        VARCHAR(50),
    last_message  TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMP NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMP NOT NULL DEFAULT NOW(),
    CONSTRAINT stalk_channel_uk UNIQUE (channelname)
);
ALTER TABLE nivek.stalk ADD COLUMN IF NOT EXISTS last_message TEXT NOT NULL DEFAULT '';

-- Per-channel !quote collection. quote_number is the per-channel number chatters
-- see and type (#1, #2, ...); the bot assigns max+1 on add. game is optional.
CREATE TABLE IF NOT EXISTS nivek.quote (
    id SERIAL PRIMARY KEY,
    channel_twitch_id VARCHAR(64) NOT NULL,
    quote_number      INTEGER NOT NULL CHECK (quote_number > 0),
    text              TEXT NOT NULL,
    added_by          VARCHAR(50) NOT NULL DEFAULT '',
    game              TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT quote_channel_number_uk UNIQUE (channel_twitch_id, quote_number)
);

-- Per-channel bonus currency for !slots / !balance (mirrors
-- database/prod-apply-slots.sql). A balance is per (channel, chatter) and never
-- shared across channels; it is created lazily with the starting grant.
-- CHECK (balance >= 0) is the last line of defence.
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
-- change ('start_grant', 'slots_bet', 'slots_win', 'slots_refill'). Deltas sum
-- to the balance.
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

-- Channel points -> coins idempotency (mirrors
-- database/prod-apply-channel-points-coins.sql): a redemption credit carries
-- its Twitch redemption id, and the partial unique index allows one credit per
-- (channel, redemption id). Other rows leave redemption_id NULL.
ALTER TABLE nivek.channel_currency_ledger ADD COLUMN IF NOT EXISTS redemption_id TEXT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS channel_currency_ledger_redemption_uniq
  ON nivek.channel_currency_ledger (channel_twitch_id, redemption_id)
  WHERE redemption_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS channel_currency_ledger_chatter_idx
  ON nivek.channel_currency_ledger (channel_twitch_id, chatter_twitch_id, created_at);

-- !top reads a channel's highest balances (mirrors
-- database/prod-apply-top-builtin.sql).
CREATE INDEX IF NOT EXISTS channel_currency_balance_top_idx
  ON nivek.channel_currency_balance (channel_twitch_id, balance DESC);

-- Optional per-channel settings; no row means the Go defaults ('coins', start
-- 100, bet 10, 1-in-20, payout 200, enabled). slots_odds is N in 1-in-N.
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
-- Channel points buy coins (mirrors database/prod-apply-channel-points-coins.sql).
-- Opt-in: channel_points_reward_id NULL/blank = off. A redemption of exactly
-- that reward credits floor(reward cost / channel_points_per_coin) coins.
ALTER TABLE nivek.channel_currency_settings ADD COLUMN IF NOT EXISTS channel_points_reward_id TEXT NULL;
ALTER TABLE nivek.channel_currency_settings ADD COLUMN IF NOT EXISTS channel_points_per_coin INTEGER NOT NULL DEFAULT 100
    CHECK (channel_points_per_coin > 0);

-- Group Bits goals, storage only (mirrors database/prod-apply-bits-goals.sql).
-- At most one 'active' goal per channel (partial unique index); 'unlocked' and
-- 'cancelled' are terminal. current only grows. A contribution counts at most
-- once per source_event_id.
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

-- Migrate the bot's original hardcoded self-promo (previously a Go ticker in
-- twitchbot.runPromotionMessageLoop) into a normal promo row so every recurring
-- message flows through one path. Idempotent on the leading message text.
INSERT INTO nivek.promo (channelname, broadcaster_id, message, interval_seconds)
SELECT 'timallenfanclubofficial',
       u.twitch_id,
       'Test out my bot! Use !joinme to have it join your channel. Get rid of it with !banish, and check out https://peanutbudderbot.com for configuration options. The bot is open source, so feel free to contribute, fork, or just learn about it at https://github.com/debugging-in-prod/nivek',
       1800
FROM nivek.users u
WHERE u.twitch_login = 'timallenfanclubofficial'
  AND u.twitch_id IS NOT NULL
  AND NOT EXISTS (
    SELECT 1 FROM nivek.promo p
    WHERE p.channelname = 'timallenfanclubofficial'
      AND p.message LIKE 'Test out my bot!%'
);


-- Idempotent upgrades for any existing database that pre-dates the Twitch
-- OAuth migration. `IF NOT EXISTS` keeps re-runs safe and lets older rows stay
-- valid with NULL twitch_* values until the user signs in via Twitch again.
-- Guarded: fresh databases never had the legacy username column, and an
-- unconditional ALTER aborts init under ON_ERROR_STOP (the postgres image
-- entrypoint runs this file that way).
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM information_schema.columns
               WHERE table_schema = 'nivek' AND table_name = 'users' AND column_name = 'username') THEN
        ALTER TABLE nivek.users ALTER COLUMN username DROP NOT NULL;
    END IF;
END $$;
ALTER TABLE nivek.users ADD COLUMN IF NOT EXISTS twitch_id VARCHAR(64) UNIQUE;
ALTER TABLE nivek.users ADD COLUMN IF NOT EXISTS twitch_login VARCHAR(50);
ALTER TABLE nivek.users ADD COLUMN IF NOT EXISTS stream_key TEXT;
ALTER TABLE nivek.users ADD COLUMN IF NOT EXISTS twitch_display_name VARCHAR(100);
ALTER TABLE nivek.users ADD COLUMN IF NOT EXISTS bot_opt_in BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE nivek.users ADD COLUMN IF NOT EXISTS is_live BOOLEAN NOT NULL DEFAULT FALSE;

-- Table to track fishing scores per user
create TABLE IF NOT EXISTS nivek.fish_score (
    id SERIAL PRIMARY KEY,
    channelname VARCHAR(255) NOT NULL,
    chattername VARCHAR(255) NOT NULL,
    score INT NOT NULL DEFAULT 0,
    fish JSONB NOT NULL DEFAULT '[]',
    trash_caught INT NOT NULL DEFAULT 0,
    times_fished INT NOT NULL DEFAULT 0,
    created_at TIMESTAMP NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMP NOT NULL DEFAULT NOW(),

    -- Composite unique constraint
    CONSTRAINT unique_user_chatter UNIQUE (channelname, chattername)
);

-- Per-channel command-usage analytics (issue #177). One row per (channel,
-- trigger, UTC day); the bot counts dispatched commands in memory and core-api
-- upserts the batched counts (uses = uses + n). Read by the public stats
-- endpoint (top channels over the last 30 days), filtered by day.
CREATE TABLE IF NOT EXISTS nivek.command_usage (
    channel_twitch_id VARCHAR(64) NOT NULL,
    channel_login     VARCHAR(50) NOT NULL DEFAULT '',
    trigger           TEXT NOT NULL,
    day               DATE NOT NULL,
    uses              INTEGER NOT NULL DEFAULT 0 CHECK (uses >= 0),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (channel_twitch_id, trigger, day)
);
CREATE INDEX IF NOT EXISTS command_usage_day_idx ON nivek.command_usage (day);

-- Table to track bread counts
create TABLE IF NOT EXISTS nivek.bread (
    id SERIAL PRIMARY KEY,
    user_id INT NOT NULL,
    chattername VARCHAR(255) NOT NULL,
    count INT DEFAULT 0,
    created_at TIMESTAMP NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMP NOT NULL DEFAULT NOW(),

    -- Composite unique constraint
    CONSTRAINT unique_bread_user_chatter UNIQUE (user_id, chattername)
);

-- Auto shoutout whitelist system
CREATE TABLE IF NOT EXISTS nivek.auto_shout (
    id SERIAL PRIMARY KEY,
    chattername VARCHAR(255) NOT NULL,
    shout_count int NOT NULL DEFAULT 0,
    created_at TIMESTAMP NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMP NOT NULL DEFAULT NOW(),
    -- Broadcaster's Twitch user id. Replaced the original channelname column;
    -- the bot fetches a channel's shoutout list by broadcaster id on go-live.
    twitch_id INTEGER NOT NULL DEFAULT 0,
    -- The users.stream_key value at the moment this chatter was last shouted.
    -- Compared against the broadcaster's current stream_key to skip re-shouting
    -- within the same stream (survives a bot restart).
    stream_key TEXT
);
ALTER TABLE nivek.auto_shout ADD COLUMN IF NOT EXISTS stream_key TEXT;

-- Per-stream, per-chatter !dad roll tally. roll_count is scoped to the stream
-- identified by stream_key (the users.stream_key value stamped when the count was
-- last touched), so a new go-live resets everyone's allotment. Persisted so the
-- bot's in-memory rate-limit counters survive a restart mid-stream.
CREATE TABLE IF NOT EXISTS nivek.dad_usage (
    id SERIAL PRIMARY KEY,
    twitch_id INTEGER NOT NULL,
    chattername TEXT NOT NULL,
    roll_count INTEGER NOT NULL DEFAULT 0,
    stream_key TEXT,
    created_at TIMESTAMP NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMP NOT NULL DEFAULT NOW(),

    CONSTRAINT dad_usage_twitch_chatter_unique
    UNIQUE (twitch_id, chattername)
);

CREATE TABLE IF NOT EXISTS nivek.bread (
    id SERIAL PRIMARY KEY,
    channelname VARCHAR(255) NOT NULL,
    chattername VARCHAR(255) NOT NULL,
    bread_count int NOT NULL DEFAULT 0,
    updated_at TIMESTAMP NOT NULL DEFAULT NOW(),
    created_at TIMESTAMP NOT NULL DEFAULT NOW(),

    CONSTRAINT bread_channel_chatter_unique
    UNIQUE (channelname, chattername)
);

CREATE TABLE lurk (
    id SERIAL PRIMARY KEY,
    channelname   TEXT NOT NULL,
    chattername   TEXT NOT NULL,
    lurk_count    INTEGER NOT NULL DEFAULT 0,
    updated TIMESTAMP NOT NULL DEFAULT NOW(),
    created TIMESTAMP NOT NULL DEFAULT NOW(),

    -- Composite unique constraint
    CONSTRAINT unique_lurker UNIQUE (channelname, chattername)
);

-- !dad responses. Global rows (is_global = TRUE, channelname NULL) are the shared
-- defaults available in every channel; per-channel rows are that channel's own
-- additions. A !dad roll picks randomly from (globals + the channel's own rows).
CREATE TABLE IF NOT EXISTS dad_response (
    id SERIAL PRIMARY KEY,
    channelname VARCHAR(50),
    response TEXT NOT NULL,
    is_global BOOLEAN NOT NULL DEFAULT FALSE,
    use_count INTEGER NOT NULL DEFAULT 0,
    updated_at TIMESTAMP NOT NULL DEFAULT NOW(),
    created_at TIMESTAMP NOT NULL DEFAULT NOW()
);

-- One response per channel; globals are unique on the text alone.
CREATE UNIQUE INDEX IF NOT EXISTS dad_response_channel_uniq
    ON dad_response (channelname, response) WHERE NOT is_global;
CREATE UNIQUE INDEX IF NOT EXISTS dad_response_global_uniq
    ON dad_response (response) WHERE is_global;

-- Seed the original hardcoded !dad lines as shared global defaults (idempotent).
INSERT INTO dad_response (channelname, response, is_global)
SELECT NULL, v.response, TRUE
FROM (VALUES
    ('still out getting milk!'),
    ('I need you to blow in this breathalyzer so we can go back to your moms house'),
    ('wrong kid died')
) AS v(response)
WHERE NOT EXISTS (
    SELECT 1 FROM dad_response d WHERE d.is_global AND d.response = v.response
);

CREATE TABLE IF NOT EXISTS hangman (
    id SERIAL PRIMARY KEY,
    channelname VARCHAR(50) NOT NULL UNIQUE,
    word VARCHAR(50),
    guesses VARCHAR(51) -- comma-delimited list of letters guessed
);

-- The Twitch user token each broadcaster granted at sign-in, used by core-api
-- for the overlay's outbound Twitch calls (/api/overlay/twitch/*,
-- docs/OVERLAY_API.md). access_token and refresh_token are sealed with
-- AES-256-GCM under a key derived from TWITCH_CLIENT_SECRET, never plaintext.
-- scopes is what the broadcaster granted, space-separated. The row goes with
-- the user.
CREATE TABLE IF NOT EXISTS nivek.twitch_user_token (
    user_id        INTEGER PRIMARY KEY REFERENCES nivek.users(id) ON DELETE CASCADE,
    twitch_user_id VARCHAR(64) NOT NULL,
    access_token   TEXT NOT NULL,
    refresh_token  TEXT NOT NULL,
    scopes         TEXT NOT NULL DEFAULT '',
    expires_at     TIMESTAMPTZ NOT NULL,
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
