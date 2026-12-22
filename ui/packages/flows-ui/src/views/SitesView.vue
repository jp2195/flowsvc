<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { Notice, ScreenHeader, WindowPicker, vScrollable } from '@jp2195/ui-kit'
import { useCatalog, useTopN } from '../api/queries'
import type { Filter, Metric } from '../api/generated'
import { METRICS, WINDOWS, decode, encode, rangeOf, emptyText, type ExplorerQuery, type Window } from '../lib/explorer'
import { formatValue, utcRange } from '../lib/format'
import { missing } from '../lib/complete'
import { OTHER_SITES, cellKey, drillable, matrixOf, pairFilter, pickedOf, shade, siteLabel, siteRequest, tintPercent } from '../lib/sites'
import FilterLine from '../components/FilterLine.vue'
import SaveView from '../components/SaveView.vue'

/**
 * Traffic between NetBox sites: sources down the side, destinations
 * across, each cell what one site sent another over the range. A cell
 * opens what that pair sent, over time or flow by flow. The URL carries
 * the Explorer's `q` (range, measure, filter) and the picked cell as
 * `src` and `dst`, so a view of it is a link.
 */
const route = useRoute()
const router = useRouter()

const decoded = computed(() => decode(typeof route.query.q === 'string' ? route.query.q : undefined))
const query = computed(() => decoded.value.query)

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
const metric = computed({ get: () => query.value.metric, set: (m: string) => update({ ...query.value, metric: m as Metric }) })

const catalog = useCatalog()
const req = computed(() => siteRequest(query.value, now.value))
const answer = useTopN(req)
const gap = computed(() => (answer.data.value ? missing(answer.data.value.meta, now.value) : undefined))

const matrix = computed(() => (answer.data.value ? matrixOf(answer.data.value) : undefined))
const fmt = (v: number) => formatValue(v, query.value.metric)
const known = computed(() => matrix.value?.sources.some((s) => s !== '' && s !== OTHER_SITES) || matrix.value?.dests.some((s) => s !== '' && s !== OTHER_SITES))
const value = (src: string, dst: string) => matrix.value?.cells.get(cellKey(src, dst))
const tint = (src: string, dst: string) => {
  const f = shade(value(src, dst), matrix.value?.scale ?? 0)
  return f ? { background: `color-mix(in srgb, var(--s1) ${tintPercent(f)}%, transparent)` } : {}
}
const label = (src: string, dst: string) => {
  const v = value(src, dst)
  return `${siteLabel(src)} to ${siteLabel(dst)}: ${v ? fmt(v) : 'nothing'}`
}

// The picked cell: in the URL, so a drilled-into pair is a link too.
const picked = computed(() => pickedOf(route.query))
const isPicked = (src: string, dst: string) => picked.value?.src === src && picked.value?.dst === dst
function pick(src: string, dst: string) {
  if (!drillable(src, dst)) return
  const next = isPicked(src, dst) ? { src: undefined, dst: undefined } : { src, dst }
  void router.replace({ query: { ...route.query, ...next } })
}
const close = () => router.replace({ query: { ...route.query, src: undefined, dst: undefined } })

const detail = computed(() => {
  const p = picked.value
  if (!p || !matrix.value) return undefined
  const v = value(p.src, p.dst) ?? 0
  const back = p.src === p.dst ? undefined : (value(p.dst, p.src) ?? 0)
  const drill: ExplorerQuery = { ...query.value, dimensions: [], filter: pairFilter(query.value.filter, p.src, p.dst) }
  delete drill.granularity
  const q = encode(drill)
  return {
    ...p,
    value: v,
    share: matrix.value.total ? v / matrix.value.total : 0,
    back,
    over: { name: 'flows-explore', query: { q, view: 'time' } },
    flows: { name: 'flows-search', query: { q } },
  }
})
const pct = (f: number) => `${(100 * f).toFixed(1)}%`
</script>

