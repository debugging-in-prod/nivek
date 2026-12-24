<script setup lang="ts">
import { errorMessage } from '~/utils/errorMessage'
import type { ActivityKey } from '~/types/activity'

// The feature-level On/Off switch at the top of an activity panel. Off pauses
// the activity in the channel; it never deletes anything.
const props = defineProps<{
  activity: ActivityKey
  label: string
  onHint: string
  offHint: string
}>()

const { states, loading, loadError, loadActivities, updateActivity } = useActivityToggles()
const saving = ref(false)
const saved = ref(false)
const saveError = ref<string | null>(null)

const enabled = computed(() => states.value[props.activity])
const isOn = computed(() => enabled.value === true)
const blocked = computed(() => loading.value || saving.value || enabled.value === undefined)
const stateText = computed(() => {
  if (enabled.value !== undefined) return isOn.value ? 'On' : 'Off'
  return loadError.value ? 'Unknown' : 'Loading…'
})
const hint = computed(() => {
  if (enabled.value === undefined) return ''
  return isOn.value ? props.onHint : props.offHint
})
const status = computed(() => (saving.value ? 'Saving…' : saved.value ? 'Saved' : ''))
const hintId = computed(() => `activity-${props.activity}-hint`)

// The switch only moves once the server confirms, so a failed save never
// leaves it showing the wrong state.
async function toggle() {
  if (blocked.value) return
  saving.value = true
  saved.value = false
  saveError.value = null
  try {
    await updateActivity(props.activity, !isOn.value)
    saved.value = true
  } catch (err: unknown) {
    console.error('toggle activity failed', err)
    saveError.value = errorMessage(err, `Couldn't update ${props.label}. Please try again.`)
  } finally {
    saving.value = false
  }
}

onMounted(() => {
  loadActivities()
})
</script>

<template>
  <div class="activity" :class="{ 'is-on': isOn }">
    <div class="activity-row">
      <!-- aria-disabled, not disabled: a disabled button drops keyboard focus. -->
      <button
        type="button"
        role="switch"
        class="switch"
        :aria-checked="isOn ? 'true' : 'false'"
        :aria-disabled="blocked ? 'true' : undefined"
        :aria-busy="loading || saving ? 'true' : undefined"
        :aria-describedby="hintId"
        @click="toggle"
      >
        <span class="switch-track" aria-hidden="true"><span class="switch-thumb" /></span>
        <span class="switch-label">{{ label }}</span>
      </button>
      <strong aria-hidden="true">{{ stateText }}</strong>
      <span class="status-saved" role="status">{{ status }}</span>
    </div>
    <p :id="hintId" class="meta">{{ hint }}</p>
    <p v-if="saveError" class="error" role="alert">{{ saveError }}</p>
    <p v-else-if="loadError" class="error" role="alert">
      {{ loadError }}
      <button type="button" class="btn btn-sm btn-secondary" @click="loadActivities">
        Try again
      </button>
    </p>
  </div>
</template>

<style scoped>
.activity {
  padding: 0.75rem 1rem;
  margin: 0.75rem 0 1rem;
  border: 1px solid var(--color-border);
  border-radius: var(--radius-md);
  background: var(--color-background-mute);
}
.activity.is-on {
  border-color: var(--nv-c-green-a50);
}
.activity-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0.4rem 0.6rem;
}
.switch {
  display: inline-flex;
  align-items: center;
  gap: 0.6rem;
  padding: 0;
  border: 0;
  border-radius: var(--radius-sm);
  background: transparent;
  color: var(--color-text);
  font: inherit;
  cursor: pointer;
}
.switch[aria-disabled='true'] {
  cursor: default;
  opacity: 0.6;
}
.switch-label {
  font-weight: 500;
}
.switch-track {
  flex: none;
  width: 2.5rem;
  height: 1.3rem;
  padding: 2px;
  border: 1px solid var(--color-text-muted);
  border-radius: 999px;
  background: var(--color-background);
  transition:
    background-color 0.15s,
    border-color 0.15s;
}
.switch-thumb {
  display: block;
  height: 100%;
  aspect-ratio: 1;
  border-radius: 50%;
  background: var(--color-text-muted);
  transition: transform 0.15s;
}
.switch[aria-checked='true'] .switch-track {
  border-color: var(--color-accent);
  background: var(--color-accent);
}
.switch[aria-checked='true'] .switch-thumb {
  background: var(--nv-c-white);
  transform: translateX(1.2rem);
}
.meta,
.error {
  margin: 0.25rem 0 0;
}
</style>
