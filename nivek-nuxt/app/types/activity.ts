// Dashboard activity switches (cmd/core-api/endpoints/activity, shapes from
// internal/libraries/activity/const.go).

// activity.Key
export type ActivityKey = 'autoshout' | 'dad' | 'fishing' | 'stalk' | 'goal'

export type ActivityStates = Partial<Record<ActivityKey, boolean>>

// GET /channel/activities. Activities never switched off are true.
export type ActivitiesResponse = { activities: ActivityStates }

// PUT /channel/activities/:key
export type ActivityUpdateResponse = { key: ActivityKey; enabled: boolean }
