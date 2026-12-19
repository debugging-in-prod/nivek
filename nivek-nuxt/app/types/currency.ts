// Dashboard Currency & Slots settings payloads (cmd/core-api/endpoints/currency,
// shapes from internal/libraries/slots/channel_settings.go).

// slots.ChannelSettings. channel_points_reward_id is null when buying coins
// with channel points is off.
export interface CurrencySettings {
  unit_name: string
  start_balance: number
  slots_bet: number
  slots_odds: number
  slots_payout: number
  slots_enabled: boolean
  channel_points_reward_id: string | null
  channel_points_per_coin: number
}

// GET and PUT /currency/settings. configured is false when the channel has
// no saved row yet and settings are the defaults.
export interface CurrencySettingsResponse {
  settings: CurrencySettings
  configured: boolean
}

// PUT /currency/settings body (slots.ChannelSettingsRequest). Replaces the
// whole row; a null or blank reward id turns channel points off.
export type CurrencySettingsRequest = CurrencySettings

// The settings form. Numbers are null while their input is empty; a blank
// reward id means off.
export interface CurrencySettingsDraft {
  unit_name: string
  start_balance: number | null
  slots_bet: number | null
  slots_odds: number | null
  slots_payout: number | null
  slots_enabled: boolean
  channel_points_reward_id: string
  channel_points_per_coin: number | null
}
