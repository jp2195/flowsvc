<script setup lang="ts">
import { computed, ref, toRef, watch } from 'vue'
import { DataTable, type Column } from '@jp2195/ui-kit'
import { useFlows, useRoutingLinks } from '../api/queries'
import OutLink from './OutLink.vue'
import type { Flow } from '../api/generated'
import {
  asLabel,
  bytes,
  endpoint,
  flowClock,
  flowTime,
  interfaces,
  protocol,
  samplingRate,
  spansDays,
  tcpFlags,
  type FlowsRequest,
} from '../lib/flows'

/**
 * Raw flow records for a range and filter, newest first, a page at a
 * time: Flow search's table and the Explorer's Matching flows tab. Pick a
 * flow's time to read every field it carries.
 */
const props = defineProps<{ req?: FlowsRequest }>()

const flows = useFlows(toRef(props, 'req'))
const links = useRoutingLinks()
type Row = Flow & Record<string, unknown>
const rows = computed(() => (flows.data.value?.pages ?? []).flatMap((p) => p.data) as Row[])

// The picked flow, by its place in the list: flows have no id, and the
// list only grows while the request stands.
const picked = ref<number>()
watch(() => JSON.stringify(props.req), () => (picked.value = undefined))
const flow = computed(() => (picked.value === undefined ? undefined : rows.value[picked.value]))
const rowAttrs = (r: Row): Record<string, string> => (flow.value === r ? { class: 'picked', 'data-picked': '' } : {})

const loadingMore = ref(false)
async function more() {
  loadingMore.value = true
  try {
    await flows.loadNextPage()
  } finally {
    loadingMore.value = false
  }
}

// The day leads each time only when the range covers more than one.
const withDay = computed(() => !!props.req && spansDays(props.req.time_range))
const columns = computed<Column<Row>[]>(() => [
  { id: 'ts', header: 'Received (UTC)', width: withDay.value ? '180px' : '128px', mono: true },
  { id: 'exporter_name', header: 'Exporter', width: '140px' },
  { id: 'src_addr', header: 'Source', mono: true },
  { id: 'dst_addr', header: 'Destination', mono: true },
  { id: 'proto', header: 'Protocol', width: '80px' },
  { id: 'bytes', header: 'Bytes', numeric: true, width: '88px' },
  { id: 'in_if', header: 'In → out', width: '88px', mono: true },
  { id: 'src_as', header: 'AS', width: '168px', mono: true },
])

const AS_FIELD = 'AS source, destination'

/** Every field of the picked flow, as label and value, in the order a reader traces a flow. */
const details = computed(() => {
  const f = flow.value
  if (!f) return []
  const or = (s: string) => s || '—'
  return [
    ['Received', `${flowTime(f.ts)} UTC`],
    ['Started, ended', `${flowTime(f.flow_start)} – ${flowTime(f.flow_end)} (exporter's clock)`],
    ['Exporter', f.exporter_name ? `${f.exporter_name} (${f.exporter_ip})` : f.exporter_ip],
    ['Exporter site', or(f.exporter_site)],
    ['Record', f.flow_type.replace('_', ' ').replace('netflow', 'NetFlow').replace('sflow', 'sFlow').replace('ipfix', 'IPFIX')],
    ['Source', endpoint(f.src_addr, f.src_port, f.proto)],
    ['Destination', endpoint(f.dst_addr, f.dst_port, f.proto)],
    ['Protocol', protocol(f)],
    ['TCP flags', or(tcpFlags(f.tcp_flags, f.proto))],
    ['Bytes, packets', `${bytes(f.bytes)} (${f.bytes.toLocaleString('en-US')}), ${f.packets.toLocaleString('en-US')} packets`],
    ['Sampling', samplingRate(f.sampling_rate)],
    ['Interfaces in, out', interfaces(f)],
    ['VLANs in, out', `${f.src_vlan || '—'} → ${f.dst_vlan || '—'}`],
    ['Next hop', f.next_hop === '::' ? '—' : f.next_hop],
    [AS_FIELD, `${asLabel(f.src_as) || '—'} → ${asLabel(f.dst_as) || '—'}`],
    ['Site source, destination', `${or(f.src_site)} → ${or(f.dst_site)}`],
    ['Role source, destination', `${or(f.src_role)} → ${or(f.dst_role)}`],
  ] as [string, string][]
})
</script>

