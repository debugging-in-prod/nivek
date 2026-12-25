<script setup lang="ts">
import { API_ROUTES } from '~/utils/constants'
import type { GreetingResponse } from '~/types/greeting'

// One personalised line under the dashboard greeting. Decorative, so it renders
// nothing while loading, on failure, or when there is no line.
const RETRY_MS = 5_000
const MAX_RETRIES = 6

const greeting = ref('')
let timer: ReturnType<typeof setTimeout> | undefined
let unmounted = false

async function loadGreeting(retriesLeft = MAX_RETRIES) {
  try {
    const res = await api<GreetingResponse>(API_ROUTES.Secure.Greeting)
    if (unmounted) return
    greeting.value = res.greeting ?? ''
    if (res.pending && retriesLeft > 0) {
      timer = setTimeout(() => loadGreeting(retriesLeft - 1), RETRY_MS)
    }
  } catch (err: unknown) {
    console.error('loadGreeting failed', err)
  }
}

onMounted(() => {
  loadGreeting()
})
onBeforeUnmount(() => {
  unmounted = true
  clearTimeout(timer)
})
</script>

<template>
  <p v-if="greeting" class="personal-greeting">{{ greeting }}</p>
</template>

<style scoped>
.personal-greeting {
  max-width: 60ch;
  margin: 0.25rem 0 0.5rem;
  padding-left: 0.65rem;
  border-left: 3px solid var(--color-secondary);
  color: var(--color-text);
  overflow-wrap: anywhere;
}
</style>
