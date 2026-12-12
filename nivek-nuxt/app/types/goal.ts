// Dashboard Bits goal payloads (cmd/core-api/endpoints/goal, shapes from
// internal/libraries/bitsgoals/const.go).

export type GoalStatus = 'active' | 'unlocked' | 'cancelled'

// bitsgoals.Goal
export interface BitsGoal {
  id: number
  channel_twitch_id: string
  title: string
  target: number
  effect_key: string
  status: GoalStatus
  current: number
  created_at: string
  unlocked_at?: string
}

// bitsgoals.Contributor. The pooled anonymous row has anonymous = true and no
// login.
export interface GoalContributor {
  chatter_twitch_id: string
  chatter_login: string
  bits: number
  anonymous: boolean
}

// GET /goal: the active goal (with up to 3 top contributors), else one that
// unlocked in the last few minutes (top empty), else goal null.
export interface GoalStatusResponse {
  goal: BitsGoal | null
  top: GoalContributor[]
}

// POST /goal (200). A goal that is already active is a 409 instead.
export interface GoalCreateResponse {
  status: 'created'
  goal: BitsGoal
}

// DELETE /goal (200). No active goal is a 404 instead.
export interface GoalCancelResponse {
  status: 'cancelled'
  goal: BitsGoal
}

// The create form.
export interface GoalDraft {
  target: number | null
  effect_key: string
  title: string
}
