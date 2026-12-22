<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import StatePill from '../components/StatePill.vue'
import { DataTable, ScreenHeader, StatTile, WindowPicker, type Column } from '@jp2195/ui-kit'
import { errorCode, useExporter, useExporterInterfaces, useTimeseries } from '../api/queries'
import type { DimensionName, ExporterInterface } from '../api/generated'
import { settled } from '../lib/complete'
import { DEFAULT_LIMIT, WINDOWS, encode, timeseriesRequest, type ExplorerQuery, type Window } from '../lib/explorer'
import { protocols, sampling } from '../lib/exporters'
import { dimensionLabel } from '../lib/dimensions'
import { formatValue, si } from '../lib/format'
import {
  DEFAULT_TALKERS,
  TALKERS,
  ifName,
  interfaceFilter,
  matchesInterface,
  peakUtil,
  percent,
  speed,
  utilTone,
  type Direction,
} from '../lib/interfaces'
import OverTime from './explorer/OverTime.vue'

/**
 * One exporter's interfaces: how hard each is driven against its line rate,
 * and, for the one picked, who is sending through it. The window, the
 * interface, the direction and the split live in the URL, so a view of it
 * is a link.
 */
const route = useRoute()
const router = useRouter()
const param = (k: string) => (typeof route.query[k] === 'string' ? (route.query[k] as string) : '')
const set = (k: string, v: string, def: string) => router.replace({ query: { ...route.query, [k]: v === def ? undefined : v } })

const ip = computed(() => String(route.params.ip))
const win = computed({
  get: () => (WINDOWS.some((w) => w.value === param('window')) ? (param('window') as Window) : '1h'),
  set: (v: string) => set('window', v, '1h'),
})
const dir = computed<Direction>({ get: () => (param('dir') === 'out' ? 'out' : 'in'), set: (v) => set('dir', v, 'in') })
const by = computed<DimensionName>({
  get: () => (TALKERS.includes(param('by') as DimensionName) ? (param('by') as DimensionName) : DEFAULT_TALKERS),
  set: (v) => set('by', v, DEFAULT_TALKERS),
})

const exporter = useExporter(ip, win)
const interfaces = useExporterInterfaces(ip, win)
const list = computed(() => interfaces.data.value?.data ?? [])

/** The interface asked for, else the busiest; null until there is one. */
const picked = computed<number | null>(() => {
  const n = Number(param('if'))
  if (Number.isInteger(n) && n > 0) return n
  return list.value[0]?.if_index ?? null
})
const pickedRow = computed(() => list.value.find((i) => i.if_index === picked.value))
const pickedName = computed(() => (picked.value === null ? '' : pickedRow.value ? ifName(pickedRow.value) : `ifIndex ${picked.value}`))
const pick = (i: ExporterInterface) => ({ query: { ...route.query, if: String(i.if_index) } })
// The chart sits above the list, so picking from far down brings it back into view.
const detailEl = ref<HTMLElement | null>(null)
const showDetail = () => void nextTick(() => detailEl.value?.scrollIntoView?.({ behavior: 'smooth', block: 'start' }))

const find = computed({ get: () => param('find'), set: (v: string) => set('find', v, '') })
const shown = computed(() => list.value.filter((i) => matchesInterface(i, find.value)))

/** The Explorer view behind the chart: this interface, this direction, split by the talkers. */
const view = computed<ExplorerQuery | undefined>(() =>
  picked.value === null
    ? undefined
    : { window: win.value, metric: 'bps', dimensions: [by.value], filter: interfaceFilter(ip.value, picked.value, dir.value), limit: DEFAULT_LIMIT },
)
// "Now" moves only when the view does, so the same view is one cached query.
const now = ref(new Date())
watch(view, () => (now.value = new Date()), { deep: true })
const req = computed(() => (view.value ? timeseriesRequest(view.value, now.value) : undefined))
const traffic = useTimeseries(req)
const chart = computed(() => (traffic.data.value ? settled(traffic.data.value, now.value) : undefined))
const explore = computed(() => (view.value ? { path: '/flows/explore', query: { q: encode(view.value) } } : undefined))

const e = computed(() => exporter.data.value?.data)
const problem = computed(() => exporter.error.value ?? interfaces.error.value)
/** Not a failure: flow-api looked, and this exporter sent nothing in the window. */
const absent = computed(() => errorCode(problem.value) === 'not_found')
const windowText = computed(() => WINDOWS.find((w) => w.value === win.value)?.label.toLowerCase().replace(/^last /, '') ?? win.value)

