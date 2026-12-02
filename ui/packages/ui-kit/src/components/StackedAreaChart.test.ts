import { mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import StackedAreaChart from './StackedAreaChart.vue'

const times = [0, 60_000, 120_000, 180_000, 240_000]
const series = [
  { label: 'AS64496', color: 'var(--s1)', values: [10, 20, 30, 20, 10] },
  { label: 'Other', color: 'var(--s-other)', values: [5, 5, 5, 5, 5] },
]

function chart() {
  return mount(StackedAreaChart, {
    props: { times, series, label: 'bits per second', formatValue: (v: number) => `${v}`, formatTime: (t: number) => `t${t / 60_000}` },
    attachTo: document.body,
  })
}

/** jsdom lays nothing out: give the plot a 1000px width to point at. */
async function pointAt(w: ReturnType<typeof chart>, fraction: number) {
  const plot = w.find('[data-plot]')
  plot.element.getBoundingClientRect = () => ({ left: 0, width: 1000, top: 0, height: 280, right: 1000, bottom: 280, x: 0, y: 0, toJSON: () => ({}) })
  await plot.trigger('pointermove', { clientX: fraction * 1000 })
}

describe('StackedAreaChart', () => {
  it('draws a band per series and labels the chart for a screen reader', () => {
    const w = chart()
    expect(w.findAll('path.band')).toHaveLength(2)
    expect(w.find('[data-plot]').attributes('aria-label')).toContain('bits per second')
  })

  it('scales to the tallest stack, on round ticks', () => {
    // The stack peaks at 35; ticks of 10 reach 40.
    expect(chart().findAll('.y span').map((s) => s.text())).toEqual(['40', '30', '20', '10', '0'])
  })

  it('labels five evenly spaced times, the ends included', () => {
    expect(chart().findAll('.x span').map((s) => s.text())).toEqual(['t0', 't1', 't2', 't3', 't4'])
  })

  it('reads out the point under the pointer: top of the stack first, then the total', async () => {
    const w = chart()
    await pointAt(w, 0.5)
    const readout = w.find('[data-readout]')
    expect(readout.find('.when').text()).toBe('t2')
    expect(readout.findAll('.row:not(.total) .name').map((n) => n.text())).toEqual(['Other', 'AS64496'])
    expect(readout.find('.total').text()).toContain('35')
    await w.find('[data-plot]').trigger('pointerleave')
    expect(w.find('[data-readout]').exists()).toBe(false)
  })

  it('keeps the readout on the side of the cursor with room for it', async () => {
    const w = chart()
    await pointAt(w, 1)
    expect(w.find('[data-readout]').attributes('style')).toContain('right:')
  })

  it('reads each point from the keyboard, and says it aloud', async () => {
    const w = chart()
    const plot = w.find('[data-plot]')
    await plot.trigger('focus')
    expect(w.find('[data-readout] .when').text()).toBe('t4')
    await plot.trigger('keydown', { key: 'ArrowLeft' })
    expect(w.find('[data-readout] .when').text()).toBe('t3')
    expect(w.find('[data-spoken]').text()).toBe('t3: Other 5, AS64496 20; total 25')
    await plot.trigger('keydown', { key: 'Home' })
    await plot.trigger('keydown', { key: 'ArrowLeft' })
    expect(w.find('[data-readout] .when').text()).toBe('t0')
    await plot.trigger('keydown', { key: 'End' })
    expect(w.find('[data-readout] .when').text()).toBe('t4')
    await plot.trigger('keydown', { key: 'Escape' })
    expect(w.find('[data-readout]').exists()).toBe(false)
    await plot.trigger('keydown', { key: 'ArrowLeft' })
    await plot.trigger('blur')
    expect(w.find('[data-readout]').exists()).toBe(false)
  })
})
