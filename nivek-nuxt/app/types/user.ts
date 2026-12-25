// Response of GET /profile.
export interface User {
  id: number
  username?: string
  created_at: string
  twitch_id: string | null
  twitch_login: string | null
  twitch_display_name: string | null
  bot_opt_in: boolean
  is_live: boolean
  // Only sent (as true) when the personalised greeting is switched on.
  greeting_enabled?: boolean
}