const tiles = computed(() => {
  const rows = list.value
  if (!interfaces.data.value) {
    return ['Flows per second', 'Interfaces seen', 'Busiest against line rate', 'No line rate'].map((label) => ({ label, value: '—', sub: '' }))
  }
  const named = rows.filter((i) => i.name).length
  const unrated = rows.filter((i) => !i.speed_bps).length
  const busiest = rows.reduce<ExporterInterface | undefined>((b, i) => ((peakUtil(i) ?? -1) > ((b && peakUtil(b)) ?? -1) ? i : b), undefined)
  const bu = busiest ? peakUtil(busiest) : null
  return [
    { label: 'Flows per second', value: e.value ? si(e.value.flows_per_second) : '—', sub: 'records as exported, over the window' },
    { label: 'Interfaces seen', value: String(rows.length), sub: `${named} named in reference data` },
    {
      label: 'Busiest against line rate',
      value: percent(bu),
      sub: busiest && bu !== null ? `${ifName(busiest)}, 95th percentile` : 'no interface has a line rate',
    },
    { label: 'No line rate', value: String(unrated), sub: unrated === 1 ? 'interface, so no utilization' : 'interfaces, so no utilization' },
  ]
})

type Row = ExporterInterface & Record<string, unknown>
const columns: Column<Row>[] = [
  { id: 'name', header: 'Interface', sortable: true, sortValue: (r) => r.name || `~${String(r.if_index).padStart(10, '0')}` },
  { id: 'speed_bps', header: 'Speed', numeric: true, width: '80px', sortable: true },
  { id: 'in_bps', header: 'In, average', numeric: true, width: '110px', sortable: true },
  { id: 'in_bps_p95', header: 'In, 95th', numeric: true, width: '100px', sortable: true },
  { id: 'out_bps', header: 'Out, average', numeric: true, width: '110px', sortable: true },
  { id: 'out_bps_p95', header: 'Out, 95th', numeric: true, width: '100px', sortable: true },
  { id: 'in_utilization', header: 'Utilization, 95th', width: '200px', sortable: true, sortValue: (r) => peakUtil(r) ?? -1 },
]
const bps = (v: number) => formatValue(v, 'bps')
const rowAttrs = (r: Row): Record<string, string> =>
  r.if_index === picked.value ? { 'aria-selected': 'true', class: 'picked' } : { 'aria-selected': 'false' }
const bar = (u: number | null) => `${Math.min(100, 100 * (u ?? 0))}%`
</script>

<template>
  <div class="page">
    <RouterLink :to="{ path: '/flows/exporters', query: win === '1h' ? {} : { window: win } }" class="back" data-back>← Exporters</RouterLink>
    <ScreenHeader :eyebrow="['Flows', 'Exporter', WINDOWS.find((w) => w.value === win)?.label.toLowerCase() ?? win]" :title="e?.name || ip">
      <template #lede>
        <span class="facts" data-facts>
          <span v-if="e?.name" class="mono">{{ ip }}</span>
          <template v-if="e">
            <span v-if="e.site">{{ e.site }}</span>
            <span>{{ protocols(e) }}</span>
            <span>sampling {{ sampling(e) }}</span>
            <StatePill :state="e.state" />
          </template>
        </span>
      </template>
      <template #actions>
        <WindowPicker v-model="win" :windows="WINDOWS" label="Window" data-range />
      </template>
    </ScreenHeader>

    <p v-if="absent" class="empty-state" data-absent>
      No flow from {{ ip }} in the last {{ windowText }}. If it used to send, a longer window may show when it stopped.
    </p>
    <p v-else-if="problem" class="error" role="alert" data-error>{{ problem.message }}</p>
    <template v-else>
      <section class="tile-grid" aria-label="Summary">
        <StatTile v-for="t in tiles" :key="t.label" :label="t.label" :value="t.value" :sub="t.sub" />
      </section>

      <section v-if="picked !== null" ref="detailEl" class="detail" aria-labelledby="detail-title" data-detail>
        <header class="detail-head">
          <h2 id="detail-title">
            {{ pickedName }}
            <span class="h-sub">{{ dir === 'in' ? 'traffic in' : 'traffic out' }}, by {{ dimensionLabel(by).toLowerCase() }}</span>
          </h2>
          <span class="grow"></span>
          <div class="seg" role="group" aria-label="Direction">
            <button type="button" :aria-pressed="dir === 'in'" data-dir="in" @click="dir = 'in'">In</button>
            <button type="button" :aria-pressed="dir === 'out'" data-dir="out" @click="dir = 'out'">Out</button>
          </div>
          <label class="inline">
            <span>Split by</span>
            <select :value="by" data-by @change="by = ($event.target as HTMLSelectElement).value as DimensionName">
              <option v-for="d in TALKERS" :key="d" :value="d">{{ dimensionLabel(d) }}</option>
            </select>
          </label>
          <RouterLink v-if="explore" :to="explore" class="btn small" data-explore>Open in Explorer</RouterLink>
        </header>
        <p v-if="traffic.error.value" class="error" role="alert">{{ traffic.error.value.message }}</p>
        <p v-else-if="!chart" class="loading" role="status">Asking flow-api…</p>
        <OverTime v-else :answer="chart" />
      </section>

      <DataTable
        :columns="columns"
        :rows="shown as Row[]"
        :loading="interfaces.isPending.value"
        :filtered-out="list.length - shown.length"
        data-interfaces
        :row-attrs="rowAttrs"
        min-width="900px"
        empty-hint="No interface carried flows in this window."
      >
        <template #toolbar>
          <input v-model="find" class="find" type="search" placeholder="Name, ifIndex or description" aria-label="Find an interface" data-find />
        </template>
        <template #cell-name="{ row }">
          <RouterLink :to="pick(row)" class="who" @click="showDetail" :aria-current="row.if_index === picked ? 'true' : undefined" data-pick>
            <span class="name" :class="{ unnamed: !row.name }">{{ ifName(row) }}</span>
            <span class="sub"><span v-if="row.name" class="mono">ifIndex {{ row.if_index }}</span>{{ row.description ? ` · ${row.description}` : '' }}</span>
          </RouterLink>
        </template>
        <template #cell-speed_bps="{ row }">{{ speed(row.speed_bps) }}</template>
        <template #cell-in_bps="{ row }">{{ bps(row.in_bps) }}</template>
        <template #cell-in_bps_p95="{ row }">{{ bps(row.in_bps_p95) }}</template>
        <template #cell-out_bps="{ row }">{{ bps(row.out_bps) }}</template>
        <template #cell-out_bps_p95="{ row }">{{ bps(row.out_bps_p95) }}</template>
        <template #cell-in_utilization="{ row }">
          <span v-if="row.speed_bps" class="util" data-util>
            <span v-for="d in (['in', 'out'] as const)" :key="d" class="util-row">
              <span class="dir">{{ d }}</span>
              <span class="bar"><span :class="utilTone(row[`${d}_utilization`])" :style="{ width: bar(row[`${d}_utilization`]) }"></span></span>
              <span class="mono pct" :class="utilTone(row[`${d}_utilization`])">{{ percent(row[`${d}_utilization`]) }}</span>
            </span>
          </span>
          <span v-else class="muted" title="Reference data gives this interface no speed">no line rate</span>
        </template>
        <template #footer>
          Averages are over the window; the 95th percentile is over its minutes, a quiet minute counting as 0. Utilization
          is the 95th percentile against the speed in reference data.
        </template>
      </DataTable>

    </template>
  </div>
