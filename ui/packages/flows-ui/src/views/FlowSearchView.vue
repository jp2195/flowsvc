<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { Notice, ScreenHeader, WindowPicker } from '@jp2195/ui-kit'
import { useCatalog, useModule } from '../api/queries'
import type { Filter } from '../api/generated'
import { WINDOWS, decode, encode, rangeOf, spanOf, type ExplorerQuery, type Window } from '../lib/explorer'
import { flowsRequest } from '../lib/flows'
import { utcRange } from '../lib/format'
import FilterLine from '../components/FilterLine.vue'
import FlowTable from '../components/FlowTable.vue'
import ExportPanel from '../components/ExportPanel.vue'
import SaveView from '../components/SaveView.vue'

/**
 * The flow records themselves, newest first, for a range and a filter:
 * what a chart in the Explorer is counting. The URL carries the same `q`
 * the Explorer does, so a view moves between the two with its range and
 * filter intact; this screen reads only those two.
 */
const route = useRoute()
const router = useRouter()

const decoded = computed(() => decode(typeof route.query.q === 'string' ? route.query.q : undefined))
const query = computed(() => decoded.value.query)

// The moment a window ends at, fixed per query so paging walks one answer;
// renewed when the query changes or on Refresh.
const now = ref(new Date())
watch(() => route.query.q, () => (now.value = new Date()))
const range = computed(() => rangeOf(query.value, now.value))

const update = (next: ExplorerQuery) => router.push({ query: { ...route.query, q: encode(next) } })
const setFilter = (filter: Filter | null) => update({ ...query.value, filter })

const windowModel = computed({
  get: () => (query.value.time_range ? '' : (query.value.window ?? '1h')),
  set: (w: string) => {
    const { time_range: _tr, ...rest } = query.value
    void _tr
    update({ ...rest, window: w as Window })
  },
})

const catalog = useCatalog()
const module = useModule()
const canExport = computed(() => module.data.value?.capabilities.includes('exports') ?? false)

/** Raw flows answer at most this long a range; a pinned link may ask for more. */
const maxSpan = computed(() => (catalog.data.value?.max_raw_range_seconds ?? 604800) * 1000)
const tooLong = computed(() => spanOf(range.value) > maxSpan.value)
const req = computed(() => (tooLong.value ? undefined : flowsRequest(query.value, now.value)))

const explorer = computed(() => ({ name: 'flows-explore', query: { q: encode(query.value) } }))
</script>

<template>
  <div class="page">
    <ScreenHeader :eyebrow="['Flows', utcRange(range.from, range.to)]" title="Flow search">
      <template #lede>The flow records behind every chart, newest first, as each exporter sent them and as they were enriched on arrival.</template>
      <template #actions>
        <WindowPicker v-model="windowModel" :windows="WINDOWS" label="Time range" data-range />
        <button v-if="query.time_range" type="button" class="btn" aria-pressed="true" title="A range from a link. Pick a window to leave it." data-pinned>
          Pinned range
        </button>
        <button type="button" class="btn" data-refresh title="Ask again, up to now" @click="now = new Date()">Refresh</button>
        <RouterLink :to="explorer" class="btn" data-open-explorer>Chart these</RouterLink>
        <SaveView />
      </template>
    </ScreenHeader>

    <Notice v-if="decoded.problem" tone="warn" data-link-problem>{{ decoded.problem }}</Notice>

    <section class="query-card qb" aria-label="Filter">
      <FilterLine :filter="query.filter" :catalog="catalog.data.value" @update="setFilter" />
    </section>

    <Notice v-if="tooLong" tone="warn" data-too-long>
      Raw flows answer at most {{ Math.round(maxSpan / 86_400_000) }} days at a time, and this range is longer. Pick a window above.
    </Notice>
    <template v-else-if="req">
      <ExportPanel v-if="canExport" :req="req" />
      <FlowTable :req="req" />
    </template>
  </div>
</template>

<style scoped>
.page { padding: var(--page-y) var(--page-x); display: flex; flex-direction: column; gap: var(--space-4); min-width: 0; }
.qb { padding: 14px 16px; display: flex; flex-direction: column; gap: 10px; }
</style>
