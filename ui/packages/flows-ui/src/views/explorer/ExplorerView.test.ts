import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { PiniaColada } from '@pinia/colada'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { configureClient } from '../../api/client'
import { routes } from '../../routes'
import { decode, encode, DEFAULT_QUERY, type ExplorerQuery } from '../../lib/explorer'
import ExplorerView from './ExplorerView.vue'

const catalog = {
  dimensions: [
    { name: 'src_as', type: 'integer', ops: ['in', 'not_in'], rollup: true, description: 'Source AS.' },
    { name: 'dst_site', type: 'string', ops: ['in', 'not_in'], rollup: true, description: 'Destination site.' },
    { name: 'dst_port', type: 'integer', ops: ['in', 'not_in'], rollup: false, description: 'Destination port.' },
  ],
  metrics: ['bps'],
  granularities: [{ name: '1m', seconds: 60 }],
  max_raw_range_seconds: 604800,
}

/** The complete range the next answers give; undefined is all of what was asked for. */
let complete: { from: string; to: string } | undefined

function timeseries(body: Record<string, unknown>) {
  return {
    data: {
      timestamps: ['2026-12-01T13:00:00Z', '2026-12-01T13:01:00Z', '2026-12-01T13:02:00Z'],
      series: seriesOf ?? [
        { key: { src_as: 64496 }, other: false, values: [3e9, 4e9, 5e9] },
        { key: null, other: true, values: [1e9, 1e9, 1e9] },
      ],
    },
    meta: {
      q: 'x',
      source: (body.filter as object | null) ? 'raw' : 'rollup_1m',
      granularity: body.granularity,
      metric: body.metric,
      dimensions: body.dimensions,
      time_range: body.time_range,
      complete_range: complete ?? body.time_range,
    },
  }
}

function topn(body: Record<string, unknown>) {
  return {
    data: { rows: [{ key: { src_as: 64496 }, value: 4e9 }, { key: { src_as: 64511 }, value: 2e9 }], other: 1e9, total: 7e9 },
    meta: { q: 'x', source: 'rollup_1m', metric: body.metric, dimensions: body.dimensions, time_range: body.time_range, complete_range: body.time_range },
  }
}

function sankey(body: Record<string, unknown>) {
  return {
    data: {
      nodes: [
        { dimension: 'src_as', value: 64496 },
        { dimension: 'dst_site', value: 'ams1' },
        { dimension: 'dst_site', value: 'fra1' },
      ],
      links: [
        { source: 0, target: 1, value: 3e9 },
        { source: 0, target: 2, value: 1e9 },
      ],
      other: 2e9,
      total: 6e9,
    },
    meta: { q: 'x', source: 'rollup_1m', metric: body.metric, dimensions: body.dimensions, time_range: body.time_range, complete_range: body.time_range },
  }
}

let asked: { path: string; search: URLSearchParams; body?: Record<string, unknown> }[]
/** The series the next time series answers give, in place of the usual two. */
let seriesOf: { key: Record<string, number> | null; other: boolean; values: number[] }[] | undefined
let failWith: { status: number; message: string } | undefined

beforeEach(() => {
  asked = []
  failWith = undefined
  vi.stubGlobal(
    'fetch',
    vi.fn(async (req: Request) => {
      const url = new URL(req.url)
      const body = req.method === 'POST' ? ((await req.json()) as Record<string, unknown>) : undefined
      asked.push({ path: url.pathname, search: url.searchParams, body })
      const json = (status: number, b: unknown) =>
        new Response(JSON.stringify(b), { status, headers: { 'Content-Type': 'application/json' } })
      if (failWith && url.pathname.startsWith('/v1/query/'))
        return json(failWith.status, { error: { code: 'limit_exceeded', message: failWith.message } })
      if (url.pathname === '/v1/dimensions') return json(200, catalog)
      if (url.pathname === '/v1/flows')
        return json(200, {
          data: [{
            ts: '2026-12-01T13:02:03.5Z', flow_start: '2026-12-01T13:02:00Z', flow_end: '2026-12-01T13:02:03Z',
            exporter_ip: '192.0.2.1', exporter_name: 'edge1-ams1', exporter_site: 'ams1', flow_type: 'ipfix',
            src_addr: '203.0.113.9', dst_addr: '198.51.100.49', src_port: 40000, dst_port: 443, proto: 6, tcp_flags: 2,
            bytes: 1500, packets: 1, sampling_rate: 1000, in_if: 1, out_if: 2, src_as: 64496, dst_as: 64500,
            src_site: '', dst_site: '', src_role: '', dst_role: '', next_hop: '::', src_vlan: 0, dst_vlan: 0,
          }],
          meta: { next_cursor: null, time_range: { from: url.searchParams.get('from'), to: url.searchParams.get('to') } },
        })
      if (url.pathname === '/v1/query/timeseries') return json(200, timeseries(body!))
      if (url.pathname === '/v1/query/topn') return json(200, topn(body!))
      if (url.pathname === '/v1/module')
        return json(200, { id: 'flows', title: 'Flows', version: 'dev', api_base: '/v1', ui_entry: null, capabilities: [], links: [{ id: 'routing', url: 'https://vantage.example.com' }] })
      if (url.pathname === '/v1/query/sankey') return json(200, sankey(body!))
      if (url.pathname === '/v1/dimensions/dst_port/values')
        return json(200, { data: [{ value: 443, label: null, bytes: 9e9 }], meta: { source: 'raw', time_range: { from: '', to: '' } } })
      return json(404, { error: { code: 'not_found', message: 'no' } })
    }),
  )
})
afterEach(() => {
  complete = undefined
  seriesOf = undefined
  vi.unstubAllGlobals()
})

