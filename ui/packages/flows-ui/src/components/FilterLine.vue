<script setup lang="ts">
import { computed, nextTick, ref } from 'vue'
import type { Catalog, Filter, FilterCondition } from '../api/generated'
import { conditionsOf, filterOf } from '../lib/explorer'
import { dimensionLabel, valueLabel } from '../lib/dimensions'
import { useRoutingLinks } from '../api/queries'
import OutLink from './OutLink.vue'
import FilterEditor from '../views/explorer/FilterEditor.vue'

/**
 * Which flows to count, as removable conditions, and the editor that adds
 * one. Each change emits the whole new filter. The Explorer's query bar and
 * Flow search both filter with it.
 */
const props = defineProps<{ filter?: Filter | null; catalog?: Catalog }>()
const emit = defineEmits<{ (e: 'update', f: Filter | null): void }>()

/**
 * The filter as conditions, when it is the kind this line builds: one
 * condition or an AND of them. A link may carry any filter the API takes;
 * one with alternatives (OR) is applied as given and shown whole.
 */
const conditions = computed(() => conditionsOf(props.filter))
const simple = computed(() => !props.filter || JSON.stringify(filterOf(conditions.value)) === JSON.stringify(props.filter))
const remove = (i: number) => emit('update', filterOf(conditions.value.filter((_, j) => j !== i)))
const adding = ref(false)
const opener = ref<HTMLButtonElement | null>(null)
/** Focus goes back to the button that opened the editor, not to the top of the page. */
function close() {
  adding.value = false
  void nextTick(() => opener.value?.focus())
}
const links = useRoutingLinks()
/** A value's routing page: an AS, or a prefix an address is matched against. */
function linkOf(c: FilterCondition, v: number | string) {
  if (c.dimension === 'src_as' || c.dimension === 'dst_as') return links.value.as(v)
  if (c.op === 'in_cidr' || c.op === 'not_in_cidr') return links.value.prefix(String(v))
  return undefined
}
function add(c: FilterCondition) {
  emit('update', filterOf([...conditions.value, c]))
  close()
}

const OPS: Record<FilterCondition['op'], string> = { in: 'is', not_in: 'is not', in_cidr: 'in', not_in_cidr: 'not in' }
</script>

<template>
  <div class="line">
    <span class="qlabel">Filter</span>
    <template v-if="simple">
      <span v-for="(c, i) in conditions" :key="i" class="chip" data-condition>
        <b>{{ dimensionLabel(c.dimension) }}</b> {{ OPS[c.op] }}
        <span class="mono"><template v-for="(v, j) in c.values" :key="j"><template v-if="j">, </template><OutLink :href="linkOf(c, v)" :label="valueLabel(c.dimension, v)" /></template></span>
        <button type="button" :aria-label="`Remove the ${dimensionLabel(c.dimension)} filter`" @click="remove(i)">×</button>
      </span>
    </template>
    <span v-else class="chip" data-custom-filter>
      <b>A filter from a link</b> with alternatives, applied as given
      <button type="button" aria-label="Remove the filter" @click="emit('update', null)">×</button>
    </span>
    <button v-if="simple && !adding" ref="opener" type="button" class="chip add" data-add-filter @click="adding = true">+ Add filter</button>
    <span v-if="simple && !conditions.length && !adding" class="hint">Every flow in the range.</span>
  </div>
  <FilterEditor v-if="adding" :catalog="catalog" @add="add" @cancel="close" />
</template>

<style scoped>
.line { display: flex; flex-wrap: wrap; align-items: center; gap: var(--space-2); }
.qlabel {
  width: 72px; flex: none; color: var(--muted);
  font: 600 var(--text-label) var(--font-ui); letter-spacing: .06em; text-transform: uppercase;
}
.hint { color: var(--muted); font: 400 var(--text-sm) var(--font-ui); }
.mono { font-family: var(--font-data); }
@media (max-width: 640px) { .qlabel { width: 100%; } }
</style>