<template>
  <div class="page">
    <ScreenHeader :eyebrow="['Flows', utcRange(range.from, range.to)]" title="Site to site">
      <template #lede>Traffic between NetBox sites, sources down the side and destinations across. Pick a cell to see what one pair sent.</template>
      <template #actions>
        <WindowPicker v-model="windowModel" :windows="WINDOWS" label="Time range" data-range />
        <button v-if="query.time_range" type="button" class="btn" aria-pressed="true" title="A range from a link. Pick a window to leave it." data-pinned>
          Pinned range
        </button>
        <button type="button" class="btn" data-refresh title="Ask again, up to now" @click="now = new Date()">Refresh</button>
        <SaveView />
      </template>
    </ScreenHeader>

    <Notice v-if="decoded.problem" tone="warn" data-link-problem>{{ decoded.problem }}</Notice>
    <Notice v-if="gap" tone="warn" data-missing>{{ gap }}</Notice>

    <section class="query-card qb" aria-label="Query">
      <div class="line">
        <span class="qlabel">Measure</span>
        <WindowPicker v-model="metric" :windows="METRICS" label="Measure" data-metric />
      </div>
      <FilterLine :filter="query.filter" :catalog="catalog.data.value" @update="setFilter" />
    </section>

    <Notice v-if="answer.error.value" tone="bad" data-problem>{{ answer.error.value.message }}</Notice>
    <p v-else-if="!matrix" class="muted" data-loading>Counting traffic between sites…</p>
    <template v-else>
      <Notice v-if="!matrix.sources.length" tone="info" data-empty>{{ emptyText(!!query.filter) }}</Notice>
      <Notice v-else-if="!known" tone="info" data-no-sites>
        No flow in this range came from or went to a known site. Sites come from the prefixes in flow-api's reference data, loaded from NetBox or
        set by hand; an address no prefix covers counts as No site.
      </Notice>

      <section v-if="matrix.sources.length" class="query-card grid" aria-label="Traffic between sites">
        <div v-scrollable class="scroll">
          <table class="matrix" data-matrix>
            <thead>
              <tr>
                <th class="corner" scope="col"><span>From</span> <span class="arrow">↓</span> <span>To</span> <span class="arrow">→</span></th>
                <th v-for="d in matrix.dests" :key="d" scope="col" class="site" :class="{ none: d === '' || d === OTHER_SITES }" data-dest>{{ siteLabel(d) }}</th>
                <th scope="col" class="sum">All</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="s in matrix.sources" :key="s">
                <th scope="row" class="site" :class="{ none: s === '' || s === OTHER_SITES }" data-source>{{ siteLabel(s) }}</th>
                <td v-for="d in matrix.dests" :key="d" :class="{ same: s === d && s !== '' && s !== OTHER_SITES }">
                  <button
                    v-if="drillable(s, d) && value(s, d)"
                    type="button"
                    class="cell"
                    :class="{ picked: isPicked(s, d) }"
                    :style="tint(s, d)"
                    :aria-label="label(s, d)"
                    :aria-pressed="isPicked(s, d)"
                    :data-cell="`${s}>${d}`"
                    @click="pick(s, d)"
                  >
                    {{ fmt(value(s, d)!) }}
                  </button>
                  <span v-else-if="value(s, d)" class="cell" :style="tint(s, d)" :aria-label="label(s, d)" :data-cell="`${s}>${d}`">{{ fmt(value(s, d)!) }}</span>
                  <span v-else class="cell empty" :aria-label="label(s, d)">·</span>
                </td>
                <td class="sum" data-row-total>{{ fmt(matrix.rowTotals.get(s) ?? 0) }}</td>
              </tr>
            </tbody>
            <tfoot>
              <tr>
                <th scope="row" class="sum">All</th>
                <td v-for="d in matrix.dests" :key="d" class="sum" data-col-total>{{ fmt(matrix.colTotals.get(d) ?? 0) }}</td>
                <td class="sum grand" data-total>{{ fmt(matrix.total) }}</td>
              </tr>
            </tfoot>
          </table>
        </div>
        <p class="foot" data-matrix-note>
          The darkest shade is {{ fmt(matrix.scale) }}, the busiest pair{{ known ? ' of two known sites' : '' }}<template v-if="known">; traffic with
          no site can be more, and has the same shade</template>.
          <template v-if="matrix.folded.sources || matrix.folded.dests">
            The quietest {{ matrix.folded.sources || matrix.folded.dests }} sites are summed as Other sites; filter on a site to see it on its own.
          </template>
          <template v-if="matrix.unlisted"> {{ fmt(matrix.unlisted) }} more went between pairs past the busiest 1,000 and is only in All.</template>
        </p>
      </section>

      <section v-if="detail" class="query-card detail" aria-label="The picked pair" data-pair-detail>
        <header>
          <h3><span class="mono">{{ siteLabel(detail.src) }}</span> → <span class="mono">{{ siteLabel(detail.dst) }}</span></h3>
          <button type="button" class="btn small" data-close-pair @click="close">Close</button>
        </header>
        <dl>
          <div><dt>Sent</dt><dd class="mono" data-pair-value>{{ fmt(detail.value) }}</dd></div>
          <div><dt>Share of all traffic</dt><dd class="mono">{{ pct(detail.share) }}</dd></div>
          <div v-if="detail.back !== undefined">
            <dt>The other way</dt><dd class="mono" data-pair-back>{{ detail.back ? fmt(detail.back) : 'nothing' }}</dd>
          </div>
          <div v-else><dt>Within</dt><dd>traffic that stayed inside the site</dd></div>
        </dl>
        <div class="actions">
          <RouterLink :to="detail.over" class="btn" data-pair-over-time>Chart over time</RouterLink>
          <RouterLink :to="detail.flows" class="btn" data-pair-flows>See the flows</RouterLink>
        </div>
      </section>
    </template>
  </div>
