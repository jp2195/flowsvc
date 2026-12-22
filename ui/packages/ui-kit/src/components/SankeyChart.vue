<script setup lang="ts">
import { computed } from 'vue'
import { layoutSankey, type SankeyLinkIn, type SankeyNodeIn } from '../lib/sankey'

const props = defineProps<{
  nodes: SankeyNodeIn[]
  links: SankeyLinkIn[]
  /** Each column's name, left to right, shown above it. */
  columns: string[]
  formatValue: (v: number) => string
  /** What the chart shows, for a screen reader; the table beside it holds the numbers. */
  label: string
  /**
   * What a band's share is a share of: everything, the paths not drawn
   * included, when the caller knows it; else the drawn paths.
   */
  total?: number
}>()

const W = 1000
const NODE = 12
const GAP = 8
const PAD = 240
/** The label's advance per character, in the 13px data face. */
const CHAR = 7.85
/** A label line, so that two never overlap however small their nodes. */
const PITCH = 24

/** Tall enough that the busiest column's nodes each get room for a label. */
const height = computed(() => {
  const perColumn = props.columns.map((_, c) => props.nodes.filter((n) => n.column === c).length)
  return Math.max(240, Math.max(0, ...perColumn) * 34)
})

const laid = computed(() => layoutSankey(props.nodes, props.links, { width: W, height: height.value, nodeWidth: NODE, gap: GAP, padX: PAD, pitch: PITCH }))
const total = computed(() => props.total ?? props.links.reduce((s, l) => s + l.value, 0))

/** A band takes its source's color: the eight busiest sources by rank, the rest neutral. */
const color = (rank: number) => (rank < 8 ? `var(--s${rank + 1})` : 'var(--s-other)')
const last = computed(() => props.columns.length - 1)
const HEAD = 28
/** Each column's bar position, as the layout places it. */
const columnX = (c: number) => PAD + (last.value > 0 ? (c * (W - 2 * PAD - NODE)) / last.value : (W - 2 * PAD - NODE) / 2)
/** A name cut to the room beside its bar, its value kept whole. */
function fit(label: string, value: string): string {
  const room = Math.floor((PAD - 16) / CHAR) - value.length - 1
  return label.length <= room ? label : `${label.slice(0, Math.max(1, room - 1))}…`
}
const pct = (v: number) => (total.value ? `${((100 * v) / total.value).toFixed(1)}%` : '0%')
</script>

<template>
  <div class="sankey">
    <svg :viewBox="`0 0 ${W} ${height + HEAD}`" role="img" :aria-label="label">
      <text
        v-for="(c, i) in columns"
        :key="`h${i}`"
        :x="i === 0 ? columnX(i) + NODE : i === last ? columnX(i) : columnX(i) + NODE / 2"
        :y="12"
        :text-anchor="i === 0 ? 'end' : i === last ? 'start' : 'middle'"
        class="head"
        data-head
      >{{ c }}</text>
      <g :transform="`translate(0 ${HEAD})`">
      <g class="bands">
        <path
          v-for="(l, i) in laid.links"
          :key="i"
          :d="l.d"
          :style="{ fill: color(laid.nodes[l.source].rank) }"
          data-band
        >
          <title>{{ laid.nodes[l.source].label }} → {{ laid.nodes[l.target].label }}: {{ formatValue(l.value) }} ({{ pct(l.value) }})</title>
        </path>
      </g>
      <g v-for="(n, i) in laid.nodes" :key="i" data-node>
        <title>{{ n.label }}: {{ formatValue(n.value) }}</title>
        <rect :x="n.x" :y="n.y" :width="NODE" :height="Math.max(n.h, 1)" class="node" />
        <text
          :x="n.column === 0 ? n.x - 8 : n.x + NODE + 8"
          :y="n.y + n.h / 2"
          :text-anchor="n.column === 0 ? 'end' : 'start'"
          dominant-baseline="middle"
          class="label"
        >
          <tspan class="name">{{ fit(n.label, formatValue(n.value)) }}</tspan>
          <tspan class="value" dx="8">{{ formatValue(n.value) }}</tspan>
        </text>
      </g>
      </g>
    </svg>
  </div>
</template>

<style scoped>
/* Narrower than this its text is too small to read; the box around it scrolls. */
.sankey { min-width: 860px; }
.head { font: 600 11px var(--font-ui); letter-spacing: .06em; text-transform: uppercase; fill: var(--muted); }
svg { width: 100%; height: auto; display: block; overflow: visible; }
.bands path { opacity: .45; transition: opacity .12s; }
.bands path:hover { opacity: .8; }
@media (prefers-reduced-motion: reduce) { .bands path { transition: none; } }
.node { fill: var(--ink-2); }
.label { font: 400 13px var(--font-data); fill: var(--ink); }
.value { fill: var(--muted); }
</style>
