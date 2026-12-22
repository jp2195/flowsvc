import { describe, expect, it } from 'vitest'
import {
  DEFAULT_QUERY,
  conditionsOf,
  decode,
  encode,
  filterOf,
  granularitiesFor,
  granularityFor,
  pin,
  sankeyRequest,
  rangeOf,
  timeseriesRequest,
  topNRequest,
  type ExplorerQuery,
} from './explorer'

const now = new Date('2026-12-01T14:00:00.750Z')
const port443 = { dimension: 'dst_port' as const, op: 'in' as const, values: [443] }

describe('the Explorer link', () => {
  it('round-trips a whole query', () => {
    const q: ExplorerQuery = { window: '6h', metric: 'pps', granularity: '5m', dimensions: ['src_as', 'dst_site'], filter: port443, limit: 10 }
    expect(decode(encode(q))).toEqual({ query: q })
  })

  it('round-trips text outside ASCII, as a site name may be', () => {
    const q: ExplorerQuery = { ...DEFAULT_QUERY, filter: { dimension: 'src_site', op: 'in', values: ['Zürich-1'] } }
    expect(decode(encode(q)).query.filter).toEqual(q.filter)
  })

  it('fills what a link leaves out with the defaults', () => {
    const q = decode(encode({ filter: port443 } as unknown as ExplorerQuery)).query
    expect(q).toEqual({ ...DEFAULT_QUERY, filter: port443 })
  })

  it('shows the default view, and says why, for a link it cannot read', () => {
    expect(decode('%%%')).toEqual({ query: DEFAULT_QUERY, problem: expect.stringContaining('could not be read') })
    expect(decode(btoa('[1,2]')).problem).toContain('not an object')
  })

  it('drops what it does not recognize rather than failing', () => {
    const raw = encode({ metric: 'furlongs', window: '3y', limit: 9999, dimensions: ['a', 'src_as', 'dst_as', 'proto'] } as unknown as ExplorerQuery)
    const q = decode(raw).query
    expect(q.metric).toBe('bps')
    expect(q.window).toBe('1h')
    expect(q.limit).toBe(DEFAULT_QUERY.limit)
    expect(q.dimensions).toEqual(['src_as', 'dst_as'])
    expect(decode(raw).problem).toContain('splits by a,')
  })

  it('prefers a fixed range to a window', () => {
    const tr = { from: '2026-12-01T13:00:00Z', to: '2026-12-01T14:00:00Z' }
    const q = decode(encode({ ...DEFAULT_QUERY, time_range: tr })).query
    expect(q.time_range).toEqual(tr)
    expect(q.window).toBeUndefined()
  })
})

describe('ranges', () => {
  it('ends a window at the current whole second', () => {
    expect(rangeOf({ ...DEFAULT_QUERY, window: '1h' }, now)).toEqual({ from: '2026-12-01T13:00:00.000Z', to: '2026-12-01T14:00:00.000Z' })
  })

  it('pins a window to the range it showed, for a copied link', () => {
    const p = pin({ ...DEFAULT_QUERY, window: '24h' }, now)
    expect(p.window).toBeUndefined()
    expect(p.time_range).toEqual({ from: '2026-11-30T14:00:00.000Z', to: '2026-12-01T14:00:00.000Z' })
  })

  it('chooses the finest bucket that keeps about 400 points, never 10 seconds unasked', () => {
    expect(granularityFor(3_600_000)).toBe('1m')
    expect(granularityFor(6 * 3_600_000)).toBe('1m')
    expect(granularityFor(24 * 3_600_000)).toBe('5m')
    expect(granularityFor(7 * 24 * 3_600_000)).toBe('1h')
    expect(granularityFor(600_000)).toBe('1m')
  })

  it('offers only buckets that fit the API: two to 4,000 of them', () => {
    expect(granularitiesFor(3_600_000)).toEqual(['10s', '1m', '5m', '15m'])
    expect(granularitiesFor(7 * 24 * 3_600_000)).toEqual(['5m', '15m', '1h', '6h', '1d'])
  })
})

describe('requests', () => {
  it('asks the time series for the chosen bucket, or the one that fits', () => {
    expect(timeseriesRequest(DEFAULT_QUERY, now).granularity).toBe('1m')
    expect(timeseriesRequest({ ...DEFAULT_QUERY, granularity: '5m' }, now).granularity).toBe('5m')
  })

  it('asks for a Sankey only with two columns, drawing five paths per series', () => {
    expect(sankeyRequest(DEFAULT_QUERY, now)).toBeUndefined()
    expect(sankeyRequest({ ...DEFAULT_QUERY, dimensions: ['src_as', 'dst_site'] }, now)).toMatchObject({ dimensions: ['src_as', 'dst_site'], limit: 30 })
    expect(sankeyRequest({ ...DEFAULT_QUERY, dimensions: ['src_as', 'dst_site'], limit: 50 }, now)!.limit).toBe(250)
  })

  it('ranks by exporter when the query splits by nothing', () => {
    expect(topNRequest({ ...DEFAULT_QUERY, dimensions: [] }, now).dimensions).toEqual(['exporter_ip'])
  })
})

describe('filters', () => {
  const sites = { dimension: 'dst_site' as const, op: 'not_in' as const, values: ['ams1'] }
  it('builds none, one, or an AND, and reads them back', () => {
    expect(filterOf([])).toBeNull()
    expect(filterOf([port443])).toEqual(port443)
    expect(filterOf([port443, sites])).toEqual({ and: [port443, sites] })
    expect(conditionsOf(filterOf([port443, sites]))).toEqual([port443, sites])
  })
})
