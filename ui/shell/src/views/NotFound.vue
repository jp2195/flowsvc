<script setup lang="ts">
import { useRoute } from 'vue-router'

const route = useRoute()
</script>

<template>
  <section class="page">
    <h1>Nothing at this address</h1>
    <p class="lede">
      <code class="mono">{{ route.fullPath }}</code> is not a screen here. A link from an older version, or from a
      module this deployment does not run, ends up here.
    </p>
    <RouterLink to="/" class="btn">Go to the start</RouterLink>
  </section>
</template>

<style scoped>
.page { padding: var(--page-y) var(--page-x); display: flex; flex-direction: column; gap: var(--space-3); align-items: flex-start; }
h1 { margin: 0; font: 600 var(--text-page) var(--font-ui); color: var(--ink); }
.lede { margin: 0; max-width: 65ch; color: var(--muted); font: 400 var(--text-body) / 1.5 var(--font-ui); }
.mono { font-family: var(--font-data); color: var(--ink-2); }
</style>
