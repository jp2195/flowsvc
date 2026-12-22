// The Explorer's query: what its URL carries, how a link is read back, and
// the API requests it becomes. Pure functions, so every rule here is tested
// without mounting a screen.
import { DIMENSION_LABELS } from './dimensions'
import type { DimensionName, Filter, FilterCondition, Granularity, Metric, TimeRange } from '../api/generated'

/** A range ending now. */
export type Window = '1h' | '6h' | '24h' | '7d'

export const WINDOWS: { value: Window; label: string; ms: number }[] = [
  { value: '1h', label: 'Last hour', ms: 3_600_000 },
  { value: '6h', label: '6 hours', ms: 6 * 3_600_000 },
  { value: '24h', label: '24 hours', ms: 24 * 3_600_000 },
  { value: '7d', label: '7 days', ms: 7 * 24 * 3_600_000 },
]

export const METRICS: { value: Metric; label: string }[] = [
  { value: 'bps', label: 'Bits/s' },
  { value: 'pps', label: 'Packets/s' },
  { value: 'bytes', label: 'Bytes' },
  { value: 'packets', label: 'Packets' },
  { value: 'flows', label: 'Flows' },
]

/** A time series takes at most two dimensions (the API's limit). */
export const MAX_SPLIT = 2
/** How many series a view may ask for: the time series' own maximum. */
export const LIMITS = [6, 10, 20, 50]
export const DEFAULT_LIMIT = 6

/**
 * What the Explorer shows, as its URL carries it: base64url JSON in `q`,
 * the same encoding the API's GET query links use. A link names only what
 * it cares about -- a filter, say -- and the rest takes its default, so
 * another module can link here without restating a whole query.
 */
export interface ExplorerQuery {
  /** A range ending now. Absent when timeRange is set. */
  window?: Window
  /** A fixed range: what a copied link pins, so its reader sees the same thing. */
  time_range?: TimeRange
  metric: Metric
  /** Absent: the finest that keeps the chart readable (granularityFor). */
  granularity?: Granularity
  dimensions: DimensionName[]
  filter?: Filter | null
  limit: number
}

export const DEFAULT_QUERY: ExplorerQuery = { window: '1h', metric: 'bps', dimensions: ['src_as'], limit: DEFAULT_LIMIT }

const GRANULARITY_MS: Record<Granularity, number> = {
  '10s': 10_000,
  '1m': 60_000,
  '5m': 300_000,
  '15m': 900_000,
  '1h': 3_600_000,
  '6h': 21_600_000,
  '1d': 86_400_000,
}

export const GRANULARITIES = Object.keys(GRANULARITY_MS) as Granularity[]

/**
 * The bucket for a range of `ms` when the query names none: the finest that
 * gives at most about 400 points, enough to read a shape and well under the
 * API's 4,000 buckets. An hour is one-minute buckets, a week one-hour.
 */
export function granularityFor(ms: number): Granularity {
  for (const g of GRANULARITIES) {
    if (g !== '10s' && ms / GRANULARITY_MS[g] <= 400) return g
  }
  return '1d'
}

/** The buckets a range of `ms` may use: at most 4,000 of them, and at least two. */
export function granularitiesFor(ms: number): Granularity[] {
  return GRANULARITIES.filter((g) => ms / GRANULARITY_MS[g] <= 4000 && ms / GRANULARITY_MS[g] >= 2)
}

/** What an empty answer means: a filter that kept nothing is not a quiet network. */
export function emptyText(filtered: boolean): string {
  return filtered ? 'No traffic in this range matched the filter.' : 'Nothing was sent in this range.'
}

/** The query's range, resolved against `now` for a window. */
export function rangeOf(q: ExplorerQuery, now: Date): TimeRange {
  if (q.time_range) return q.time_range
  const w = WINDOWS.find((x) => x.value === q.window) ?? WINDOWS[0]
  const to = new Date(Math.floor(now.getTime() / 1000) * 1000)
  return { from: new Date(to.getTime() - w.ms).toISOString(), to: to.toISOString() }
}

export function spanOf(r: TimeRange): number {
  return new Date(r.to).getTime() - new Date(r.from).getTime()
}

export function timeseriesRequest(q: ExplorerQuery, now: Date) {
  const time_range = rangeOf(q, now)
  return {
    time_range,
    granularity: q.granularity ?? granularityFor(spanOf(time_range)),
    metric: q.metric,
    dimensions: q.dimensions,
    filter: q.filter ?? null,
    limit: q.limit,
  }
}

