import { describe as group, expect, it } from 'vitest'
import { encode, type ExplorerQuery } from './explorer'
import { describe, isRelative, screenOf, suggestName } from './saved'

const q = (over: Partial<ExplorerQuery>) => encode({ metric: 'bps', dimensions: [], limit: 6, window: '1h', ...over })
const tcp = { dimension: 'proto' as const, op: 'in' as const, values: [6] }
const web = { dimension: 'dst_port' as const, op: 'in' as const, values: [443] }

group('screenOf', () => {
  it('names the screen a link opens, and Flows for one this build does not know', () => {
    expect(screenOf('/flows/explore?q=x')).toBe('Explorer')
    expect(screenOf('/flows/search')).toBe('Flow search')
    expect(screenOf('/flows/sites?src=&dst=ams1')).toBe('Site to site')
    expect(screenOf('/flows/exporters')).toBe('Exporters')
    expect(screenOf('/flows/exporters/192.0.2.1?window=24h')).toBe('Exporter')
    expect(screenOf('/flows/later')).toBe('Flows')
  })
})

group('describe', () => {
  it('reads an Explorer view: the measure, its split, the window and the filter', () => {
    expect(describe(`/flows/explore?q=${q({ dimensions: ['src_as', 'dst_site'], window: '24h', filter: { and: [tcp, web] } })}&view=top`)).toBe(
      'Bits/s by Source AS and Destination site, last 24 hours, 2 filters',
    )
    expect(describe(`/flows/explore?q=${q({ metric: 'flows' })}`)).toBe('Flows, total, last hour')
    // No q is the default view.
    expect(describe('/flows/explore')).toBe('Bits/s by Source AS, last hour')
  })
  it('reads a pinned range as its dates, and a Site to site cell as its pair', () => {
    const time_range = { from: '2026-12-20T10:00:00Z', to: '2026-12-20T12:00:00Z' }
    expect(describe(`/flows/search?q=${q({ time_range, filter: tcp })}`)).toBe('Sun 20 Dec, 10:00–12:00 UTC, 1 filter')
    expect(describe(`/flows/sites?q=${q({ metric: 'bytes', window: '7d' })}&src=&dst=ams1`)).toBe('Bytes, No site → ams1, last 7 days')
  })
  it('reads an exporter link by its window, and says so of a q it cannot read', () => {
    expect(describe('/flows/exporters/192.0.2.1?window=24h')).toBe('window 24h')
    expect(describe('/flows/exporters')).toBe('the default window')
    expect(describe('/flows/explore?q=!!!')).toBe('a view this build cannot read')
  })
})

group('suggestName and isRelative', () => {
  it('offers the description as a name, led by the screen past the Explorer', () => {
    expect(suggestName(`/flows/explore?q=${q({ dimensions: ['proto'] })}`)).toBe('Bits/s by Protocol, last hour')
    expect(suggestName('/flows/sites?src=lon1&dst=ams1')).toBe('Site to site: Bits/s, lon1 → ams1, last hour')
  })
  it('knows a window from a pinned range', () => {
    expect(isRelative(`/flows/search?q=${q({ window: '6h' })}`)).toBe(true)
    expect(isRelative('/flows/sites')).toBe(true)
    expect(isRelative(`/flows/search?q=${q({ time_range: { from: '2026-12-20T10:00:00Z', to: '2026-12-20T11:00:00Z' } })}`)).toBe(false)
  })
})
