import { describe, expect, it } from 'vitest'
import { layoutSankey } from './sankey'

const o = { width: 1000, height: 100, nodeWidth: 10, gap: 10, padX: 100 }
// Two sources, two targets: a→x 30, a→y 10, b→y 20.
const nodes = [
  { column: 0, label: 'a' },
  { column: 0, label: 'b' },
  { column: 1, label: 'x' },
  { column: 1, label: 'y' },
]
const links = [
  { source: 0, target: 2, value: 30 },
  { source: 0, target: 3, value: 10 },
  { source: 1, target: 3, value: 20 },
]

describe('layoutSankey', () => {
  const { nodes: n, links: l } = layoutSankey(nodes, links, o)

  it('sizes each node by the traffic through it, on one scale for every column', () => {
    // 60 in each column over 100 - 10 of gap: 1.5 per unit.
    expect(n.map((x) => x.value)).toEqual([40, 20, 30, 30])
    expect(n.map((x) => x.h)).toEqual([60, 30, 45, 45])
  })

  it('stacks each column largest first, with the gap between', () => {
    // Both columns fill the height exactly (60 + 30 + 10), so start at 0.
    expect([n[0].y, n[1].y]).toEqual([0, 70])
    expect(n[0].rank).toBe(0)
    expect(n[1].rank).toBe(1)
  })

  it('puts the outer columns inside the label room', () => {
    expect(n[0].x).toBe(100)
    expect(n[2].x).toBe(890)
  })

  it('makes a band as thick as its traffic at both ends', () => {
    expect(l.map((x) => x.w)).toEqual([45, 15, 30])
  })

  it('orders bands leaving a node by where they arrive, so they cross least', () => {
    // a's bands: to x (top) first, then to y.
    expect(l[0].d.startsWith('M110,0C')).toBe(true)
    expect(l[1].d.startsWith('M110,45C')).toBe(true)
  })

  it('centers a column with room to spare', () => {
    // One source split two ways: the right column needs a gap the left one
    // does not, so the left node sits half a gap down.
    const one = layoutSankey(
      [{ column: 0, label: 'a' }, { column: 1, label: 'x' }, { column: 1, label: 'y' }],
      [{ source: 0, target: 1, value: 10 }, { source: 0, target: 2, value: 10 }],
      o,
    )
    expect(one.nodes[0].y).toBe(5)
    expect(one.nodes[1].y).toBe(0)
  })

  it('has nothing to scale when nothing was sent', () => {
    const empty = layoutSankey([{ column: 0, label: 'a' }, { column: 1, label: 'x' }], [{ source: 0, target: 1, value: 0 }], o)
    expect(empty.nodes.every((x) => x.h === 0)).toBe(true)
  })
})

it('gives every node room for its label, and keeps the column inside the chart', () => {
  const many = [{ column: 0, label: 'a' }, ...[...Array(5).keys()].map((i) => ({ column: 1, label: `t${i}` }))]
  const values = [1000, 1, 1, 1, 1]
  const { nodes: n } = layoutSankey(many, values.map((value, i) => ({ source: 0, target: i + 1, value })), { ...o, height: 200, pitch: 24 })
  const mid = n.slice(1).map((x) => x.y + x.h / 2)
  for (let i = 1; i < mid.length; i++) expect(mid[i] - mid[i - 1]).toBeGreaterThanOrEqual(23.99)
  expect(Math.min(...n.map((x) => x.y))).toBeGreaterThanOrEqual(-0.01)
  expect(Math.max(...n.map((x) => x.y + x.h))).toBeLessThanOrEqual(200.01)
})
