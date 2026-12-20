# Overlay diagnostics upload

The overlay app (ridiculous-stream-overlay) has an opt-in "Share diagnostics"
toggle (off by default) and a "Send diagnostics" button. The button posts the
overlay's **already sanitized** log to core-api, which redacts it again and
keeps it for a bounded time. This page is the contract the overlay client
implements.

The overlay sends only the newest few sanitized log files (`*.log` / `*.txt`)
and the metadata fields below: never sounds, videos, `settings.tres`, or any
other file. The client is `classes/RSDiagnostics.gd` in the overlay repo; it
sends a `"startup"` report once per session and a `"manual"` one from the
button, both only while the toggle is on.

## Request

```
POST /api/overlay/diagnostics
Authorization: Bearer rsov_…
Content-Type: application/json
```

```json
{
  "schema": 1,
  "app_version": "2024.11.10.1",
  "platform": "Windows",
  "engine": "4.6.1-stable (official)",
  "sent_at": "2026-12-19T12:00:00Z",
  "trigger": "manual",
  "logs": [
    {"name": "godot.log", "content": "<sanitized text>"},
    {"name": "godot2026-12-18T21.14.03.log", "content": "<sanitized text>"}
  ]
}
```

- **Auth.** The overlay's device token (the `rsov_…` token the streamer pasted
  in, the same one sent in the relay's `hello` frame) as a bearer header. It
  is checked exactly like the relay handshake: `sha256(token)` must match a
  non-revoked `nivek.overlay_device` row. The route is outside the dashboard
  session/JWT middleware; no cookie, CSRF header, or CORS is involved. The
  overlay omits the header when no token is configured; that gets 401.
