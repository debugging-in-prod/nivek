// Pure helpers for the dashboard Currency & Slots settings panel
// (components/CurrencySettings.vue). Kept free of Nuxt auto-imports so
// `node --test` can run them. The server re-validates everything
// (slots.NormalizeChannelSettingsRequest); these only give the form instant
// feedback with the same rules.
import {
  CURRENCY_MAX_AMOUNT,
  CURRENCY_MAX_ODDS,
  CURRENCY_MAX_POINTS_PER_COIN,
  CURRENCY_MAX_REWARD_ID_LEN,
  CURRENCY_MAX_UNIT_NAME_LEN,
  CURRENCY_MIN_ODDS,
} from './constants.ts'
import { normalizeTitle } from './goal.ts'
import type {
  CurrencySettings,
  CurrencySettingsDraft,
  CurrencySettingsRequest,
} from '../types/currency.ts'

const REWARD_ID_RE = /^[A-Za-z0-9_-]+$/

// Mirrors slots.NormalizeUnitName: the same cleaning as a goal title (control
// characters become spaces, whitespace runs collapse, trimmed).
export function normalizeUnitName(s: string): string {
  return normalizeTitle(s)
}

// The form state for loaded settings.
export function settingsToDraft(s: CurrencySettings): CurrencySettingsDraft {
  return {
    unit_name: s.unit_name,
    start_balance: s.start_balance,
    slots_bet: s.slots_bet,
    slots_odds: s.slots_odds,
    slots_payout: s.slots_payout,
    slots_enabled: s.slots_enabled,
    channel_points_reward_id: s.channel_points_reward_id ?? '',
    channel_points_per_coin: s.channel_points_per_coin,
  }
}

function inRange(v: number | null, min: number, max: number): v is number {
  return v !== null && Number.isInteger(v) && v >= min && v <= max
}

const fmt = (n: number) => n.toLocaleString('en-US')

// First problem with the draft, or null when it would be accepted.
export function validateCurrencyDraft(d: CurrencySettingsDraft): string | null {
  const name = normalizeUnitName(d.unit_name)
  if (!name || [...name].length > CURRENCY_MAX_UNIT_NAME_LEN) {
    return `Currency name must be 1-${CURRENCY_MAX_UNIT_NAME_LEN} characters.`
  }
  if (!inRange(d.start_balance, 0, CURRENCY_MAX_AMOUNT)) {
    return `Starting balance must be a whole number from 0 to ${fmt(CURRENCY_MAX_AMOUNT)}.`
  }
  if (!inRange(d.slots_bet, 1, CURRENCY_MAX_AMOUNT)) {
    return `Default bet must be a whole number from 1 to ${fmt(CURRENCY_MAX_AMOUNT)}.`
  }
  if (!inRange(d.slots_odds, CURRENCY_MIN_ODDS, CURRENCY_MAX_ODDS)) {
    return `Win odds must be a whole number from ${CURRENCY_MIN_ODDS} to ${fmt(CURRENCY_MAX_ODDS)}.`
  }
  if (!inRange(d.slots_payout, 0, CURRENCY_MAX_AMOUNT)) {
    return `Payout must be a whole number from 0 to ${fmt(CURRENCY_MAX_AMOUNT)}.`
  }
  const reward = d.channel_points_reward_id.trim()
  if (reward.length > CURRENCY_MAX_REWARD_ID_LEN) {
    return `Reward id must be at most ${CURRENCY_MAX_REWARD_ID_LEN} characters.`
  }
  if (reward && !REWARD_ID_RE.test(reward)) {
    return 'Reward id may only use letters, digits, - and _.'
  }
  if (!inRange(d.channel_points_per_coin, 1, CURRENCY_MAX_POINTS_PER_COIN)) {
    return `Channel points per coin must be a whole number from 1 to ${fmt(CURRENCY_MAX_POINTS_PER_COIN)}.`
  }
  return null
}

// The PUT /currency/settings body for a valid draft. A blank reward id is
// sent as null (channel points off).
export function currencySettingsBody(d: CurrencySettingsDraft): CurrencySettingsRequest {
  const reward = d.channel_points_reward_id.trim()
  return {
    unit_name: normalizeUnitName(d.unit_name),
    start_balance: d.start_balance ?? 0,
    slots_bet: d.slots_bet ?? 0,
    slots_odds: d.slots_odds ?? 0,
    slots_payout: d.slots_payout ?? 0,
    slots_enabled: d.slots_enabled,
    channel_points_reward_id: reward || null,
    channel_points_per_coin: d.channel_points_per_coin ?? 0,
  }
}

// What a win at the default bet pays relative to the bet ("20x"), matching
// slots.WinPayout for a bet of exactly slots_bet. Empty when not computable.
export function payoutMultiplier(
  d: Pick<CurrencySettingsDraft, 'slots_bet' | 'slots_payout'>,
): string {
  const bet = d.slots_bet
  const payout = d.slots_payout
  if (!bet || bet <= 0 || payout === null || payout < 0) return ''
  const x = payout / bet
  return `${Number.isInteger(x) ? x : x.toFixed(2)}x`
}
