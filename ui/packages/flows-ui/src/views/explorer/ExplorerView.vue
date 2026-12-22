<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { Notice, ScreenHeader, WindowPicker } from '@jp2195/ui-kit'
import { useCatalog, useSankey, useTimeseries, useTopN } from '../../api/queries'
import type { DimensionName } from '../../api/generated'
import {
  WINDOWS,
  conditionsOf,
  decode,
  encode,
  granularitiesFor,
  pin,
  rangeOf,
  sankeyRequest,
  spanOf,
  timeseriesRequest,
  topNRequest,
  type ExplorerQuery,
  type Window,
} from '../../lib/explorer'
import { dimensionLabel } from '../../lib/dimensions'
import { utcRange } from '../../lib/format'
import { flowsRequest } from '../../lib/flows'
import { missing, settled } from '../../lib/complete'
import FlowTable from '../../components/FlowTable.vue'
import QueryBar from './QueryBar.vue'
import OverTime from './OverTime.vue'
import TopKeys from './TopKeys.vue'
import Paths from './Paths.vue'
import SaveView from '../../components/SaveView.vue'

/**
 * Traffic over time or ranked, split by up to two dimensions and filtered.
 * The URL is the state: `q` carries the query and `view` the tab, so every
 * view is a link, and the back button undoes a change.
 */
const route = useRoute()
const router = useRouter()

const decoded = computed(() => decode(typeof route.query.q === 'string' ? route.query.q : undefined))
const query = computed(() => decoded.value.query)
type View = 'time' | 'top' | 'sankey' | 'flows'
const VIEWS: View[] = ['time', 'top', 'sankey', 'flows']
const view = computed<View>(() => (VIEWS.includes(route.query.view as View) ? (route.query.view as View) : 'time'))

/**
 * The moment a window ends at. Fixed per query, so the request -- and its
 * cache key -- does not change on every render; renewed when the query
 * changes or on Refresh.
 */
const now = ref(new Date())
watch(() => route.query.q, () => (now.value = new Date()))

const range = computed(() => rangeOf(query.value, now.value))
const span = computed(() => spanOf(range.value))

function update(next: ExplorerQuery) {
  // A bucket the new range cannot take is dropped, so the API is never
  // asked for 4,000 buckets it would refuse.
  if (next.granularity && !granularitiesFor(spanOf(rangeOf(next, new Date()))).includes(next.granularity)) {
    next = { ...next, granularity: undefined }
  }
  router.push({ query: { ...route.query, q: encode(next) } })
}
const setView = (v: View) => router.replace({ query: { ...route.query, view: v } })

const windowModel = computed({
  get: () => (query.value.time_range ? '' : (query.value.window ?? '1h')),
  set: (w: string) => {
    const { time_range: _tr, ...rest } = query.value
    void _tr
    update({ ...rest, window: w as Window })
  },
})

// A custom range, typed in UTC.
const custom = ref(false)
const customFrom = ref('')
const customTo = ref('')
const customProblem = ref('')
function openCustom() {
  customFrom.value = range.value.from.slice(0, 16)
  customTo.value = range.value.to.slice(0, 16)
  customProblem.value = ''
  custom.value = true
}
function applyCustom() {
  const from = Date.parse(`${customFrom.value}:00Z`)
  const to = Date.parse(`${customTo.value}:00Z`)
  if (isNaN(from) || isNaN(to) || from >= to) {
    customProblem.value = 'The start has to come before the end.'
    return
  }
  const { window: _w, ...rest } = query.value
  void _w
  update({ ...rest, time_range: { from: new Date(from).toISOString(), to: new Date(to).toISOString() } })
  custom.value = false
}

const catalog = useCatalog()
const tsReq = computed(() => (view.value === 'time' ? timeseriesRequest(query.value, now.value) : undefined))
const topReq = computed(() => (view.value === 'top' ? topNRequest(query.value, now.value) : undefined))
const sankeyReq = computed(() => (view.value === 'sankey' ? sankeyRequest(query.value, now.value) : undefined))
const ts = useTimeseries(tsReq)
const top = useTopN(topReq)
const sankey = useSankey(sankeyReq)
/** What was asked for at `now`, less the bucket that was still filling then. */
const overTime = computed(() => (ts.data.value ? settled(ts.data.value, now.value) : undefined))
const active = computed(() => (view.value === 'top' ? top : view.value === 'sankey' ? sankey : ts))

/**
 * The flows the view counts: its range and filter, a page at a time. The
 * measure and splits do not narrow them. Raw flows answer at most
 * max_raw_range_seconds, so a longer pinned range asks the reader to narrow it.
 */
