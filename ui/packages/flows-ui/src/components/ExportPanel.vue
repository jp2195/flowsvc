<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import { useQueryCache } from '@pinia/colada'
import { requestExport, useExport, useExports } from '../api/queries'
import type { Export } from '../api/generated'
import { EXPORT_STATES, bytes, settled, type FlowsRequest } from '../lib/flows'
import { utcRange } from '../lib/format'

/**
 * Write every flow the table pages through to one file in the
 * deployment's object storage, and follow it until it is written. The
 * file is not served from here: its key says where it is.
 */
const props = defineProps<{ req: FlowsRequest }>()

const format = ref<Export['format']>('parquet')
const id = ref<string>()
const starting = ref(false)
const problem = ref('')

const current = useExport(id)
const recent = useExports()
const cache = useQueryCache()

async function start() {
  starting.value = true
  problem.value = ''
  try {
    const e = await requestExport({ time_range: props.req.time_range, filter: props.req.filter, format: format.value })
    id.value = e.id
    void cache.invalidateQueries({ key: ['flows', 'exports'] })
  } catch (err) {
    problem.value = err instanceof Error ? err.message : String(err)
  } finally {
    starting.value = false
  }
}

// Ask again every two seconds until it has finished, one way or the other.
let timer: ReturnType<typeof setInterval> | undefined
const exp = computed(() => current.data.value)
watch(
  exp,
  (e) => {
    clearInterval(timer)
    timer = undefined
    if (!e) return
    if (settled(e)) {
      void cache.invalidateQueries({ key: ['flows', 'exports'] })
      return
    }
    timer = setInterval(() => void current.refetch(), 2000)
  },
  { immediate: true },
)
onUnmounted(() => clearInterval(timer))

// A copy of the key, the one thing a reader takes away.
const copied = ref('')
async function copy(key: string) {
  try {
    await navigator.clipboard.writeText(key)
    copied.value = key
    setTimeout(() => (copied.value = ''), 2000)
  } catch {
    copied.value = ''
  }
}

const others = computed(() => (recent.data.value ?? []).filter((e) => e.id !== id.value).slice(0, 5))
</script>

<template>
  <section class="export query-card" aria-label="Export" data-export>
    <div class="line">
      <span class="qlabel">Export</span>
      <span class="what">These flows, oldest first, to one file in export storage, as</span>
      <select v-model="format" aria-label="File format" data-format>
        <option value="parquet">Parquet</option>
        <option value="csv">CSV</option>
      </select>
      <button type="button" class="btn small primary" :disabled="starting" data-start-export @click="start">
        {{ starting ? 'Starting…' : 'Start export' }}
      </button>
    </div>
    <p v-if="problem" class="problem" role="alert" data-export-problem>{{ problem }}</p>

    <div v-if="exp" class="current" data-export-current role="status">
      <span class="state" :class="EXPORT_STATES[exp.state].tone" data-export-state>{{ EXPORT_STATES[exp.state].label }}</span>
      <template v-if="exp.state === 'done'">
        <span>{{ (exp.rows ?? 0).toLocaleString('en-US') }} flows, {{ bytes(exp.bytes ?? 0) }}, at</span>
        <code class="key" data-export-key>{{ exp.object_key }}</code>
        <button type="button" class="btn small" @click="copy(exp.object_key ?? '')">{{ copied === exp.object_key ? 'Copied' : 'Copy key' }}</button>
      </template>
      <span v-else-if="exp.state === 'failed'" class="why">{{ exp.error }}</span>
      <span v-else class="why">{{ exp.state === 'queued' ? 'Waiting for a turn.' : 'Writing the file.' }} This updates as it goes.</span>
    </div>

    <details v-if="others.length" class="recent" data-recent-exports>
      <summary>Recent exports ({{ others.length }})</summary>
      <ul>
        <li v-for="e in others" :key="e.id">
          <span class="state" :class="EXPORT_STATES[e.state].tone">{{ EXPORT_STATES[e.state].label }}</span>
          <span>{{ e.format === 'csv' ? 'CSV' : 'Parquet' }}, {{ utcRange(e.time_range.from, e.time_range.to) }}, by {{ e.created_by }}</span>
          <code v-if="e.object_key" class="key">{{ e.object_key }}</code>
          <span v-else-if="e.error" class="why">{{ e.error }}</span>
        </li>
      </ul>
    </details>
  </section>
</template>

<style scoped>
.export { padding: 12px 16px; display: flex; flex-direction: column; gap: 10px; }
.line { display: flex; flex-wrap: wrap; align-items: center; gap: var(--space-2); }
.qlabel {
  width: 72px; flex: none; color: var(--muted);
  font: 600 var(--text-label) var(--font-ui); letter-spacing: .06em; text-transform: uppercase;
}
.what, .why { color: var(--muted); font: 400 var(--text-sm) var(--font-ui); }
select { min-height: 32px; }
.problem { margin: 0; color: var(--bad-2); font: 400 var(--text-sm) var(--font-ui); }
.current, .recent li { display: flex; flex-wrap: wrap; align-items: center; gap: 6px 10px; font: 400 var(--text-sm) var(--font-ui); color: var(--ink-2); }
.state { padding: 1px 9px; border-radius: 999px; font-weight: 500; }
.state.good { background: var(--good-tint); color: var(--good); }
.state.bad { background: var(--bad-tint); color: var(--bad-2); }
.state.info { background: var(--info-tint); color: var(--info); }
.key { font: 400 var(--text-sm) var(--font-data); color: var(--ink); overflow-wrap: anywhere; }
.recent summary { cursor: pointer; color: var(--link); font: 400 var(--text-sm) var(--font-ui); }
.recent ul { margin: 8px 0 0; padding: 0; list-style: none; display: flex; flex-direction: column; gap: 6px; }
@media (max-width: 640px) { .qlabel { width: 100%; } }
</style>