async function explorer(q?: ExplorerQuery | string, view?: string) {
  configureClient({ apiBase: window.location.origin, token: () => 't', onUnauthorized: () => {} })
  const router = createRouter({ history: createMemoryHistory(), routes })
  const query: Record<string, string> = {}
  if (q) query.q = typeof q === 'string' ? q : encode(q)
  if (view) query.view = view
  await router.push({ path: '/flows/explore', query })
  const w = mount(ExplorerView, { global: { plugins: [createPinia(), PiniaColada, router] }, attachTo: document.body })
  await flushPromises()
  return { w, router }
}

const queryIn = (router: ReturnType<typeof createRouter>) => decode(router.currentRoute.value.query.q as string).query
const lastBody = (path: string) => asked.filter((a) => a.path === path).at(-1)?.body

describe('ExplorerView', () => {
  it('asks for the last hour in bits per second by source AS, in minutes, and draws it', async () => {
    const { w } = await explorer()
    const body = lastBody('/v1/query/timeseries')!
    expect(body).toMatchObject({ metric: 'bps', dimensions: ['src_as'], granularity: '1m', limit: 6, filter: null })
    const tr = body.time_range as { from: string; to: string }
    expect(Date.parse(tr.to) - Date.parse(tr.from)).toBe(3_600_000)
    expect(w.findAll('.legend li').map((l) => l.text())).toEqual(['AS64496', 'Other'])
    expect(w.findAll('path.band')).toHaveLength(2)
    expect(w.find('tbody tr').text()).toContain('4.00 Gb/s') // the average of 3, 4 and 5
    expect(w.find('[data-source]').text()).toContain('Per-minute rollup')
  })

  it('says when flows of the range are missing, and nothing when none are', async () => {
    expect((await explorer()).w.find('[data-missing]').exists()).toBe(false)
    complete = { from: '2026-12-01T13:20:00Z', to: '2026-12-01T14:00:00Z' }
    const range = { from: '2026-12-01T13:00:00Z', to: '2026-12-01T14:00:00Z' }
    const { window: _w, ...rest } = DEFAULT_QUERY
    void _w
    const { w } = await explorer({ ...rest, time_range: range })
    expect(w.find('[data-missing]').text()).toContain('Flows are stored from 1 Dec 13:20 UTC')
  })

  it('ranks keys on the Top keys tab, and withholds sorting from a ranking with a remainder', async () => {
    const { w, router } = await explorer()
    await w.find('[data-tab=top]').trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.query.view).toBe('top')
    expect(lastBody('/v1/query/topn')).toMatchObject({ dimensions: ['src_as'], metric: 'bps', limit: 6 })
    expect(w.findAll('tbody tr').map((tr) => tr.find('td').text())).toEqual(['AS64496', 'AS64511', 'Other'])
    expect(w.findAll('th button')).toHaveLength(0)
    // Each AS is a link to the routing module, which discovery lists; Other is no AS.
    expect(w.findAll('tbody tr').map((tr) => tr.find('[data-out-link]').exists() && tr.find('[data-out-link]').attributes('href'))).toEqual([
      'https://vantage.example.com/routing/as/64496',
      'https://vantage.example.com/routing/as/64511',
      false,
    ])
  })

  it('puts every change in the URL, so the view is a link', async () => {
    const { w, router } = await explorer()
    await w.find('[data-metric] button[value=pps]').trigger('click')
    await flushPromises()
    expect(queryIn(router).metric).toBe('pps')
    await w.find('[data-range] button[value="24h"]').trigger('click')
    await flushPromises()
    expect(queryIn(router).window).toBe('24h')
    expect(lastBody('/v1/query/timeseries')).toMatchObject({ metric: 'pps', granularity: '5m' })
  })

  it('splits by a second dimension, and by no more than two', async () => {
    const { w, router } = await explorer()
    await w.find('[data-add-split]').setValue('dst_site')
    await flushPromises()
    expect(queryIn(router).dimensions).toEqual(['src_as', 'dst_site'])
    expect(w.find('[data-add-split]').exists()).toBe(false)
  })

  it('adds a filter from a picked value, and says when a split needs raw flows', async () => {
    const { w, router } = await explorer()
    await w.find('[data-add-filter]').trigger('click')
    await w.find('[data-dim]').setValue('dst_port')
    await w.find('[data-typed]').setValue('44')
    await new Promise((r) => setTimeout(r, 250))
    await flushPromises()
    await w.find('[data-pick]').trigger('click')
    await w.find('[data-filter-editor]').trigger('submit')
    await flushPromises()
    expect(queryIn(router).filter).toEqual({ dimension: 'dst_port', op: 'in', values: [443] })
    expect(w.find('[data-condition]').text()).toContain('Destination port')
    expect(w.find('[data-source]').text()).toContain('Destination port needs raw flows, which answer at most 7 days')
  })

  it('refuses a value that cannot be one before asking flow-api', async () => {
    const { w } = await explorer()
    await w.find('[data-add-filter]').trigger('click')
    await w.find('[data-dim]').setValue('dst_port')
    await w.find('[data-typed]').setValue('https')
    await w.find('[data-typed]').trigger('keydown', { key: 'Enter' })
    expect(w.find('[data-problem]').text()).toContain('"https" is not a whole number')
  })

  it("shows flow-api's sentence when the query fails", async () => {
    failWith = { status: 422, message: 'the query exceeded the memory limit' }
    const { w } = await explorer()
    expect(w.find('[data-error]').text()).toBe('the query exceeded the memory limit')
  })

  it('says so when a link cannot be read, and shows the default view', async () => {
    const { w, router } = await explorer('%%%')
    expect(w.find('[data-link-problem]').text()).toContain('could not be read')
    expect(queryIn(router)).toEqual(DEFAULT_QUERY)
  })

  it('copies a link with the range pinned, so its reader sees this view', async () => {
    let copied = ''
    vi.stubGlobal('navigator', { clipboard: { writeText: async (s: string) => void (copied = s) } })
    const { w } = await explorer({ ...DEFAULT_QUERY, window: '6h' })
    await w.find('[data-copy]').trigger('click')
    await flushPromises()
    const q = decode(new URL(copied).searchParams.get('q')).query
    expect(q.window).toBeUndefined()
    expect(Date.parse(q.time_range!.to) - Date.parse(q.time_range!.from)).toBe(6 * 3_600_000)
    expect(w.find('[data-copy]').text()).toBe('Copied')
  })

  it('shows a pinned link as a pinned range, with no window chosen', async () => {
    const { w } = await explorer({ ...DEFAULT_QUERY, window: undefined, time_range: { from: '2026-12-01T13:00:00Z', to: '2026-12-01T14:00:00Z' } })
    expect(w.find('[data-custom]').text()).toBe('Pinned range')
    expect(w.findAll('[data-range] button.on')).toHaveLength(0)
    expect(w.find('[data-eyebrow]').text()).toContain('Tue 1 Dec, 13:00–14:00 UTC')
  })

  it('asks for a second split before drawing a Sankey, and asks flow-api nothing meanwhile', async () => {
    const { w } = await explorer(undefined, 'sankey')
    expect(w.find('[data-needs-second]').text()).toContain('Add a second split')
    expect(asked.some((a) => a.path === '/v1/query/sankey')).toBe(false)
  })

  it('draws where traffic goes between the two splits, five paths per series', async () => {
    const { w } = await explorer({ ...DEFAULT_QUERY, dimensions: ['src_as', 'dst_site'] }, 'sankey')
    expect(lastBody('/v1/query/sankey')).toMatchObject({ dimensions: ['src_as', 'dst_site'], limit: 30 })
    expect(w.findAll('[data-band]')).toHaveLength(2)
    expect(w.findAll('tbody tr').map((tr) => tr.findAll('td').map((td) => td.text()))).toEqual([
      ['AS64496', 'ams1', '3.00 Gb/s', '50.0%'],
      ['AS64496', 'fra1', '1.00 Gb/s', '16.7%'],
    ])
    expect(w.find('.footer').text()).toContain('the rest carry 2.00 Gb/s (33.3%)')
    // The chart's shares are of the same total as the table's.
    expect(w.find('[data-band] title').text()).toBe('AS64496 → ams1: 3.00 Gb/s (50.0%)')
  })

  it('lists the flows a view counts on the Matching flows tab, by its range and filter', async () => {
    const filter = { dimension: 'dst_port' as const, op: 'in' as const, values: [443] }
    const { w, router } = await explorer({ ...DEFAULT_QUERY, window: '6h', metric: 'pps', filter })
    await w.find('[data-tab=flows]').trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.query.view).toBe('flows')
    const ask = asked.filter((a) => a.path === '/v1/flows').at(-1)!
    expect(JSON.parse(ask.search.get('filter')!)).toEqual(filter)
    expect(Date.parse(ask.search.get('to')!) - Date.parse(ask.search.get('from')!)).toBe(6 * 3_600_000)
    expect(w.find('[data-flows] tbody tr').text()).toContain('203.0.113.9:40000')
    expect(w.find('[data-source]').exists()).toBe(false)
    const href = w.find('[data-open-search]').attributes('href')!
    expect(href.startsWith('/flows/search?')).toBe(true)
    expect(decode(new URL(href, 'http://x').searchParams.get('q')).query).toMatchObject({ window: '6h', filter })
  })

  it('asks for a shorter range before listing flows past what raw flows answer', async () => {
    const before = asked.length
    const { w } = await explorer({ ...DEFAULT_QUERY, time_range: { from: '2026-10-01T00:00:00Z', to: '2026-12-01T00:00:00Z' } }, 'flows')
    expect(w.find('[data-flows-too-long]').text()).toContain('at most 7 days')
    expect(asked.slice(before).filter((a) => a.path === '/v1/flows')).toHaveLength(0)
  })

  it('gives each key its own color, and adds the ones past the last to Other', async () => {
    seriesOf = [...Array(10).keys()].map((i) => ({ key: { src_as: 64496 + i }, other: false, values: [20 - i, 20 - i, 20 - i] }))
    seriesOf.push({ key: null, other: true, values: [1, 1, 1] })
    const { w } = await explorer({ ...DEFAULT_QUERY, limit: 10 })
    const legend = w.findAll('.legend .swatch').map((s) => s.attributes('style'))
    expect(legend).toHaveLength(9)
    expect(new Set(legend).size).toBe(9)
    expect(w.find('[data-folded]').text()).toContain('The next 2 are in its Other band')
    expect(w.findAll('tbody tr')).toHaveLength(11)
  })

  it('lists keys largest first by what is shown, Other last', async () => {
    seriesOf = [
      { key: { src_as: 64496 }, other: false, values: [1, 1, 1] },
      { key: { src_as: 64511 }, other: false, values: [5, 5, 5] },
      { key: null, other: true, values: [9, 9, 9] },
    ]
    const { w } = await explorer()
    expect(w.findAll('tbody tr').map((tr) => tr.find('td').text())).toEqual(['AS64511', 'AS64496', 'Other'])
  })

  it('averages from where the stored flows begin', async () => {
    complete = { from: '2026-12-01T13:01:00Z', to: '2026-12-01T13:03:00Z' }
    seriesOf = [{ key: { src_as: 64496 }, other: false, values: [0, 4e9, 6e9] }]
    expect((await explorer()).w.find('tbody tr').text()).toContain('5.00 Gb/s')
  })

  it('tells a filter that kept nothing from a range with nothing in it, and draws no empty table', async () => {
    seriesOf = []
    const plain = (await explorer()).w
    expect(plain.find('[data-no-traffic]').text()).toBe('Nothing was sent in this range.')
    expect(plain.find('.answer .wrap').exists()).toBe(false)
    const filter = { dimension: 'src_as' as const, op: 'in' as const, values: [64496] }
    expect((await explorer({ ...DEFAULT_QUERY, filter })).w.find('[data-no-traffic]').text()).toBe('No traffic in this range matched the filter.')
  })

  it('leaves out a split no flow has, and says so in place of the API error', async () => {
    const { w } = await explorer({ ...DEFAULT_QUERY, dimensions: ['src_ip', 'src_as'] as never })
    expect(w.find('[data-link-problem]').text()).toContain('splits by src_ip')
    expect(lastBody('/v1/query/timeseries')).toMatchObject({ dimensions: ['src_as'] })
  })

  it('moves the focus into the filter editor, and back to its button after', async () => {
    const { w } = await explorer()
    await w.find('[data-add-filter]').trigger('click')
    expect(document.activeElement).toBe(w.find('[data-dim]').element)
    await w.find('[data-filter-editor]').trigger('keydown', { key: 'Escape' })
    await flushPromises()
    expect(document.activeElement).toBe(w.find('[data-add-filter]').element)
  })
})
