import { mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import SankeyChart from './SankeyChart.vue'

const props = {
  nodes: [
    { column: 0, label: 'AS64496' },
    { column: 0, label: 'AS64511' },
    { column: 1, label: 'ams1' },
  ],
  links: [
    { source: 0, target: 2, value: 30 },
    { source: 1, target: 2, value: 10 },
  ],
  columns: ['Source AS', 'Destination site'],
  formatValue: (v: number) => `${v} b/s`,
  label: 'bits per second from source AS to destination site',
}

describe('SankeyChart', () => {
  it('draws a band per link, a bar per node, and the columns named', () => {
    const w = mount(SankeyChart, { props })
    expect(w.findAll('[data-band]')).toHaveLength(2)
    expect(w.findAll('[data-node]')).toHaveLength(3)
    expect(w.findAll('[data-head]').map((h) => h.text())).toEqual(['Source AS', 'Destination site'])
    expect(w.find('svg').attributes('aria-label')).toBe(props.label)
  })

  it('names each band, its value and its share on hover', () => {
    const w = mount(SankeyChart, { props })
    expect(w.findAll('[data-band] title').map((t) => t.text())).toEqual(['AS64496 → ams1: 30 b/s (75.0%)', 'AS64511 → ams1: 10 b/s (25.0%)'])
  })

  it('takes shares of the whole when told it, paths not drawn included', () => {
    const w = mount(SankeyChart, { props: { ...props, total: 80 } })
    expect(w.find('[data-band] title').text()).toBe('AS64496 → ams1: 30 b/s (37.5%)')
  })

  it('colors bands by their source: the busiest first', () => {
    const w = mount(SankeyChart, { props })
    expect(w.findAll('[data-band]').map((b) => b.attributes('style'))).toEqual(['fill: var(--s1);', 'fill: var(--s2);'])
  })

  it('cuts a name too long for its room, and keeps the whole of it on hover', () => {
    const long = '2001:db8:1234:5678:9abc:def0:1234:5678'
    const w = mount(SankeyChart, { props: { ...props, nodes: [...props.nodes.slice(0, 2), { column: 1, label: long }] } })
    const node = w.findAll('[data-node]')[2]
    expect(node.find('.name').text()).toMatch(/^2001:db8:1234.*…$/)
    expect(node.find('.value').text()).toBe('40 b/s')
    expect(node.find('title').text()).toBe(`${long}: 40 b/s`)
  })

  it('labels a node with the traffic through it', () => {
    const w = mount(SankeyChart, { props })
    expect(w.findAll('[data-node] text').map((t) => t.text())).toEqual(['AS6449630 b/s', 'AS6451110 b/s', 'ams140 b/s'])
  })
})
