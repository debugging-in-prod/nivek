# Local LLM greeting (prototype)

Adds one personalised line (at most 150 characters) under the dashboard's
"Good Afternoon, name" header. It is written by Qwen2.5-0.5B-Instruct (Q4_K_M)
running in a local llama.cpp `llama-server`. **Off by default.**

## How it works

1. The dashboard calls `GET /api/greeting` after it has rendered, and only when
   `/api/profile` says the feature is on.
2. core-api answers at once from an in-memory cache. If the line is missing or
   older than the TTL, it starts one background refresh and serves the old line
   meanwhile. Only one generation runs at a time, across all channels.
3. A refresh reads the title, category and live status from Twitch. Unless the
   channel is offline, it also asks the bot for recent chat.
4. The reply is reduced to one line of plain text. If anything fails, the
   dashboard shows nothing extra, and core-api waits a minute before retrying.

**Chat buffer.** The bot keeps the last 8 messages of each live channel in
memory, without chatter names or `!commands`. core-api reads them through the
bot's existing HMAC-signed listener (`POST /internal/recent-chat`) when it
refreshes that channel. Nothing is written to Postgres, and the buffer is
dropped when the stream ends.

**Limitations**

- Restarting the bot empties the buffer; restarting core-api empties the cache.
- Channels that haven't granted chat-read have no buffer. Their line uses the
  Twitch channel info only.
- Chat and titles are untrusted, and a model this small can be steered by them
  or write something odd. Only the signed-in streamer sees the line. It is shown
  as plain text, with web addresses removed.

## Settings

| Variable | Default | Read by | Purpose |
| --- | --- | --- | --- |
| `GREETING_LLM_ENABLED` | `false` | core-api, twitch-bot | Turns the feature on. Without it on the bot, greetings use Twitch channel info only. |
| `GREETING_LLM_URL` | `http://127.0.0.1:8081` | core-api | `llama-server` address. `docker-compose.yml` defaults to `http://172.19.0.1:8081`, the host as seen from the container. |
| `GREETING_LLM_MODEL` | `Qwen2.5-0.5B-Instruct` | core-api | Model name sent in the request. |
| `GREETING_LLM_API_KEY` | empty | core-api | Optional key sent to `llama-server` as a bearer token. Must match its `--api-key`. Empty sends none. |
| `GREETING_LLM_TIMEOUT` | `20s` | core-api | Limit for one generation (1s to 60s). |
| `GREETING_LLM_TTL` | `20m` | core-api | How long a line stays fresh (15m to 30m). |

Out-of-range durations are clamped. Malformed values fall back to the default.

## Run the model

Install [llama.cpp](https://github.com/ggml-org/llama.cpp), then:

```bash
llama-server \
  -hf Qwen/Qwen2.5-0.5B-Instruct-GGUF:Q4_K_M \
  --alias Qwen2.5-0.5B-Instruct \
  --host 127.0.0.1 --port 8081 \
  --api-key "$GREETING_LLM_API_KEY" \
  --ctx-size 512 --threads 1 --parallel 1 \
  --cache-ram 0 --no-ui
```

The API key is optional. To use one, export `GREETING_LLM_API_KEY` in this shell
and set the same value for core-api. Use one random value without commas
(`llama-server` reads commas as a list of keys), for example from
`openssl rand -hex 32`. Without a key, leave out the `--api-key` line.

The first run downloads about 491 MB. To use a file you already have, replace
`-hf ...` with `-m qwen2.5-0.5b-instruct-q4_k_m.gguf`.

## Test locally

Unit tests use a fake model server, so they need no download:

```bash
go test -race ./internal/libraries/greeting ./internal/libraries/twitchbot ./cmd/core-api/...
```

Check the real model on its own:

```bash
curl -s http://127.0.0.1:8081/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -H "Authorization: Bearer $GREETING_LLM_API_KEY" \
  -d '{"model":"Qwen2.5-0.5B-Instruct","max_tokens":48,"messages":[{"role":"user","content":"Greet a Twitch streamer named Alex who is live playing Chess, in one short line."}]}'
```

For the whole path, set `GREETING_LLM_ENABLED=true` in your local `.env`,
start core-api (and the bot, for chat) as usual, and sign in to the dashboard.
The line appears a few seconds after the first load. Failures are logged by
core-api as `[Greeting]` warnings.

## Small VPS notes (1 vCPU, about 1.2 GiB free RAM)

- Keep `--ctx-size 512 --threads 1 --parallel 1`. The prompt is sized for that
  context.
- Keep `--cache-ram 0`. The prompt cache may otherwise grow to 8 GiB.
- Expect memory use somewhat above the 491 MB model file. Measure it on the
  host before leaving it on.
- A generation keeps the only vCPU busy, so run `llama-server` at low priority
  (`nice -n 19`, or `CPUWeight=` and `MemoryMax=` in a systemd unit). If it is
  too slow, requests time out and the dashboard stays as it was.
- Set `GREETING_LLM_API_KEY` so `llama-server` rejects completion requests
  without the key. Without it, anything that can reach the port can use the
  model. A key given as `--api-key` shows in the host's process list;
  `llama-server` also reads it from the `LLAMA_API_KEY` environment variable.
- Never expose the port publicly, even with a key: the connection is plain HTTP
  and the health check stays open. For core-api in Docker, bind it to the bridge
  address (`--host 172.19.0.1`), not to all interfaces.
