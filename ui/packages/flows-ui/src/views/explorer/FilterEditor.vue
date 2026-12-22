<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import type { Catalog, DimensionName, FilterCondition } from '../../api/generated'
import { useDimensionValues } from '../../api/queries'
import { dimensionLabel, valueLabel } from '../../lib/dimensions'
import { si } from '../../lib/format'
import { parseValue } from '../../lib/values'

/**
 * One filter condition, built a field at a time: a dimension, how to match
 * it (what the catalog says that dimension takes), and its values, typed
 * or picked from the busiest values flow-api has seen that match.
 */
const props = defineProps<{ catalog?: Catalog }>()
const emit = defineEmits<{ (e: 'add', c: FilterCondition): void; (e: 'cancel'): void }>()

// Opened to be filled in, so it takes the focus from the button that opened it.
const first = ref<HTMLSelectElement | null>(null)
onMounted(() => first.value?.focus())

const dim = ref<DimensionName | ''>('')
const op = ref<FilterCondition['op']>('in')
const values = ref<(number | string)[]>([])
const typed = ref('')
const problem = ref('')

const entry = computed(() => props.catalog?.dimensions.find((d) => d.name === dim.value))
const ops = computed(() => entry.value?.ops ?? [])
watch(dim, () => {
  values.value = []
  problem.value = ''
  if (!ops.value.includes(op.value)) op.value = ops.value[0] ?? 'in'
})
// A prefix takes an address block; any other op takes values.
watch(op, () => {
  values.value = []
  problem.value = ''
})

const OP_LABELS: Record<FilterCondition['op'], string> = {
  in: 'is',
  not_in: 'is not',
  in_cidr: 'is in prefix',
  not_in_cidr: 'is not in prefix',
}

// Autocomplete asks after a pause in typing, not on every key.
const settled = ref('')
let timer: ReturnType<typeof setTimeout> | undefined
watch(typed, (t) => {
  clearTimeout(timer)
  timer = setTimeout(() => (settled.value = t.trim()), 200)
})
onBeforeUnmount(() => clearTimeout(timer))
const cidr = computed(() => op.value === 'in_cidr' || op.value === 'not_in_cidr')
const dimRef = computed(() => (dim.value && !cidr.value ? dim.value : undefined))
const suggestions = useDimensionValues(dimRef, settled)
const picks = computed(() => (suggestions.data.value?.data ?? []).filter((s) => !values.value.includes(s.value)).slice(0, 8))

function take(raw: string) {
  if (!entry.value) return
  const parsed = parseValue(entry.value.name, entry.value.type, op.value, raw)
  if ('problem' in parsed) {
    problem.value = parsed.problem
    return
  }
  problem.value = ''
  if (!values.value.includes(parsed.value)) values.value.push(parsed.value)
  typed.value = ''
}

function onKey(e: KeyboardEvent) {
  if ((e.key === 'Enter' || e.key === ',') && typed.value.trim()) {
    e.preventDefault()
    take(typed.value)
  } else if (e.key === 'Backspace' && !typed.value && values.value.length) {
    values.value.pop()
  }
}

function add() {
  if (typed.value.trim()) take(typed.value)
  if (!dim.value || values.value.length === 0 || problem.value) return
  emit('add', { dimension: dim.value, op: op.value, values: [...values.value] })
}
</script>

<template>
  <form class="editor" data-filter-editor @submit.prevent="add" @keydown.esc="emit('cancel')">
    <select ref="first" v-model="dim" aria-label="Dimension" data-dim required>
      <option value="" disabled>Dimension…</option>
      <option v-for="d in catalog?.dimensions ?? []" :key="d.name" :value="d.name">{{ dimensionLabel(d.name) }}</option>
    </select>
    <select v-model="op" aria-label="Match" data-op :disabled="!dim">
      <option v-for="o in ops" :key="o" :value="o">{{ OP_LABELS[o] }}</option>
    </select>
    <div class="values" :class="{ off: !dim }">
      <span v-for="(v, i) in values" :key="i" class="value mono" data-value>
        {{ dim ? valueLabel(dim, v) : v }}
        <button type="button" :aria-label="`Remove ${v}`" @click="values.splice(i, 1)">×</button>
      </span>
      <input
        v-model="typed"
        class="mono"
        data-typed
        :disabled="!dim"
        :placeholder="cidr ? '10.0.0.0/8' : values.length ? 'another…' : 'a value, Enter to add'"
        :aria-label="dim ? `${dimensionLabel(dim)} values` : 'Values'"
        autocomplete="off"
        spellcheck="false"
        @keydown="onKey"
      />
    </div>
    <button type="submit" class="btn primary small" data-apply :disabled="!dim || (!values.length && !typed.trim())">Add</button>
    <button type="button" class="btn small" @click="emit('cancel')">Cancel</button>
    <p v-if="problem" class="problem" role="alert" data-problem>{{ problem }}</p>
    <ul v-if="dim && picks.length" class="picks" aria-label="Busiest matching values">
      <li v-for="p in picks" :key="String(p.value)">
        <button type="button" class="pick" data-pick @click="values.push(p.value); typed = ''">
          <span class="mono">{{ valueLabel(dim, p.value) }}</span>
          <span v-if="p.label" class="label">{{ p.label }}</span>
          <span class="bytes mono">{{ si(p.bytes) }}B</span>
        </button>
      </li>
    </ul>
  </form>
</template>

<style scoped>
.editor {
  display: flex; flex-wrap: wrap; align-items: center; gap: var(--space-2);
  padding: 10px 12px; margin-left: 80px; border: 1px solid var(--line); border-radius: var(--radius-md); background: var(--surface-2);
}
.editor select { min-height: 32px; }
.values {
  flex: 1 1 260px; min-width: 0; display: flex; flex-wrap: wrap; align-items: center; gap: 4px;
  min-height: 32px; padding: 2px 6px; border: 1px solid var(--line-2); border-radius: var(--radius-md); background: var(--surface);
}
.values.off { opacity: .6; }
.values input { flex: 1; min-width: 120px; border: 0; outline: none; background: transparent; color: var(--ink); font-size: var(--text-sm); min-height: 26px; }
.value {
  display: inline-flex; align-items: center; gap: 2px; padding: 0 2px 0 8px; min-height: 24px;
  border-radius: var(--radius-sm); background: var(--info-tint); color: var(--ink); font-size: var(--text-sm);
}
.value button { border: 0; background: none; color: var(--muted); cursor: pointer; width: 24px; height: 24px; padding: 0; }
.problem { flex-basis: 100%; margin: 0; color: var(--bad-2); font: 400 var(--text-sm) var(--font-ui); }
.picks { flex-basis: 100%; margin: 0; padding: 0; list-style: none; display: flex; flex-wrap: wrap; gap: 4px; }
.pick {
  display: inline-flex; align-items: baseline; gap: 8px; padding: 4px 10px; border: 1px solid var(--line); border-radius: var(--radius-md);
  background: var(--surface); color: var(--ink); font: 400 var(--text-sm) var(--font-ui); cursor: pointer;
}
.pick:hover { border-color: var(--link); }
.label { color: var(--ink-2); }
.bytes { color: var(--muted); }
.mono { font-family: var(--font-data); }
@media (max-width: 640px) { .editor { margin-left: 0; } }
</style>
