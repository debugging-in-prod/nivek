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
  (who reached the balance first, then chatter id). Read-only.
- Deploy order: [docs/deploy-runbook.md](docs/deploy-runbook.md#feature-rollout-slots--bonus-currency).

**Follow-ups:**

- Overlay slot animation (separate overlay PR, consumes the `slots` payload).
- Settings dashboard UI for `channel_currency_settings` (unit name, amounts,
  odds, enable/disable). Today the settings are table-only.
- Optional channel-point reward that buys currency.
- Leaderboard command.
