import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, expect, it } from 'vitest'
import type { TopNResponse } from '../api/generated'
import { OTHER_SITES, cellKey, drillable, matrixOf, pairFilter, pickedOf, shade, siteLabel, siteRequest, tintPercent } from './sites'

const answer = (rows: [string, string, number][], other: number | null = null): TopNResponse => ({
  data: {
    rows: rows.map(([src_site, dst_site, value]) => ({ key: { src_site, dst_site }, value })),
    other,
    total: rows.reduce((s, r) => s + r[2], 0) + (other ?? 0),
  },
  meta: {
    q: 'x', source: 'rollup_1m', metric: 'bps', dimensions: ['src_site', 'dst_site'],
    time_range: { from: '2026-12-21T03:00:00Z', to: '2026-12-21T04:00:00Z' },
    complete_range: { from: '2026-12-21T03:00:00Z', to: '2026-12-21T04:00:00Z' },
  },
} as TopNResponse)

describe('siteRequest', () => {
  it('ranks src_site by dst_site over the range with the filter, as many pairs as the API gives', () => {
    const now = new Date('2026-12-21T04:00:00.400Z')
    const filter = { dimension: 'proto' as const, op: 'in' as const, values: [6] }
    expect(siteRequest({ window: '1h', metric: 'bytes', dimensions: ['src_as'], limit: 6, filter }, now)).toEqual({
      time_range: { from: '2026-12-21T03:00:00.000Z', to: '2026-12-21T04:00:00.000Z' },
      metric: 'bytes',
      dimensions: ['src_site', 'dst_site'],
      filter,
      limit: 1000,
    })
  })
})

describe('matrixOf', () => {
  it('orders each axis busiest first, with No site last however busy, and sums rows and columns', () => {
    const m = matrixOf(answer([['', '', 900], ['ams1', 'fra1', 30], ['fra1', 'ams1', 20], ['ams1', '', 5], ['lon1', 'ams1', 40]]))
    expect(m.sources).toEqual(['lon1', 'ams1', 'fra1', ''])
    expect(m.dests).toEqual(['ams1', 'fra1', ''])
    expect(m.cells.get(cellKey('ams1', 'fra1'))).toBe(30)
    expect(m.cells.has(cellKey('lon1', 'fra1'))).toBe(false)
    expect(m.rowTotals.get('ams1')).toBe(35)
    expect(m.colTotals.get('ams1')).toBe(60)
    expect(m.total).toBe(995)
    expect(m.unlisted).toBeNull()
  })

  it('shades against the busiest pair of two known sites, not the unplaced traffic', () => {
    expect(matrixOf(answer([['', '', 900], ['ams1', 'fra1', 30], ['ams1', '', 50]])).scale).toBe(30)
    // With no site known there is nothing else to measure against.
    expect(matrixOf(answer([['', '', 900]])).scale).toBe(900)
  })

  it('folds the quietest sites into Other sites, before No site, keeping every total', () => {
    const rows: [string, string, number][] = [['a', 'x', 50], ['b', 'x', 40], ['c', 'x', 30], ['d', 'x', 20], ['', 'x', 1]]
    const m = matrixOf(answer(rows, 7), 2)
    expect(m.sources).toEqual(['a', 'b', OTHER_SITES, ''])
    expect(m.folded).toEqual({ sources: 2, dests: 0 })
    expect(m.cells.get(cellKey(OTHER_SITES, 'x'))).toBe(50)
    expect(m.rowTotals.get(OTHER_SITES)).toBe(50)
    expect(m.unlisted).toBe(7)
    expect(m.total).toBe(148)
  })

  it('does not fold a single site: it would hide it and save no room', () => {
    const m = matrixOf(answer([['a', 'x', 3], ['b', 'x', 2], ['c', 'x', 1]]), 2)
    expect(m.sources).toEqual(['a', 'b', 'c'])
    expect(m.folded.sources).toBe(0)
  })

  it('is empty when nothing was sent', () => {
    const m = matrixOf(answer([]))
    expect(m.sources).toEqual([])
    expect(m.scale).toBe(0)
  })
})

describe('shade', () => {
  it('is the square root of the share of the scale, full past it, nothing for no traffic', () => {
    expect(shade(25, 100)).toBe(0.5)
    expect(shade(400, 100)).toBe(1)
    expect(shade(undefined, 100)).toBe(0)
    expect(shade(5, 0)).toBe(0)
  })
})

describe('pairFilter', () => {
  const pair = [
    { dimension: 'src_site', op: 'in', values: ['ams1'] },
    { dimension: 'dst_site', op: 'in', values: [''] },
  ]
  it('is the pair alone with no filter', () => {
    expect(pairFilter(null, 'ams1', '')).toEqual({ and: pair })
  })
  it('extends an AND, and keeps any other filter whole inside one', () => {
    const tcp = { dimension: 'proto' as const, op: 'in' as const, values: [6] }
    expect(pairFilter({ and: [tcp] }, 'ams1', '')).toEqual({ and: [tcp, ...pair] })
    const either = { or: [tcp, { dimension: 'proto' as const, op: 'in' as const, values: [17] }] }
    expect(pairFilter(either, 'ams1', '')).toEqual({ and: [either, ...pair] })
  })
})

describe('labels and the picked cell', () => {
  it('names No site and the fold', () => {
    expect(siteLabel('')).toBe('No site')
    expect(siteLabel(OTHER_SITES)).toBe('Other sites')
    expect(siteLabel('ams1')).toBe('ams1')
  })
  it('reads src and dst from the URL, either of which may be No site, but never the fold', () => {
    expect(pickedOf({ src: 'ams1', dst: '' })).toEqual({ src: 'ams1', dst: '' })
    expect(pickedOf({ src: 'ams1' })).toBeUndefined()
    expect(pickedOf({ src: OTHER_SITES, dst: 'ams1' })).toBeUndefined()
    expect(drillable('ams1', OTHER_SITES)).toBe(false)
  })
})

// The figures sit on the shade, so its darkest is set by them.
it('keeps a cell readable at its darkest, in both themes', () => {
  const css = readFileSync(resolve(process.cwd(), 'packages/ui-kit/src/styles/tokens.css'), 'utf8')
  const split = css.indexOf('@media (prefers-color-scheme: dark)')
  const lum = (c: number[]) => {
    const [r, g, b] = c.map((x) => (x / 255 <= 0.04045 ? x / 255 / 12.92 : ((x / 255 + 0.055) / 1.055) ** 2.4))
    return 0.2126 * r + 0.7152 * g + 0.0722 * b
  }
  for (const theme of [css.slice(0, split), css.slice(split)]) {
    const rgb = (t: string) => [1, 3, 5].map((i) => parseInt(theme.match(new RegExp(`${t}: (#[0-9a-f]{6})`))![1].slice(i, i + 2), 16))
    const [s1, surface, ink] = [rgb('--s1'), rgb('--surface'), rgb('--ink')]
    const p = tintPercent(1) / 100
    const [hi, lo] = [lum(ink), lum(s1.map((c, i) => c * p + surface[i] * (1 - p)))].sort((a, b) => b - a)
    expect((hi + 0.05) / (lo + 0.05)).toBeGreaterThanOrEqual(4.5)
  }
})
