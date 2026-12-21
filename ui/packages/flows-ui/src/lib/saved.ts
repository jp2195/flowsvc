// Saved queries: a name and the view's link, a path under /flows/ and its
// query string. What a link opens and how it reads are worked out here, as
// pure functions, so a saved view is described the same way everywhere.
import { METRICS, WINDOWS, conditionsOf, decode, type ExplorerQuery } from './explorer'
import { dimensionLabel } from './dimensions'
import { utcRange } from './format'

/** The screens a saved link can open, by path. */
const SCREENS: { path: RegExp; label: string }[] = [
  { path: /^\/flows\/explore$/, label: 'Explorer' },
  { path: /^\/flows\/search$/, label: 'Flow search' },
  { path: /^\/flows\/sites$/, label: 'Site to site' },
  { path: /^\/flows\/exporters$/, label: 'Exporters' },
  { path: /^\/flows\/exporters\/[^/]+$/, label: 'Exporter' },
]

function parts(link: string): { path: string; params: URLSearchParams } {
  const u = new URL(link, 'http://flows.invalid')
  return { path: u.pathname, params: u.searchParams }
}

/** The screen a link opens: "Explorer", "Site to site"; "Flows" for one this build does not know. */
export function screenOf(link: string): string {
  const { path } = parts(link)
  return SCREENS.find((s) => s.path.test(path))?.label ?? 'Flows'
}

/** The query a link carries in q, when it carries one that reads. */
function queryOf(params: URLSearchParams): ExplorerQuery | undefined {
  const q = params.get('q')
  if (!q) return undefined
  const d = decode(q)
  return d.problem ? undefined : d.query
}

const windowLabel = (q: ExplorerQuery) => {
  if (q.time_range) return utcRange(q.time_range.from, q.time_range.to)
  const w = WINDOWS.find((x) => x.value === q.window) ?? WINDOWS[0]
  return w.value === '1h' ? 'last hour' : `last ${w.label.toLowerCase()}`
}
const filterLabel = (q: ExplorerQuery) => {
  if (!q.filter) return ''
  const n = conditionsOf(q.filter).length
  return n === 0 ? 'a filter' : n === 1 ? '1 filter' : `${n} filters`
}

/**
 * What a saved link shows, in a line: "Bits/s by Source AS, last 24 hours,
 * 2 filters". A link with no q shows its screen's default view.
 */
export function describe(link: string): string {
  const { path, params } = parts(link)
  const q = queryOf(params) ?? (params.get('q') ? undefined : decode(undefined).query)
  if (!q) return 'a view this build cannot read'
  const metric = METRICS.find((m) => m.value === q.metric)?.label ?? q.metric
  const bits: string[] = []
  if (path === '/flows/explore') {
    bits.push(q.dimensions.length ? `${metric} by ${q.dimensions.map(dimensionLabel).join(' and ')}` : `${metric}, total`)
  } else if (path === '/flows/sites') {
    bits.push(metric)
    const src = params.get('src')
    const dst = params.get('dst')
    if (src !== null && dst !== null) bits.push(`${src || 'No site'} → ${dst || 'No site'}`)
  } else if (path !== '/flows/search') {
    const w = params.get('window')
    return w ? `window ${w}` : 'the default window'
  }
  bits.push(windowLabel(q))
  const f = filterLabel(q)
  if (f) bits.push(f)
  return bits.join(', ')
}

/** A name to offer for the view at link: its screen and what it shows. */
export function suggestName(link: string): string {
  const d = describe(link)
  const screen = screenOf(link)
  return screen === 'Explorer' ? d.charAt(0).toUpperCase() + d.slice(1) : `${screen}: ${d}`
}

/** Whether a link's range ends now, so it shows the latest whenever it is opened. */
export function isRelative(link: string): boolean {
  const q = queryOf(parts(link).params)
  return !q?.time_range
}
