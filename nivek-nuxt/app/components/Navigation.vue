<script setup lang="ts">
import { isNavLinkActive, siteNavLinks } from '~/utils/navigation'

// Site-wide navigation. `bar` renders a horizontal list for the public top
// bar; `sidebar` renders a vertical list for the signed-in app shell. The link
// set and the "current page" rule come from utils/navigation.ts. `signedIn`
// comes from the layout, which holds it false until mounted so that hydration
// matches the server's HTML; don't read the auth store for it here.
const props = withDefaults(defineProps<{ variant?: 'bar' | 'sidebar'; signedIn?: boolean }>(), {
  variant: 'bar',
  signedIn: false,
})

const route = useRoute()
const hasOverlayAccess = useHasOverlayAccess()

const links = computed(() =>
  siteNavLinks({ signedIn: props.signedIn, overlayAccess: hasOverlayAccess.value }),
)
</script>

<template>
  <nav class="site-nav" :class="`site-nav--${variant}`" aria-label="Main">
    <ul>
      <li v-for="link in links" :key="link.to">
        <NuxtLink
          class="site-nav-link"
          :class="{ 'is-active': isNavLinkActive(route.path, link.to) }"
          :to="link.to"
          :aria-current="isNavLinkActive(route.path, link.to) ? 'page' : undefined"
          >{{ link.label }}</NuxtLink
        >
      </li>
    </ul>
  </nav>
</template>

<style scoped>
.site-nav ul {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  gap: 0.25rem;
}
.site-nav--bar ul {
  align-items: center;
  flex-wrap: wrap;
}
.site-nav--sidebar ul {
  flex-direction: column;
}
.site-nav-link {
  display: block;
  padding: 0.45rem 0.8rem;
  border-radius: var(--radius-sm);
  color: var(--color-text);
  font-weight: 500;
  white-space: nowrap;
  transition:
    background-color 0.15s,
    color 0.15s;
}
.site-nav-link:hover {
  background-color: var(--color-background-mute);
  color: var(--color-heading);
  text-decoration: none;
}
.site-nav-link.is-active {
  color: var(--color-accent);
  background-color: var(--color-accent-soft);
}
.site-nav--sidebar .site-nav-link {
  border-left: 3px solid transparent;
  border-radius: 0 var(--radius-sm) var(--radius-sm) 0;
}
.site-nav--sidebar .site-nav-link.is-active {
  border-left-color: var(--color-accent);
}
</style>
