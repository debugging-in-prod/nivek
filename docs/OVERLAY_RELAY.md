# Overlay relay

Delivers Twitch monetisation events — cheers and channel point redemptions — to
a streamer's overlay application running on their own machine. It also carries
nivek's own `slots` events (chat slot-machine spins, see
[Event kinds](#event-kinds)), which come from the bot, not from Twitch.

## Why a relay at all

The overlay can already subscribe to `channel.cheer` itself over EventSub
websockets. The relay exists for two things that in-process subscription cannot
do:

- **Distribution.** Without it, every streamer must register their own Twitch
  application and configure a client ID and secret into their overlay. With it
  they sign in once at `peanutbudderbot.com`, mint a device token, and paste it
  in.
- **Durability.** A websocket subscription only receives events while the
  overlay is running. The relay writes every event to a durable log, so a cheer
  that lands during a restart is replayed on reconnect rather than lost.

## Shape

The overlay sits behind residential NAT and cannot be reached from here, so it
dials out over `wss://` and holds the connection open. This is the same shape
every tool in this class uses (Tangia, Crowd Control, Streamer.bot) because it
is the only one that works without port forwarding or a VPN.

```
Twitch  --webhook-->  POST /api/overlay/eventsub
                            |
                            v
                      overlay_event  (durable log, per-user cursor)
                            |
                            v
                      Registry.Push  --wss-->  overlay on the streamer's PC
```

**The log is the truth; the socket is an optimisation.** Ingest commits to
Postgres before it pushes. If no overlay is attached, or the client is wedged,
the push is dropped and the event is picked up from the cursor on the next
connect. Nothing on the ingest path ever blocks on a slow client — Twitch
expects an acknowledgement within seconds.

## Routes

| Route | Auth | Purpose |
|---|---|---|
| `POST /api/overlay/eventsub` | Twitch message signature | Ingest |
| `GET /api/overlay/connect` | Device token in the handshake | Event stream |
| `GET /api/overlay/device` | Session | List devices + live connection state |
| `POST /api/overlay/device` | Session + CSRF | Mint a device token (replaces any prior one) |
| `DELETE /api/overlay/device/:id` | Session + CSRF | Revoke a device token |

`/api/overlay/eventsub` must stay outside the JWT middleware and the
credentialed CORS policy: Twitch authenticates by signing the message, not by
carrying a session.

## Wire protocol

Overlay opens the socket and sends its cursor:

```json
{"type":"hello","token":"rsov_…","since":411}
```

The relay replays everything after `since`, then sends `{"type":"ready"}`, then
streams live:

```json
{"type":"event","event":{"seq":412,"kind":"cheer","id":"a1b2…","ts":"…",
                         "data":{"user_login":"x","bits":500,"message":"Cheer500 nuke"}}}
```

The overlay persists `seq` as it processes each event and sends that value as
`since` on the next connect. It should also keep the set of executed `id`s:
**bits are not refundable, so acting on one twice is the failure that cannot be
undone.** Deduplication happens at ingest too, but the overlay is the last line.

### Event kinds

| `kind` | Produced by | `data` |
|---|---|---|
| `cheer` | Twitch EventSub `channel.cheer` | `CheerPayload` |
| `redemption` | Twitch EventSub `channel.channel_points_custom_reward_redemption.add` | `RedemptionPayload` |
| `power_up` | Twitch EventSub `channel.custom_power_up_redemption.add` | `PowerUpPayload` |
| `extension` | `POST /api/overlay/extension` (verified Bits receipt) | `ExtensionPayload` |
| `slots` | `POST /api/bot/slots/spin` (a `!slots` chat spin, via the bot) | `SlotsPayload` |

The payload structs live in `internal/libraries/overlayrelay/const.go`.

### `redemption`

A channel point custom reward redemption, narrowed to `RedemptionPayload`:
`user_id`, `user_login`, `user_name`, `reward_id`, `reward_title`,
`reward_cost`, `user_input`, `status`, and `redemption_id`.

`redemption_id` is the redemption's own id (EventSub `event.id`), which is
different from the event's `id` (the Twitch message id). It was added later and
is `omitempty`: events stored before it existed don't have it, and clients that
don't know it ignore it.

Besides relaying the event, core-api credits nivek coins for it when the
broadcaster opted in (channel points buy coins). The credit is keyed on
`(broadcaster, redemption_id)`, so a Twitch retry never pays twice. It happens
after the event is stored and pushed, so it never delays or blocks the overlay.
The rule and the settings are documented in
`internal/libraries/slots/channel_points.go`. A failed credit returns 500 so
Twitch retries. The retried event is already in the log, so it isn't pushed to
the overlay again.

### `slots`

A `!slots` spin in chat. It is **not** a Twitch event: the bot calls core-api's
HMAC-authenticated `POST /api/bot/slots/spin`, core-api decides the outcome
(server-side RNG), commits the currency ledger, and only then ingests this event
into the same durable log and pushes it under the same per-broadcaster lock as
the EventSub events. Only real spins (`win` / `lose`) produce an event;
insufficient funds and a disabled machine produce none. Like the EventSub
subscriptions, the event is only written for broadcasters with an active
(non-revoked) overlay device; if that lookup fails, the event is written
anyway. The spin and its event are finished even if the bot has already
given up on the request, so a committed spin always gets its event. The
overlay only animates the result it is told; it never decides or pays
anything.

`id` (`twitch_message_id`) is `slots:<spin_id>`. The `(user_id,
twitch_message_id)` unique constraint makes the ingest idempotent per spin, so a
repeated ingest is not stored or pushed twice.

```json
{"type":"event","event":{"seq":413,"kind":"slots","id":"slots:4f1c…","ts":"…",
  "data":{"spin_id":"4f1c…","user_id":"12345","user_login":"alice","user_name":"Alice",
          "result":"win","symbols":["seven","seven","seven"],"bet":10,"payout":200,
          "new_balance":290,"unit_name":"coins","created_at":"2026-12-05T12:00:00Z"}}}
```

| Field | Type | Meaning |
|---|---|---|
| `spin_id` | string | Unique id of the spin (32 hex chars). |
| `user_id` | string | Chatter's Twitch user id. |
| `user_login` | string | Chatter's login. |
| `user_name` | string | Chatter's display name (falls back to the login). |
| `result` | string | `"win"` or `"lose"`. |
| `symbols` | string[3] | Reel symbols from the fixed set `cherry`, `lemon`, `bell`, `star`, `seven`, `bar`. Three identical on a win; never three identical on a loss. Cosmetic: chosen after the outcome. |
| `bet` | int | Amount debited for the spin: the channel's default bet, or the chatter's custom bet from `!slots <amount>`. |
| `payout` | int | Gross amount credited on a win; `0` on a loss. It scales with the bet (`bet * slots_payout / slots_bet`, 20x the bet by default). The bet is debited first, so a win's net change is `payout - bet`. |
| `new_balance` | int | Chatter's balance in this channel after the spin. |
| `unit_name` | string | The channel's currency name (`coins` by default). |
| `created_at` | string | When the spin happened, RFC 3339 in UTC. |

The overlay should dedupe on `id` and **ignore `slots` events whose
`created_at` is more than ~30s old**: they are cosmetic, and a restart that
replays the backlog should not play a burst of stale spin animations. (Unlike a
cheer, nothing is lost by skipping one: the currency was already settled
server-side.) An overlay that doesn't know the kind logs it and still advances
its cursor, which is safe.

### Client frames

Client may send `{"type":"ping"}` (answered with `pong`) and
`{"type":"ack","seq":N}` (advisory — the cursor on reconnect is what actually
determines delivery). The relay pings every 30s to keep NAT state alive.

## Design notes

**Per-user `seq`, not the `BIGSERIAL` id.** Sequence values are allocated before
commit, so under concurrent inserts a lower id can become visible *after* a
higher one, and a cursor reader can step past an event that had not committed
yet. `seq` is assigned as `MAX(seq)+1` inside the insert, and
`UNIQUE (user_id, seq)` turns a lost race into a retry rather than a silently
dropped event.

**Opaque device tokens, not JWTs.** Device tokens are long-lived, and a JWT
cannot be revoked without a blocklist that reduces it to a database lookup
anyway. Only `sha256(token)` is stored. The short-lived browser session keeps
using the `jwt` package.

**Server timeouts are cleared per-connection.** `core-api` sets
`ReadTimeout`/`WriteTimeout` on its `http.Server`. Those deadlines are already
on the connection when the handler runs and `websocket.Accept` hijacks without
clearing them, so a socket would die ~30s in. `connect.go` clears them via
`http.NewResponseController` rather than weakening the timeouts for every other
route.

**The registry is process-local.** With one `core-api` instance the map *is* the
truth, which is how `GET /api/overlay/device` answers "is your overlay running?"
with no heartbeat table and no TTL to guess at. Running more than one instance
would need this behind Postgres `LISTEN`/`NOTIFY` or Redis.

**One live overlay per streamer, one active token per account.** The registry
keys connections by user, so a second overlay signing in with the same account
displaces the first — this is how a reconnect after an unclean disconnect
presents itself, and the stale entry would otherwise sit there absorbing pushes
nothing reads. Because only one overlay is ever live, multiple tokens serve no
purpose the registry does not already cover, so **minting replaces**:
`POST /api/overlay/device` revokes any prior active token (atomically) and drops
whatever overlay was connected on it, since that overlay is now holding a revoked
token. `GET /api/overlay/device` therefore lists at most one active device and
marks whether it is connected. Concurrent multi-overlay would mean keying the
registry by device id and lifting the replace-on-mint.

## Deploy

1. Apply `database/overlay-relay.sql` (safe to run before or after the deploy —
   nothing reads the tables until the new `core-api` is live).
2. Set `OVERLAY_EVENTSUB_SECRET` and `OVERLAY_EVENTSUB_CALLBACK_URL`. Blank
   secret leaves the webhook answering 503 and changes nothing else.
3. Deploy `core-api`. Confirm the callback is reachable over TLS before creating
   any subscriptions — Twitch verifies it synchronously at creation time.

## Subscriptions

core-api creates the overlay's EventSub subscriptions itself
(`cmd/core-api/endpoints/overlay/eventsub_subs.go`), on the overlay callback
and secret, separate from the bot's own subscriptions:

- **On device mint** (`POST /api/overlay/device`), `subscribeOverlayWebhooks`
  creates the cheer, redemption and power-up subscriptions for that
  broadcaster (a 409 means it already exists). Revoking the broadcaster's last
  active device removes them (`unsubscribeOverlayWebhooks`).
- **On core-api boot**, `ReconcileOverlaySubscriptions` converges Twitch's
  overlay subscriptions with the broadcasters who hold an active device:
  missing ones are created, orphans are pruned.
- Both are no-ops when the overlay EventSub callback/secret are unset.

## Client

The overlay-side client is `RSNivekRelay.gd` in the overlay repo
(ridiculous-stream-overlay). It dials in, persists the `seq` cursor and sends it
as `since`, and acts on `cheer`, `power_up` and `extension`. `redemption` frames
are received (so the cursor advances) but left to the overlay's direct Twitch
path. Any other kind, including `slots` until the overlay ships its slot
animation, is logged as unknown and the cursor still advances.

## Not yet built

- **`slots` animation in the overlay.** The event and payload above are live on
  the nivek side; the overlay change that animates them is a separate PR.
- Broadcasters authorised before `bits:read` and `channel:read:redemptions` were
  added to the OAuth scope string hold tokens without them and must sign in
  again. A 403 from subscription creation is logged and skipped (it heals when
  they next sign in); `cmd/eventsub-healthcheck` is the natural place to detect
  it proactively.
