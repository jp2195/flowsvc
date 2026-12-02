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
const PAD = 190

/** Tall enough that the busiest column's nodes each get room for a label. */
const height = computed(() => {
  const perColumn = props.columns.map((_, c) => props.nodes.filter((n) => n.column === c).length)
  return Math.max(240, Math.max(0, ...perColumn) * 30)
})

const laid = computed(() => layoutSankey(props.nodes, props.links, { width: W, height: height.value, nodeWidth: NODE, gap: GAP, padX: PAD }))
const total = computed(() => props.total ?? props.links.reduce((s, l) => s + l.value, 0))

/** A band takes its source's color: the six busiest sources by rank, the rest neutral. */
const color = (rank: number) => (rank < 6 ? `var(--s${rank + 1})` : 'var(--s-other)')
const last = computed(() => props.columns.length - 1)
const HEAD = 28
/** Each column's bar position, as the layout places it. */
const columnX = (c: number) => PAD + (last.value > 0 ? (c * (W - 2 * PAD - NODE)) / last.value : (W - 2 * PAD - NODE) / 2)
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
        <rect :x="n.x" :y="n.y" :width="NODE" :height="Math.max(n.h, 1)" class="node" />
        <text
          :x="n.column === 0 ? n.x - 8 : n.x + NODE + 8"
          :y="n.y + n.h / 2"
          :text-anchor="n.column === 0 ? 'end' : 'start'"
          dominant-baseline="middle"
          class="label"
        >
          <tspan class="name">{{ n.label }}</tspan>
          <tspan class="value" dx="8">{{ formatValue(n.value) }}</tspan>
        </text>
      </g>
      </g>
    </svg>
  </div>
</template>

<style scoped>
.sankey { min-width: 640px; }
.head { font: 600 11px var(--font-ui); letter-spacing: .06em; text-transform: uppercase; fill: var(--muted); }
svg { width: 100%; height: auto; display: block; overflow: visible; }
.bands path { opacity: .45; transition: opacity .12s; }
.bands path:hover { opacity: .8; }
@media (prefers-reduced-motion: reduce) { .bands path { transition: none; } }
.node { fill: var(--ink-2); }
.label { font: 400 13px var(--font-data); fill: var(--ink); }
.value { fill: var(--muted); }
</style>
