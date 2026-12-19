# Deploy runbook: applying `prod-apply-*.sql`

Schema and seed changes ship as hand-run `database/prod-apply-*.sql` files.
They are **not** applied by the deploy pipeline. This runbook is the procedure
for applying one safely.

Why it exists: incident [#172](https://github.com/debugging-in-prod/nivek/issues/172).
An additive `ALTER TABLE ... ADD COLUMN` was applied while core-api was running.
core-api's pooled connections had cached prepared statements for whole-row
selects, and those statements started failing intermittently with
`bind message has N result formats but query has M columns (SQLSTATE 08P01)`.
Then twitch-bot crashed at boot because `/commands` failed. A restart of
core-api drops the pool and fixes it. This runbook makes that restart
mandatory, not something you do after the alert fires.

> CI already proves every `prod-apply-*.sql` applies cleanly on top of
> `init.sql` and is idempotent (job `db-migrations` in `.github/workflows/ci.yml`).
> Don't apply a file whose PR didn't pass that job.

## Where things are

| Thing | Location |
|---|---|
| Host | `ssh vultr` (user `deploy`) |
| Compose project (postgres, core-api, web) | `/home/deploy/actions-runner/_work/nivek/nivek` |
| twitch-bot | host systemd unit `twitch-bot.service` (not in Docker) |
| core-api health | `GET /api/healthz` (container healthcheck + public `https://peanutbudderbot.com/api/healthz`) |

All `docker compose` commands below run from the compose project directory:

```sh
cd /home/deploy/actions-runner/_work/nivek/nivek
```

## 0. Check the deploy order first

Read the header comment of the `prod-apply-*.sql` file. Some files depend on
code being deployed first. For example, a new builtin's seed row needs the bot
binary with that handler. The current bot doesn't crash on an unknown
`handler_key`: `buildCommandMaps` (`internal/libraries/twitchbot/command_loader.go`)
logs `skipping invalid command row: ... unknown handler_key` and skips the row.
The order still matters, for two reasons:

- binaries from before #174 do fail boot on an unknown `handler_key`;
- on the current binary, a row applied before its handler ships stays
  inactive (the trigger does nothing) until the binary is deployed and the
  bot restarted.

Older `prod-apply-*.sql` headers still give the old "fails boot" reason. Leave
them as they are (they're applied history); the order they ask for is still
right. Make sure the merge/deploy that the file depends on is done (GitHub
Actions run is green) before you continue.

## 1. Back up the database (always)

```sh
mkdir -p ~/backups
docker compose exec -T postgres sh -c 'pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Fc' \
  > ~/backups/nivek-$(date -u +%Y%m%dT%H%M%SZ).dump
ls -lh ~/backups | tail -n 3   # non-zero size, fresh timestamp
```

The command runs inside the postgres container, so no credentials touch the
host shell or its history. Restore, if you ever need it:

```sh
docker compose exec -T postgres sh -c 'pg_restore -U "$POSTGRES_USER" -d "$POSTGRES_DB" --clean --if-exists' \
  < ~/backups/<file>.dump
```

## 2. Apply the SQL

```sh
docker compose exec -T postgres sh -c 'psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"' \
  < database/prod-apply-<name>.sql
```

`ON_ERROR_STOP=1` aborts on the first error, so a failure doesn't leave the
rest of the file half-applied. The files are written to be idempotent, so
re-running one after fixing the cause is safe.

## 3. ALWAYS restart core-api and wait until it is healthy

Do this even when the change "only adds a column" or "only inserts rows".
Additive changes are exactly what broke #172.

```sh
docker compose restart core-api

# Wait for every core-api container to report healthy (up to ~2 min).
for i in $(seq 1 24); do
  s=$(docker compose ps -q core-api | xargs docker inspect --format '{{.State.Health.Status}}' | sort -u)
  echo "core-api: $s"
  [ "$s" = "healthy" ] && break
  sleep 5
done

curl -fsS https://peanutbudderbot.com/api/healthz && echo
# DB-backed public route (the one that 500'd in #172). Hit it a few times so
# it lands on more than one pooled connection.
for i in 1 2 3 4 5; do curl -fsS -o /dev/null -w '%{http_code}\n' https://peanutbudderbot.com/api/commands; done
```

Don't continue until core-api reports `healthy` and every request returns `200`.

## 4. Restart twitch-bot

The bot loads global commands only at boot, so it has to restart after
core-api is healthy, never before.

```sh
sudo systemctl restart twitch-bot
systemctl status twitch-bot --no-pager
```

## 5. Verify the bot in journalctl

```sh
journalctl -u twitch-bot --since "5 min ago" --no-pager
```

Look for:

- a clean boot: no `panic`, no `unable to load commands`, no restart loop
  (`systemctl status` shows one recent start, not several);
- no `SQLSTATE`, `08P01`, or `5xx` lines;
- the bot joining its channels.

Also check core-api for 5xx since the restart:

```sh
docker compose logs --since 5m core-api | grep -E '5xx|SQLSTATE' || echo "clean"
```

## If something is wrong

- **core-api 500s with `08P01` after the apply:** you skipped or raced step 3.
  Restart core-api again (step 3), then the bot (step 4).
- **The SQL itself failed:** nothing after the failing statement ran
  (`ON_ERROR_STOP`). Fix the cause and re-run the file (it's idempotent). If
  data is wrong, restore from the step 1 dump.
- **A new command does nothing, and the bot logs
  `skipping invalid command row: ... unknown handler_key`:** a seed row was
  applied before the binary that handles it was deployed (see step 0). The
  bot keeps running and skips that row. Deploy the binary, then restart the
  bot (step 4) so it reloads commands.
- **twitch-bot crash-loops at boot:** check `journalctl -u twitch-bot` for the
  cause. An unknown `handler_key` only crashes binaries from before #174; on
  the current binary it is logged and skipped (see above).

## Feature rollout: slots / bonus currency

This feature ships as two SQL files plus one deploy, in this exact order. Each
SQL apply uses steps 1–5 above (backup, apply, restart core-api, restart the
bot, check the journal).

1. Apply `database/prod-apply-slots.sql` (the three `channel_currency_*`
   tables only). It's safe at any time, because nothing reads them until the
   new binary is live.
2. Merge/deploy the slots PR so core-api and twitch-bot have the `slots` and
   `balance` handlers and the `/bot/slots/spin` and `/bot/balance` endpoints.
   Restart twitch-bot (the deploy never restarts it) and confirm a clean boot
   in `journalctl -u twitch-bot`.
3. Only after step 2 is verified (the bot is running the new binary), apply
   `database/prod-apply-slots-commands.sql` (the `!slots` and `!balance` seed
   rows), then restart core-api and the bot so the bot loads the rows. Before
   applying, check that no channel has a custom `!slots` or `!balance` command
   (the global builtin would shadow it); the query is in the file header.
4. The overlay animation comes in a later, separate overlay PR. Until then the
   overlay logs `slots` events as an unknown kind and its cursor still
   advances, which is safe.

### Follow-up: `!refill` and custom `!slots <amount>` bets

No schema change (the new ledger reason `slots_refill` fits the existing
unconstrained `reason` column). One seed row, applied in this order:

1. Merge/deploy the PR so core-api has `POST /bot/slots/refill` and custom bets,
   and the bot has the `refill` handler. Restart core-api (wait for healthy),
   then restart twitch-bot, and confirm a clean boot in `journalctl -u twitch-bot`.
   Custom bets and the new `!slots` replies work from here on; `!refill`
   stays inactive until its row exists.
2. Only after step 1 is verified, apply `database/prod-apply-slots-refill.sql`
   (the `!refill` seed row), then restart core-api and the bot so the bot
   loads it. Before applying, check that no channel has a custom `!refill`
   (the query is in the file header).

### Follow-up: `!refill` grants 1000

The refill amount is the Go constant `slots.DefaultRefill` (100 -> 1000), not a
`channel_currency_settings` column, so no balance, ledger or settings row
changes and there is no schema change. `!refill` still only works at a balance
of exactly 0. The only stored text with the old amount is the global `!refill`
command description, fixed by `database/prod-apply-refill-1000.sql` (an
idempotent `UPDATE` guarded on the old text). Apply in this order:

1. Merge/deploy the PR. Restart core-api (wait for healthy), then restart
   twitch-bot and confirm a clean boot in `journalctl -u twitch-bot`. From here
   `!refill` grants 1000 and the "out of coins" reply says 1000.
2. Only after step 1 is verified, apply `database/prod-apply-refill-1000.sql`
   with steps 1–5 above (back up, apply, restart core-api, restart the bot) so
   the dashboard description says 1000. Skipping it is harmless apart from the
   stale "100 more" text.

### Follow-up: `!top` leaderboard

One additive index on `channel_currency_balance` and one seed row, both in
`database/prod-apply-top-builtin.sql`, applied in this order:

1. Merge/deploy the PR so core-api has `GET /bot/balance/top` and the bot has
   the `top` handler. Restart core-api (wait for healthy), then restart
   twitch-bot, and confirm a clean boot in `journalctl -u twitch-bot`. `!top`
   stays inactive until its row exists.
2. Only after step 1 is verified, apply `database/prod-apply-top-builtin.sql`
   (index + `!top` seed row), then restart core-api and the bot so the bot
   loads it. Before applying, check that no channel has a custom `!top`
   (the query is in the file header).

### Follow-up: `!roulette`

No schema change (the ledger reasons `roulette_bet` / `roulette_win` fit the
unconstrained `reason` column). One seed row, applied in this order:

1. Merge/deploy the PR so core-api has `POST /bot/roulette/spin` and the bot
   has the `roulette` handler. Restart core-api (wait for healthy), then
   restart twitch-bot, and confirm a clean boot in `journalctl -u twitch-bot`.
   `!roulette` stays inactive until its row exists.
2. Only after step 1 is verified, apply
   `database/prod-apply-roulette-commands.sql` (the `!roulette` seed row), then
   restart core-api and the bot so the bot loads it. Before applying, check
   that no channel has a custom `!roulette` (the query is in the file header).
   Then, still before applying, take a `pg_dump` backup as in
   [section 1, "Back up the database (always)"](#1-back-up-the-database-always).
   Apply the file with `psql -v ON_ERROR_STOP=1` exactly as in
   [section 2, "Apply the SQL"](#2-apply-the-sql), so a failure stops at the
   first error instead of half-applying the file.
3. The overlay wheel ships in a separate overlay PR; until then `roulette`
   events are logged as an unknown kind and the cursor still advances.

### Follow-up: channel points buy coins

One schema-only SQL file, `database/prod-apply-channel-points-coins.sql`. It
adds two settings columns (`channel_points_reward_id` NULL,
`channel_points_per_coin` DEFAULT 100), one nullable ledger column
(`redemption_id`), and one partial unique index. No seed rows and no bot change.

1. Apply `database/prod-apply-channel-points-coins.sql` with steps 1–5 above.
   It's safe before the deploy because old binaries ignore the new columns.
2. Merge/deploy the PR, then restart core-api and wait until it's healthy.
   The bot doesn't need a restart for this feature (there is no bot change),
   but restarting it per the usual routine does no harm.

The order is recommended, not required. The new core-api reads the new columns
only on the redemption path, so `!slots`, `!balance` and `!refill` work either
way. A redemption that arrives before step 1 is logged ("channel points columns
missing") and acknowledged, which is safe because no channel can have opted in
yet. To opt a channel in afterwards, set its reward id by SQL (the statement is
in the file header).

### Follow-up: channel points without an overlay device

No SQL, no new env var, no bot change. `prod-apply-channel-points-coins.sql`
(above) must already be applied.

1. Merge/deploy the PR, then restart core-api and wait until it's healthy.
   The bot doesn't need a restart (no bot change).
2. On boot, core-api's overlay subscription reconcile now also creates a
   `channel.channel_points_custom_reward_redemption.add` subscription on the
   overlay callback (`OVERLAY_EVENTSUB_CALLBACK_URL`) for every channel with
   `channel_points_reward_id` set, and prunes cheer/power-up subscriptions of
   broadcasters without an active device. Check the core-api log for
   `overlay reconcile: complete for N broadcaster(s) with active devices, M
   buying coins with channel points`.
3. A `not authorized: broadcaster must re-auth` warning for a channel means
   the broadcaster signed in before `channel:read:redemptions` was requested.
   They sign in to the dashboard again, then re-save Currency & Slots (or wait
   for the next core-api restart) to get the subscription.

Requirements: `OVERLAY_EVENTSUB_SECRET` and `OVERLAY_EVENTSUB_CALLBACK_URL`
must be set (they are in prod for the overlay relay). With either unset the
feature is off and nothing changes. The bot's `TWITCH_EVENTSUB_*` settings and
`/eventsub` subscriptions are not touched.

Rollback: redeploying the previous core-api is safe. Its reconcile prunes the
redemption subscriptions of no-device channels on its next boot; credits
already written stay.

## Feature rollout: group Bits goals

B1 is storage only: one schema-only SQL file,
`database/prod-apply-bits-goals.sql`, adding the `bits_goal` and
`bits_goal_contribution` tables and their indexes. No seed rows, and nothing
reads or writes the tables yet.

1. Apply `database/prod-apply-bits-goals.sql` with steps 1–5 above. It's safe
   at any time, before or after the deploy. No binary uses the tables yet, so
   no restart is needed for the feature itself. Still restart core-api
   (step 3), as you do after every apply. The twitch-bot restart is harmless
   but not needed.

B2 (wiring Bits ingest to the store) will need this file applied first.

### B3: `!goal` chat command

No schema change. One seed row in `database/prod-apply-goal-command.sql`,
applied in this order. B1's `database/prod-apply-bits-goals.sql` must already
be applied.

1. Merge/deploy the PR so core-api has `GET /bot/goal`, `POST /bot/goal` and
   `POST /bot/goal/cancel`, and the bot has the `goal` handler. Restart
   core-api (wait for healthy), then restart twitch-bot, and confirm a clean
   boot in `journalctl -u twitch-bot`. `!goal` stays inactive until its row
   exists.
2. Only after step 1 is verified, apply `database/prod-apply-goal-command.sql`
   (the `!goal` seed row) with steps 1–5 above: back up, apply, restart
   core-api (wait for healthy), then restart the bot so it loads the row.
   Before applying, check that no channel has a custom `!goal` (the global
   builtin would shadow it); the query is in the file header.
3. Smoke test as a mod in a channel the bot is in: `!goal` (expect
   `No Bits goal is active. ...`), `!goal 500 test Test goal`
   (`Goal set: Test goal, 500 Bits.`), `!goal` (progress line),
   `!goal cancel` (`Goal cancelled.`). A non-mod's `!goal` gets no reply.

## Automated post-deploy check

`.github/workflows/deploy-prod.yml` ends with a read-only smoke step. It sends
`GET /api/healthz` (retried through the rollout) and then `GET /api/commands`
five times (not retried, so an intermittent 500 isn't hidden). The deploy job
fails on any non-2xx. It doesn't restart anything and it doesn't apply SQL.
This runbook is still the only way prod-apply SQL reaches prod.

## twitch-bot binary location

The canonical twitch-bot binary is `/home/deploy/nivek-bin/twitch-bot`,
outside the checkout. Both `deploy-prod.yml` and `build.yml` rebuild it there
from their own commit on every deploy (build to `twitch-bot.new`, then an
atomic rename). The two workflows share the `production-deploy` concurrency
group, so a pending run can be cancelled; building in both means the binary
still matches the last deployed commit (issue
[#256](https://github.com/debugging-in-prod/nivek/issues/256)). If the build
fails in `build.yml`, the previous canonical binary is kept and still
installed, and the run goes red. The last step of the deploy job in
both `deploy-prod.yml` and `build.yml` copies it into
`/home/deploy/actions-runner/_work/nivek/nivek/bin/twitch-bot`, the path the
`twitch-bot.service` `ExecStart` runs. The copy happens on every deploy, even
when an earlier step failed. It's needed because `actions/checkout` cleans the
gitignored `bin/` in the shared workspace (issue
[#248](https://github.com/debugging-in-prod/nivek/issues/248)). The two
workflows share the `production-deploy` concurrency group, so they never run
at the same time. Deploys never restart the bot.

If the bot fails to start with `status=203/EXEC` (binary missing), reinstall
the canonical copy and restart. Run this as `deploy`, not root:

```sh
cd /home/deploy/actions-runner/_work/nivek/nivek
mkdir -p bin
cp -f /home/deploy/nivek-bin/twitch-bot bin/twitch-bot.new \
  && chmod 755 bin/twitch-bot.new && mv -f bin/twitch-bot.new bin/twitch-bot
sudo systemctl restart twitch-bot
```

If `/home/deploy/nivek-bin/twitch-bot` is missing too, build it first (as
`deploy`, from the checkout):

```sh
mkdir -p /home/deploy/nivek-bin
/usr/local/go/bin/go build -o /home/deploy/nivek-bin/twitch-bot.new ./cmd/twitch-bot \
  && mv -f /home/deploy/nivek-bin/twitch-bot.new /home/deploy/nivek-bin/twitch-bot
```
