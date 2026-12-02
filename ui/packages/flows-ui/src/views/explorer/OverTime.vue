<script setup lang="ts">
import { computed } from 'vue'
import { DataTable, StackedAreaChart, type Column } from '@jp2195/ui-kit'
import type { Metric, TimeseriesResponse } from '../../api/generated'
import { keyLabel, seriesColor } from '../../lib/dimensions'
import { formatValue, utcClock } from '../../lib/format'

/**
 * The metric over time, one band per key and the rest as Other, with each
 * key's figures below. A rate (bits or packets per second) reads as its
 * average and peak; a count (bytes, packets, flows) as its total and its
 * busiest bucket.
 */
const props = defineProps<{ answer: TimeseriesResponse }>()

const metric = computed<Metric>(() => props.answer.meta.metric)
const rate = computed(() => metric.value === 'bps' || metric.value === 'pps')
const times = computed(() => props.answer.data.timestamps.map((t) => Date.parse(t)))

const series = computed(() =>
  props.answer.data.series.map((s, i) => ({
    label: s.other ? 'Other' : keyLabel(s.key, props.answer.meta.dimensions) || 'Total',
    color: s.other ? 'var(--s-other)' : seriesColor(i),
    values: s.values,
  })),
)

type Row = { label: string; color: string; avg: number; peak: number; sum: number; share: number }
const rows = computed<Row[]>(() => {
  const sums = series.value.map((s) => s.values.reduce((a, b) => a + b, 0))
  const all = sums.reduce((a, b) => a + b, 0)
  return series.value.map((s, i) => ({
    label: s.label,
    color: s.color,
    avg: s.values.length ? sums[i] / s.values.length : 0,
    peak: Math.max(0, ...s.values),
    sum: sums[i],
    share: all ? sums[i] / all : 0,
  }))
})

const columns = computed<Column<Row>[]>(() => [
  { id: 'label', header: 'Key', mono: true },
  rate.value
    ? { id: 'avg', header: 'Average', numeric: true, width: '130px', sortable: true }
    : { id: 'sum', header: 'Total', numeric: true, width: '130px', sortable: true },
  { id: 'peak', header: rate.value ? 'Peak' : 'Busiest bucket', numeric: true, width: '130px', sortable: true },
  { id: 'share', header: 'Share of total', width: '28%', sortable: true },
])

const fmt = (v: number) => formatValue(v, metric.value)
const pct = (f: number) => `${(100 * f).toFixed(1)}%`
const empty = computed(() => series.value.every((s) => s.values.every((v) => v === 0)))
</script>

<template>
  <div class="over-time">
    <p v-if="empty" class="none" data-no-traffic>No traffic matched in this range.</p>
    <template v-else>
      <ul class="legend" aria-label="Keys">
        <li v-for="(s, i) in series" :key="i"><span class="swatch" :style="{ background: s.color }"></span><span class="mono">{{ s.label }}</span></li>
      </ul>
      <StackedAreaChart
        :times="times"
        :series="series"
        :format-value="fmt"
        :format-time="utcClock"
        :label="`${metric} over time, split by ${answer.meta.dimensions.join(' and ') || 'nothing'}`"
      />
    </template>
    <DataTable :columns="columns" :rows="rows" min-width="640px" empty-hint="Nothing was sent in this range.">
      <template #cell-label="{ row }">
        <span class="key"><span class="swatch" :style="{ background: row.color }"></span>{{ row.label }}</span>
      </template>
      <template #cell-avg="{ row }">{{ fmt(row.avg) }}</template>
      <template #cell-sum="{ row }">{{ fmt(row.sum) }}</template>
      <template #cell-peak="{ row }">{{ fmt(row.peak) }}</template>
      <template #cell-share="{ row }">
        <span class="share"><span class="bar"><span :style="{ width: pct(row.share), background: row.color }"></span></span><span class="mono pct">{{ pct(row.share) }}</span></span>
      </template>
      <template #footer>
        {{ answer.data.timestamps.length }} buckets of {{ answer.meta.granularity }}, in UTC
      </template>
    </DataTable>
  </div>
</template>

<style scoped>
.over-time { display: flex; flex-direction: column; gap: var(--space-4); }
.legend { margin: 0; padding: 0; list-style: none; display: flex; flex-wrap: wrap; gap: 8px 18px; font-size: var(--text-sm); color: var(--ink-2); }
.legend li { display: inline-flex; align-items: center; gap: 6px; }
.swatch { width: 10px; height: 10px; border-radius: 2px; flex: none; }
.mono { font-family: var(--font-data); }
.key { display: inline-flex; align-items: center; gap: 8px; }
.share { display: flex; align-items: center; gap: 10px; }
.bar { flex: 1; height: 6px; background: var(--divider); border-radius: 3px; overflow: hidden; }
.bar span { display: block; height: 100%; }
.pct { width: 48px; text-align: right; }
.none { margin: 0; padding: 48px 0; text-align: center; color: var(--muted); font: 400 var(--text-body) var(--font-ui); }
</style>