- **Body.** At most **960 KiB** (983040 bytes), uncompressed (no
  `Content-Encoding`). The overlay caps itself at 3 files, 64 Ki characters
  per file and 160 Ki characters in total; even if every character were a
  4-byte UTF-8 one, that body is about 640 KiB. (core-api's global body limit
  is 1,000,000 bytes, so this route's own limit answers first.)
- **Fields.** Only `logs` is required. Unknown fields are refused, at the top
  level and inside each `logs` entry.

  | Field | Type | Limit | Stored as |
  |---|---|---|---|
  | `logs` | array of `{"name", "content"}` objects, 1 to 10 entries, at least one with non-blank `content` | whole body ≤ 960 KiB; `name` ≤ 255 characters | `logs` (one text, see below) |
  | `schema` | integer, optional | must be `1` | not stored |
  | `app_version` | string, optional | 64 characters | `overlay_version` |
  | `platform` | string, optional (Godot `OS.get_name()`) | 128 characters | `os` |
  | `engine` | string, optional (Godot version string) | 64 characters | `godot_version` |
  | `trigger` | string, optional: `"manual"` or `"startup"` (other short values are kept as-is) | 32 characters | `upload_trigger` |
  | `sent_at` | string, optional | RFC 3339 (`2026-12-19T12:00:00Z`); a zone-less `2026-12-19T12:00:00` is read as UTC | `client_sent_at` |

  The entries are stored as one text, in the order sent, each under a header
  line naming the file:

  ```
  === godot.log ===
  <content>

  === godot2026-12-18T21.14.03.log ===
  <content>
  ```

  Names are flattened to one line and redacted like the content; a blank
  name shows as `(unnamed)`.
- **Godot JSON quirks.** Godot's `JSON.stringify` writes a vertical tab as
  the non-standard escape `\v` and leaves other control characters (except
  `\b \f \n \r \t`) raw. Inside
  strings the server rewrites both to `\u00XX` before decoding, so such logs
  are accepted.
- **Older form (still accepted).** `logs` may be a single string, and
  `overlay_version` / `os` / `godot_version` may be used instead of
  `app_version` / `platform` / `engine` (sending both names of a pair is a
  400). `Content-Type: text/plain` is also accepted: the body is the log and
  there is no metadata. New clients should use the form above.

## Responses

All error bodies are `{"error": "<message>"}`.

| Status | When |
|---|---|
| `201 Created` | Stored. Body: `{"id": 123, "received_at": "2026-12-19T12:00:00Z"}` |
| `400 Bad Request` | Invalid JSON, unknown field (top level or in a `logs` entry), trailing data, missing/empty `logs` or all contents blank, more than 10 `logs` entries, a field over its limit, `schema` other than 1, unparseable `sent_at`, both a field and its older alias |
| `401 Unauthorized` | Missing or non-bearer `Authorization`, malformed token, unknown or revoked token (`WWW-Authenticate: Bearer`). Indistinguishable on purpose |
| `413 Payload Too Large` | Body over 960 KiB |
| `415 Unsupported Media Type` | `Content-Type` not `application/json` or `text/plain`, or a `Content-Encoding` other than `identity` |
| `429 Too Many Requests` | More than 5 uploads from this device in the last hour. `Retry-After` gives the seconds until the next one is accepted |
| `500 Internal Server Error` | Server-side failure (generic message) |

The token is checked before the body is read, so a request with a bad token
gets 401 even when it is also too large.

## Server side

- **Redaction (defense in depth).** Before storing, core-api runs each log
  file's content and name, and the metadata, through `overlaydiag.Sanitize`,
  which replaces with `[REDACTED]`: device tokens (`rsov_…`), bare Twitch
  stream keys (`live_<digits>_<alphanumerics>`), `oauth:…` tokens, JWTs, bearer
  credentials, `Authorization` values, and the value of any `key=value`,
  `key: value` or `"key": "value"` pair whose key ends in `token`, `secret`,
  `password`, `passwd`, `pwd`, `api_key`/`apikey`, `cookie`,
  `stream_key`/`stream-key`/`streamkey`, `private_key`/`private-key`/`privatekey`,
  `auth` or `credential` (so `obs_password`, `twitch_client_secret`,
  `refresh_token`, `device_token`, `auth_token`, `Set-Cookie`, …). A quoted
  value is redacted up to its closing quote, spaces included; an unquoted
  `Cookie`/`Set-Cookie` value is redacted to the end of the line; any other
  unquoted value stops at whitespace, a quote, `&`, `,`, `;` or `}`.
  - **Unterminated quoted values.** A secret key whose value opens a quote
    but has no closing quote before the end of the line (truncated or
    malformed text) is redacted from the quote to the end of the line, so a
    value with spaces is never left partly visible. A line ends at `\n`,
    `\r\n`, a lone `\r`, or the end of the text, and the line break is kept.
    If such a value runs into another secret key that opens the same kind of
    quote on that line (`password="a b token="c"`), the rest of the line is
    redacted too, so the later value can't be mistaken for a closing quote.
  - **Private key blocks.** PEM private keys (`-----BEGIN PRIVATE KEY-----`,
    `-----BEGIN RSA PRIVATE KEY-----`, `EC`, `ENCRYPTED`, `OPENSSH`, …) and
    PGP private keys (`-----BEGIN PGP PRIVATE KEY BLOCK-----`) are redacted
    from the `BEGIN` line through the matching `END` line, across lines, so
    no body line is stored. A `BEGIN` line with no `END` (truncated text) is
    redacted to the end of the text. Public key blocks are left alone.
  It also drops NUL bytes and replaces invalid UTF-8. The overlay must still
  sanitize first: the server cannot recognise channel names or usernames.
- **What is stored** (`nivek.overlay_diagnostic`): the redacted log text, the
  three metadata strings, `trigger` as `upload_trigger`, `sent_at` as
  `client_sent_at`, `received_at`, and the
  **device id only**. The token is never stored; the owning user is reachable
  through `overlay_device` when abuse needs tracing, so no user id is copied.
- **Retention.** Uploads older than **30 days** are deleted on every accepted
  upload and once at each core-api boot. Each device keeps only its newest
  **20** uploads. Rows are also deleted with their device (and so with the
  user's account).
- **Rate limit.** 5 uploads per device per rolling hour, counted from the
  stored rows inside the insert transaction (the device row is locked, so
  concurrent uploads cannot slip past the limit).

Code: `internal/libraries/overlaydiag` (validation, redaction, store,
retention) and `cmd/core-api/endpoints/overlay/diagnostics.go` (HTTP).
Schema: `database/prod-apply-overlay-diagnostics.sql`, mirrored in
`database/overlay-relay.sql` next to `overlay_device`.