const rawSpan = computed(() => (catalog.data.value?.max_raw_range_seconds ?? 604800) * 1000)
const flowsTooLong = computed(() => span.value > rawSpan.value)
const flowsReq = computed(() => (view.value === 'flows' && !flowsTooLong.value ? flowsRequest(query.value, now.value) : undefined))
const search = computed(() => ({ name: 'flows-search', query: { q: encode(query.value) } }))
/** A Sankey needs a second split: its columns are the splits. */
const needsSecond = computed(() => view.value === 'sankey' && query.value.dimensions.length < 2)

/**
 * Where the answer came from, and why: raw flows when a split or filter
 * names a dimension the rollups do not keep, which limits the range.
 */
const source = computed(() => active.value.data.value?.meta.source)
const gap = computed(() => (active.value.data.value ? missing(active.value.data.value.meta, now.value) : undefined))
const rawOnly = computed(() => {
  const named = new Set<DimensionName>([...query.value.dimensions, ...conditionsOf(query.value.filter).map((c) => c.dimension)])
  return (catalog.data.value?.dimensions ?? []).filter((d) => !d.rollup && named.has(d.name)).map((d) => dimensionLabel(d.name))
})
const rawDays = computed(() => Math.round((catalog.data.value?.max_raw_range_seconds ?? 604800) / 86400))
const SOURCE_LABELS = { raw: 'Raw flows', rollup_1m: 'Per-minute rollup', rollup_1h: 'Hourly rollup' } as const

// Copy link: the view with its range pinned, so its reader sees what this
// screen shows now rather than the hour they open it in.
const copied = ref<'idle' | 'done' | 'failed'>('idle')
const shared = ref('')
async function copyLink() {
  const href = router.resolve({ query: { ...route.query, q: encode(pin(query.value, now.value)) } }).href
  shared.value = new URL(href, window.location.origin).toString()
  try {
    await navigator.clipboard.writeText(shared.value)
    copied.value = 'done'
  } catch {
    copied.value = 'failed'
  }
  setTimeout(() => (copied.value = 'idle'), 2500)
}
</script>

<template>
  <div class="page">
    <ScreenHeader :eyebrow="['Flows', utcRange(range.from, range.to)]" title="Explorer">
      <template #lede>Traffic over time or ranked, split by up to two dimensions. Change the split or the filter and the view follows.</template>
      <template #actions>
        <WindowPicker v-model="windowModel" :windows="WINDOWS" label="Time range" data-range />
        <button type="button" class="btn" :aria-pressed="custom || !!query.time_range" data-custom @click="openCustom">
          {{ query.time_range ? 'Pinned range' : 'Custom' }}
        </button>
        <button type="button" class="btn" data-refresh title="Ask again, up to now" @click="now = new Date()">Refresh</button>
        <button type="button" class="btn" data-copy @click="copyLink">
          {{ copied === 'done' ? 'Copied' : 'Copy link' }}
        </button>
        <SaveView />
      </template>
    </ScreenHeader>

    <form v-if="custom" class="custom query-card" data-custom-form @submit.prevent="applyCustom">
      <label>From <input v-model="customFrom" type="datetime-local" required /></label>
      <label>To <input v-model="customTo" type="datetime-local" required /></label>
      <span class="utc">UTC</span>
      <button type="submit" class="btn primary small">Show</button>
      <button type="button" class="btn small" @click="custom = false">Cancel</button>
      <p v-if="customProblem" class="problem" role="alert">{{ customProblem }}</p>
    </form>
    <p v-if="copied === 'failed'" class="copy-fallback" data-copy-fallback>
      This browser would not copy; select the link: <input :value="shared" readonly class="mono" @focus="($event.target as HTMLInputElement).select()" />
    </p>

    <Notice v-if="decoded.problem" tone="warn" data-link-problem>{{ decoded.problem }}</Notice>

    <QueryBar :query="query" :catalog="catalog.data.value" :span="span" @update="update" />

    <section class="answer" aria-label="Answer">
      <div class="tabbar" role="tablist" aria-label="View">
        <button type="button" role="tab" :aria-selected="view === 'time'" data-tab="time" @click="setView('time')">Over time</button>
        <button type="button" role="tab" :aria-selected="view === 'top'" data-tab="top" @click="setView('top')">Top keys</button>
        <button type="button" role="tab" :aria-selected="view === 'sankey'" data-tab="sankey" @click="setView('sankey')">Sankey</button>
        <button type="button" role="tab" :aria-selected="view === 'flows'" data-tab="flows" @click="setView('flows')">Matching flows</button>
      </div>

      <p v-if="view === 'flows'" class="source" data-flows-note>
        <span class="badge raw">Raw flows</span>
        <span>The records this view counts, newest first: its range and filter, whatever the measure and split.</span>
        <RouterLink :to="search" data-open-search>Open in Flow search</RouterLink>
      </p>
      <p v-else-if="source && !needsSecond" class="source" data-source>
        <span class="badge" :class="source">{{ SOURCE_LABELS[source] }}</span>
        <span v-if="source === 'raw' && rawOnly.length">
          {{ rawOnly.join(' and ') }} {{ rawOnly.length === 1 ? 'needs' : 'need' }} raw flows, which answer at most {{ rawDays }} days. Without
          {{ rawOnly.length === 1 ? 'it' : 'them' }} this view reads the rollups and reaches further back.
        </span>
        <span v-else-if="source === 'raw'">The range is short enough to read raw flows.</span>
        <span v-else>A split or filter on a dimension the rollups do not keep, such as an address or a port, reads raw flows instead.</span>
      </p>

      <Notice v-if="gap && view !== 'flows' && !needsSecond" tone="warn" class="gap" data-missing>{{ gap }}</Notice>

      <div class="body">
        <template v-if="view === 'flows'">
          <p v-if="flowsTooLong" class="prompt" data-flows-too-long>
            Raw flows answer at most {{ rawDays }} days at a time, and this range is longer. Pick a shorter range to see them.
          </p>
          <FlowTable v-else :req="flowsReq" />
        </template>
        <p v-else-if="needsSecond" class="prompt" data-needs-second>
          A Sankey shows where traffic goes from one split to another, so it needs two.
          {{ query.dimensions.length ? 'Add a second split above' : 'Add two splits above' }}, such as Source AS and then Destination site.
        </p>
        <p v-else-if="active.error.value" class="error" role="alert" data-error>{{ active.error.value.message }}</p>
        <p v-else-if="active.isPending.value" class="loading" role="status">Asking flow-api…</p>
        <template v-else>
          <OverTime v-if="view === 'time' && overTime" :answer="overTime" :filtered="!!query.filter" />
          <TopKeys v-else-if="view === 'top' && top.data.value" :answer="top.data.value" :filtered="!!query.filter" />
          <Paths v-else-if="view === 'sankey' && sankey.data.value" :answer="sankey.data.value" :filtered="!!query.filter" />
        </template>
      </div>
    </section>
  </div>
