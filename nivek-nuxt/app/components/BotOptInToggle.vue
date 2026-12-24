<script setup lang="ts">
import { API_ROUTES } from '~/utils/constants'

// Opt the bot in/out of the logged-in broadcaster's chat. The initial state
// comes from the profile (bot_opt_in, read fresh from the DB), so a prior
// !banish shows as "off" and can be reversed here.
const auth = useAuthStore()
const saving = ref(false)
const error = ref<string | null>(null)

const optedIn = computed(() => auth.user?.bot_opt_in ?? false)

async function toggle(event: Event) {
  // Keep the checkbox driven by saved state: snap it back until the server
  // confirms, so a failed request never leaves it showing the wrong value.
  ;(event.target as HTMLInputElement).checked = optedIn.value
  if (!auth.user || saving.value) return
  const next = !optedIn.value
  saving.value = true
  error.value = null
  try {
    const res = await api<{ opted_in: boolean }>(API_ROUTES.Secure.PutBotOptIn, {
      method: 'PUT',
      body: { opted_in: next },
    })
    auth.setBotOptIn(res.opted_in)
  } catch (err: unknown) {
    console.error('error updating bot opt-in: ', err)
    error.value = 'Could not update the bot setting. Please try again.'
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <div class="optin" :class="{ 'is-on': optedIn }">
    <div class="form-check form-switch m-0">
      <input
        id="botOptIn"
        class="form-check-input"
        type="checkbox"
        role="switch"
        :checked="optedIn"
        :disabled="saving || !auth.user"
        aria-describedby="botOptInHint"
        @change="toggle"
      />
      <label class="form-check-label" for="botOptIn"
        >Bot in my chat: <strong>{{ optedIn ? 'On' : 'Off' }}</strong></label
      >
    </div>
    <p id="botOptInHint" class="meta">
      {{ optedIn ? 'peanutbudderbot is in your chat.' : 'Turn on to add the bot to your chat.' }}
    </p>
    <p v-if="error" class="error" role="alert">{{ error }}</p>
  </div>
</template>

<style scoped>
.optin {
  padding: 0.75rem 1rem;
  border: 1px solid var(--color-border);
  border-radius: var(--radius-md);
  background: var(--color-background-mute);
}
.optin.is-on {
  border-color: var(--nv-c-green-a50);
}
.form-check-input {
  width: 2.5rem;
  height: 1.3rem;
  cursor: pointer;
}
.form-check-label {
  margin-left: 0.4rem;
  cursor: pointer;
}
.meta,
.error {
  margin: 0.25rem 0 0;
}
</style>
