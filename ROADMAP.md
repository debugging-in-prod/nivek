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
- `!refill`: grants 100 only when the chatter's balance is exactly 0.
- `!top`: one line with the channel's top 5 balances above 0
  (`Top coins: 1. alice 540, 2. bob 300, ...`); ties keep a stable order
  (the balance that changed least recently first, then chatter id). Read-only.
- Channel points buy coins (opt-in per channel). A streamer names one of their
  channel point rewards in `channel_currency_settings.channel_points_reward_id`
  (set by SQL; NULL or blank means off). Redeeming exactly that reward credits
  `floor(reward cost / channel_points_per_coin)` coins (default 100 points = 1
  coin; the remainder is discarded, and a reward cheaper than the rate credits
  nothing). Only `unfulfilled`/`fulfilled` redemptions count. Each redemption
  is credited at most once, keyed by (channel, redemption id). Nothing is
  posted to chat; the coins show in `!balance`. Redemptions only reach nivek for
  broadcasters with an active overlay device, because the overlay's EventSub
  subscription delivers them. Rule and details:
  `internal/libraries/slots/channel_points.go`.
- Deploy order: [docs/deploy-runbook.md](docs/deploy-runbook.md#feature-rollout-slots--bonus-currency).

**Follow-ups:**

- Overlay slot animation (separate overlay PR, consumes the `slots` payload).
- Settings dashboard UI for `channel_currency_settings` (unit name, amounts,
  odds, enable/disable, channel points reward and rate). Today the settings
  are table-only.
- Channel points without an overlay device: redemptions currently arrive only
  through the overlay's EventSub subscription.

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
- Nothing calls it yet: no ingest, relay, bot command or endpoint.
- Rollout: [docs/deploy-runbook.md](docs/deploy-runbook.md#feature-rollout-group-bits-goals).

**Next:**

- B2: wire Bits ingest (cheer, power-up, extension) to `AddContribution`.
