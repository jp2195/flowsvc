<script setup lang="ts">
import { computed, ref } from 'vue'
import { ticks } from '../lib/ticks'

/** One stacked series: its label, its color token, a value per time. */
export interface ChartSeries {
  label: string
  /** A color from tokens.css, such as `var(--s1)`. */
  color: string
  values: number[]
}

const props = withDefaults(
  defineProps<{
    /** Each point's time, in milliseconds since the epoch, ascending. */
    times: number[]
    /** Bottom first: the largest series sits on the axis, the remainder on top. */
    series: ChartSeries[]
    formatValue: (v: number) => string
    formatTime: (t: number) => string
    /** What the chart shows, for a screen reader; the table beside it holds the numbers. */
    label: string
    height?: number
  }>(),
  { height: 280 },
)

const W = 1000

/** The stack's height at each point, which sets the scale. */
const totals = computed(() => props.times.map((_, i) => props.series.reduce((s, x) => s + (x.values[i] ?? 0), 0)))
const scale = computed(() => ticks(Math.max(0, ...totals.value)))
const ymax = computed(() => scale.value[scale.value.length - 1] || 1)

const x = (i: number) => (props.times.length > 1 ? (i / (props.times.length - 1)) * W : W / 2)
const y = (v: number) => props.height - (v / ymax.value) * props.height

/** Each series as a closed band from the stack below it to its own top. */
const areas = computed(() => {
  const n = props.times.length
  const under = new Array<number>(n).fill(0)
  return props.series.map((s) => {
    const bottom: string[] = []
    const top: string[] = []
    for (let i = 0; i < n; i++) {
      bottom.push(`${x(i).toFixed(1)},${y(under[i]).toFixed(1)}`)
      under[i] += s.values[i] ?? 0
      top.push(`${x(i).toFixed(1)},${y(under[i]).toFixed(1)}`)
    }
    return { d: `M${top.join('L')}L${bottom.reverse().join('L')}Z`, color: s.color, label: s.label }
  })
})

/** Five time labels, evenly spaced by index, the ends included. */
const timeLabels = computed(() => {
  const n = props.times.length
  if (n === 0) return []
  const picks = n < 5 ? [...Array(n).keys()] : [0, 1, 2, 3, 4].map((k) => Math.round((k * (n - 1)) / 4))
  return picks.map((i) => props.formatTime(props.times[i]))
})

/** The point under the pointer, or null. */
const at = ref<number | null>(null)
function hover(e: PointerEvent) {
  const box = (e.currentTarget as HTMLElement).getBoundingClientRect()
  const n = props.times.length
  if (n === 0 || box.width === 0) return
  const f = Math.min(1, Math.max(0, (e.clientX - box.left) / box.width))
  at.value = Math.round(f * (n - 1))
}

/**
 * The same readout from the keyboard: focus the plot, then the arrows step
 * a point (with Shift, a tenth of the range), Home and End jump to the
 * ends, and Escape puts it away.
 */
function focusIn() {
  if (at.value === null && props.times.length) at.value = props.times.length - 1
}
function key(e: KeyboardEvent) {
  const n = props.times.length
  if (n === 0) return
  const step = e.shiftKey ? Math.max(1, Math.round(n / 10)) : 1
  const from = at.value ?? n - 1
  const next =
    e.key === 'ArrowLeft' ? from - step
    : e.key === 'ArrowRight' ? from + step
    : e.key === 'Home' ? 0
    : e.key === 'End' ? n - 1
    : undefined
  if (e.key === 'Escape') {
    at.value = null
    return
  }
  if (next === undefined) return
  e.preventDefault()
  at.value = Math.min(n - 1, Math.max(0, next))
}

/** The readout at the pointer: top of the stack first, as the eye reads it. */
const readout = computed(() => {
  const i = at.value
  if (i === null) return null
  const rows = props.series.map((s) => ({ label: s.label, color: s.color, value: s.values[i] ?? 0 })).reverse()
  return { time: props.formatTime(props.times[i]), rows, total: totals.value[i], left: (100 * x(i)) / W }
})

/** The readout as one sentence, for a screen reader following the keys. */
const spoken = computed(() => {
  const r = readout.value
  if (!r) return ''
  return `${r.time}: ${r.rows.map((x) => `${x.label} ${props.formatValue(x.value)}`).join(', ')}; total ${props.formatValue(r.total)}`
})
</script>

