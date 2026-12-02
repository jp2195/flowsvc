<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { DataTable, ScreenHeader, StatTile, WindowPicker, type Column } from '@jp2195/ui-kit'
import { useExporters } from '../api/queries'
import type { Exporter } from '../api/generated'
import { DEFAULT_QUERY, WINDOWS, encode } from '../lib/explorer'
import { STATES, ago, byAttention, matches, protocols, sampling } from '../lib/exporters'
import { si } from '../lib/format'

/**
 * Every device sending flow records, and whether what it sends can be
 * counted on: silent, missing templates, no sampling rate. The window, the
 * filter and the finder live in the URL, so a view of it is a link.
 */
const route = useRoute()
const router = useRouter()
const param = (k: string) => (typeof route.query[k] === 'string' ? (route.query[k] as string) : '')
const set = (k: string, v: string, def: string) => router.replace({ query: { ...route.query, [k]: v === def ? undefined : v } })

const win = computed({ get: () => param('window') || '1h', set: (v: string) => set('window', v, '1h') })
const attention = computed({ get: () => param('show') === 'attention', set: (v: boolean) => set('show', v ? 'attention' : '', '') })
const find = computed({ get: () => param('find'), set: (v: string) => set('find', v, '') })

const exporters = useExporters(win)

// A health view: "silent" is only true now, so it asks again while open,
// and "ago" counts from the last answer.
const now = ref(new Date())
let timer: ReturnType<typeof setInterval> | undefined
onMounted(() => {
  timer = setInterval(() => {
    void exporters.refetch()
    now.value = new Date()
  }, 30_000)
})
onUnmounted(() => clearInterval(timer))

const all = computed(() => [...(exporters.data.value?.data ?? [])].sort(byAttention))
const needing = computed(() => all.value.filter((e) => e.state !== 'sending'))
const shown = computed(() => (attention.value ? needing.value : all.value).filter((e) => matches(e, find.value)))

const tiles = computed(() => {
  // Before the first answer there is nothing to sum: "0 / 0, none silent"
  // would read as a fleet with no exporters.
  if (!exporters.data.value) {
    return ['Sending now', 'Flows per second', 'Collectors answering', 'Counts not scaled'].map((label) => ({ label, value: '—', sub: '' }))
  }
  const list = all.value
  const sending = list.filter((e) => e.state !== 'silent').length
  const silent = list.length - sending
  const unscaled = list.filter((e) => e.state === 'no_sampling_rate').length
  const c = exporters.data.value?.meta.collectors
  return [
    { label: 'Sending now', value: `${sending} / ${list.length}`, sub: silent ? `${silent} silent for 10 minutes or more` : 'none silent' },
    { label: 'Flows per second', value: si(list.reduce((s, e) => s + e.flows_per_second, 0)), sub: 'records as exported, over the window' },
    {
      label: 'Collectors answering',
      value: c ? `${c.answered} / ${c.configured}` : '—',
      sub: c && c.answered < c.configured ? 'templates and errors are missing for the rest' : 'templates and decode errors from each',
    },
    { label: 'Counts not scaled', value: String(unscaled), sub: unscaled === 1 ? 'exporter with no sampling rate' : 'exporters with no sampling rate' },
  ]
})

type Row = Exporter & Record<string, unknown>
const columns: Column<Row>[] = [
  { id: 'name', header: 'Exporter', width: '190px', sortable: true, sortValue: (r) => r.name || r.exporter_ip },
  { id: 'site', header: 'Site', mono: true, width: '80px', sortable: true },
  { id: 'flow_types', header: 'Protocol', width: '110px' },
  { id: 'flows_per_second', header: 'Flows/s', numeric: true, width: '90px', sortable: true },
  { id: 'sampling_rates', header: 'Sampling', numeric: true, width: '100px' },
  { id: 'templates', header: 'Templates', numeric: true, width: '90px', sortable: true },
  { id: 'last_datagram', header: 'Last heard', width: '100px', sortable: true, sortValue: (r) => Date.parse(r.last_datagram ?? r.last_seen) },
  { id: 'decode_errors', header: 'Decode errors', numeric: true, width: '110px', sortable: true },
  { id: 'state', header: 'State', width: '160px', sortable: true },
]

/** The Explorer, filtered to this exporter, over the same window. */
function explore(e: Exporter) {
  const w = WINDOWS.some((x) => x.value === win.value) ? (win.value as (typeof WINDOWS)[number]['value']) : '1h'
  const q = { ...DEFAULT_QUERY, window: w, dimensions: ['in_if' as const], filter: { dimension: 'exporter_ip' as const, op: 'in' as const, values: [e.exporter_ip] } }
  return { path: '/flows/explore', query: { q: encode(q) } }
}

