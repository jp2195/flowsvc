<script setup lang="ts">
import { computed } from 'vue'
import { DataTable, type Column } from '@jp2195/ui-kit'
import type { TopNResponse } from '../../api/generated'
import { dimensionLabel, seriesColor, valueLabel } from '../../lib/dimensions'
import { emptyText } from '../../lib/explorer'
import { formatValue } from '../../lib/format'
import { useRoutingLinks } from '../../api/queries'
import OutLink from '../../components/OutLink.vue'

/**
 * The busiest keys over the whole range, largest first, and what the rest
 * add up to. Sorting is withheld when there is a rest: the table is the
 * top of a ranking, and sorted another way it would read as something else.
 */
const props = defineProps<{ answer: TopNResponse; filtered?: boolean }>()

const dims = computed(() => props.answer.meta.dimensions)
type Row = Record<string, unknown> & { value: number; share: number; color: string; other: boolean; hrefs: (string | undefined)[] }
const links = useRoutingLinks()
const isAS = (d: string) => d === 'src_as' || d === 'dst_as'

const rows = computed<Row[]>(() => {
  const { rows: top, other, total } = props.answer.data
  const out: Row[] = top.map((r, i) => {
    const hrefs = dims.value.map((d) => (isAS(d) ? links.value.as(r.key[d]) : undefined))
    const row: Row = { value: r.value, share: total ? r.value / total : 0, color: seriesColor(i), other: false, hrefs }
    dims.value.forEach((d, j) => (row[`k${j}`] = valueLabel(d, r.key[d])))
    return row
  })
  if (other !== null && other > 0) {
    const row: Row = { value: other, share: total ? other / total : 0, color: 'var(--s-other)', other: true, hrefs: [] }
    dims.value.forEach((_, j) => (row[`k${j}`] = j === 0 ? 'Other' : ''))
    out.push(row)
  }
  return out
})

const columns = computed<Column<Row>[]>(() => [
  ...dims.value.map((d, j) => ({ id: `k${j}`, header: dimensionLabel(d), mono: true })),
  { id: 'value', header: 'Value', numeric: true, width: '140px' },
  { id: 'share', header: 'Share of total', width: '30%' },
])

/** The key columns past the first, which has its swatch. */
const later = computed(() => dims.value.map((_, j) => j).slice(1))

const pct = (f: number) => `${(100 * f).toFixed(1)}%`
const fmt = (v: number) => formatValue(v, props.answer.meta.metric)
</script>

<template>
  <p v-if="!rows.length" class="none" data-no-traffic>{{ emptyText(!!filtered) }}</p>
  <DataTable v-else :columns="columns" :rows="rows" :partial="answer.data.other !== null && answer.data.other > 0" min-width="560px">
    <template #cell-k0="{ row }">
      <span class="key" :class="{ other: row.other }"><span class="swatch" :style="{ background: row.color }"></span><OutLink :href="row.hrefs[0]" :label="String(row.k0)" /></span>
    </template>
    <template v-for="j in later" :key="j" #[`cell-k${j}`]="{ row }"><OutLink :href="row.hrefs[j]" :label="String(row[`k${j}`])" /></template>
    <template #cell-value="{ row }">{{ fmt(row.value) }}</template>
    <template #cell-share="{ row }">
      <span class="share"><span class="bar"><span :style="{ width: pct(row.share), background: row.color }"></span></span><span class="mono pct">{{ pct(row.share) }}</span></span>
    </template>
    <template #footer>
      {{ answer.data.rows.length }} keys shown<template v-if="answer.data.other">; the rest are summed as Other</template>. Total {{ fmt(answer.data.total) }}.
    </template>
  </DataTable>
</template>

<style scoped>
.key { display: inline-flex; align-items: center; gap: 8px; }
.none { margin: 0; padding: 48px 0; text-align: center; color: var(--muted); font: 400 var(--text-body) var(--font-ui); }
.key.other { color: var(--muted); }
.swatch { width: 10px; height: 10px; border-radius: 2px; flex: none; }
.share { display: flex; align-items: center; gap: 10px; }
.bar { flex: 1; height: 6px; background: var(--divider); border-radius: 3px; overflow: hidden; }
.bar span { display: block; height: 100%; }
.mono { font-family: var(--font-data); }
.pct { width: 48px; text-align: right; }
</style>
