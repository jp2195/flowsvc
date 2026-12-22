<script setup lang="ts">
import { computed } from 'vue'
import { DataTable, SankeyChart, vScrollable, type Column } from '@jp2195/ui-kit'
import type { SankeyResponse } from '../../api/generated'
import { dimensionLabel, valueLabel } from '../../lib/dimensions'
import { emptyText } from '../../lib/explorer'
import { formatValue } from '../../lib/format'

/**
 * Where traffic goes: each split a column, left to right, and the busiest
 * paths between them as bands. The paths are listed below, for reading the
 * numbers and for anyone not reading the chart.
 */
const props = defineProps<{ answer: SankeyResponse; filtered?: boolean }>()

const dims = computed(() => props.answer.meta.dimensions)
const fmt = (v: number) => formatValue(v, props.answer.meta.metric)
const pct = (v: number) => (props.answer.data.total ? `${((100 * v) / props.answer.data.total).toFixed(1)}%` : '0%')

const nodes = computed(() =>
  props.answer.data.nodes.map((n) => ({ column: Math.max(0, dims.value.indexOf(n.dimension)), label: valueLabel(n.dimension, n.value) })),
)

type Row = { from: string; to: string; value: number; share: string }
const rows = computed<Row[]>(() =>
  props.answer.data.links.map((l) => ({
    from: nodes.value[l.source].label,
    to: nodes.value[l.target].label,
    value: l.value,
    share: pct(l.value),
  })),
)
const columns = computed<Column<Row>[]>(() => [
  { id: 'from', header: 'From', mono: true },
  { id: 'to', header: 'To', mono: true },
  { id: 'value', header: 'Value', numeric: true, width: '140px' },
  { id: 'share', header: 'Share of total', numeric: true, width: '130px' },
])
</script>

<template>
  <div class="paths">
    <p v-if="answer.data.links.length === 0" class="none" data-no-traffic>{{ emptyText(!!filtered) }}</p>
    <div v-else v-scrollable class="scroll scroll-shade">
      <SankeyChart
        :nodes="nodes"
        :links="answer.data.links"
        :columns="dims.map(dimensionLabel)"
        :format-value="fmt"
        :total="answer.data.total"
        :label="`${answer.meta.metric} from ${dims.map(dimensionLabel).join(' to ')}`"
      />
    </div>
    <DataTable v-if="answer.data.links.length" :columns="columns" :rows="rows" :partial="answer.data.other !== null" min-width="560px">
      <template #cell-value="{ row }">{{ fmt(row.value) }}</template>
      <template #footer>
        {{ answer.data.links.length }} {{ answer.data.links.length === 1 ? 'path' : 'paths' }} drawn<template v-if="answer.data.other !== null">;
          the rest carry {{ fmt(answer.data.other) }} ({{ pct(answer.data.other) }})</template>. Total {{ fmt(answer.data.total) }}.
      </template>
    </DataTable>
  </div>
</template>

<style scoped>
.paths { display: flex; flex-direction: column; gap: var(--space-4); }
.scroll { overflow-x: auto; }
.none { margin: 0; padding: 48px 0; text-align: center; color: var(--muted); font: 400 var(--text-body) var(--font-ui); }
</style>
