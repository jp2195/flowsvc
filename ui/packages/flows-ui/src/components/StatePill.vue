<script setup lang="ts">
import type { ExporterState } from '../api/generated'
import { STATES } from '../lib/exporters'

/** An exporter's state as a colored pill, its meaning on hover. */
defineProps<{ state: ExporterState }>()
</script>

<template>
  <span class="pill" :class="STATES[state].tone" :title="STATES[state].means" data-state>{{ STATES[state].label }}</span>
</template>

<style scoped>
.pill {
  display: inline-flex; align-items: center; gap: 6px; padding: 2px 9px; border-radius: 999px;
  font: 500 var(--text-sm) var(--font-ui); white-space: nowrap; border: 1px solid transparent;
}
.pill::before { content: ''; width: 6px; height: 6px; border-radius: 50%; background: currentColor; }
.pill.good { background: var(--good-tint); color: var(--good); }
.pill.warn { background: var(--warn-tint); color: var(--warn); border-color: var(--warn-line); }
.pill.bad { background: var(--bad-tint); color: var(--bad); border-color: var(--bad-line); }
</style>