<template>
  <div class="chart">
    <div class="y mono" :style="{ height: `${height}px` }" aria-hidden="true">
      <span v-for="t in [...scale].reverse()" :key="t">{{ formatValue(t) }}</span>
    </div>
    <div class="plot-col">
      <div
        class="plot"
        :style="{ height: `${height}px` }"
        data-plot
        tabindex="0"
        role="group"
        :aria-label="`${label}. Arrow keys read each point.`"
        @pointermove="hover"
        @pointerleave="at = null"
        @keydown="key"
        @focus="focusIn"
        @blur="at = null"
      >
        <svg :viewBox="`0 0 ${W} ${height}`" preserveAspectRatio="none" aria-hidden="true">
          <line
            v-for="t in scale"
            :key="t"
            :x1="0"
            :x2="W"
            :y1="y(t)"
            :y2="y(t)"
            class="grid"
            vector-effect="non-scaling-stroke"
          />
          <path v-for="(a, i) in areas" :key="i" :d="a.d" :style="{ fill: a.color }" class="band" vector-effect="non-scaling-stroke" />
          <line
            v-if="readout"
            :x1="(readout.left / 100) * W"
            :x2="(readout.left / 100) * W"
            :y1="0"
            :y2="height"
            class="cursor"
            vector-effect="non-scaling-stroke"
          />
        </svg>
        <!-- The readout sits on the side of the cursor with room for it. -->
        <div
          v-if="readout"
          class="readout"
          data-readout
          :style="readout.left > 60 ? { right: `calc(${100 - readout.left}% + 12px)` } : { left: `calc(${readout.left}% + 12px)` }"
        >
          <span class="mono when">{{ readout.time }}</span>
          <span v-for="(r, i) in readout.rows" :key="i" class="row">
            <span class="swatch" :style="{ background: r.color }"></span>
            <span class="mono name">{{ r.label }}</span>
            <span class="mono">{{ formatValue(r.value) }}</span>
          </span>
          <span class="row total"><span class="name">Total</span><span class="mono">{{ formatValue(readout.total) }}</span></span>
        </div>
        <span class="sr" aria-live="polite" data-spoken>{{ spoken }}</span>
      </div>
      <div class="x mono" aria-hidden="true">
        <span v-for="(t, i) in timeLabels" :key="i">{{ t }}</span>
      </div>
    </div>
  </div>
</template>

<style scoped>
.chart { display: flex; gap: var(--space-2); min-width: 0; }
.mono { font-family: var(--font-data); font-variant-numeric: tabular-nums; }
.y {
  width: 76px; flex: none; display: flex; flex-direction: column; justify-content: space-between; align-items: flex-end;
  font-size: var(--text-sm); color: var(--muted); line-height: 1; white-space: nowrap;
}
.plot-col { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 6px; }
.plot { position: relative; touch-action: pan-y; border-radius: var(--radius-sm); }
.plot:focus-visible { outline: 2px solid var(--link); outline-offset: 4px; }
.sr { position: absolute; width: 1px; height: 1px; overflow: hidden; clip-path: inset(50%); white-space: nowrap; }
svg { position: absolute; inset: 0; width: 100%; height: 100%; display: block; }
.grid { stroke: var(--divider); stroke-width: 1; }
.band { stroke: var(--surface); stroke-width: .6; }
.cursor { stroke: var(--ink); stroke-width: 1; stroke-dasharray: 3 3; }
.x { display: flex; justify-content: space-between; font-size: var(--text-sm); color: var(--muted); }
.readout {
  position: absolute; top: 10px; z-index: 1; min-width: 220px; max-width: 80%;
  display: flex; flex-direction: column; gap: 4px; padding: 10px 12px;
  background: var(--surface); border: 1px solid var(--line); border-radius: var(--radius-lg);
  box-shadow: var(--shadow-pop); font: 400 var(--text-sm) var(--font-ui); color: var(--ink);
  pointer-events: none;
}
.when { font-weight: 500; }
.row { display: flex; align-items: center; gap: 8px; }
.name { flex: 1; min-width: 0; color: var(--ink-2); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.swatch { width: 8px; height: 8px; border-radius: 2px; flex: none; }
.total { border-top: 1px solid var(--divider); padding-top: 4px; margin-top: 2px; }
.total .mono { font-weight: 500; }
</style>
