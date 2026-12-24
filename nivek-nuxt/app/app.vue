<script setup lang="ts">
// The site has a single dark theme; data-bs-theme puts Bootstrap's own
// components (tables, forms, list groups) in dark mode to match it.
useHead({
  htmlAttrs: { lang: 'en', 'data-bs-theme': 'dark' },
  titleTemplate: (title) => (title ? title : 'peanutbudderbot · Twitch chat bot'),
})
</script>

<template>
  <NuxtLayout>
    <NuxtPage />
  </NuxtLayout>
</template>
