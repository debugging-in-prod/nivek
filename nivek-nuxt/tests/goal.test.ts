import { test } from 'node:test'
import assert from 'node:assert/strict'
import {
  ANONYMOUS_NAME,
  contributorName,
  goalCreateBody,
  goalPercent,
  normalizeTitle,
  validateGoalDraft,
} from '../app/utils/goal.ts'

test('goalPercent floors and clamps to 0-100', () => {
  assert.equal(goalPercent({ current: 0, target: 500 }), 0)
  assert.equal(goalPercent({ current: 250, target: 500 }), 50)
  assert.equal(goalPercent({ current: 333, target: 1000 }), 33)
  assert.equal(goalPercent({ current: 900, target: 500 }), 100)
  assert.equal(goalPercent({ current: 10, target: 0 }), 0)
})

test('contributorName labels the anonymous pool, never invents a login', () => {
  assert.equal(
    contributorName({
      chatter_twitch_id: 'anonymous',
      chatter_login: '',
      bits: 90,
      anonymous: true,
    }),
    ANONYMOUS_NAME,
  )
  assert.equal(
    contributorName({ chatter_twitch_id: '1', chatter_login: 'alice', bits: 5, anonymous: false }),
    'alice',
  )
  assert.equal(
    contributorName({ chatter_twitch_id: '2', chatter_login: '', bits: 5, anonymous: false }),
    'unknown',
  )
})

test('validateGoalDraft mirrors the server rules', () => {
  const ok = { target: 500, effect_key: ' Chaos ', title: 'Chaos Mode' }
  assert.equal(validateGoalDraft(ok), null)
  assert.match(validateGoalDraft({ ...ok, target: null }) ?? '', /^Bits/)
  assert.match(validateGoalDraft({ ...ok, target: 0 }) ?? '', /^Bits/)
  assert.match(validateGoalDraft({ ...ok, target: 1.5 }) ?? '', /^Bits/)
  assert.match(validateGoalDraft({ ...ok, target: 1_000_000_001 }) ?? '', /^Bits/)
  assert.equal(validateGoalDraft({ ...ok, target: 1_000_000_000 }), null)
  assert.match(validateGoalDraft({ ...ok, effect_key: '  ' }) ?? '', /^Effect must/)
  assert.match(validateGoalDraft({ ...ok, effect_key: 'two words' }) ?? '', /a-z/)
  assert.match(validateGoalDraft({ ...ok, effect_key: 'x'.repeat(65) }) ?? '', /^Effect must/)
  assert.match(validateGoalDraft({ ...ok, title: ' \n\t ' }) ?? '', /^Title/)
  assert.match(validateGoalDraft({ ...ok, title: 'x'.repeat(101) }) ?? '', /^Title/)
  assert.equal(validateGoalDraft({ ...ok, title: '🎉'.repeat(100) }), null)
})

test('goalCreateBody normalises like the server', () => {
  assert.deepEqual(
    goalCreateBody({ target: 500, effect_key: ' Chaos ', title: '  Chaos \u0007  Mode ' }),
    {
      target: 500,
      effect_key: 'chaos',
      title: 'Chaos Mode',
    },
  )
  assert.equal(normalizeTitle('a\nb\tc'), 'a b c')
})