const count = (n: number | null) => (n === null ? '—' : n.toLocaleString('en-US'))
</script>

<template>
  <div class="page">
    <ScreenHeader :eyebrow="['Flows', WINDOWS.find((w) => w.value === win)?.label.toLowerCase() ?? win]" title="Exporters">
      <template #lede>Every device sending flow records, and whether what it sends can be counted on.</template>
      <template #actions>
        <WindowPicker v-model="win" :windows="WINDOWS" label="Window" data-range />
      </template>
    </ScreenHeader>

    <section class="tile-grid" aria-label="Summary">
      <StatTile v-for="t in tiles" :key="t.label" :label="t.label" :value="t.value" :sub="t.sub" />
    </section>

    <DataTable
      :columns="columns"
      :rows="shown as Row[]"
      :loading="exporters.isPending.value"
      :error="exporters.error.value ?? undefined"
      :filtered-out="all.length - shown.length"
      min-width="1030px"
      empty-hint="No exporter sent flows in this window."
    >
      <template #toolbar>
        <input v-model="find" class="find" type="search" placeholder="Name, address or site" aria-label="Find an exporter" data-find />
        <div class="seg" role="group" aria-label="Show">
          <button type="button" :aria-pressed="!attention" data-show="all" @click="attention = false">All {{ all.length }}</button>
          <button type="button" :aria-pressed="attention" data-show="attention" @click="attention = true">
            Needs attention {{ needing.length }}
          </button>
        </div>
      </template>
      <template #cell-name="{ row }">
        <RouterLink :to="explore(row)" class="who" :title="`Open ${row.name || row.exporter_ip} in the Explorer`">
          <span class="name" :class="{ unnamed: !row.name }">{{ row.name || 'no name' }}</span>
          <span class="mono ip">{{ row.exporter_ip }}</span>
        </RouterLink>
      </template>
      <template #cell-site="{ row }">{{ row.site || '—' }}</template>
      <template #cell-flow_types="{ row }">{{ protocols(row) }}</template>
      <template #cell-flows_per_second="{ row }">{{ si(row.flows_per_second) }}</template>
      <template #cell-sampling_rates="{ row }">
        <span :class="{ warn: row.sampling_rates.includes(0) }">{{ sampling(row) }}</span>
      </template>
      <template #cell-templates="{ row }">{{ count(row.templates) }}</template>
      <template #cell-last_datagram="{ row }">
        <span :class="{ bad: row.state === 'silent' }">{{ ago(row.last_datagram ?? row.last_seen, now) }}</span>
      </template>
      <template #cell-decode_errors="{ row }">{{ count(row.decode_errors) }}</template>
      <template #cell-state="{ row }">
        <span class="pill" :class="STATES[row.state].tone" :title="STATES[row.state].means" data-state>{{ STATES[row.state].label }}</span>
      </template>
      <template #footer>
        <span v-for="(s, k) in STATES" :key="k" class="legend"><b>{{ s.label }}:</b> {{ s.means }}.</span>
      </template>
    </DataTable>
  </div>
</template>

<style scoped>
.page { padding: var(--page-y) var(--page-x); display: flex; flex-direction: column; gap: var(--space-4); min-width: 0; }
/* The kit's grid leaves the columns to the screen: four, wrapping on a narrow one. */
.tile-grid { grid-template-columns: repeat(auto-fit, minmax(200px, 1fr)); }
.find { width: 260px; max-width: 100%; min-height: 34px; }
.who { display: flex; flex-direction: column; gap: 2px; color: var(--ink); text-decoration: none; }
.who:hover .name { text-decoration: underline; }
.name { font-weight: 500; }
.name.unnamed { color: var(--muted); font-style: italic; font-weight: 400; }
.ip { font-size: var(--text-sm); color: var(--muted); }
.mono { font-family: var(--font-data); }
.warn { color: var(--warn); }
.bad { color: var(--bad); }
.pill {
  display: inline-flex; align-items: center; gap: 6px; padding: 2px 9px; border-radius: 999px;
  font: 500 var(--text-sm) var(--font-ui); white-space: nowrap; border: 1px solid transparent;
}
.pill::before { content: ''; width: 6px; height: 6px; border-radius: 50%; background: currentColor; }
.pill.good { background: var(--good-tint); color: var(--good); }
.pill.warn { background: var(--warn-tint); color: var(--warn); border-color: var(--warn-line); }
.pill.bad { background: var(--bad-tint); color: var(--bad); border-color: var(--bad-line); }
.legend { display: inline; margin-right: var(--space-3); }
.legend b { font-weight: 500; color: var(--ink-2); }
</style>
