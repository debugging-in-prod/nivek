-- Production apply for !refill granting 1000 instead of 100: description only.
--
-- The refill amount itself is the Go constant slots.DefaultRefill, not a
-- column, so the new amount takes effect with the deploy and no balance,
-- ledger or channel_currency_settings row changes. The only stored text that
-- names the old amount is the global !refill command's description (shown in
-- the dashboard command list), which still says "100 more".
--
-- No schema change. Safe to re-run: the UPDATE only touches the global
-- !refill row while it still has the exact old description, so a second run
-- (or a description someone has since edited by hand) changes nothing.
--
-- Apply AFTER the new binary is deployed (core-api and twitch-bot restarted
-- onto it), so the text never promises 1000 while chat still grants 100. Then
-- restart core-api (wait for healthy) and twitch-bot so both reload command
-- rows. See docs/deploy-runbook.md, "Follow-up: !refill grants 1000".
--
-- Check before / after:
--   SELECT trigger, scope, description FROM nivek.command
--    WHERE trigger = '!refill' AND scope = 'global';

UPDATE nivek.command
   SET description = 'Out of this channel''s bonus currency? !refill gives you 1000 more, but only when your balance is exactly 0. Balances are per channel.',
       updated_at = now()
 WHERE trigger = '!refill'
   AND scope = 'global'
   AND description = 'Out of this channel''s bonus currency? !refill gives you 100 more, but only when your balance is exactly 0. Balances are per channel.';
