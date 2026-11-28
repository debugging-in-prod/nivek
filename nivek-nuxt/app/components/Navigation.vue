<script setup lang="ts">
import { API_ROUTES } from '~/utils/constants'

const auth = useAuthStore()
const route = useRoute()
const hasOverlayAccess = useHasOverlayAccess()
</script>

<template>
  <nav class="nav" aria-label="Primary navigation">
    <NuxtLink v-if="route.path !== '/'" class="nav-link" to="/">Home</NuxtLink>
    <NuxtLink class="nav-link" to="/commands">Commands</NuxtLink>
    <NuxtLink class="nav-link" to="/df">DF Dashboard</NuxtLink>
    <a v-if="auth.initialized && !auth.user" class="nav-link" :href="API_ROUTES.TwitchStart"
      >Sign in with Twitch</a
    >
    <NuxtLink v-if="hasOverlayAccess" class="nav-link" to="/overlay">Overlay</NuxtLink>
    <NuxtLink class="nav-link" to="/devlog">Devlog</NuxtLink>
  </nav>
</template>

<style scoped>
.nav {
  display: flex;
  align-items: center;
  gap: 0.25rem;
  flex-wrap: wrap;
}
.nav-link {
  padding: 0.4rem 0.7rem;
  border-radius: 6px;
  color: var(--color-text);
  text-decoration: none;
  white-space: nowrap;
  transition:
    background-color 0.2s,
    color 0.2s;
}
.nav-link:hover {
  background-color: var(--nv-c-green-a15);
  color: var(--nv-c-green);
}
.router-link-active.nav-link {
  color: var(--nv-c-green);
  background-color: var(--nv-c-green-a10);
}
</style>
