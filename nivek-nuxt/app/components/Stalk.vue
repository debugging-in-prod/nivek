<script setup lang="ts">
import { API_ROUTES } from '~/utils/constants'
import type { StalkConfig } from '~/types/stalk'

const loading = ref(true)
const saving = ref(false)
const error = ref<string | null>(null)
const config = ref<StalkConfig>({ found: false, target: '', last_message: '', set_by: '' })
const targetInput = ref('')
const confirmingClear = ref(false)

async function getStalk() {
  loading.value = true
  error.value = null
  try {
    config.value = await api<StalkConfig>(API_ROUTES.Secure.GetStalk)
  } catch (err: unknown) {
    console.error('error fetching stalk target: ', err)
    error.value = 'Could not load stalk settings.'
  } finally {
    loading.value = false
  }
}

async function saveTarget() {
  const target = targetInput.value.trim()
  if (!target) return
  saving.value = true
  error.value = null
  try {
    await api(API_ROUTES.Secure.PostStalk, {
      method: 'POST',
      body: { target },
    })
    targetInput.value = ''
    confirmingClear.value = false
    await getStalk()
  } catch (err: unknown) {
    console.error('error setting stalk target: ', err)
    error.value = 'Could not save that username.'
  } finally {
    saving.value = false
  }
}

async function clearTarget() {
  saving.value = true
  error.value = null
  try {
    await api(API_ROUTES.Secure.DeleteStalk, { method: 'DELETE' })
    confirmingClear.value = false
    await getStalk()
  } catch (err: unknown) {
    console.error('error clearing stalk target: ', err)
    error.value = 'Could not clear the stalk target.'
  } finally {
    saving.value = false
  }
}

onMounted(() => {
  getStalk()
})
</script>

<template>
  <h2 class="panel-title">Stalk</h2>
  <ActivityToggle
    activity="stalk"
    label="Stalk"
    on-hint="Your chat can use !stalk."
    off-hint="Paused: the bot ignores !stalk and stops recording messages. Your target is kept."
  />
  <p class="panel-lede">
    Pick one chatter. Anyone in your chat can then run <code>!stalk</code> and the bot quotes that
    person's last message, verbatim.
  </p>
  <p class="panel-note">
    Broadcaster/mods can also set this from chat: <code>!stalk set Stan</code> (or
    <code>!stalk Stan</code>), and <code>!stalk clear</code> to stop.
  </p>

  <form class="panel-form" @submit.prevent="saveTarget()">
    <div class="form-group">
      <label for="stalkTarget" class="form-label">Chatter to stalk</label>
      <input
        id="stalkTarget"
        type="text"
        class="form-control"
        v-model="targetInput"
        placeholder="username"
        required
      />
    </div>
    <button type="submit" class="btn btn-primary" :disabled="saving">
      {{ config.found ? 'Update target' : 'Set target' }}
    </button>
  </form>

  <p v-if="loading" class="empty">Loading…</p>
  <p v-else-if="error" class="error" role="alert">{{ error }}</p>

  <div v-else-if="config.found" class="current">
    <div class="current-head">
      Currently stalking <code>{{ config.target }}</code>
      <span v-if="config.set_by" class="meta">set by {{ config.set_by }}</span>
    </div>
    <div v-if="config.last_message" class="last-message">
      Last message: “{{ config.last_message }}”
    </div>
    <div v-else class="meta">No message stored yet — they'll be quoted after they talk.</div>
    <div class="item-actions">
      <button
        v-if="!confirmingClear"
        type="button"
        class="btn btn-sm btn-danger"
        :disabled="saving"
        @click="confirmingClear = true"
      >
        Clear
      </button>
      <template v-else>
        <button type="button" class="btn btn-sm btn-danger" :disabled="saving" @click="clearTarget"
          >Yes, clear</button
        >
        <button type="button" class="btn btn-sm btn-secondary" @click="confirmingClear = false"
          >Cancel</button
        >
      </template>
    </div>
  </div>
  <p v-else class="empty">Nobody is being stalked yet — set a username above.</p>
</template>

<style scoped>
.current {
  display: flex;
  flex-direction: column;
  gap: 0.5rem;
  padding: 1rem 1.1rem;
  border: 1px solid var(--color-border);
  border-radius: var(--radius-md);
  background: var(--color-background-soft);
}
.current-head {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 0.6rem;
  color: var(--color-heading);
}
.last-message {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
</style>
