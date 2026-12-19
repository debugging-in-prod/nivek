# Roadmap

Short, factual notes on features in flight. Refactors are tracked separately in
[docs/standards/refactor-plan.md](docs/standards/refactor-plan.md).

## Bonus currency and slots

Twitch can't grant channel points, so nivek has its own per-channel currency.

**Shipped (nivek side):**

- Per-channel balances (`nivek.channel_currency_balance`), keyed by
  (channel, chatter) and never shared across channels, with an append-only
  ledger (`nivek.channel_currency_ledger`) and optional per-channel settings
  (`nivek.channel_currency_settings`). Defaults: `coins`, start 100, bet 10,
  1-in-20 win, payout 200, enabled.
- `!slots` / `!slots <amount>`: server-side spin (crypto/rand) with the bet
  debited atomically. A custom bet is 1 up to the chatter's balance; a win pays
  the channel's payout/bet ratio times the bet (20x by default). Wins reply in
  chat, and so does a spin the chatter can't afford (with a hint to bet less or
  `!refill`); losses stay silent. Win and lose spins are relayed to the overlay
  as the `slots` event kind (payload contract in
  [docs/OVERLAY_RELAY.md](docs/OVERLAY_RELAY.md#slots)).
- `!balance`: replies with the chatter's balance.
- `!refill`: grants 1000 (`slots.DefaultRefill`, hardcoded, not a channel
  setting) only when the chatter's balance is exactly 0, so a refill never
  leaves a balance above 1000. Start balance, bet, odds and payout are
  unchanged. Was 100; the command description in prod is updated by
  `database/prod-apply-refill-1000.sql` (no schema change).
- `!top`: one line with the channel's top 5 balances above 0
  (`Top coins: 1. alice 540, 2. bob 300, ...`); ties keep a stable order
  (the balance that changed least recently first, then chatter id). Read-only.
- Channel points buy coins (opt-in per channel). A streamer names one of their
  channel point rewards in `channel_currency_settings.channel_points_reward_id`
  (set from the dashboard panel or by SQL; NULL or blank means off).
  Redeeming exactly that reward credits
  `floor(reward cost / channel_points_per_coin)` coins (default 100 points = 1
  coin; the remainder is discarded, and a reward cheaper than the rate credits
  nothing). Only `unfulfilled`/`fulfilled` redemptions count. Each redemption
  is credited at most once, keyed by (channel, redemption id). Nothing is
  posted to chat; the coins show in `!balance`. Rule and details:
  `internal/libraries/slots/channel_points.go`.
- Channel points without an overlay device: a broadcaster with
  `channel_points_reward_id` set gets redemptions credited whether or not they
  run the overlay. core-api keeps a
  `channel.channel_points_custom_reward_redemption.add` webhook subscription on
  its existing overlay EventSub callback (`/api/overlay/eventsub`, secret
  `OVERLAY_EVENTSUB_SECRET`) for every such broadcaster, on top of the
  broadcasters with an active device. It is created on a dashboard settings
  save that sets a reward id, kept when the last device is revoked, deleted on
  a save that turns channel points off (if no device), and converged by the
  boot-time reconcile (which gives no-device broadcasters the redemption type
  only, not cheer/power-up). A redemption without a device is credited but not
  written to the overlay relay log. Same webhook, same credit code, so a
  redemption is credited at most once per (channel, redemption id) however it
  arrives. Not on the bot's `/eventsub`: Twitch allows one subscription per
  type + condition per app regardless of callback, so a second one would 409.
  OAuth: the broadcaster must have granted `channel:read:redemptions`, which
  dashboard sign-in already requests; a broadcaster who signed in before that
  scope existed gets a logged 403 and must sign in again (then re-save the
  settings or wait for the next core-api restart). No schema change, no new
  env var, no bot change. Off entirely when the overlay EventSub
  secret/callback are unset.
- Subscription lock (#310 follow-up): subscribe on device mint, unsubscribe
  on device revoke and the settings-save redemption sync now run one at a
  time per broadcaster (a shared in-process lock, `overlay.NewSubscriptionLocks`),
  read the device and channel-points state inside the lock, and re-check it
  right before any delete. A settings save racing a mint or revoke can no
  longer delete a redemption subscription that is still needed. The boot-time
  reconcile is unchanged (not under the lock).
- Settings hardening: a `channel_currency_settings` row edited by hand outside
  the dashboard's save bounds is applied and shown clamped to them (odds capped
  at 1,000,000, points per coin at 10^9, control characters in the unit name
  turned into spaces, a malformed reward id treated as off), so the dashboard
  can always save back what it shows.
- `!roulette <amount> <bet>` (e.g. `!roulette 100 red`, `!roulette 50 17`):
  one bet on a European single-zero wheel (0-36), spun server-side
  (crypto/rand) on the same balances, ledger and settings as `!slots`
  (follows `slots_enabled`). `<bet>` is `red` / `black` / `even` / `odd`
  (pays 2x gross) or a number 0-36 (straight, pays 36x gross); 0 is green and
  loses every outside bet. `<amount>` is 1 up to the balance. `!roulette <bet>
  <amount>` also works when the first reading is invalid; with two numbers
  the first is the amount. Chat matches `!slots`: a win gets one line
  (pocket and the gross payout credited, `+N`), a spin the chatter can't
  afford gets "you only have N" / the `!refill` hint, bad input gets a usage
  line, and losses, a disabled channel and errors are silent; default
  cooldowns like `!slots`, never retried. Ledger reasons `roulette_bet` /
  `roulette_win`, no schema change. Relayed as the `roulette` overlay kind
  ([contract](docs/OVERLAY_RELAY.md#roulette)). Seed row:
  `database/prod-apply-roulette-commands.sql`, after the deploy.
- Deploy order: [docs/deploy-runbook.md](docs/deploy-runbook.md#feature-rollout-slots--bonus-currency).
- Settings dashboard UI: a **Currency & Slots** panel in the Nuxt dashboard
  shows and saves every `channel_currency_settings` field (unit name, start
  balance, default bet, 1-in-N odds, payout, slots on/off, channel points
  reward id and points per coin). core-api `GET /currency/settings` (the
  defaults with `"configured": false` when there is no row) and
  `PUT /currency/settings` (replaces the whole row with one
  `INSERT ... ON CONFLICT DO UPDATE`), session auth, the channel is always the
  session user's linked Twitch id (broadcaster only). Validated server-side
  (`slots.NormalizeChannelSettingsRequest`, 400 with a message): name 1-32
  characters after trimming and control-character cleanup, start 0-10^12,
  bet 1-10^12, odds 2-1,000,000, payout 0-10^12, reward id blank (= off, stored
  NULL) or up to 64 of `[A-Za-z0-9_-]`, points per coin 1-10^9. A saved value
  applies to the next `!slots` / `!roulette` / redemption. Nothing posts to
  chat. No SQL, no bot change; core-api + web deploy only.
  The panel warns under the payout field when it is 0 (a win then credits
  nothing); 0 stays a valid value.

**Follow-ups:**

- Overlay slot animation (separate overlay PR, consumes the `slots` payload).
- Re-subscribe on sign-in: a broadcaster who re-authorizes to grant
  `channel:read:redemptions` only gets the subscription on their next settings
  save or core-api restart (the OAuth callback does not trigger it).

## Group Bits goals

A channel sets one Bits target; every cheer, power-up and Bits extension
purchase in the channel adds to it, and the goal unlocks once at the target.

**B1 (storage only, no behaviour yet):**

- Tables `nivek.bits_goal` (at most one `active` goal per channel; `unlocked`
  and `cancelled` are terminal, no re-arm) and `nivek.bits_goal_contribution`
  (one row per counted event, unique `source_event_id` for idempotency).
- Store in `internal/libraries/bitsgoals`: create / get active / cancel,
  `AddContribution` inside a caller's transaction (row-locked; replays count
  once; unlocks exactly once; contributions to a non-active goal are ignored
  and not recorded), and top contributors.
- Rollout: [docs/deploy-runbook.md](docs/deploy-runbook.md#feature-rollout-group-bits-goals).

**B2 (counting + overlay events, no chat):**

- Every newly ingested cheer, power-up and Bits extension purchase counts
  toward the channel's active goal, in the same transaction as the event's
  own dedupe (one counting point per source; a redelivery counts nothing).
  No active goal or Bits <= 0 is a no-op; anonymous cheers count, pooled
  under chatter id `anonymous`.
- The goal write runs under a `SAVEPOINT` with panic recovery: a goal failure
  is logged and only that contribution is skipped; cheers, power-ups and
  extension purchases are stored, acknowledged and relayed exactly as before.
- New overlay relay kinds `goal` (full goal state, per counted contribution)
  and `goal_unlocked` (exactly once per goal), written for broadcasters with an
  active overlay device and pushed after commit. After `ready` the relay also
  sends the current goal (active, or unlocked within 10 minutes) as an
  unsequenced `goal` frame. Contract and old-overlay behaviour:
  [docs/OVERLAY_RELAY.md](docs/OVERLAY_RELAY.md#goal-and-goal_unlocked).
- Nothing is posted to Twitch chat; before B3 a goal could only be created by
  SQL. No new SQL: B1's `prod-apply-bits-goals.sql` must already be
  applied; B2 only needs the core-api restart a deploy does.

**B3 (`!goal` chat command, mods/broadcaster only):**

- `!goal` shows the active goal in one line
  (`Goal: Chaos Mode 250/500 Bits (50%). Top: alice 120, Anonymous 90, bob 80`,
  top 3), or `Goal unlocked: <title> (<current>/<target>)` for a goal that
  unlocked in the last 10 minutes, or how to set one.
- `!goal <bits> <effect> <title>` (e.g. `!goal 500 chaos Chaos Mode`) starts a
  goal: bits 1..1,000,000,000, effect one `[a-z0-9_-]` token (lowercased, at
  most 64), title at most 100 characters (control characters stripped). One
  active goal per channel; a second create gets
  `A goal is already active (250/500). !goal cancel first.`
- `!goal cancel` cancels the active goal. Unlocked goals are never touched; a
  goal still ends when it unlocks (no re-arm).
- Non-mods get no reply at all. Every reply goes through the cooldown gate
  (5s row cooldown; mods are held to the 2s floor) and the reply sanitiser.
  Nothing is posted unprompted (the overlay shows the unlock). A core-api
  failure is logged and silent.
- core-api endpoints (bot HMAC): `GET /bot/goal`, `POST /bot/goal`,
  `POST /bot/goal/cancel`, backed by `bitsgoals.Store`. Counting is unchanged.
- Follow-up: a successful create or cancel also appends and pushes a full-state
  `goal` relay frame (`status` `active` / `cancelled`, id
  `goal:<id>:active` / `goal:<id>:cancelled`), in the same transaction as the
  goal write and pushed after commit, gated on an active overlay device. The
  overlay stops showing a cancelled goal right away. No-op calls push nothing,
  and a failed append or push never fails the command. See
  [docs/OVERLAY_RELAY.md](docs/OVERLAY_RELAY.md#goal-frames-on-goal-create-and-cancel).
  No SQL, no bot change; core-api deploy only.
- `!goal add <bits>` (broadcaster only; mods and viewers get no reply) adds
  test Bits to the active goal without real Bits or EventSub, so the
  broadcaster can test progress and the unlock on stream. Bits are plain
  digits 1..1,000,000,000 (`bitsgoals.MaxManualAdd`, equal to the largest goal
  target, so one add can finish any goal); anything else gets one usage line.
  Replies once: `Test add +100: Chaos Mode 350/500 Bits (70%).`,
  `Test add +300: Chaos Mode unlocked (550/500 Bits)!`, or the usual
  `No Bits goal is active...`. core-api `POST /bot/goal/add` →
  `GoalManager.Add` → `overlayrelay.Service.AddToGoal`: the same
  `AddContribution` (row lock, unlock once) and the same `goal` /
  `goal_unlocked` frames as real Bits, under the ingest lock. **Decision: no
  schema change.** The add is a contribution row under the reserved chatter id
  `manual` with key `manual:<chat message id>` (idempotent per message) and
  `source` `cheer` (the CHECK only allows real sources); `TopContributors`
  excludes `manual`, so a test add never shows in "Top:", the dashboard, or
  the unlock thank-you, while contribution rows still sum to `current`. No
  SQL; core-api deploy plus a bot restart. See
  [docs/OVERLAY_RELAY.md](docs/OVERLAY_RELAY.md#broadcaster-test-adds-goal-add).
- Anonymous contributions are labelled: `bitsgoals.Contributor` has an
  `anonymous` flag and `DisplayName()` (`Anonymous`), never a login.
- Rollout: [docs/deploy-runbook.md](docs/deploy-runbook.md#b3-goal-chat-command)
  (code first, then `database/prod-apply-goal-command.sql`).

**Next:**

- B4: overlay goal bar (separate overlay PR, consumes `goal` /
  `goal_unlocked`).
- B5: overlay unlock effect plus an on-screen thank-you to the goal's top
  contributor. nivek part done: `goal_unlocked` now carries an optional
  `top_contributor` (`name`, `bits`, `anonymous`), computed in the unlocking
  contribution's transaction with the `TopContributors` order; a failed lookup
  is logged and the field omitted, never costing the contribution. Other goal
  frames are unchanged. See
  [docs/OVERLAY_RELAY.md](docs/OVERLAY_RELAY.md#goal-and-goal_unlocked).
  No SQL, no bot change; core-api deploy only. The overlay side (effect +
  thank-you) is a separate overlay PR.
- B6 (dashboard part done): a **Bits Goal** panel in the Nuxt dashboard shows
  the active goal (title, effect, progress, top 3) and creates or cancels it.
  core-api `GET /goal`, `POST /goal` (409 when one is active),
  `DELETE /goal` (404 when none), session auth, the channel is always the
  session user's linked Twitch id (broadcaster only: the dashboard has no mod
  concept; mods keep `!goal`). Show/create/cancel logic moved into
  `overlayrelay.GoalManager`, called by both these endpoints and `/bot/goal`,
  so the validation and the overlay `goal` frame are identical. Nothing posts
  to chat. No SQL, no bot change; core-api + web deploy only.
- B7 / Task 3 (done): the **Twitch Extension panel** shows the goal above the
  Bits products: title, current/target Bits, a progress bar, the unlocked
  state and the top 3 contributors (display names only; `Anonymous` for the
  pool), hidden when there is no goal. core-api
  `GET /overlay/extension/goal` returns the same answer as `!goal` and
  `GET /goal` (active goal + top 3, else a goal unlocked in the last
  10 minutes with an empty top list, else `{"goal": null, "top": []}`),
  trimmed to `title`, `target`, `current`, `status`, `unlocked_at` and
  `top[].name/bits/anonymous` (no ids, no effect key). Authenticated by the
  viewer's Extension identity token (`Authorization: Bearer`, verified with
  `OVERLAY_EXTENSION_SECRET` like the Bits receipt endpoint; logged-out
  viewers work); the channel is the token's `channel_id`, never a request
  parameter. 401 without a bearer, 403 for a bad token, 503 when the
  extension isn't configured. Cached 5 s per channel so every open panel costs
  at most one goal lookup per channel per 5 s. The panel loads it on
  authorize, right after an accepted Bits receipt (and again 6 s later, past
  the cache), and every 30 s while visible. No SQL, no schema change, no bot
  change; core-api deploy, then upload the new `twitch-extension/` files as a
  new extension version (same allowlisted domain, so no console URL change).

## Parked ideas

Future ideas, written down so they aren't lost. Nothing here is being built.

### Headless CLI control (parked, needs Kevin's go-ahead)

- **Status:** not started; needs Kevin's go-ahead.
- **Concept:** a local socket or port the live overlay listens on, so terminal
  commands can trigger effects, change settings, and query state.
- **Requirements:** applies uniformly across the whole system (overlay and
  nivek), and preserves connection reliability so it never drops mid-stream.
  Kevin isn't sure about opening it up yet.
- **Current state:** no CLI exists; overlay `start.sh` passes args straight to
  Godot, test scripts fire effects only in headless runs, and nivek reaches
  the overlay only through Twitch events, the Extension, and chat commands.
- **Open questions:** localhost-only binding and auth, how it relates to the
  nivek relay, and a command set shared with chat commands.

### ESPN football tracker (parked, needs Kevin's go-ahead)

- **Status:** not started; needs Kevin's go-ahead.
- **Concept:** nivek follows one college football team picked by the streamer
  or mods (e.g. Alabama), pulls live game updates from ESPN's public
  scoreboard JSON
  (<https://site.api.espn.com/apis/site/v2/sports/football/college-football/scoreboard?week=9&seasontype=2>),
  and the overlay plays effects on key events like a touchdown, including
  something silly.
- **Requirements:** selective team following, live ESPN updates, overlay
  effects for key events, and streamer/mod control over which team. Kevin
  knows of no other Twitch bot or overlay with football integration, so it
  would be novel.
- **Open questions:** the ESPN endpoint is unofficial with no documented terms
  or rate limits, poll interval, how to detect touchdowns from score deltas or
  play data, how it reaches the overlay (likely as a new relay kind), and the
  chat command shape for setting the team.
