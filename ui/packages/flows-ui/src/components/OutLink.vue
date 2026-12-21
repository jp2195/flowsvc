<script setup lang="ts">
/**
 * A value that links to another module's page when it has one, and reads
 * as plain text when it has none. It opens in a new tab: the other module
 * is another application, and the flow view stays as it was.
 */
defineProps<{ href?: string; label: string }>()
</script>

<template>
  <a v-if="href" :href="href" target="_blank" rel="noopener noreferrer" class="value-link out" :title="`Open ${label} in Routing`" data-out-link>{{ label }}</a>
  <span v-else>{{ label }}</span>
</template>

<style scoped>
.out { text-decoration: underline dotted; text-underline-offset: 3px; }
</style>
