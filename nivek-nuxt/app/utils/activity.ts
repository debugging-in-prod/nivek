// Pure helpers that keep the panels' On/Off switches and the Command Settings
// panel in step: for these activities both edit the same saved value
// (channel_command_settings.enabled). Free of Nuxt auto-imports so
// `node --test` can run them.
import type { ActivityKey, ActivityStates } from '../types/activity.ts'
import type { CommandSetting } from '../types/commands.ts'

// Mirrors `commandTriggers` in internal/libraries/activity/const.go. AutoShout
// has no command, so it never appears in Command Settings.
const TRIGGER_ACTIVITY: Record<string, ActivityKey | undefined> = {
  '!dad': 'dad',
  '!fish': 'fishing',
  '!stalk': 'stalk',
  '!goal': 'goal',
}

// An activity is on unless the channel switched it off.
const isOn = (s: CommandSetting) => s.enabled ?? true

// The switch states implied by freshly loaded command settings.
export function statesFromSettings(settings: CommandSetting[]): ActivityStates {
  const states: ActivityStates = {}
  for (const s of settings) {
    const key = TRIGGER_ACTIVITY[s.trigger]
    if (key) states[key] = isOn(s)
  }
  return states
}

// The settings rows that no longer match the switches.
export function settingsOutOfSync(
  settings: CommandSetting[],
  states: ActivityStates,
): { setting: CommandSetting; enabled: boolean }[] {
  return settings.flatMap((setting) => {
    const key = TRIGGER_ACTIVITY[setting.trigger]
    const enabled = key && states[key]
    return enabled === undefined || enabled === isOn(setting) ? [] : [{ setting, enabled }]
  })
}
