-- Production apply for the !goal global builtin (group Bits goals, B3): one
-- seed row. Mods/broadcaster create, show and cancel the channel's goal from
-- chat ("!goal", "!goal <bits> <effect> <title>", "!goal cancel").
-- Safe to re-run: INSERT ... ON CONFLICT (trigger) WHERE scope = 'global' DO
-- NOTHING. Purely additive: no table, column or index changes. !goal uses the
-- B1 tables (nivek.bits_goal, nivek.bits_goal_contribution), so
-- database/prod-apply-bits-goals.sql must already be applied.
--
-- !!! APPLY ONLY AFTER the new binary is deployed AND twitch-bot has been
-- !!! restarted onto it. A command row whose handler_key ('goal') is not in the
-- !!! running binary's builtinRegistry must never exist in prod: binaries from
-- !!! before #174 fail boot on an unknown handler_key, and the current binary
-- !!! logs "skipping invalid command row" and leaves the command dead until the
-- !!! next restart. See docs/deploy-runbook.md step 0.
--
-- Deploy order (important):
--   1. Merge/deploy the PR FIRST (core-api gets GET /bot/goal,
--      POST /bot/goal and POST /bot/goal/cancel; the bot gets the 'goal'
--      handler). Restart core-api (wait for healthy), THEN restart twitch-bot,
--      per docs/deploy-runbook.md. Verify the bot is running the new binary
--      (clean boot in journalctl).
--   2. THEN apply this file (backup first, ON_ERROR_STOP=1), restart core-api
--      (wait for healthy), and restart twitch-bot so it loads the row (global
--      commands load only at boot).
--
-- Before step 2, check no channel has a custom !goal (a global builtin wins
-- the trigger, so it would shadow it); expect zero rows:
--   SELECT channel_twitch_id, trigger FROM nivek.command
--    WHERE scope = 'channel' AND trigger = '!goal';
--
-- min_role 'mod' is what the commands page shows; the bot enforces
-- mod/broadcaster in the handler (non-mods get no reply). 5s cooldown.

INSERT INTO nivek.command (trigger, kind, handler_key, min_role, cooldown_secs, description) VALUES
    ('!goal', 'builtin', 'goal', 'mod', 5, 'Group Bits goal (broadcaster/mods only). "!goal" shows progress and top contributors, "!goal <bits> <effect> <title>" starts one (e.g. "!goal 500 chaos Chaos Mode"), "!goal cancel" cancels it. Every cheer, power-up and Bits extension purchase counts; the goal unlocks once at its target.')
ON CONFLICT (trigger) WHERE scope = 'global' DO NOTHING;
