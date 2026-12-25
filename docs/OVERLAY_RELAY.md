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

[Chat commands](#chat-commands) and [chat activity](#chat-activity) are the
exception: they skip the log and are only pushed to an overlay that is connected
at that moment.

## Routes

| Route | Auth | Purpose |
|---|---|---|
| `POST /api/overlay/eventsub` | Twitch message signature | Ingest |
| `GET /api/overlay/connect` | Device token in the handshake | Event stream |
| `GET /api/overlay/device` | Session | List devices + live connection state |
| `POST /api/overlay/device` | Session + CSRF | Mint a device token (replaces any prior one) |
| `DELETE /api/overlay/device/:id` | Session + CSRF | Revoke a device token |
| `POST /api/bot/overlay/command` | Bot HMAC | Push one chat command to the connected overlay ([live only](#chat-commands)) |
| `POST /api/bot/overlay/activity` | Bot HMAC | Push the channel's chat activity level to the connected overlay ([live only](#chat-activity)) |
| `POST /api/overlay/diagnostics` | Device token as `Authorization: Bearer` | Sanitized diagnostics log upload ([contract](OVERLAY_DIAGNOSTICS.md)) |
| `/api/overlay/twitch/*` | Device token as `Authorization: Bearer` | Outbound Twitch calls as the broadcaster: lookups, chat, shoutout, raid, title, rewards ([contract](OVERLAY_API.md)) |

`/api/overlay/eventsub` must stay outside the JWT middleware and the
credentialed CORS policy: Twitch authenticates by signing the message, not by
carrying a session.

## Wire protocol

Overlay opens the socket and sends its cursor:

```json
{"type":"hello","token":"rsov_…","since":411}
```

The relay replays everything after `since`, then sends a `ready` frame (see
[Broadcaster identity](#broadcaster-identity) for its `broadcaster_user_id` and
`broadcaster_user_login` fields and
[Enabled subscription types](#enabled-subscription-types) for its `enabled_subscription_types`
field), then streams live:

```json
{"type":"event","event":{"seq":412,"kind":"cheer","id":"a1b2…","ts":"…",
                         "data":{"user_login":"x","bits":500,"message":"Cheer500 nuke"}}}
```

The overlay persists `seq` as it processes each event and sends that value as
`since` on the next connect. It should also keep the set of executed `id`s:
**bits are not refundable, so acting on one twice is the failure that cannot be
undone.** Deduplication happens at ingest too, but the overlay is the last line.

### Broadcaster identity

The `ready` frame names the broadcaster the device token belongs to, so the
overlay can fill its broadcaster id and channel settings from nivek instead of
asking the streamer:

```json
{"type":"ready","broadcaster_user_id":"443367221","broadcaster_user_login":"streamer",
 "enabled_subscription_types":["channel.cheer","channel.raid"]}
```

| Field | Type | Meaning |
|---|---|---|
| `broadcaster_user_id` | string | The broadcaster's Twitch user id. |
| `broadcaster_user_login` | string | The broadcaster's Twitch login, lowercase (the channel name). |

- Both come from the device token's own account (`nivek.users.twitch_id` and
  `twitch_login`), looked up on every connect, so they always match the token.
- Each field is left out when the account has no value for it. Both are left
  out when the lookup fails (logged); the connection carries on, and the frame
  is then the plain `{"type":"ready"}`.
- Only `ready` carries them. `event`, `subscriptions` and `pong` frames are
  unchanged.
- Older overlays ignore the unknown fields. No existing field changed.
- Implementation: `overlayrelay.ReadyFrame` and `Service.BroadcasterIdentity`.

### Event kinds

| `kind` | Produced by | `data` |
|---|---|---|
| `cheer` | Twitch EventSub `channel.cheer` | `CheerPayload` |
| `redemption` | Twitch EventSub `channel.channel_points_custom_reward_redemption.add` | `RedemptionPayload` |
| `power_up` | Twitch EventSub `channel.custom_power_up_redemption.add` | `PowerUpPayload` |
| `follow` | Twitch EventSub `channel.follow` (v2) | `FollowPayload`: `user_id`, `user_login`, `user_name`, `followed_at` |
| `subscribe` | Twitch EventSub `channel.subscribe` (new subs, including each gifted recipient) | `SubscribePayload`: `user_id`, `user_login`, `user_name`, `tier`, `is_gift` |
| `sub_gift` | Twitch EventSub `channel.subscription.gift` (one per gift batch, gifter's side) | `SubGiftPayload`: `user_id`, `user_login`, `user_name` (all `""` when anonymous), `is_anonymous`, `tier`, `total`, `cumulative_total` (omitempty) |
| `resub` | Twitch EventSub `channel.subscription.message` (a resub shared in chat) | `ResubPayload`: `user_id`, `user_login`, `user_name`, `tier`, `message`, `cumulative_months`, `streak_months` (omitempty), `duration_months` |
| `raid` | Twitch EventSub `channel.raid` with `to_broadcaster_user_id` (incoming raids only) | `RaidPayload`: `from_broadcaster_user_id`, `from_broadcaster_user_login`, `from_broadcaster_user_name`, `viewers` |
| `extension` | `POST /api/overlay/extension` (verified Bits receipt) | `ExtensionPayload` |
| `slots` | `POST /api/bot/slots/spin` (a `!slots` chat spin, via the bot) | `SlotsPayload` |
| `roulette` | `POST /api/bot/roulette/spin` (a `!roulette` chat spin, via the bot) | `RoulettePayload` |
| `goal` | A Bits event (`cheer`, `power_up`, `extension`) or a broadcaster's `!goal add` test add (`POST /api/bot/goal/add`) that counted toward the channel's group Bits goal; a `!goal` create or cancel (`POST /api/bot/goal`, `POST /api/bot/goal/cancel`) or the same from the dashboard (`POST /api/goal`, `DELETE /api/goal`); also the after-ready state frame | `GoalPayload` |
| `goal_unlocked` | The one contribution (real Bits or a `!goal add` test add) that unlocked a goal (right after its `goal` event) | `GoalUnlockedPayload` (`GoalPayload` + optional `top_contributor`) |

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

### `follow`, `subscribe`, `sub_gift`, `resub` and `raid`

Audience events, relayed so an overlay can show follow, sub and raid alerts
without its own Twitch client id and secret. They use the same envelope as
every other kind (`seq`, `id`, `ts`, `kind`, `data`), the event `id` is the
Twitch message id (so a Twitch retry is stored once), and none of them counts
toward a Bits goal.

```json
{"type":"event","event":{"seq":430,"kind":"sub_gift","id":"b2c3…","ts":"…",
  "data":{"user_id":"","user_login":"","user_name":"","is_anonymous":true,
          "tier":"1000","total":5}}}
{"type":"event","event":{"seq":431,"kind":"raid","id":"c3d4…","ts":"…",
  "data":{"from_broadcaster_user_id":"1234","from_broadcaster_user_login":"cool_user",
          "from_broadcaster_user_name":"Cool_User","viewers":9001}}}
```

- `tier` is Twitch's string: `"1000"`, `"2000"` or `"3000"`.
- **Gifts arrive twice; don't double-count them.** A gift of N subs produces one
  `sub_gift` (the gifter, `total` N) **and** N `subscribe` events, one per
  recipient, each with `is_gift: true`. Twitch's delivery order between them
  isn't guaranteed. An overlay that celebrates the gift from `sub_gift` should
  ignore `subscribe` with `is_gift: true` (or show it only as a small
  per-recipient line), and one that counts subs should count either the
  `subscribe` events or `sub_gift.total`, not both.
- `sub_gift` from an anonymous gifter has `is_anonymous: true` and empty
  `user_id`, `user_login` and `user_name` (the fields are still present).
  `cumulative_total` is the gifter's all-time gift count in the channel and is
  omitted when Twitch sends null (anonymous, or the gifter hides it).
- `resub` is only sent when the viewer shares their resub in chat; a silent
  renewal produces no event. `message` is the plain text (emote positions are
  dropped) and may be `""`. `streak_months` is omitted when the viewer doesn't
  share their streak. `duration_months` is the length of the purchase just
  made (1 for a monthly renewal).
- `followed_at` is Twitch's RFC 3339 timestamp, passed through unchanged.
- `raid` is incoming only: the relay subscribes to `channel.raid` with
  `to_broadcaster_user_id` set to the broadcaster, so the `from_*` fields are
  the raider. Raids the broadcaster sends elsewhere are never subscribed to; if
  one arrives on the overlay callback (condition `from_broadcaster_user_id`)
  it is acknowledged and dropped, not stored.
- Follows are not rate limited or deduplicated per follower beyond the Twitch
  message id: a follow-bot wave writes one `follow` row per follow, and an
  unfollow/refollow is a new event. An overlay replaying after a long gap gets
  every one of them, so it should throttle or collapse follow alerts itself.
- Overlays that predate these kinds log them as unknown and still advance
  their cursor, so adding them changes nothing for existing clients.

**Deduplication.** For every EventSub kind (`cheer`, `redemption`,
`power_up`, and the five above) the event `id` is the
`Twitch-Eventsub-Message-Id` of the delivery. Twitch keeps it across retries,
so a retry is stored and pushed once, and each real notification gets its own
id, so repeats with identical content (two gifted subs to one viewer, one
raider raiding twice) are all delivered. Twitch assigns message ids per
subscription, so a notification the overlay also receives over its own Twitch
connection arrives there under a different message id. Dedupe across the two
sources on the payload instead: `redemption_id` for `redemption` is Twitch's
own event id; `follow` has `followed_at`; the other kinds have no Twitch event
id, so match on their fields within a short time window.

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

### `roulette`

A `!roulette` spin in chat: one bet on a European single-zero wheel (pockets
0-36). Delivered exactly like [`slots`](#slots): core-api picks the pocket
(crypto/rand), commits the ledger, then ingests and pushes this event under the
shared per-broadcaster lock, only for broadcasters with an active overlay
device (failing open on a lookup error). Only real spins (`win` / `loss`)
produce an event; insufficient funds and a disabled channel produce none.

`id` (`twitch_message_id`) is `roulette:<spin_id>`, so a repeated ingest is not
stored or pushed twice.

```json
{"type":"event","event":{"seq":414,"kind":"roulette","id":"roulette:9a0b…","ts":"…",
  "data":{"spin_id":"9a0b…","user":"Alice","bet_type":"straight","bet_value":"17",
          "pocket":17,"color":"black","result":"win","bet":100,"payout":3600,
          "new_balance":4500,"unit_name":"coins","created_at":"2026-12-05T12:00:00Z"}}}
```

| Field | Type | Meaning |
|---|---|---|
| `spin_id` | string | Unique id of the spin (32 hex chars). |
| `user` | string | Chatter's display name (falls back to the login). |
| `bet_type` | string | `"straight"`, `"red"`, `"black"`, `"even"` or `"odd"`. |
| `bet_value` | string | `"0"`..`"36"` for `straight`; otherwise the same as `bet_type`. |
| `pocket` | int | Winning pocket, 0..36. |
| `color` | string | `"green"` (0), `"red"` or `"black"` (European layout). |
| `result` | string | `"win"` or `"loss"`. |
| `bet` | int | Amount debited for the spin. |
| `payout` | int | Gross amount credited on a win (36x the bet for `straight`, 2x otherwise); `0` on a loss. 0 loses every outside bet. |
| `new_balance` | int | Chatter's balance in this channel after the spin. |
| `unit_name` | string | The channel's currency name (`coins` by default). |
| `created_at` | string | When the spin happened, RFC 3339 in UTC. |

As with `slots`, the overlay should dedupe on `id` and skip stale replayed
spins; an overlay that doesn't know the kind logs it and advances its cursor.

### `goal` and `goal_unlocked`

Group Bits goals (roadmap B2). A channel has at most one active goal
(`nivek.bits_goal`, managed by `internal/libraries/bitsgoals`). Every newly
ingested Bits event adds its Bits to it, and the goal unlocks once when
`current` reaches `target`.

**Counting.** There is exactly one counting point per Bits source, the event's
own ingest (`ingestAndPush` in `cmd/core-api/endpoints/overlay/eventsub.go`,
shared by the EventSub webhook and the extension endpoint):

| Source | Arrives through | Contribution key (`bits_goal_contribution.source_event_id`) |
|---|---|---|
| `cheer` | `POST /api/overlay/eventsub` (`channel.cheer`) | `cheer:<EventSub message id>` |
| `power_up` | `POST /api/overlay/eventsub` (`channel.custom_power_up_redemption.add`) | `power_up:<EventSub message id>` |
| `extension` | `POST /api/overlay/extension` | `extension:<Bits transaction id>` |

The raw id is the same one the relay log dedupes on (`twitch_message_id`); the
source prefix keeps ids from different Twitch systems from ever colliding in the
globally unique contribution key. Rules: no active goal means nothing happens (no
error, no event); Bits `<= 0` are skipped; an anonymous cheer counts with no
identity, pooled under chatter id `anonymous` (an extension purchase is counted
under the purchaser's id with an empty login). `redemption` and `slots` never
count.

**Error isolation.** The goal write is exactly-once with the Bits event and can
never break it:

- It runs in the **same transaction** as the event's dedupe insert
  (`overlayrelay.Service.IngestWith`), only when the event is new. A Twitch
  redelivery is a dedupe replay and counts nothing; a crash before commit loses
  both, and Twitch retries both.
- It runs inside a **`SAVEPOINT`**, and a panic is recovered. If the goal write
  fails (an error aborts a Postgres transaction) or panics, the transaction is
  rolled back to the savepoint, the error is logged (`[BitsGoals] ... goal
  contribution skipped`), and the Bits event commits, is acknowledged and is
  pushed exactly as before. Only that one contribution is lost; it is not
  retried, because a redelivery is a replay.
- If the savepoint statements themselves fail (the connection is gone), the
  event's transaction can't commit either, and the request returns 500 like any
  ingest failure, so Twitch retries.

**Emission.** When a contribution counts, a `goal` event with the goal's full
state is appended to the log **in the same transaction** (so it is durable
exactly when the contribution is), and, on the one contribution that unlocks
the goal, a `goal_unlocked` event right after it. They are pushed only after
commit, after the Bits event, in seq order: `cheer` (seq N), `goal` (N+1),
`goal_unlocked` (N+2). A replay or an event that doesn't count emits nothing.
Goal events are only written for broadcasters with an active overlay device (the
`slots` gate; a failed device lookup fails open); without one the goal is still
counted.

`id` is `goal:<goal id>:<current>` for `goal` (`current` strictly increases, so
it is unique per step) and `goal_unlocked:<goal id>` for `goal_unlocked` (one per
goal, so the log's unique constraint also guarantees a single unlock event).

```json
{"type":"event","event":{"seq":413,"kind":"goal","id":"goal:9:750","ts":"…",
  "data":{"id":9,"title":"Confetti rain","current":750,"target":1000,"status":"active","effect_key":"confetti"}}}
{"type":"event","event":{"seq":415,"kind":"goal","id":"goal:9:1200","ts":"…",
  "data":{"id":9,"title":"Confetti rain","current":1200,"target":1000,"status":"unlocked","effect_key":"confetti"}}}
{"type":"event","event":{"seq":416,"kind":"goal_unlocked","id":"goal_unlocked:9","ts":"…",
  "data":{"id":9,"title":"Confetti rain","current":1200,"target":1000,"status":"unlocked","effect_key":"confetti",
          "top_contributor":{"name":"alice","bits":700,"anonymous":false}}}}
```

| Field | Type | Meaning |
|---|---|---|
| `id` | int | Goal id. A new goal has a new id. |
| `title` | string | Goal title (1-100 characters). |
| `current` | int | Bits counted so far. Never decreases for one goal id; may overshoot `target`. |
| `target` | int | Bits needed to unlock. |
| `status` | string | `active`, `unlocked` (terminal) or `cancelled` (terminal; sent once, on `!goal cancel`). |
| `effect_key` | string | Identifier the overlay maps to an unlock effect; may be empty. |

Every frame carries the full state, so the overlay draws from the latest one and
never applies deltas. For a given goal id it may ignore a frame whose `current`
is lower than what it already shows. `goal_unlocked` is the cue to play the
unlock effect once.

**`top_contributor` (`goal_unlocked` only, roadmap B5).** `goal_unlocked` carries
the same fields as `goal` plus an optional `top_contributor` object, for the
overlay's on-screen thank-you. No other frame has it: `goal` frames, the
`!goal` create/cancel frames and the after-ready state frame are unchanged.

| Field | Type | Meaning |
|---|---|---|
| `top_contributor.name` | string | `Anonymous` for the pooled anonymous Bits; otherwise the chatter's most recent login. May be `""` (an extension purchaser with no login); the overlay picks its own placeholder then. |
| `top_contributor.bits` | int | That contributor's total Bits toward the goal. |
| `top_contributor.anonymous` | bool | `true` for the anonymous pool. |

It is the first row of `bitsgoals.Store.TopContributors` (most Bits, then
earliest first contribution, then chatter id), read in the unlocking
contribution's transaction, so the contribution that unlocked the goal counts.
Broadcaster test adds (`!goal add`, below) are never a top contributor: they
count toward `current` but `TopContributors` leaves them out. It is omitted
when there are no (real) contributions, and also when the lookup fails:
the lookup is display-only, runs in its own savepoint, and a failure is logged
(`[BitsGoals] ... goal_unlocked sent without top contributor`) without rolling
back the contribution or the unlock event. Overlays that predate the field
ignore unknown JSON fields, so this is backwards compatible.

#### Broadcaster test adds (`!goal add`)

`!goal add <bits>` (broadcaster only, `POST /api/bot/goal/add`) adds test Bits
to the active goal without real Bits or EventSub, so a broadcaster can check
the bar and the unlock on stream. For the overlay it is indistinguishable from
real Bits: the same `goal` frame (`id` `goal:<goal id>:<current>`) and, for the
add that reaches the target, the same single `goal_unlocked`.

- **Same path.** The add is one `bits_goal_contribution` row counted by
  `bitsgoals.Tx.AddContribution` (goal row lock, replay-once, unlock-once), so
  manual and real Bits share one unlock: whichever crosses the target unlocks
  it, and nothing counts after. The events are appended by the same code as
  B2's (`appendGoalProgress`) in the add's transaction and pushed after commit
  under the broadcaster's ingest lock (`overlayrelay.Service.AddToGoal`, called
  by `GoalManager.Add`). Unlike B2 there is no triggering Bits event, so no
  `cheer` frame precedes the `goal` frame.
- **Marked, not credited.** The row is stored under chatter id `manual` with
  contribution key `manual:<chat message id>` (a redelivered chat message
  counts once and is `duplicate`, so the bot stays silent, even after the
  goal unlocked or was cancelled) and `source` `cheer` (the table's CHECK
  allows only the three real sources; no schema change). `TopContributors`
  excludes chatter id `manual`, so a test add never appears in `!goal`'s
  "Top:" list, the dashboard, or `top_contributor`. Any future per-source
  count or sum must also exclude chatter id `manual`, or test Bits are
  counted as cheers.
- **Atomic.** If the append fails the whole add rolls back (core-api returns
  500, the bot stays silent), so a committed unlock always has its
  `goal_unlocked` when the broadcaster has an overlay device. No active goal
  appends nothing. Same device gate as B2.

#### Goal frames on `!goal` create and cancel

A successful `!goal <bits> <effect> <title>` (`POST /api/bot/goal`) and a
successful `!goal cancel` (`POST /api/bot/goal/cancel`) each append one `goal`
event with the goal's full state: `status` `active` (with `current` 0) after a
create, `cancelled` after a cancel. The overlay shows a new goal at once and
hides a cancelled one without waiting for the next Bits event or a reconnect.

The dashboard's Bits goal panel (`POST /api/goal`, `DELETE /api/goal`, session
auth, the broadcaster's own channel only) writes the exact same frames: both
paths call `overlayrelay.GoalManager` (`Create` / `Cancel`), so the rules
below apply to either.

- **Same transaction.** The event is appended in the same transaction as the
  goal insert or update (`overlayrelay.Service.ChangeGoal`, which runs the
  write on a `bitsgoals.Store` bound to the transaction), so it is durable
  exactly when the change is. It gets a normal `seq`, is replayed on reconnect
  like any other event, and is pushed only after commit, under the
  broadcaster's ingest lock (so live frames stay in seq order with Bits events
  and `slots`).
- **`id`** is `goal:<goal id>:active` or `goal:<goal id>:cancelled`. B2's
  progress ids end in a number (`goal:<goal id>:<current>`), so they never
  collide, and a goal is created once and cancelled at most once.
- **No-ops push nothing.** A create while a goal is already active, a cancel
  with no active goal (including one that unlocked first), invalid input, or a
  failed write appends and pushes nothing; the HTTP response is unchanged.
- **Gate.** Only broadcasters with an active overlay device get the event (the
  same gate and fail-open device lookup as B2's goal frames).
- **Never fails the command.** The append runs under a `SAVEPOINT` with panic
  recovery: if it fails, it alone is rolled back, the create or cancel still
  commits, the failure is logged (`[BitsGoal] goal <id> for channel <id> is now
  <status>, overlay goal event skipped: ...`, ids and error only), and the bot
  gets the same response as before. A push never fails or blocks: a wedged
  overlay is dropped and replays the event on reconnect.

```json
{"type":"event","event":{"seq":420,"kind":"goal","id":"goal:10:active","ts":"…",
  "data":{"id":10,"title":"Chaos Mode","current":0,"target":500,"status":"active","effect_key":"chaos"}}}
{"type":"event","event":{"seq":424,"kind":"goal","id":"goal:10:cancelled","ts":"…",
  "data":{"id":10,"title":"Chaos Mode","current":250,"target":500,"status":"cancelled","effect_key":"chaos"}}}
```

After a cancel, the after-`ready` state frame (below) never sends the cancelled
goal. If another goal unlocked within the last 10 minutes, that unlocked goal is
sent instead.

#### Goal state after `ready`

After `hello` -> backlog -> `ready` (and any live frames buffered during the
replay), the relay sends the broadcaster's current goal, if any, as one ordinary
`event` frame of kind `goal` **with `seq` 0**:

```json
{"type":"event","event":{"seq":0,"kind":"goal","id":"goal_state:9:750","ts":"…",
  "data":{"id":9,"title":"Confetti rain","current":750,"target":1000,"status":"active","effect_key":"confetti"}}}
```

- It is the active goal, or else the most recently unlocked goal if it unlocked
  within the last 10 minutes (`overlayrelay.GoalStateUnlockedWindow`), so a
  restarted overlay can draw the bar complete. Cancelled and older goals send
  nothing; with no goal nothing extra is sent.
- `seq` 0 means it is not in the replay log: it is never replayed, and it must
  not move the cursor (the overlay only advances its cursor on a higher seq).
- A failure to load the goal is logged and the connection carries on normally.

**Older overlays.** An overlay that predates goals logs `goal` and
`goal_unlocked` as unknown kinds with a warning and skips them. For the
sequenced ones its cursor still advances, so nothing is replayed again; the
seq-0 state frame leaves the cursor alone. The `hello`/backlog/`ready` sequence
and every existing frame are unchanged.

### Enabled subscription types

nivek tells the overlay which overlay EventSub subscription types Twitch has
confirmed for the broadcaster, so the overlay can take any other kind (say
`channel.follow` after a 403 because the broadcaster never granted
`moderator:read:followers`) from its own source instead. A type counts as
confirmed only when Twitch lists it with status `enabled`, when nivek answers
its `webhook_callback_verification`, or when a notification arrives for it. A
create that Twitch answers with 202 does **not** count: that subscription is
still `webhook_callback_verification_pending`. A 403, a failed create, a
revocation, or a delete (device revoke, channel points off, boot prune) takes
the type out.

**In `ready`.** The `ready` frame carries the set as `enabled_subscription_types`,
sorted:

```json
{"type":"ready","enabled_subscription_types":["channel.cheer","channel.raid"]}
```

- Once nivek knows anything for the broadcaster the field is always present,
  and may be `[]` (nivek confirms none).
- The field is left out while nothing is known yet: before the boot reconcile
  reaches the broadcaster, when Twitch's subscription list failed, or when the
  broadcaster's Twitch id could not be looked up. The frame is then the plain
  `{"type":"ready"}` older overlays already parse.
- Whether the field is missing or present, a type that is not listed means
  "not delivered by nivek".

**The `subscriptions` frame.** Whenever the set changes while the overlay is
connected, the relay sends:

```json
{"type":"subscriptions","enabled_subscription_types":["channel.cheer","channel.raid"]}
```

- `enabled_subscription_types` is always present, sorted, and `[]` when empty. Each
  frame is the whole set, not a delta: the latest frame replaces whatever the
  overlay had from `ready` or an earlier `subscriptions` frame.
- It is sent only when the set actually changes, or when the broadcaster goes
  from unknown to known (so an overlay that connected before the boot
  reconcile finished hears about it without reconnecting). It comes from the
  boot reconcile, device mint and revoke, a settings save, a webhook
  verification, a notification for a type not yet recorded, and a revocation.
  A write that leaves the set as it was sends nothing.
- It has no `seq`, no `id` and no `event`. It is never stored or replayed,
  and it must not move the cursor or count as an ack.
- It goes through the same outbox as live events. A change during replay is
  held and sent after `ready` (which already reflects it), so it never lands
  in the middle of the backlog. If the outbox is full the relay drops the
  connection, as it does for events, and the `ready` frame on reconnect
  carries the current set.
- Implementation: `EnabledSubscriptions.OnChange` in
  `internal/libraries/overlayrelay/enabled_subs.go` calls
  `Registry.PushSubscriptions` (wired in `routes.RegisterRoutes`), which
  never blocks and starts no goroutines.

**Older overlays.** An overlay that only knows `ready`, `event` and `pong`
ignores the unknown `enabled_subscription_types` field on `ready` and the unknown
`subscriptions` frame type. Neither carries a `seq`, so its cursor, replay and
dedup are unaffected.

### Chat commands

A chat command for the overlay to perform, such as `!b 20` or `!nuke`, arrives
as a `command` frame:

```json
{"type":"command","command":"b","args":["20"],"user_id":"12345","user_login":"alice",
 "user_name":"Alice","user_color":"#FF7F50","is_mod":false,"is_broadcaster":false,
 "ts":"2026-12-24T12:00:00Z"}
```

**Only commands are sent. Chat is not.** The bot reads chat in the cloud, and
any message that does not start with one of the commands below is dropped there:
the bot makes no relay call for it, so it is never written to `overlay_event` or
forwarded to the overlay. An overlay cannot get a channel's chat from this
connection. ([Chat activity](#chat-activity) carries message counts, never text or
who spoke.)

Every field is always present.

| Field | Type | Meaning |
|---|---|---|
| `type` | string | `"command"`. |
| `command` | string | Canonical name from the table below: lowercase, no `!`, aliases already resolved. |
| `args` | string[] | The words after the command, in their original case, at most the number in the table. `[]` when there are none. Not checked further: the overlay parses and clamps them. |
| `user_id` | string | Chatter's Twitch user id. |
| `user_login` | string | Chatter's login. |
| `user_name` | string | Chatter's display name (falls back to the login). |
| `user_color` | string | Chatter's name colour as `#RRGGBB`, or `""` when they never set one. |
| `is_mod` | bool | The chatter has the moderator badge. `false` for the broadcaster. |
| `is_broadcaster` | bool | The chatter is the broadcaster. |
| `ts` | string | When nivek sent the command, RFC 3339 in UTC. |

**Live only, never replayed.** The frame has no `seq`, no `id` and no `event`:

- It is never written to `overlay_event`, and it does not use up or change a
  `seq`. It must not move the overlay's cursor or be acked.
- With no overlay connected, the command is dropped for good. Reconnecting
  does not bring it back. (Replaying `!nuke` twenty minutes later would fire it
  with nobody around who asked for it.)
- One sent while the overlay is still replaying its backlog is held until just
  after `ready`, so it never lands inside the backlog. `ts` tells the overlay
  how old it is.
- If the overlay is so far behind that its outbox is full, the command is
  dropped and the connection stays up. It is delivered at most once.

**Commands.** A command is recognised only as the first word of a message, in
any case. The list is `overlayCommands` in
`internal/libraries/twitchbot/cmd_overlay.go`.

| `command` | Chat triggers | `args` |
|---|---|---|
| `b` | `!b` | Up to 1: count or preset name |
| `g` | `!g`, `!grenade`, `!grenades`, `!granade`, `!grandma` | Up to 1: count |
| `laser` | `!laser` | Up to 1: angle |
| `zerog` | `!zerog`, `!0g` | Up to 1: seconds |
| `n` | `!n` | None |
| `nuke` | `!nuke` | None |
| `shake` | `!shake` | None |
| `snow` | `!snow` | None |
| `beginning` | `!beginning` | None |
| `d` | `!d` | None |
| `fart` | `!fart` | None |
| `knock` | `!knock` | None |
| `quack` | `!quack` | None |
| `twist_it` | `!twist_it` | None |
| `yippee` | `!yippee` | None |
| `add_me` | `!add_me` | None |
| `discord` | `!discord` | None |
| `whostream` | `!whostream` | None |
| `c_source` | `!c_source` | None |
| `irad` | `!irad` | None |
| `mika` | `!mika` | None |
| `pandano` | `!pandano` | None |
| `scawy` | `!scawy` | None |
| `toggle_music` | `!toggle_music` | None |

An overlay should ignore a `command` it doesn't know: new ones can be added in
nivek without an overlay release. The overlay's own settings still decide
whether an effect is shown.

`!slots`, `!roulette` and `!goal` are not in the list. They keep their durable
event kinds above and never also arrive as `command`.

**What the bot checks first**, in this order. A refused command is silent in
chat:

1. The bot itself, other chat bots and messages relayed from another channel's
   Shared Chat are ignored.
2. A bot command, or the channel's own custom command, with the same trigger
   wins. That message is not sent to the overlay.
3. Role: every command in the list is open to everyone today.
4. The channel's activity switch, for a command that has one. None in the list
   has a switch today, so the overlay's own settings are how a streamer turns
   an effect off.
5. An argument longer than 100 characters refuses the command.
6. Cooldown: the bot's default windows, per channel and command (aliases
   share one): 5 seconds for everyone and 15 seconds per chatter. The
   broadcaster and mods only wait 2 seconds.

A command that passes goes to `POST /api/bot/overlay/command`, signed with the
bot HMAC key like every other `/api/bot` route. The body has the frame's fields
except `type` and `ts`, plus `channel_twitch_id`. The answer is
`{"delivered":true}`, or `{"delivered":false}` when no overlay took it. The bot
never retries.

The bot only sees commands in channels where it can read chat over EventSub.
The overlay is found by the Twitch id looked up when it connected, so an
overlay whose `ready` frame has no `broadcaster_user_id` gets no commands until
it reconnects.

**Older overlays** ignore the unknown frame type. An overlay that acts on
`command` frames must stop running the same commands from its own Twitch chat
connection, or each one fires twice.

### Chat activity

How busy a channel's chat is, for a temperature widget that fills up and fires an
effect. It works the same whether or not the channel is streaming, so it can be
set up and tested offline. It arrives as a `chat_activity` frame:

```json
{"type":"chat_activity","level":0.4,"msgs_per_min":8,"target":20,
 "triggered":false,"cooldown":false,"live":true,"ts":"2026-12-24T12:00:00Z"}
```

Every field is always present.

| Field | Type | Meaning |
|---|---|---|
| `type` | string | `"chat_activity"`. |
| `level` | number | `msgs_per_min / target`, from 0 to 1 (capped). |
| `msgs_per_min` | number | Counted messages in the last 60 seconds. Not capped by `target`. |
| `target` | number | The rate that gives level 1. 20 today; read it from the frame. |
| `triggered` | bool | Fire the effect now. `true` on one frame per trigger. |
| `cooldown` | bool | `true` from the trigger (that frame included) until another one is possible, 3 minutes later. |
| `live` | bool | Always `true` today, also while the stream is offline: it does not say whether the channel is streaming. An overlay shows level 0 for a frame with `false`, which must have `level` and `msgs_per_min` 0. |
| `ts` | string | When nivek sent the frame, RFC 3339 in UTC. |

**Live only, never replayed**, exactly like a `command` frame: no `seq`, no `id`,
no `event`, nothing in the database, and it must not move the cursor. A frame
that finds no overlay is dropped, a trigger included.

**What counts.** Every chat message, `!` commands included. The text is ignored
and never leaves the bot. One chatter adds at most 3 messages to the window. The
bot itself, other chat bots, Twitch redeliveries and messages relayed from
another channel's Shared Chat don't count. Cheers, redemptions, follows, subs and
raids add nothing of their own; a cheer's chat message counts as one message. The
window is six 10-second buckets, so a message leaves it 50 to 60 seconds after it
was sent.

**Trigger.** The level has to stay at 1 for 2 seconds. A trigger only starts the
3-minute cooldown: the level is not reset and keeps following chat. The 2 seconds
aren't counted during the cooldown, so chat that is still at level 1 when it ends
triggers again 2 seconds later.

**When frames are sent.** At most every 2 seconds, when `level` moved by 0.02 or
more, and at least every 10 seconds. A trigger is sent at once. While no overlay
is connected the bot only tries every 10 seconds (and on a trigger), so a newly
connected overlay gets its first frame within about 10 seconds, if there is
activity to report. Once the window is empty and any cooldown is over, one last
frame with `level` 0 and `cooldown` `false` is sent, and then nothing until the
next counted message. A stream starting or ending changes nothing.

An overlay should treat about 30 seconds without a frame as level 0: the last
frame can be lost, for example when the bot restarts.

The bot sends the frame's fields except `type` and `ts`, plus
`channel_twitch_id`, to `POST /api/bot/overlay/activity`, signed like every other
`/api/bot` route. The answer is `{"delivered":true}`, or `{"delivered":false}`
when no overlay took it. Out-of-range values, or `live` `false` with any
activity, get a 400. The bot never retries. As with commands, it only sees chat
in channels where it can read it over EventSub.

The scorer is `internal/libraries/twitchbot/chat_activity.go`. **Older overlays**
ignore the unknown frame type.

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
  creates every overlay subscription for that broadcaster (a 409 means it
  already exists): `channel.cheer`, the channel points redemption,
  `channel.custom_power_up_redemption.add`, `channel.follow` v2
  (`broadcaster_user_id` and `moderator_user_id` both the broadcaster),
  `channel.subscribe`, `channel.subscription.gift`,
  `channel.subscription.message`, and `channel.raid` with
  `to_broadcaster_user_id` (incoming raids only; that condition has no
  `broadcaster_user_id`, so the subscription code matches subscriptions to a
  broadcaster with `EventSubSubscription.OwnerUserID`). Revoking the broadcaster's last
  active device removes them (`unsubscribeOverlayWebhooks`), except the
  redemption subscription when the broadcaster buys coins with channel points.
- **On a Currency & Slots settings save** (`PUT /api/currency/settings`), the
  broadcaster's redemption subscription is created when
  `channel_points_reward_id` is set, or deleted when it is off and they have no
  active device (`NewChannelPointsSubscriptionSync`, in the background).
- **On core-api boot**, `ReconcileOverlaySubscriptions` converges Twitch's
  overlay subscriptions: broadcasters with an active device get every type
  above, broadcasters with channel points set but no device get only the
  redemption type. Missing ones are created, anything else is pruned.
- All of these are no-ops when the overlay EventSub callback/secret are unset.
- Each type is created on its own and a failure is never fatal: a 403 (the
  broadcaster signed in before that type's scope was requested:
  `bits:read`, `channel:read:redemptions`, `moderator:read:followers` or
  `channel:read:subscriptions`; raids need none) is logged with the missing
  scope and skipped, a 409 is logged as already subscribed, and any other
  error is logged; the remaining types are still created.
- A 403 does not heal when the broadcaster signs in again: sign-in does not
  create overlay subscriptions. After they re-authorize with the missing
  scope, the subscription is created at the next core-api restart (boot
  reconcile) or overlay device mint (the redemption type also on the next
  Currency & Slots settings save).
- A create Twitch accepts (202) is `webhook_callback_verification_pending`;
  the type is reported to the overlay as enabled only once the overlay
  callback answers Twitch's verification (see
  [Enabled subscription types](#enabled-subscription-types)).
- A redemption for a broadcaster with no active device is credited as coins
  but not written to the relay log (there is no overlay to feed, and a device
  minted later must not replay it).
- The redemption subscription is never created on the bot's `/eventsub`
  callback: Twitch allows one subscription per type + condition per app,
  whatever the callback, so a second one there would 409.

## Client

The overlay-side client is `RSNivekRelay.gd` in the overlay repo
(ridiculous-stream-overlay). It dials in, persists the `seq` cursor and sends it
as `since`, and acts on `cheer`, `power_up` and `extension`. `redemption` frames
are received (so the cursor advances) but left to the overlay's direct Twitch
path. Any other kind, including `goal` and `goal_unlocked` until the overlay
ships its goal bar and `follow`, `subscribe`, `sub_gift`, `resub` and `raid`
until it handles them, is logged as unknown with a warning and skipped; the cursor
still advances for sequenced events.

## Not yet built

- **`slots` animation in the overlay.** The event and payload above are live on
  the nivek side; the overlay change that animates them is a separate PR.
- **Goal bar in the overlay.** `goal` / `goal_unlocked` and the after-ready
  state frame are live on the nivek side; drawing them is a separate overlay PR.
- **Follow, sub and raid alerts in the overlay.** The kinds above are live on
  the nivek side; acting on them in `RSNivekRelay.gd` (in place of the
  overlay's own Twitch client) is a separate overlay PR.
- **Chat commands in the overlay.** nivek sends the `command` frames above;
  acting on them in `RSNivekRelay.gd` (in place of the overlay's own Twitch
  chat) is a separate overlay PR.
- **Chat activity widget in the overlay.** nivek sends the `chat_activity`
  frames above; drawing the widget and its effect is a separate overlay PR.
- Broadcasters authorised before `bits:read`, `channel:read:redemptions`,
  `moderator:read:followers` and `channel:read:subscriptions` were added to
  the OAuth scope string hold tokens without them and must sign in again. A
  403 from subscription creation is logged and skipped. Signing in again does
  not create the subscription by itself: it is retried at the next core-api
  restart (boot reconcile) or overlay device mint. `cmd/eventsub-healthcheck`
  is the natural place to detect it proactively.