</template>

<style scoped>
.page { padding: var(--page-y) var(--page-x); display: flex; flex-direction: column; gap: var(--space-4); min-width: 0; }
/* A row: .query-card stacks what it holds. */
.custom { display: flex; flex-direction: row; flex-wrap: wrap; align-items: center; gap: var(--space-2); padding: 10px 14px; }
.custom label { display: inline-flex; align-items: center; gap: 6px; color: var(--muted); font: 400 var(--text-sm) var(--font-ui); }
.utc { color: var(--muted); font: 500 var(--text-sm) var(--font-data); }
.problem { flex-basis: 100%; margin: 0; color: var(--bad-2); font: 400 var(--text-sm) var(--font-ui); }
.copy-fallback { margin: 0; display: flex; gap: 8px; align-items: center; color: var(--muted); font: 400 var(--text-sm) var(--font-ui); }
.copy-fallback input { flex: 1; min-width: 0; }
.answer {
  display: flex; flex-direction: column; min-width: 0;
  border: 1px solid var(--line); border-radius: var(--radius-lg); background: var(--surface);
}
.tabbar { padding: 0 16px; border-bottom: 1px solid var(--line); }
.source { margin: 0; padding: 12px 16px 0; display: flex; flex-wrap: wrap; gap: 8px 12px; align-items: center; color: var(--muted); font: 400 var(--text-sm) / 1.5 var(--font-ui); }
/* As tall as a target, on a line no taller than its text. */
.source a { padding-block: 4px; margin-block: -4px; }
.badge { padding: 2px 10px; border-radius: 999px; font-weight: 500; border: 1px solid var(--line); background: var(--surface-2); color: var(--ink-2); }
.badge.raw { background: var(--info-tint); border-color: var(--info-line); color: var(--info); }
.gap { margin: 12px 16px 0; }
.body { padding: 16px; min-width: 0; }
.error { margin: 0; padding: 14px 16px; border-radius: var(--radius-md); background: var(--bad-tint); color: var(--bad-2); font: 400 var(--text-body) var(--font-ui); }
.prompt { margin: 0; padding: 32px 0; text-align: center; color: var(--muted); font: 400 var(--text-body) / 1.5 var(--font-ui); }
.loading { margin: 0; padding: 48px 0; text-align: center; color: var(--muted); font: 400 var(--text-body) var(--font-ui); }
.mono { font-family: var(--font-data); }
</style>
