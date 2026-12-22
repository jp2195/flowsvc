// Site-to-site: traffic between NetBox sites as a matrix, sources down the
// side and destinations across, from one top-N over src_site x dst_site.
// Pure functions, so every rule here is tested without mounting a screen.
import type { DimensionName, Filter, FilterCondition, TopNRequest, TopNResponse } from '../api/generated'
import { rangeOf, type ExplorerQuery } from './explorer'

/** The matrix's two axes, as the API names them. */
export const SITE_DIMS: DimensionName[] = ['src_site', 'dst_site']

/** How many pairs of sites to ask for: the API's maximum, so the matrix is nearly always whole. */
export const SITE_PAIRS = 1000

/** How many sites an axis shows before the rest are folded into "Other sites". */
export const MAX_SITES = 12

/** The folded row or column. Not a slug a site can have: slugs are letters, digits, - and _. */
export const OTHER_SITES = '*other'

export function siteRequest(q: ExplorerQuery, now: Date): TopNRequest {
  return { time_range: rangeOf(q, now), metric: q.metric, dimensions: SITE_DIMS, filter: q.filter ?? null, limit: SITE_PAIRS }
}

/** A site as it reads: its slug, "No site" for an address no prefix places, "Other sites" for the fold. */
export function siteLabel(site: string): string {
  if (site === OTHER_SITES) return 'Other sites'
  return site === '' ? 'No site' : site
}

export interface Matrix {
  /** Source sites, busiest first; then OTHER_SITES when some were folded, then "" (No site). */
  sources: string[]
  /** Destination sites, likewise. */
  dests: string[]
  /** The metric for each drawn pair, keyed by cellKey. A pair with no traffic is absent. */
  cells: Map<string, number>
  rowTotals: Map<string, number>
  colTotals: Map<string, number>
  /** The metric over every matching flow, as the API counted it. */
  total: number
  /** The metric over pairs past SITE_PAIRS, which no cell holds; null when every pair was returned. */
  unlisted: number | null
  /** How many sites each axis folded into OTHER_SITES. */
  folded: { sources: number; dests: number }
  /**
   * The value a full shade stands for: the busiest pair of two known sites,
   * or the busiest pair of all when no site is known. Traffic with no site
   * is usually most of it (the internet), and on its scale every pair of
   * real sites would be the same pale shade.
   */
  scale: number
}

export const cellKey = (src: string, dst: string) => `${src}\n${dst}`

function axis(totals: Map<string, number>, max: number): { shown: string[]; folded: Set<string> } {
  // Known sites busiest first; "No site" always last and never folded, so
  // the sites themselves lead even when unplaced traffic is most of it.
  const order = [...totals.entries()].filter(([s]) => s !== '').sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0])).map(([s]) => s)
  const none = totals.has('') ? [''] : []
  // Folding one site into "Other sites" hides it and saves no room.
  if (order.length <= max + 1) return { shown: [...order, ...none], folded: new Set() }
  return { shown: [...order.slice(0, max), ...none], folded: new Set(order.slice(max)) }
}

/** The fold goes after the known sites and before No site. */
function withOther(shown: string[], folded: boolean): string[] {
  if (!folded) return shown
  const known = shown.filter((x) => x !== '')
  return shown.length > known.length ? [...known, OTHER_SITES, ''] : [...known, OTHER_SITES]
}

export function matrixOf(answer: TopNResponse, max = MAX_SITES): Matrix {
  const pairs = answer.data.rows.map((r) => ({ src: String(r.key.src_site ?? ''), dst: String(r.key.dst_site ?? ''), value: r.value }))

  const srcTotals = new Map<string, number>()
  const dstTotals = new Map<string, number>()
  for (const p of pairs) {
    srcTotals.set(p.src, (srcTotals.get(p.src) ?? 0) + p.value)
    dstTotals.set(p.dst, (dstTotals.get(p.dst) ?? 0) + p.value)
  }
  const s = axis(srcTotals, max)
  const d = axis(dstTotals, max)

  const cells = new Map<string, number>()
  const rowTotals = new Map<string, number>()
  const colTotals = new Map<string, number>()
  let scale = 0
  let busiest = 0
  for (const p of pairs) {
    const src = s.folded.has(p.src) ? OTHER_SITES : p.src
    const dst = d.folded.has(p.dst) ? OTHER_SITES : p.dst
    const k = cellKey(src, dst)
    cells.set(k, (cells.get(k) ?? 0) + p.value)
    rowTotals.set(src, (rowTotals.get(src) ?? 0) + p.value)
    colTotals.set(dst, (colTotals.get(dst) ?? 0) + p.value)
  }
  for (const [k, v] of cells) {
    const [src, dst] = k.split('\n')
    busiest = Math.max(busiest, v)
    if (src !== '' && dst !== '' && src !== OTHER_SITES && dst !== OTHER_SITES) scale = Math.max(scale, v)
  }

  return {
    sources: withOther(s.shown, s.folded.size > 0),
    dests: withOther(d.shown, d.folded.size > 0),
    cells,
    rowTotals,
    colTotals,
    total: answer.data.total,
    unlisted: answer.data.other,
    folded: { sources: s.folded.size, dests: d.folded.size },
    scale: scale || busiest,
  }
}

/**
 * How dark a cell is, 0 to 1: the square root of its share of the scale, so
 * a pair a tenth the size of the busiest still shows. Past the scale (traffic
 * with no site, usually) is full.
 */
export function shade(v: number | undefined, scale: number): number {
  if (!v || v <= 0 || scale <= 0) return 0
  return Math.sqrt(Math.min(1, v / scale))
}

/**
 * How much of --s1 goes behind a cell's figure at this shade, in percent. The
 * top is where the text over it still has 4.5:1 in both themes, not a full
 * swatch.
 */
export const tintPercent = (f: number): number => Math.round(8 + 42 * f)

/** A pair a cell can be drilled into: two real sites or "No site", never the fold. */
export function drillable(src: string, dst: string): boolean {
  return src !== OTHER_SITES && dst !== OTHER_SITES
}

/**
 * The view's filter with one pair of sites added: what a cell counts. A
 * filter that is an OR is kept whole inside the AND, not flattened.
 */
export function pairFilter(base: Filter | null | undefined, src: string, dst: string): Filter {
  const pair: FilterCondition[] = [
    { dimension: 'src_site', op: 'in', values: [src] },
    { dimension: 'dst_site', op: 'in', values: [dst] },
  ]
  if (!base) return { and: pair }
  if ('and' in base) return { and: [...base.and, ...pair] }
  return { and: [base, ...pair] }
}

/** The picked cell, as the URL carries it: `src` and `dst`, either of which may be "" (No site). */
export function pickedOf(query: Record<string, unknown>): { src: string; dst: string } | undefined {
  const { src, dst } = query
  if (typeof src !== 'string' || typeof dst !== 'string') return undefined
  if (!drillable(src, dst)) return undefined
  return { src, dst }
}
