<script setup lang="ts">
import { computed } from 'vue'
import { WindowPicker } from '@jp2195/ui-kit'
import type { Catalog, DimensionName, Granularity, Metric } from '../../api/generated'
import {
  LIMITS,
  MAX_SPLIT,
  METRICS,
  granularitiesFor,
  granularityFor,
  type ExplorerQuery,
} from '../../lib/explorer'
import { dimensionLabel } from '../../lib/dimensions'
import FilterLine from '../../components/FilterLine.vue'

/**
 * What to measure, how to split it and what to keep: the Explorer's query,
 * edited in place. Each change emits a whole new query; the screen puts it
 * in the URL, and the URL is what the answer is drawn from.
 */
const props = defineProps<{
  query: ExplorerQuery
  catalog?: Catalog
  /** The range's length, which decides the buckets on offer. */
  span: number
}>()
const emit = defineEmits<{ (e: 'update', q: ExplorerQuery): void }>()

const set = (patch: Partial<ExplorerQuery>) => emit('update', { ...props.query, ...patch })

const metric = computed({ get: () => props.query.metric, set: (m: string) => set({ metric: m as Metric }) })

const granularities = computed(() => granularitiesFor(props.span))
const auto = computed(() => granularityFor(props.span))
function setGranularity(e: Event) {
  const v = (e.target as HTMLSelectElement).value
  set({ granularity: v === '' ? undefined : (v as Granularity) })
}

const splitOptions = computed(() =>
  (props.catalog?.dimensions ?? []).filter((d) => !props.query.dimensions.includes(d.name)),
)
function addSplit(e: Event) {
  const sel = e.target as HTMLSelectElement
  if (sel.value) set({ dimensions: [...props.query.dimensions, sel.value as DimensionName] })
  sel.value = ''
}
const removeSplit = (d: DimensionName) => set({ dimensions: props.query.dimensions.filter((x) => x !== d) })

</script>

<template>
  <section class="query-card qb" aria-label="Query">
    <div class="line">
      <span class="qlabel">Measure</span>
      <WindowPicker v-model="metric" :windows="METRICS" label="Measure" data-metric />
      <span class="grow"></span>
      <label class="inline">
        <span>Every</span>
        <select :value="query.granularity ?? ''" data-granularity @change="setGranularity">
          <option value="">{{ auto }} (fits the range)</option>
          <option v-for="g in granularities" :key="g" :value="g">{{ g }}</option>
        </select>
      </label>
      <label class="inline">
        <span>Show top</span>
        <select :value="query.limit" data-limit @change="set({ limit: Number(($event.target as HTMLSelectElement).value) })">
          <option v-for="n in LIMITS" :key="n" :value="n">{{ n }}</option>
        </select>
      </label>
    </div>

    <div class="line">
      <span class="qlabel">Split by</span>
      <span v-for="d in query.dimensions" :key="d" class="chip" data-split>
        {{ dimensionLabel(d) }}
        <button type="button" :aria-label="`Remove ${dimensionLabel(d)}`" @click="removeSplit(d)">×</button>
      </span>
      <select v-if="query.dimensions.length < MAX_SPLIT" class="chip add" aria-label="Add a split" data-add-split @change="addSplit">
        <option value="">+ Split by</option>
        <option v-for="d in splitOptions" :key="d.name" :value="d.name">{{ dimensionLabel(d.name) }}</option>
      </select>
      <span v-else class="hint">Two at most on a time series</span>
      <span v-if="query.dimensions.length === 0" class="hint">Unsplit: the total, and top keys by exporter.</span>
    </div>

    <FilterLine :filter="query.filter" :catalog="catalog" @update="(f) => set({ filter: f })" />
  </section>
</template>

<style scoped>
.qb { display: flex; flex-direction: column; gap: 10px; padding: 14px 16px; }
.line { display: flex; flex-wrap: wrap; align-items: center; gap: var(--space-2); }
.qlabel {
  width: 72px; flex: none; color: var(--muted);
  font: 600 var(--text-label) var(--font-ui); letter-spacing: .06em; text-transform: uppercase;
}
.grow { flex: 1; }
.inline { display: inline-flex; align-items: center; gap: 6px; color: var(--muted); font: 400 var(--text-sm) var(--font-ui); }
.inline select { min-height: 32px; }
.hint { color: var(--muted); font: 400 var(--text-sm) var(--font-ui); }
@media (max-width: 640px) { .qlabel { width: 100%; } }
</style>