/** Top-N needs at least one dimension; with none it ranks by exporter. */
export function topNRequest(q: ExplorerQuery, now: Date) {
  return {
    time_range: rangeOf(q, now),
    metric: q.metric,
    dimensions: q.dimensions.length ? q.dimensions : (['exporter_ip'] as DimensionName[]),
    filter: q.filter ?? null,
    limit: q.limit,
  }
}

/** A Sankey draws more paths than a chart draws series: five per series asked for. */
export const SANKEY_PATHS_PER_SERIES = 5

/** A Sankey needs two columns; with fewer it is not asked for (undefined). */
export function sankeyRequest(q: ExplorerQuery, now: Date) {
  if (q.dimensions.length < 2) return undefined
  return {
    time_range: rangeOf(q, now),
    metric: q.metric,
    dimensions: q.dimensions,
    filter: q.filter ?? null,
    limit: Math.min(500, q.limit * SANKEY_PATHS_PER_SERIES),
  }
}

/** The same view with its range fixed, for a link that shows its reader what it showed its writer. */
export function pin(q: ExplorerQuery, now: Date): ExplorerQuery {
  const { window: _w, ...rest } = q
  void _w
  return { ...rest, time_range: rangeOf(q, now) }
}

/** The conditions of a filter the Explorer builds: one AND of them, or one alone. */
export function conditionsOf(f: Filter | null | undefined): FilterCondition[] {
  if (!f) return []
  if ('and' in f) return f.and.flatMap((x) => conditionsOf(x))
  if ('or' in f) return [] // not built here; kept as it is, see filterWith
  return [f]
}

/** A filter from conditions: none, one, or their AND. */
export function filterOf(conds: FilterCondition[]): Filter | null {
  if (conds.length === 0) return null
  if (conds.length === 1) return conds[0]
  return { and: conds }
}

export function encode(q: ExplorerQuery): string {
  const json = JSON.stringify(q)
  const bytes = new TextEncoder().encode(json)
  let bin = ''
  for (const b of bytes) bin += String.fromCharCode(b)
  return btoa(bin).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
}

/**
 * The query a link carries, with defaults for what it leaves out, and the
 * reason when it could not be read. A link that does not parse shows the
 * default view and says so, rather than failing the screen.
 */
export function decode(raw: string | undefined | null): { query: ExplorerQuery; problem?: string } {
  if (!raw) return { query: { ...DEFAULT_QUERY } }
  let parsed: unknown
  try {
    const bin = atob(raw.replace(/-/g, '+').replace(/_/g, '/'))
    parsed = JSON.parse(new TextDecoder().decode(Uint8Array.from(bin, (c) => c.charCodeAt(0))))
  } catch {
    return { query: { ...DEFAULT_QUERY }, problem: "This link's query could not be read, so the default view is shown." }
  }
  if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) {
    return { query: { ...DEFAULT_QUERY }, problem: "This link's query is not an object, so the default view is shown." }
  }
  const p = parsed as Record<string, unknown>
  const q: ExplorerQuery = { ...DEFAULT_QUERY }
  let problem: string | undefined
  const tr = p.time_range as Partial<TimeRange> | undefined
  if (tr && typeof tr.from === 'string' && typeof tr.to === 'string' && !isNaN(Date.parse(tr.from)) && !isNaN(Date.parse(tr.to))) {
    q.time_range = { from: tr.from, to: tr.to }
    delete q.window
  } else if (WINDOWS.some((w) => w.value === p.window)) {
    q.window = p.window as Window
  }
  if (METRICS.some((m) => m.value === p.metric)) q.metric = p.metric as Metric
  if (GRANULARITIES.includes(p.granularity as Granularity)) q.granularity = p.granularity as Granularity
  if (Array.isArray(p.dimensions) && p.dimensions.every((d) => typeof d === 'string')) {
    const unknown = (p.dimensions as string[]).filter((d) => !(d in DIMENSION_LABELS))
    q.dimensions = (p.dimensions as DimensionName[]).filter((d) => d in DIMENSION_LABELS).slice(0, MAX_SPLIT)
    if (unknown.length) problem = `This link splits by ${unknown.join(' and ')}, which is not something flows are split by here, so that is left out.`
  }
  if (p.filter && typeof p.filter === 'object') q.filter = p.filter as Filter
  if (typeof p.limit === 'number' && Number.isInteger(p.limit) && p.limit >= 1 && p.limit <= 50) q.limit = p.limit
  return problem ? { query: q, problem } : { query: q }
}
