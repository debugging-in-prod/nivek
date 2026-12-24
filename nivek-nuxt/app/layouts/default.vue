<script setup lang="ts">
import { API_ROUTES } from '~/utils/constants'
import {
  DASH_PANELS,
  dashPanelLabel,
  isFullWidthRoute,
  pageTitleFor,
  type DashPanelId,
} from '~/utils/navigation'

// Site shell, in two shapes:
// - signed out: a top bar (brand, site nav, "Sign in with Twitch") over a
//   full-width content column, with no empty sidebar;
// - signed in: an app shell with the top bar (page title, user, log out) and a
//   left sidebar that unifies the site nav with the dashboard settings panels.
// Below 900px both collapse behind one "Menu" button.
const auth = useAuthStore()
const route = useRoute()
const { activePanel, togglePanel, selectPanel } = useDashPanels()

// The server never knows the session, but auth.client.ts resolves it before
// hydration. Hold the signed-out shell until mounted so the client's first
// render matches the server's HTML. Everything here that depends on auth state
// must go through these two.
const mounted = ref(false)
onMounted(() => {
  mounted.value = true
})
const signedIn = computed(() => mounted.value && !!auth.user)
const authReady = computed(() => mounted.value && auth.initialized)

const fullWidth = computed(() => isFullWidthRoute(route.path))
const onDashboard = computed(() => route.path === '/')
const navOpen = ref(false)

const displayName = computed(
  () => auth.user?.twitch_display_name || auth.user?.twitch_login || auth.user?.username || '',
)

const pageTitle = computed(() => {
  const base = pageTitleFor(route.path, signedIn.value)
  const panel = onDashboard.value && signedIn.value ? dashPanelLabel(activePanel.value) : null
  return panel ? `${base} · ${panel}` : base
})

// Panel buttons toggle in place on the dashboard; from any other page they
// open the dashboard with that panel selected.
async function openPanel(id: DashPanelId) {
  navOpen.value = false
  if (onDashboard.value) {
    togglePanel(id)
    return
  }
  selectPanel(id)
  await navigateTo('/')
}

watch(
  () => route.fullPath,
  () => {
    navOpen.value = false
  },
)
</script>

<template>
  <div
    class="shell"
    :class="[signedIn ? 'shell--app' : 'shell--public', { 'shell--wide': fullWidth }]"
    @keydown.esc="navOpen = false"
  >
    <a class="skip-link" href="#main-content">Skip to main content</a>

    <header class="topbar">
      <NuxtLink to="/" class="brand">
        <span class="brand-mark" aria-hidden="true">pb</span>
        <span class="brand-name">peanutbudderbot</span>
      </NuxtLink>

      <div v-if="signedIn" class="topbar-title">{{ pageTitle }}</div>

      <button
        type="button"
        class="nav-toggle"
        aria-controls="shell-nav"
        :aria-expanded="navOpen ? 'true' : 'false'"
        @click="navOpen = !navOpen"
      >
        <span class="nav-toggle-icon" aria-hidden="true"></span>
        {{ navOpen ? 'Close' : 'Menu' }}
      </button>

      <div v-if="!signedIn" id="shell-nav" class="topbar-nav" :class="{ open: navOpen }">
        <Navigation variant="bar" :signed-in="signedIn" />
        <a v-if="authReady" class="btn btn-twitch btn-sm" :href="API_ROUTES.TwitchStart"
          >Sign in with Twitch</a
        >
      </div>

      <div v-else class="topbar-user">
        <span class="user-name">{{ displayName }}</span>
        <Logout />
      </div>
    </header>

    <div class="shell-body">
      <aside
        v-if="signedIn"
        id="shell-nav"
        class="sidebar"
        :class="{ open: navOpen }"
        aria-label="App navigation"
      >
        <!-- munk image preserved: authed-only, as before -->
        <img class="sidebar-logo" src="/munk.gif" width="72" height="72" alt="" />

        <Navigation variant="sidebar" :signed-in="signedIn" />

        <nav class="panel-nav" aria-labelledby="panel-nav-heading">
          <h2 id="panel-nav-heading" class="sidebar-heading">Bot settings</h2>
          <ul>
            <li v-for="p in DASH_PANELS" :key="p.id">
              <button
                type="button"
                class="panel-nav-btn"
                :class="{ 'is-active': onDashboard && activePanel === p.id }"
                :aria-pressed="onDashboard && activePanel === p.id ? 'true' : 'false'"
                @click="openPanel(p.id)"
              >
                {{ p.label }}
              </button>
            </li>
          </ul>
        </nav>
      </aside>

      <div class="shell-main">
        <main id="main-content" class="content" tabindex="-1">
          <slot />
        </main>

        <footer class="site-footer">
          <span
            >peanutbudderbot · build <code>{{ BUILD_VERSION }}</code></span
          >
          <a href="https://github.com/debugging-in-prod/nivek/">Open source on GitHub</a>
        </footer>
      </div>
    </div>
  </div>
