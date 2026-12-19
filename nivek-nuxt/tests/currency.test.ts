import { test } from 'node:test'
import assert from 'node:assert/strict'
import {
  currencySettingsBody,
  normalizeUnitName,
  payoutMultiplier,
  settingsToDraft,
  validateCurrencyDraft,
} from '../app/utils/currency.ts'
import type { CurrencySettingsDraft } from '../app/types/currency.ts'

const ok: CurrencySettingsDraft = {
  unit_name: 'coins',
  start_balance: 100,
  slots_bet: 10,
  slots_odds: 20,
  slots_payout: 200,
  slots_enabled: true,
  channel_points_reward_id: '',
  channel_points_per_coin: 100,
}

test('validateCurrencyDraft mirrors the server rules', () => {
  assert.equal(validateCurrencyDraft(ok), null)
  assert.match(validateCurrencyDraft({ ...ok, unit_name: ' \t ' }) ?? '', /^Currency name/)
  assert.match(validateCurrencyDraft({ ...ok, unit_name: 'x'.repeat(33) }) ?? '', /^Currency name/)
  assert.equal(validateCurrencyDraft({ ...ok, unit_name: '🥜'.repeat(32) }), null)
  assert.match(validateCurrencyDraft({ ...ok, start_balance: -1 }) ?? '', /^Starting balance/)
  assert.equal(validateCurrencyDraft({ ...ok, start_balance: 0 }), null)
  assert.match(validateCurrencyDraft({ ...ok, start_balance: null }) ?? '', /^Starting balance/)
  assert.match(validateCurrencyDraft({ ...ok, slots_bet: 0 }) ?? '', /^Default bet/)
  assert.match(validateCurrencyDraft({ ...ok, slots_bet: 1.5 }) ?? '', /^Default bet/)
  assert.match(validateCurrencyDraft({ ...ok, slots_bet: 1_000_000_000_001 }) ?? '', /^Default bet/)
  assert.match(validateCurrencyDraft({ ...ok, slots_odds: 1 }) ?? '', /^Win odds/)
  assert.match(validateCurrencyDraft({ ...ok, slots_odds: 1_000_001 }) ?? '', /^Win odds/)
  assert.match(validateCurrencyDraft({ ...ok, slots_payout: -1 }) ?? '', /^Payout/)
  assert.equal(validateCurrencyDraft({ ...ok, slots_payout: 0 }), null)
  assert.match(
    validateCurrencyDraft({ ...ok, channel_points_reward_id: 'two words' }) ?? '',
    /^Reward id may/,
  )
  assert.match(
    validateCurrencyDraft({ ...ok, channel_points_reward_id: 'a'.repeat(65) }) ?? '',
    /^Reward id must/,
  )
  assert.equal(validateCurrencyDraft({ ...ok, channel_points_reward_id: ' 0a1b-2c3d_E ' }), null)
  assert.match(
    validateCurrencyDraft({ ...ok, channel_points_per_coin: 0 }) ?? '',
    /^Channel points per coin/,
  )
})

test('currencySettingsBody normalises like the server; blank reward is null', () => {
  assert.deepEqual(
    currencySettingsBody({
      ...ok,
      unit_name: '  peanut \u0007 bucks ',
      channel_points_reward_id: '   ',
    }),
    { ...ok, unit_name: 'peanut bucks', channel_points_reward_id: null },
  )
  assert.equal(
    currencySettingsBody({ ...ok, channel_points_reward_id: ' abc ' }).channel_points_reward_id,
    'abc',
  )
  assert.equal(normalizeUnitName('a\nb'), 'a b')
})

test('settingsToDraft maps a null reward id to blank', () => {
  const d = settingsToDraft({ ...ok, channel_points_reward_id: null })
  assert.equal(d.channel_points_reward_id, '')
  assert.equal(
    settingsToDraft({ ...ok, channel_points_reward_id: 'r1' }).channel_points_reward_id,
    'r1',
  )
})

test('payoutMultiplier is payout / bet', () => {
  assert.equal(payoutMultiplier({ slots_bet: 10, slots_payout: 200 }), '20x')
  assert.equal(payoutMultiplier({ slots_bet: 3, slots_payout: 10 }), '3.33x')
  assert.equal(payoutMultiplier({ slots_bet: null, slots_payout: 10 }), '')
  assert.equal(payoutMultiplier({ slots_bet: 0, slots_payout: 10 }), '')
})
