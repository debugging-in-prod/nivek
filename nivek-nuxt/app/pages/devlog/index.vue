<script setup lang="ts">
import { marked } from 'marked'
import updatesMd from '~/content/bot-updates.md?raw'

const updatesHtml = computed(() => marked.parse(updatesMd) as string)
</script>

<template>
  <section class="updates-section">
    <h2>Project updates</h2>
    <div class="updates-body" v-html="updatesHtml" />
  </section>
</template>

<style scoped>
.updates-section {
  padding: 1rem;
}
.updates-section h2 {
  color: var(--nv-c-mint);
}
.updates-body :deep(h3) {
  color: var(--nv-c-mint);
  margin-top: 2rem;
}
.updates-body :deep(a) {
  color: var(--nv-c-mint);
}
</style>
