// Pure helpers for the dashboard Bits goal panel (components/BitsGoal.vue).
// Kept free of Nuxt auto-imports so `node --test` can run them. The server
// re-validates everything (bitsgoals.NormalizeCreateRequest); these only give
// the form instant feedback with the same rules.
import { GOAL_MAX_EFFECT_LEN, GOAL_MAX_TARGET, GOAL_MAX_TITLE_LEN } from './constants.ts'
import type { BitsGoal, GoalContributor, GoalDraft } from '../types/goal.ts'

const EFFECT_RE = /^[a-z0-9_-]+$/

// Mirrors bitsgoals.AnonymousDisplayName.
export const ANONYMOUS_NAME = 'Anonymous'

// Whole-number progress, 0-100 (an unlocked goal may overshoot its target).
export function goalPercent(goal: Pick<BitsGoal, 'current' | 'target'>): number {
  if (!goal.target || goal.target <= 0) return 0
  const pct = Math.floor((goal.current / goal.target) * 100)
  return Math.max(0, Math.min(100, pct))
}

// Mirrors bitsgoals.Contributor.DisplayName: "Anonymous" for the pooled
// anonymous row, otherwise the login (or a placeholder if Twitch sent none).
export function contributorName(c: GoalContributor): string {
  if (c.anonymous) return ANONYMOUS_NAME
  return c.chatter_login || 'unknown'
}

// Mirrors bitsgoals.NormalizeEffectKey's cleaning (trim + lowercase).
export function normalizeEffectKey(s: string): string {
  return s.trim().toLowerCase()
}

// Mirrors bitsgoals.NormalizeTitle: control characters become spaces,
// whitespace runs collapse, and the result is trimmed.
export function normalizeTitle(s: string): string {
  // Unicode Cc (what Go's unicode.IsControl matches): U+0000-001F, U+007F-009F.
  const isControl = (code: number) => code <= 0x1f || (code >= 0x7f && code <= 0x9f)
  return Array.from(s, (ch) => (isControl(ch.codePointAt(0) ?? 0) ? ' ' : ch))
    .join('')
    .split(/\s+/)
    .filter(Boolean)
    .join(' ')
}

// First problem with the draft, or null when it would be accepted.
export function validateGoalDraft(d: GoalDraft): string | null {
  const target = d.target
  if (target === null || !Number.isInteger(target) || target < 1 || target > GOAL_MAX_TARGET) {
    return `Bits must be a whole number from 1 to ${GOAL_MAX_TARGET.toLocaleString('en-US')}.`
  }
  const effect = normalizeEffectKey(d.effect_key)
  if (!effect || effect.length > GOAL_MAX_EFFECT_LEN) {
    return `Effect must be 1-${GOAL_MAX_EFFECT_LEN} characters.`
  }
  if (!EFFECT_RE.test(effect)) {
    return 'Effect may only use a-z, 0-9, _ and -.'
  }
  const title = normalizeTitle(d.title)
  if (!title || [...title].length > GOAL_MAX_TITLE_LEN) {
    return `Title must be 1-${GOAL_MAX_TITLE_LEN} characters.`
  }
  return null
}

// The POST /goal body for a valid draft.
export function goalCreateBody(d: GoalDraft): {
  target: number
  effect_key: string
  title: string
} {
  return {
    target: d.target ?? 0,
    effect_key: normalizeEffectKey(d.effect_key),
    title: normalizeTitle(d.title),
  }
}