<template>
  <div class="flows">
    <section v-if="flow" class="detail query-card" aria-label="The picked flow" data-flow-detail>
      <header>
        <h3>{{ endpoint(flow.src_addr, flow.src_port, flow.proto) }} → {{ endpoint(flow.dst_addr, flow.dst_port, flow.proto) }}</h3>
        <button type="button" class="btn small" data-close-detail @click="picked = undefined">Close</button>
      </header>
      <dl>
        <div v-for="[k, v] in details" :key="k" class="field">
          <dt>{{ k }}</dt>
          <dd v-if="k === AS_FIELD">
            <OutLink :href="links.as(flow.src_as)" :label="asLabel(flow.src_as) || '—'" /> →
            <OutLink :href="links.as(flow.dst_as)" :label="asLabel(flow.dst_as) || '—'" />
          </dd>
          <dd v-else>{{ v }}</dd>
        </div>
      </dl>
    </section>

    <DataTable
      :columns="columns"
      :rows="rows"
      :loading="flows.isPending.value && !!req"
      :error="flows.error.value ?? undefined"
      :partial="flows.hasNextPage.value"
      :row-attrs="rowAttrs"
      min-width="1030px"
      empty-hint="No flow in the range matched. A wider range or fewer conditions may find some."
      data-flows
    >
      <template #cell-ts="{ row }">
        <button
          type="button"
          class="pick"
          :aria-pressed="flow === row"
          :aria-label="`Show every field of the flow received ${flowTime(row.ts)}`"
          data-pick-flow
          @click="picked = flow === row ? undefined : rows.indexOf(row)"
        >
          {{ flowClock(row.ts, withDay) }}
        </button>
      </template>
      <template #cell-exporter_name="{ row }"><span :class="{ mono: !row.exporter_name }">{{ row.exporter_name || row.exporter_ip }}</span></template>
      <template #cell-src_addr="{ row }">{{ endpoint(row.src_addr, row.src_port, row.proto) }}</template>
      <template #cell-dst_addr="{ row }">{{ endpoint(row.dst_addr, row.dst_port, row.proto) }}</template>
      <template #cell-proto="{ row }">{{ protocol(row) }}</template>
      <template #cell-bytes="{ row }">{{ bytes(row.bytes) }}</template>
      <template #cell-in_if="{ row }">{{ interfaces(row) }}</template>
      <template #cell-src_as="{ row }">
        <OutLink :href="links.as(row.src_as)" :label="asLabel(row.src_as) || '—'" /> →
        <OutLink :href="links.as(row.dst_as)" :label="asLabel(row.dst_as) || '—'" />
      </template>
      <template v-if="rows.length" #footer>
        <span data-shown>{{ rows.length.toLocaleString('en-US') }} {{ rows.length === 1 ? 'flow' : 'flows' }}, newest first</span>
        <button v-if="flows.hasNextPage.value" type="button" class="btn small" :disabled="loadingMore" data-more @click="more">
          {{ loadingMore ? 'Loading…' : 'Load more' }}
        </button>
        <span v-else-if="rows.length" class="quiet">That is every flow that matched.</span>
      </template>
    </DataTable>
  </div>
</template>

<style scoped>
.flows { display: flex; flex-direction: column; gap: var(--space-3); min-width: 0; }
.detail { padding: 14px 16px; display: flex; flex-direction: column; gap: 10px; }
.detail header { display: flex; align-items: center; gap: var(--space-2); }
.detail h3 { margin: 0; flex: 1; min-width: 0; font: 500 var(--text-body) var(--font-data); color: var(--ink); overflow-wrap: anywhere; }
/* Fields flow into as many columns as fit, each a label over its value. */
dl { margin: 0; display: grid; grid-template-columns: repeat(auto-fill, minmax(260px, 1fr)); gap: 10px 24px; }
.field { display: flex; flex-direction: column; gap: 2px; min-width: 0; }
dt { color: var(--muted); font: 400 var(--text-sm) var(--font-ui); }
dd { margin: 0; min-width: 0; color: var(--ink); font: 400 var(--text-sm) var(--font-data); overflow-wrap: anywhere; }
.pick {
  border: 0; padding: 5px 0; margin: -5px 0; background: transparent; cursor: pointer;
  color: var(--link); font: inherit; text-align: left;
}
.pick:hover { text-decoration: underline; }
.pick[aria-pressed='true'] { color: var(--ink); }
.quiet { color: var(--muted); }
:deep(tr.picked td) { background: var(--info-tint); }
:deep(tr.picked td:first-child) { box-shadow: inset 3px 0 0 var(--link); }
</style>