</template>

<style scoped>
.page { padding: var(--page-y) var(--page-x); display: flex; flex-direction: column; gap: var(--space-4); min-width: 0; }
.back { align-self: flex-start; padding-block: 5px; margin-bottom: calc(-1 * var(--space-2)); color: var(--link); font: 400 var(--text-sm) var(--font-ui); text-decoration: none; }
.back:hover { text-decoration: underline; }
.facts { display: inline-flex; flex-wrap: wrap; align-items: center; gap: 4px 14px; }
.tile-grid { grid-template-columns: repeat(auto-fit, minmax(min(200px, calc(50% - 6px)), 1fr)); }
.find { width: 260px; max-width: 100%; min-height: 34px; }
.who { display: flex; flex-direction: column; gap: 2px; color: var(--ink); text-decoration: none; }
.who:hover .name { text-decoration: underline; }
.name { font-weight: 500; font-family: var(--font-data); }
.name.unnamed { color: var(--ink-2); }
.sub { font-size: var(--text-sm); color: var(--muted); }
.mono { font-family: var(--font-data); }
.muted { color: var(--muted); font-size: var(--text-sm); }
:deep(tr.picked td) { background: var(--info-tint); }
:deep(tr.picked td:first-child) { box-shadow: inset 3px 0 0 var(--link); }
.util { display: flex; flex-direction: column; gap: 3px; }
.util-row { display: flex; align-items: center; gap: 8px; font-size: var(--text-sm); }
.dir { width: 24px; color: var(--muted); }
.bar { flex: 1; height: 6px; background: var(--divider); border-radius: 3px; overflow: hidden; }
.bar span { display: block; height: 100%; background: var(--s1); }
.bar span.warn { background: var(--warn); }
.bar span.bad { background: var(--bad); }
.pct { width: 44px; text-align: right; }
.pct.warn { color: var(--warn); }
.pct.bad { color: var(--bad); }
.detail {
  scroll-margin-top: var(--space-4);
  display: flex; flex-direction: column; gap: var(--space-4); padding: 16px;
  border: 1px solid var(--line); border-radius: var(--radius-lg); background: var(--surface);
}
.detail-head { display: flex; flex-wrap: wrap; align-items: center; gap: var(--space-2) var(--space-3); }
.detail-head h2 { margin: 0; font: 600 var(--text-title) var(--font-data); color: var(--ink); }
.h-sub { margin-left: 8px; font: 400 var(--text-sm) var(--font-ui); color: var(--muted); }
.grow { flex: 1; }
.inline { display: inline-flex; align-items: center; gap: 6px; color: var(--muted); font: 400 var(--text-sm) var(--font-ui); }
.inline select { min-height: 32px; }
.error { margin: 0; padding: 14px 16px; border-radius: var(--radius-md); background: var(--bad-tint); color: var(--bad-2); font: 400 var(--text-body) var(--font-ui); }
.loading { margin: 0; padding: 48px 0; text-align: center; color: var(--muted); font: 400 var(--text-body) var(--font-ui); }
</style>
