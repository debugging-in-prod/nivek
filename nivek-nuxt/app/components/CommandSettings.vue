<script setup lang="ts">
import { API_ROUTES, ROLES, MIN_COOLDOWN, MAX_COOLDOWN } from '~/utils/constants'
import { settingsOutOfSync, statesFromSettings } from '~/utils/activity'
import { errorMessage } from '~/utils/errorMessage'
import type { CommandSetting, CommandSettingsResponse } from '~/types/commands'

// Per-channel overrides of the bot's built-in commands
// (nivek.channel_command_settings). "Default" means the channel inherits the
// command's global setting; the server scopes every write to the session
// user's channel and validates every field.

interface CommandDraft {
  enabled: '' | 'on' | 'off'
  min_role: string // '' = default
  cooldown: string | number // '' = default (Vue casts number inputs)
}

const settings = ref<CommandSetting[]>([])
const drafts = reactive<Record<number, CommandDraft>>({})
const loading = ref(true)
const savingId = ref<number | null>(null)
const error = ref<string | null>(null)
const savedId = ref<number | null>(null)

// !dad, !fish, !stalk and !goal also have an On/Off switch in their own panel,
// which edits the same saved value. Follow it here without touching unsaved
// edits to the other fields, and pass changes made here back to it.
const { states: activityStates, mergeStates } = useActivityToggles()
watch(activityStates, (states) => {
  for (const { setting, enabled } of settingsOutOfSync(settings.value, states)) {
    setting.enabled = enabled
    const draft = drafts[setting.command_id]
    if (draft) draft.enabled = enabled ? 'on' : 'off'
  }
})

function draftOf(s: CommandSetting): CommandDraft {
  return {
    enabled: s.enabled === null ? '' : s.enabled ? 'on' : 'off',
    min_role: s.min_role ?? '',
    cooldown: s.cooldown_secs === null ? '' : String(s.cooldown_secs),
  }
}

function isOverridden(s: CommandSetting): boolean {
  return s.enabled !== null || s.min_role !== null || s.cooldown_secs !== null
}

// Resolves to whether the settings are fresh.
async function load(): Promise<boolean> {
  loading.value = true
  try {
    const res = await api<CommandSettingsResponse>(API_ROUTES.Secure.GetCommandSettings)
    settings.value = res.settings ?? []
    settings.value.forEach((s) => {
      drafts[s.command_id] = draftOf(s)
    })
    return true
  } catch (err: unknown) {
    console.error('error fetching command settings: ', err)
    error.value = errorMessage(err, 'Could not load command settings.')
    return false
  } finally {
    loading.value = false
  }
}

async function save(s: CommandSetting) {
  const d = drafts[s.command_id]
  if (!d || savingId.value !== null) return
  error.value = null
  savedId.value = null
  const cooldown = String(d.cooldown).trim()
  savingId.value = s.command_id
  try {
    await api(API_ROUTES.Secure.PutCommandSetting(s.command_id), {
      method: 'PUT',
      body: {
        enabled: d.enabled === '' ? null : d.enabled === 'on',
        min_role: d.min_role === '' ? null : d.min_role,
        cooldown_secs: cooldown === '' ? null : Math.round(Number(cooldown)),
      },
    })
    if (await load()) mergeStates(statesFromSettings(settings.value))
    savedId.value = s.command_id
  } catch (err: unknown) {
    error.value = `${s.trigger}: ${errorMessage(err, 'could not save.')}`
  } finally {
    savingId.value = null
  }
}

async function reset(s: CommandSetting) {
  if (savingId.value !== null) return
  error.value = null
  savedId.value = null
  savingId.value = s.command_id
  try {
    await api(API_ROUTES.Secure.DeleteCommandSetting(s.command_id), { method: 'DELETE' })
    if (await load()) mergeStates(statesFromSettings(settings.value))
  } catch (err: unknown) {
    error.value = `${s.trigger}: ${errorMessage(err, 'could not reset.')}`
  } finally {
    savingId.value = null
  }
}

onMounted(load)
</script>

<template>
  <h2 class="panel-title">Command Settings</h2>
  <p class="panel-lede">
    Choose how the bot's built-in commands behave in your channel. "Default" keeps the bot-wide
    setting.
  </p>
  <p class="panel-note">
    Turning <code>!dad</code>, <code>!fish</code>, <code>!stalk</code> or <code>!goal</code> on or
    off applies within a few seconds. Your other preferences are saved now; the bot will start
    applying them in an upcoming update.
  </p>

  <p v-if="error" class="error" role="alert">{{ error }}</p>
  <p v-if="loading" class="empty">Loading…</p>

  <ul v-else class="item-list set-list">
    <li v-for="s in settings" :key="s.command_id" class="set-item">
      <div class="set-head">
        <code class="trigger">{{ s.trigger }}</code>
        <span v-if="isOverridden(s)" class="badge-soft accent">customized</span>
        <span v-if="savedId === s.command_id" class="status-saved" role="status">Saved</span>
        <div class="meta">{{ s.description }}</div>
      </div>
      <div v-if="drafts[s.command_id]" class="set-fields">
        <label
          >Enabled
          <select v-model="drafts[s.command_id]!.enabled" class="form-select form-select-sm">
            <option value="">Default ({{ s.default_enabled ? 'on' : 'off' }})</option>
            <option value="on">On</option>
            <option value="off">Off</option>
          </select>
        </label>
        <label
          >Who can use it
          <select v-model="drafts[s.command_id]!.min_role" class="form-select form-select-sm">
            <option value="">Default ({{ s.default_min_role }})</option>
            <option v-for="r in ROLES" :key="r" :value="r">{{ r }}</option>
          </select>
        </label>
        <label
          >Cooldown (s)
          <input
            v-model="drafts[s.command_id]!.cooldown"
            type="number"
            class="form-control form-control-sm"
            :min="MIN_COOLDOWN"
            :max="MAX_COOLDOWN"
            :placeholder="`Default (${s.default_cooldown_secs})`"
          />
        </label>
        <div class="item-actions">
          <button
            type="button"
            class="btn btn-sm btn-primary"
            :disabled="savingId !== null"
            @click="save(s)"
            >Save</button
          >
          <button
            type="button"
            class="btn btn-sm btn-secondary"
            :disabled="savingId !== null || !isOverridden(s)"
            @click="reset(s)"
            >Reset</button
          >
        </div>
      </div>
    </li>
  </ul>
</template>

<style scoped>
.set-list {
  max-height: 560px;
}
.set-list > li.set-item {
  display: block;
}
.set-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0.25rem 0.5rem;
  margin-bottom: 0.6rem;
}
.set-head .meta {
  flex-basis: 100%;
}
.trigger {
  font-weight: 600;
}
.set-fields {
  display: flex;
  gap: 0.75rem;
  flex-wrap: wrap;
  align-items: flex-end;
}
.set-fields label {
  flex: 1 1 9rem;
  font-size: 0.85rem;
}
.set-fields label > * {
  margin-top: 0.25rem;
}
</style>
