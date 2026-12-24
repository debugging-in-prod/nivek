# Overlay Twitch API

HTTP routes on core-api that let the overlay app (ridiculous-stream-overlay)
act on Twitch as its broadcaster: look up users and live streams, send chat
messages and announcements, shout out, raid, change the stream title, and list
or change channel point rewards. The overlay holds only its nivek device token;
core-api holds the Twitch token, refreshes it, and never returns it.

This page is the contract the overlay implements. The event stream is in
[OVERLAY_RELAY.md](OVERLAY_RELAY.md).

## Authentication

```
Authorization: Bearer rsov_…
```

The same device token as the relay's `hello` frame, checked the same way
(`sha256(token)` must match a non-revoked `nivek.overlay_device` row). No
cookie, CSRF header or CORS is involved. The broadcaster is always the
device's owner; no request names them.

Base URL: `https://peanutbudderbot.com/api` (the relay URL with `wss` changed
to `https` and `/overlay/connect` removed).

## Conventions

- Every success is **200** with a JSON body. Every failure is a non-2xx with
  the [error body](#errors).
- Request bodies are JSON, at most 16 KiB. **Unknown fields are refused**
  (400 `invalid_request`). Godot's `JSON.stringify` output is accepted.
- **All ids are strings** (`"42"`, not `42`), in requests and responses. A
  numeric id in a request body is refused.
- Allow at least 30 seconds before timing out: a request can include a token
  refresh.

## Routes

| Route | Twitch scope | Replaces in the overlay |
|---|---|---|
| [`GET /api/overlay/twitch/user`](#get-apioverlaytwitchuser) | none | `get_user`, `get_user_by_id` |
| [`GET /api/overlay/twitch/user/color`](#get-apioverlaytwitchusercolor) | none | `get_user_color` |
| [`GET /api/overlay/twitch/streams`](#get-apioverlaytwitchstreams) | none | `get_live_streamers_data` |
| [`POST /api/overlay/twitch/chat`](#post-apioverlaytwitchchat) | `user:write:chat` | `chat`, `chat_message_to_t_user` |
| [`POST /api/overlay/twitch/announcement`](#post-apioverlaytwitchannouncement) | `moderator:manage:announcements` | `announcement` |
| [`POST /api/overlay/twitch/shoutout`](#post-apioverlaytwitchshoutout) | `moderator:manage:shoutouts` | `api.send_a_shoutout` |
| [`POST /api/overlay/twitch/raid`](#post-apioverlaytwitchraid) | `channel:manage:raids` | `raid` |
| [`PUT /api/overlay/twitch/channel`](#put-apioverlaytwitchchannel) | `channel:manage:broadcast` | `api.modify_channel_information` |
| [`GET /api/overlay/twitch/rewards`](#get-apioverlaytwitchrewards) | `channel:read:redemptions` | `api.get_custom_reward` |
| [`PUT /api/overlay/twitch/rewards/:id`](#put-apioverlaytwitchrewardsid) | `channel:manage:redemptions` | `api.update_custom_reward` |

Routes with no scope still need the broadcaster's stored Twitch token, so they
can answer `twitch_reauth_required` too.

### `GET /api/overlay/twitch/user`

Query: exactly one of `id` (numeric Twitch user id) or `login` (case and a
leading `@` do not matter; URL-encode it).

```json
{
  "id": "42",
  "login": "bob",
  "display_name": "Bob",
  "type": "",
  "broadcaster_type": "affiliate",
  "description": "…",
  "profile_image_url": "https://…",
  "offline_image_url": "https://…",
  "created_at": "2020-01-01T00:00:00Z"
}
```

Unknown user: 404 `user_not_found`. Twitch's deprecated `view_count` is not
returned.

### `GET /api/overlay/twitch/user/color`

Query: `user_id`.

```json
{"user_id": "42", "user_login": "bob", "user_name": "Bob", "color": "#9146FF"}
```

`color` is `""` when the user never picked one. Unknown user: 404
`user_not_found`.

### `GET /api/overlay/twitch/streams`

Query: `user_id`, repeated 1 to 100 times (`?user_id=42&user_id=43`; not comma
separated). Split longer lists into several requests.

```json
{
  "streams": [
    {
      "id": "9",
      "user_id": "42",
      "user_login": "bob",
      "user_name": "Bob",
      "game_id": "1",
      "game_name": "Software and Game Development",
      "type": "live",
      "title": "…",
      "viewer_count": 7,
      "started_at": "2026-12-24T10:00:00Z",
      "language": "en",
      "thumbnail_url": "https://…-{width}x{height}.jpg"
    }
  ]
}
```

Only live users are listed; nobody live is `{"streams": []}`. `thumbnail_url`
keeps the literal `{width}` and `{height}` for the overlay to fill in.

### `POST /api/overlay/twitch/chat`

```json
{"message": "Hello!", "broadcaster_id": "42"}
```

| Field | Required | Meaning |
|---|---|---|
| `message` | yes | The text, see [message text](#message-text) |
| `broadcaster_id` | no | Whose chat to post in. Omitted or `""`: the broadcaster's own |

```json
{"message_id": "abc-123", "message": "Hello!"}
```

The sender is always the broadcaster, never the bot. A message Twitch accepts
but does not post (AutoMod, slow mode, duplicate) is 422 `message_dropped` with
Twitch's reason in `error`.

### `POST /api/overlay/twitch/announcement`

```json
{"message": "Check this out", "color": "purple"}
```

`message` as above. `color` is optional: `primary` (default), `blue`, `green`,
`orange` or `purple`. Always posts in the broadcaster's own chat.

```json
{"message": "Check this out", "color": "purple"}
```

### Message text

For chat and announcements alike, nivek applies the bot's own reply rules
before sending: newlines, tabs and whitespace runs become one space, leading
`/` and `.` are removed (viewer text must never become a chat command), and the
text is cut to 450 characters, ending in `…`. The response's `message` is the
text as sent. Text with nothing left is 400 `invalid_request`.

### `POST /api/overlay/twitch/shoutout`

```json
{"to_broadcaster_id": "42"}
```

The response repeats the request. Twitch requires the broadcaster to be live
(otherwise 400 `twitch_rejected`) and allows one shoutout every 2 minutes, and
one per target every 60 minutes (otherwise 429 `twitch_rate_limited`).

### `POST /api/overlay/twitch/raid`

```json
{"to_broadcaster_id": "42"}
```

```json
{"to_broadcaster_id": "42", "created_at": "2026-12-24T12:00:00Z"}
```

This starts Twitch's raid countdown, as `/raid` does. Already raiding: 409
`twitch_conflict`. Twitch allows 10 raid requests per 10 minutes.

### `PUT /api/overlay/twitch/channel`

```json
{"title": "New stream title"}
```

`title` is 1 to 140 characters after trimming; longer is refused, not cut. The
response is the title as set, in the same shape.

### `GET /api/overlay/twitch/rewards`

Query: `only_manageable` (`true` or `false`, default `false`). `true` lists only
the rewards nivek may change, see [below](#put-apioverlaytwitchrewardsid).

```json
{
  "rewards": [
    {
      "broadcaster_id": "1001",
      "broadcaster_login": "me",
      "broadcaster_name": "Me",
      "id": "92af127c-7326-4483-a52b-b0da0be61c01",
      "title": "beans",
      "prompt": "",
      "cost": 50,
      "image": {"url_1x": "https://…", "url_2x": "https://…", "url_4x": "https://…"},
      "default_image": {"url_1x": "https://…", "url_2x": "https://…", "url_4x": "https://…"},
      "background_color": "#00E5CB",
      "is_enabled": true,
      "is_user_input_required": false,
      "max_per_stream_setting": {"is_enabled": false, "max_per_stream": 0},
      "max_per_user_per_stream_setting": {"is_enabled": false, "max_per_user_per_stream": 0},
      "global_cooldown_setting": {"is_enabled": false, "global_cooldown_seconds": 0},
      "is_paused": false,
      "is_in_stock": true,
      "should_redemptions_skip_request_queue": false,
      "redemptions_redeemed_current_stream": null,
      "cooldown_expires_at": null
    }
  ]
}
```

Field names and nesting are Twitch's, so rewards the overlay already saved to
disk keep the same shape. `image`, `redemptions_redeemed_current_stream` and
`cooldown_expires_at` can be `null`.

### `PUT /api/overlay/twitch/rewards/:id`

```json
{"is_enabled": false, "title": "beans"}
```

Send either field or both; an omitted field is unchanged. `title` is 1 to 45
characters. The response is the updated reward, one object from the list above.

**Twitch lets only the application that created a reward change it.** Rewards
made in the Twitch dashboard, or by the overlay's old Twitch application, answer
403 `reward_not_manageable`, and signing in again does not help. nivek does not
create rewards today, so `?only_manageable=true` normally returns an empty list.
The overlay should disable the toggle for any reward that list lacks.

## Errors

```json
{
  "error": "a Twitch permission is missing; sign in with Twitch again at peanutbudderbot.com",
  "code": "missing_twitch_scope",
  "required_scope": "channel:manage:raids"
}
```

Branch on `code`. `error` is text for a person, may change, and never holds a
token. `required_scope` is present only with `missing_twitch_scope`.

| Status | `code` | Meaning | The overlay should |
|---|---|---|---|
| 400 | `invalid_request` | nivek refused the request; Twitch was not called | Fix the request |
| 400 | `twitch_rejected` | Twitch refused it (not live, blocked target, AutoMod) | Show `error` |
| 401 | `invalid_device_token` | Device token missing, wrong or revoked | Ask for a new device token |
| 403 | `twitch_reauth_required` | No usable Twitch token: they have not signed in since nivek began storing it, or they disconnected nivek on Twitch or changed their password | Ask the streamer to sign in at peanutbudderbot.com |
| 403 | `missing_twitch_scope` | They have not granted `required_scope` | Same as above |
| 403 | `reward_not_manageable` | Another application created the reward | Say it can only be changed on Twitch |
| 403 | `twitch_forbidden` | Twitch does not allow it (banned in that chat, not an affiliate) | Show `error` |
| 404 | `user_not_found` | No such Twitch user | Show "not found" |
| 404 | `twitch_not_found` | The raid target or reward does not exist | Show `error` |
| 409 | `twitch_conflict` | Already raiding | Show `error` |
| 422 | `message_dropped` | Twitch did not post the chat message | Show `error` |
| 429 | `twitch_rate_limited` | Twitch limit or cooldown. `Retry-After` (seconds) is set only when Twitch says when it ends | Wait; do not loop |
| 500 | `internal_error` | nivek failed | Try later |
| 502 | `twitch_unavailable` | Twitch is down, too slow, or gave an unusable answer | Try later |

**401 always means the device token**, never Twitch. Signing in with Twitch
again does not change the device token, so the overlay can simply retry
afterwards.

Lookups are safe to retry. Do not automatically retry an action after a 502 or a
dropped connection: Twitch may have done it, and a repeat could post twice.

## The Twitch token

- **Stored at sign-in.** The OAuth callback stores the broadcaster's access and
  refresh token in `nivek.twitch_user_token`, replacing any earlier pair. A
  failure to store never fails the sign-in. Before this table existed nivek kept
  no user token, so **every broadcaster must sign in once more** before these
  routes work for them.
- **Encrypted.** Both tokens are sealed with AES-256-GCM under a key derived
  from `TWITCH_CLIENT_SECRET`. Changing that secret makes the stored tokens
  unreadable, and everyone gets `twitch_reauth_required` until they sign in.
- **Refreshed automatically**, when under 5 minutes from expiry or when Twitch
  rejects it, with one retry of the call. Refreshes are serialised per user
  inside the process (single core-api, as the relay assumes).

### Scopes

Sign-in requests these (`signInScopes` in
`cmd/core-api/endpoints/user/auth/twitch.go`):

| Scope | For | |
|---|---|---|
| `channel:bot` | Bot chat | existing |
| `bits:read` | EventSub | existing |
| `channel:read:redemptions` | EventSub, listing rewards | existing |
| `channel:read:subscriptions` | EventSub | existing |
| `moderator:read:followers` | EventSub | existing |
| `user:write:chat` | Chat | **added** |
| `moderator:manage:announcements` | Announcements | **added** |
| `moderator:manage:shoutouts` | Shoutouts | **added** |
| `channel:manage:raids` | Raids | **added** |
| `channel:manage:broadcast` | Stream title | **added** |
| `channel:manage:redemptions` | Changing rewards | **added** |

## Deploy

1. Apply `database/prod-apply-twitch-user-token.sql` (additive, safe to re-run)
   before the deploy, per [deploy-runbook.md](deploy-runbook.md). Without the
   table sign-in still works, but no token is stored and these routes answer
   500.
2. Deploy, then restart core-api. No new env var, no twitch-bot change.
3. Each streamer who uses the overlay signs in at peanutbudderbot.com again and
   accepts the new permissions.