</template>

<style scoped>
.page { padding: var(--page-y) var(--page-x); display: flex; flex-direction: column; gap: var(--space-4); min-width: 0; }
.qb { padding: 14px 16px; display: flex; flex-direction: column; gap: 10px; }
.line { display: flex; flex-wrap: wrap; align-items: center; gap: var(--space-2); }
.qlabel {
  width: 72px; flex: none; color: var(--muted);
  font: 600 var(--text-label) var(--font-ui); letter-spacing: .06em; text-transform: uppercase;
}
@media (max-width: 640px) { .qlabel { width: 100%; } }
.muted { color: var(--muted); }
.grid { padding: 0; min-width: 0; }
.scroll { overflow-x: auto; }
.matrix { border-collapse: separate; border-spacing: 2px; font-family: var(--font-data); font-size: var(--text-data); margin: 8px; }
.matrix th { font-weight: 500; color: var(--ink-2); white-space: nowrap; }
.matrix thead th.site { text-align: center; padding: 4px 6px; max-width: 96px; overflow: hidden; text-overflow: ellipsis; }
.matrix tbody th.site, .matrix tfoot th { text-align: right; padding: 0 10px 0 4px; }
.matrix tbody th, .matrix tfoot th, .corner { position: sticky; left: 0; z-index: 1; background: var(--surface); }
.site.none { color: var(--muted); font-style: italic; }
.corner { font-family: var(--font-ui); font-size: var(--text-label); color: var(--muted); text-transform: uppercase; letter-spacing: 0.06em; text-align: left; padding-right: 10px; }
.arrow { color: var(--faint); }
td { padding: 0; }
.cell {
  display: block; width: 100%; min-width: 76px; height: 34px; padding: 0 6px; border: 0; border-radius: var(--radius-sm);
  font: inherit; color: var(--ink); text-align: right; line-height: 34px; background: var(--surface-2); white-space: nowrap;
}
button.cell { cursor: pointer; }
button.cell:hover { outline: 1px solid var(--line-2); }
button.cell:focus-visible { outline: 2px solid var(--focus); outline-offset: 1px; }
button.cell.picked { outline: 2px solid var(--info); outline-offset: 0; }
.cell.empty { color: var(--faint); text-align: center; }
td.same .cell { box-shadow: inset 0 0 0 1px var(--line-2); }
.sum { color: var(--muted); text-align: right; padding: 0 8px; white-space: nowrap; }
.sum.grand { color: var(--ink); font-weight: 600; }
.foot { margin: 0; padding: 10px 14px 12px; border-top: 1px solid var(--line-faint); color: var(--muted); font-size: var(--text-sm); }
.detail { padding: 14px 16px; display: flex; flex-direction: column; gap: 12px; }
.detail header { display: flex; align-items: center; justify-content: space-between; gap: 10px; }
.detail h3 { margin: 0; font-size: var(--text-title); font-weight: 600; }
.detail dl { margin: 0; display: grid; grid-template-columns: repeat(auto-fill, minmax(200px, 1fr)); gap: 10px 20px; }
.detail dt { font-size: var(--text-label); color: var(--muted); text-transform: uppercase; letter-spacing: 0.06em; }
.detail dd { margin: 2px 0 0; }
.actions { display: flex; gap: 8px; flex-wrap: wrap; }
.mono { font-family: var(--font-data); }
</style>
