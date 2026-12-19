# Roadmap

Open and parked work only. Refactors are tracked separately in
[docs/standards/refactor-plan.md](docs/standards/refactor-plan.md).

## Bonus currency and slots

- Re-subscribe on sign-in: a broadcaster who re-authorizes to grant
  `channel:read:redemptions` only gets the channel points redemption
  subscription on their next currency settings save or core-api restart (the
  OAuth callback does not trigger it).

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