</template>

<style scoped>
.shell {
  min-height: 100vh;
  display: flex;
  flex-direction: column;
}

/* ---------- Top bar ---------- */
.topbar {
  position: sticky;
  top: 0;
  z-index: 20;
  display: flex;
  align-items: center;
  gap: 1rem 1.5rem;
  min-height: var(--shell-topbar-height);
  padding: 0.6rem 1.5rem;
  background: var(--color-background-soft);
  border-bottom: 1px solid var(--color-border);
}
.brand {
  display: inline-flex;
  align-items: center;
  gap: 0.6rem;
  color: var(--color-heading);
  font-weight: 700;
  font-size: 1.05rem;
  white-space: nowrap;
}
.brand:hover {
  color: var(--color-heading);
  text-decoration: none;
}
.brand-mark {
  display: inline-grid;
  place-items: center;
  width: 2rem;
  height: 2rem;
  border-radius: var(--radius-sm);
  background: var(--color-accent);
  color: var(--color-accent-contrast);
  font-size: 0.9rem;
  font-weight: 800;
  letter-spacing: -0.02em;
}
.shell--app .brand {
  width: calc(var(--shell-sidebar-width) - 1.5rem);
}
.topbar-title {
  font-weight: 600;
  color: var(--color-heading);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  min-width: 0;
}
.topbar-nav {
  display: flex;
  align-items: center;
  gap: 1rem;
  margin-left: auto;
}
.topbar-user {
  display: flex;
  align-items: center;
  gap: 0.75rem;
  margin-left: auto;
}
.user-name {
  color: var(--color-text-muted);
  font-weight: 500;
  white-space: nowrap;
}
.nav-toggle {
  display: none;
  align-items: center;
  gap: 0.5rem;
  margin-left: auto;
  padding: 0.4rem 0.75rem;
  border: 1px solid var(--color-border-hover);
  border-radius: var(--radius-sm);
  background: var(--color-background-mute);
  color: var(--color-text);
  font: inherit;
  font-weight: 600;
  cursor: pointer;
}
.nav-toggle-icon,
.nav-toggle-icon::before,
.nav-toggle-icon::after {
  display: block;
  width: 1rem;
  height: 2px;
  background: currentColor;
  border-radius: 1px;
}
.nav-toggle-icon {
  position: relative;
}
.nav-toggle-icon::before,
.nav-toggle-icon::after {
  content: '';
  position: absolute;
  left: 0;
}
.nav-toggle-icon::before {
  top: -5px;
}
.nav-toggle-icon::after {
  top: 5px;
}

