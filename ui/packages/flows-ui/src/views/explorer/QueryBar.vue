<script setup lang="ts">
import { computed, ref } from 'vue'
import { WindowPicker } from '@jp2195/ui-kit'
import type { Catalog, DimensionName, FilterCondition, Granularity, Metric } from '../../api/generated'
import {
  LIMITS,
  MAX_SPLIT,
  METRICS,
  conditionsOf,
  filterOf,
  granularitiesFor,
  granularityFor,
  type ExplorerQuery,
} from '../../lib/explorer'
import { dimensionLabel, valueLabel } from '../../lib/dimensions'
import FilterEditor from './FilterEditor.vue'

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

/**
 * The filter as conditions, when it is the kind this bar builds: one
 * condition or an AND of them. A link may carry any filter the API takes;
 * one with alternatives (OR) is applied as given and shown whole.
 */
const conditions = computed(() => conditionsOf(props.query.filter))
const simple = computed(() => {
  const f = props.query.filter
  return !f || JSON.stringify(filterOf(conditions.value)) === JSON.stringify(f)
})
const removeCondition = (i: number) => set({ filter: filterOf(conditions.value.filter((_, j) => j !== i)) })
const addCondition = (c: FilterCondition) => {
  set({ filter: filterOf([...conditions.value, c]) })
  adding.value = false
}
const adding = ref(false)

const OPS: Record<FilterCondition['op'], string> = { in: 'is', not_in: 'is not', in_cidr: 'in', not_in_cidr: 'not in' }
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

    <div class="line">
      <span class="qlabel">Filter</span>
      <template v-if="simple">
        <span v-for="(c, i) in conditions" :key="i" class="chip" data-condition>
          <b>{{ dimensionLabel(c.dimension) }}</b> {{ OPS[c.op] }}
          <span class="mono">{{ c.values.map((v) => valueLabel(c.dimension, v)).join(', ') }}</span>
          <button type="button" :aria-label="`Remove the ${dimensionLabel(c.dimension)} filter`" @click="removeCondition(i)">×</button>
        </span>
      </template>
      <span v-else class="chip" data-custom-filter>
        <b>A filter from a link</b> with alternatives, applied as given
        <button type="button" aria-label="Remove the filter" @click="set({ filter: null })">×</button>
      </span>
      <button v-if="simple && !adding" type="button" class="chip add" data-add-filter @click="adding = true">+ Add filter</button>
    </div>
    <FilterEditor v-if="adding" :catalog="catalog" @add="addCondition" @cancel="adding = false" />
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
.chip {
  display: inline-flex; align-items: center; gap: 6px; min-height: 28px; padding: 0 6px 0 10px;
  border-radius: var(--radius-md); background: var(--surface-2); border: 1px solid var(--line);
  color: var(--ink); font: 400 var(--text-sm) var(--font-ui);
}
.chip b { font-weight: 500; color: var(--muted); }
.chip button {
  border: 0; background: transparent; color: var(--muted); width: 22px; height: 22px;
  border-radius: var(--radius-sm); cursor: pointer; font-size: 15px; line-height: 1;
}
.chip button:hover { color: var(--ink); background: var(--line); }
.chip.add { background: transparent; border-style: dashed; border-color: var(--line-2); color: var(--link); padding: 0 10px; cursor: pointer; }
select.chip.add { appearance: none; }
.mono { font-family: var(--font-data); }
@media (max-width: 640px) { .qlabel { width: 100%; } }
</style>