/* ---------- Body ---------- */
.shell-body {
  flex: 1 1 auto;
  display: flex;
  min-height: 0;
}
.shell-main {
  flex: 1 1 auto;
  min-width: 0;
  display: flex;
  flex-direction: column;
}
.content {
  flex: 1 1 auto;
  width: 100%;
  padding: 2rem 1.5rem;
}
.content:focus {
  outline: none;
}
.shell--public .content {
  max-width: 1120px;
  margin: 0 auto;
}
.shell--app .content {
  max-width: 1200px;
}
/* The DF map uses all the width it can get (see isFullWidthRoute). */
.shell--wide .content {
  max-width: none;
}

/* ---------- Sidebar (signed in) ---------- */
.sidebar {
  flex: 0 0 var(--shell-sidebar-width);
  width: var(--shell-sidebar-width);
  position: sticky;
  top: var(--shell-topbar-height);
  height: calc(100vh - var(--shell-topbar-height));
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: 1.25rem;
  padding: 1.25rem 0.75rem 1.5rem 0;
  background: var(--color-background-soft);
  border-right: 1px solid var(--color-border);
}
.sidebar-logo {
  display: block;
  margin: 0 0 0 0.75rem;
  border-radius: var(--radius-md);
}
.sidebar-heading {
  margin: 0 0 0.4rem 0.9rem;
  font-size: 0.75rem;
  font-weight: 700;
  letter-spacing: 0.08em;
  text-transform: uppercase;
  color: var(--color-text-muted);
}
.panel-nav ul {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 0.15rem;
}
.panel-nav-btn {
  display: block;
  width: 100%;
  text-align: left;
  padding: 0.4rem 0.8rem;
  border: 0;
  border-left: 3px solid transparent;
  border-radius: 0 var(--radius-sm) var(--radius-sm) 0;
  background: transparent;
  color: var(--color-text);
  font: inherit;
  font-weight: 500;
  cursor: pointer;
  transition:
    background-color 0.15s,
    color 0.15s;
}
.panel-nav-btn:hover {
  background-color: var(--color-background-mute);
  color: var(--color-heading);
}
.panel-nav-btn.is-active {
  color: var(--color-link);
  background-color: var(--color-secondary-soft);
  border-left-color: var(--color-secondary);
}

/* ---------- Footer ---------- */
.site-footer {
  display: flex;
  flex-wrap: wrap;
  justify-content: space-between;
  gap: 0.5rem 1.5rem;
  padding: 1.25rem 1.5rem;
  border-top: 1px solid var(--color-border);
  color: var(--color-text-muted);
  font-size: 0.85rem;
}
.shell--public .site-footer {
  width: 100%;
  max-width: 1120px;
  margin: 0 auto;
}
.shell--wide .site-footer {
  max-width: none;
}
.site-footer code {
  color: var(--color-text-muted);
}

/* ---------- Narrow screens ---------- */
@media (max-width: 900px) {
  .topbar {
    flex-wrap: wrap;
    padding: 0.6rem 1rem;
  }
  .shell--app .brand {
    width: auto;
  }
  .topbar-title {
    display: none;
  }
  .nav-toggle {
    display: inline-flex;
  }
  .topbar-nav {
    display: none;
    flex-basis: 100%;
    flex-direction: column;
    align-items: stretch;
    margin-left: 0;
    padding-top: 0.5rem;
    border-top: 1px solid var(--color-border);
  }
  .topbar-nav.open {
    display: flex;
  }
  .topbar-nav :deep(.site-nav ul) {
    flex-direction: column;
    align-items: stretch;
  }
  .topbar-user {
    margin-left: 0;
  }
  .user-name {
    display: none;
  }
  .shell-body {
    flex-direction: column;
  }
  .sidebar {
    display: none;
    position: static;
    width: 100%;
    flex-basis: auto;
    height: auto;
    padding: 1rem 1rem 1.25rem 0;
    border-right: 0;
    border-bottom: 1px solid var(--color-border);
  }
  .sidebar.open {
    display: flex;
  }
  .sidebar-logo {
    display: none;
  }
  .content {
    padding: 1.5rem 1rem;
  }
}
</style>
