import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { PiniaColada } from '@pinia/colada'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { configureClient } from '../api/client'
import { routes } from '../routes'
import { decode, encode, type ExplorerQuery } from '../lib/explorer'
import FlowSearchView from './FlowSearchView.vue'

const catalog = {
  dimensions: [{ name: 'dst_port', type: 'integer', ops: ['in', 'not_in'], rollup: false, description: 'Destination port.' }],
  metrics: ['bps'],
  granularities: [{ name: '1m', seconds: 60 }],
  max_raw_range_seconds: 604800,
}

const flow = (over: Record<string, unknown> = {}) => ({
  ts: '2026-12-21T02:07:04.705137089Z', flow_start: '2026-12-21T02:06:06.834Z', flow_end: '2026-12-21T02:07:04.704Z',
  exporter_ip: '192.0.2.1', exporter_name: 'edge1-ams1', exporter_site: 'ams1', flow_type: 'ipfix',
  src_addr: '203.0.113.186', dst_addr: '198.51.100.49', src_port: 20123, dst_port: 443, proto: 6, tcp_flags: 0x12,
  bytes: 4_522_000, packets: 14_000, sampling_rate: 1000, in_if: 531, out_if: 532, src_as: 64502, dst_as: 64507,
  src_site: 'ams1', dst_site: '', src_role: 'customer', dst_role: '', next_hop: '::', src_vlan: 0, dst_vlan: 0, ...over,
})
const PAGES: Record<string, { data: unknown[]; next: string | null }> = {
  '': { data: [flow(), flow({ src_addr: '2001:db8::7', dst_addr: '2001:db8::9', proto: 17, tcp_flags: 0 })], next: 'c2' },
  c2: { data: [flow({ src_addr: '192.0.2.200', proto: 1, src_port: 0, dst_port: 0, tcp_flags: 0 })], next: null },
}

const exportOf = (state: string, over: Record<string, unknown> = {}) => ({
  data: {
    id: 'e1', state, format: 'csv', time_range: { from: '2026-12-21T01:00:00Z', to: '2026-12-21T02:00:00Z' }, filter: null,
    created_by: 'ops', created_at: '2026-12-21T02:00:00Z', started_at: null, finished_at: null,
    object_key: null, rows: null, bytes: null, error: null, ...over,
  },
})

let asked: { method: string; path: string; search: URLSearchParams; body?: Record<string, unknown> }[]
let capabilities: string[]
let links: { id: string; url: string }[]
let exportStates: ReturnType<typeof exportOf>[]
let startFails: boolean
beforeEach(() => {
  // Times gain their date when the range spans midnight UTC, so the last
  // hour must not.
  vi.setSystemTime('2026-12-21T02:30:00Z')
  asked = []
  capabilities = []
  links = []
  exportStates = []
  startFails = false
  vi.stubGlobal(
    'fetch',
    vi.fn(async (req: Request) => {
      const url = new URL(req.url)
      const body = req.method === 'POST' ? ((await req.json()) as Record<string, unknown>) : undefined
      asked.push({ method: req.method, path: url.pathname, search: url.searchParams, body })
      const json = (status: number, b: unknown) => new Response(JSON.stringify(b), { status, headers: { 'Content-Type': 'application/json' } })
      if (url.pathname === '/v1/dimensions') return json(200, catalog)
      if (url.pathname === '/v1/module')
        return json(200, { id: 'flows', title: 'Flows', version: 'dev', api_base: '/v1', ui_entry: null, capabilities, links })
      if (url.pathname === '/v1/flows') {
        const page = PAGES[url.searchParams.get('cursor') ?? '']
        const tr = { from: url.searchParams.get('from'), to: url.searchParams.get('to') }
        return json(200, { data: page.data, meta: { next_cursor: page.next, time_range: tr } })
      }
      if (url.pathname === '/v1/exports' && req.method === 'POST') {
        if (startFails) return json(503, { error: { code: 'unavailable', message: 'this server has no export storage' } })
        return json(202, exportOf('queued', { format: body!.format }))
      }
      if (url.pathname === '/v1/exports') return json(200, { data: [] })
      if (url.pathname === '/v1/exports/e1') return json(200, exportStates.length > 1 ? exportStates.shift() : exportStates[0])
      return json(404, { error: { code: 'not_found', message: 'no' } })
    }),
  )
})
afterEach(() => {
  vi.unstubAllGlobals()
  vi.useRealTimers()
})

async function screen(q?: Partial<ExplorerQuery>) {
  configureClient({ apiBase: window.location.origin, token: () => 't', onUnauthorized: () => {} })
  const router = createRouter({ history: createMemoryHistory(), routes })
  await router.push({ name: 'flows-search', query: q ? { q: encode({ metric: 'bps', dimensions: [], limit: 6, ...q }) } : {} })
  const w = mount(FlowSearchView, { global: { plugins: [createPinia(), PiniaColada, router] } })
  await flushPromises()
  return { w, router }
}

const rows = (w: Awaited<ReturnType<typeof screen>>['w']) => w.findAll('[data-flows] tbody tr')
const flowAsks = () => asked.filter((a) => a.path === '/v1/flows')

describe('FlowSearchView', () => {
  it('counts no flows before the first answer', async () => {
    vi.stubGlobal('fetch', vi.fn(() => new Promise(() => {})))
    expect((await screen()).w.find('[data-shown]').exists()).toBe(false)
  })

  it('asks for the last hour of flows, a hundred at a time, with no filter, and lists them', async () => {
    const { w } = await screen()
    const [a] = flowAsks()
    expect(a.search.get('limit')).toBe('100')
    expect(a.search.has('filter')).toBe(false)
    expect(a.search.has('cursor')).toBe(false)
    expect(Date.parse(a.search.get('to')!) - Date.parse(a.search.get('from')!)).toBe(3_600_000)

    expect(rows(w)).toHaveLength(2)
    const cells = rows(w)[0].findAll('td').map((td) => td.text())
    expect(cells).toEqual(['02:07:04.705', 'edge1-ams1', '203.0.113.186:20123', '198.51.100.49:443', 'TCP', '4.52 MB', '531 → 532', 'AS64502 → AS64507'])
    expect(rows(w)[1].text()).toContain('[2001:db8::7]:20123')
    expect(w.find('[data-shown]').text()).toBe('2 flows, newest first')
  })

  it('sends the filter as JSON in one parameter', async () => {
    const filter = { dimension: 'dst_port' as const, op: 'in' as const, values: [443] }
    const { w } = await screen({ window: '6h', filter })
    expect(JSON.parse(flowAsks()[0].search.get('filter')!)).toEqual(filter)
    expect(w.find('[data-condition]').text()).toContain('Destination port')
  })

  it('links ASNs and filtered prefixes to the routing module only while discovery lists it', async () => {
    const filter = { and: [
      { dimension: 'dst_addr' as const, op: 'in_cidr' as const, values: ['198.51.100.0/24', '2001:db8::/32'] },
      { dimension: 'src_as' as const, op: 'in' as const, values: [64502] },
      { dimension: 'dst_port' as const, op: 'in' as const, values: [443] },
    ] }
    const off = await screen({ filter })
    expect(off.w.findAll('[data-out-link]')).toHaveLength(0)
    expect(rows(off.w)[0].text()).toContain('AS64502 → AS64507')
    off.w.unmount()

    links = [{ id: 'bmp', url: 'https://elsewhere.example' }, { id: 'routing', url: 'https://vantage.example.com' }]
    const { w } = await screen({ filter })
    const hrefs = (el: ReturnType<typeof w.find>) => el.findAll('[data-out-link]').map((a) => a.attributes('href'))
    const [cidr, asn, port] = w.findAll('[data-condition]')
    expect(hrefs(cidr)).toEqual(['https://vantage.example.com/routing/prefix/198.51.100.0/24', 'https://vantage.example.com/routing/prefix/2001:db8::/32'])
    expect(cidr.text()).toContain('198.51.100.0/24, 2001:db8::/32')
    expect(hrefs(asn)).toEqual(['https://vantage.example.com/routing/as/64502'])
    expect(hrefs(port)).toEqual([])
    expect(hrefs(rows(w)[0].find('td:last-child'))).toEqual(['https://vantage.example.com/routing/as/64502', 'https://vantage.example.com/routing/as/64507'])
    const a = rows(w)[0].find('[data-out-link]')
    expect(a.attributes('target')).toBe('_blank')
    expect(a.attributes('rel')).toContain('noopener')

    // The picked flow's AS line links too; the empty AS of the third row does not.
    await rows(w)[0].find('[data-pick-flow]').trigger('click')
    expect(hrefs(w.find('[data-flow-detail]'))).toHaveLength(2)
  })

  it('loads the next page with the cursor and the same range, and says when there are no more', async () => {
    const { w } = await screen()
    await w.find('[data-more]').trigger('click')
    await flushPromises()
    const [first, second] = flowAsks()
    expect(second.search.get('cursor')).toBe('c2')
    expect(second.search.get('from')).toBe(first.search.get('from'))
    expect(second.search.get('to')).toBe(first.search.get('to'))
    expect(rows(w)).toHaveLength(3)
    // ICMP has no ports.
    expect(rows(w)[2].findAll('td')[2].text()).toBe('192.0.2.200')
    expect(w.find('[data-more]').exists()).toBe(false)
    expect(w.find('[data-flows]').text()).toContain('That is every flow that matched.')
  })

  it('shows every field of a picked flow, and closes it', async () => {
    const { w } = await screen()
    await rows(w)[0].find('[data-pick-flow]').trigger('click')
    const detail = w.find('[data-flow-detail]')
    expect(detail.find('h3').text()).toBe('203.0.113.186:20123 → 198.51.100.49:443')
    const text = detail.text()
    expect(text).toContain('edge1-ams1 (192.0.2.1)')
    expect(text).toContain('IPFIX')
    expect(text).toContain('SYN ACK')
    expect(text).toContain('1:1000')
    expect(text).toContain('4.52 MB (4,522,000), 14,000 packets')
    expect(rows(w)[0].classes()).toContain('picked')
    await w.find('[data-close-detail]').trigger('click')
    expect(w.find('[data-flow-detail]').exists()).toBe(false)
  })

  it('puts the day in front of each time when the range covers more than one', async () => {
    const { w } = await screen({ window: '7d' })
    expect(rows(w)[0].find('td').text()).toBe('21 Dec 02:07:04.705')
  })

  it('refuses a range longer than raw flows answer, and asks nothing', async () => {
    const { w } = await screen({ time_range: { from: '2026-11-01T00:00:00Z', to: '2026-12-01T00:00:00Z' } })
    expect(w.find('[data-too-long]').text()).toContain('at most 7 days')
    expect(flowAsks()).toHaveLength(0)
    expect(w.find('[data-pinned]').exists()).toBe(true)
  })

  it('links to the Explorer with the same range and filter', async () => {
    const filter = { dimension: 'dst_port' as const, op: 'in' as const, values: [443] }
    const { w } = await screen({ window: '24h', filter })
    const href = w.find('[data-open-explorer]').attributes('href')!
    const q = decode(new URL(href, 'http://x').searchParams.get('q')).query
    expect(q).toMatchObject({ window: '24h', filter })
  })

  it('offers no export when this deployment has no export storage', async () => {
    const { w } = await screen()
    expect(w.find('[data-export]').exists()).toBe(false)
  })

  it('starts an export of these flows and follows it until it is written', async () => {
    capabilities = ['exports']
    exportStates = [exportOf('running'), exportOf('done', { object_key: 'default/2026-12-21/e1.csv', rows: 3, bytes: 1200 })]
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    const filter = { dimension: 'dst_port' as const, op: 'in' as const, values: [443] }
    const { w } = await screen({ filter })

    await w.find('[data-format]').setValue('csv')
    await w.find('[data-start-export]').trigger('click')
    await flushPromises()
    const post = asked.find((a) => a.method === 'POST' && a.path === '/v1/exports')!
    const [first] = flowAsks()
    expect(post.body).toEqual({ time_range: { from: first.search.get('from'), to: first.search.get('to') }, filter, format: 'csv' })
    expect(w.find('[data-export-state]').text()).toBe('Running')

    vi.advanceTimersByTime(2000)
    await flushPromises()
    expect(w.find('[data-export-state]').text()).toBe('Done')
    expect(w.find('[data-export-current]').text()).toContain('3 flows, 1.20 kB')
    expect(w.find('[data-export-key]').text()).toBe('default/2026-12-21/e1.csv')

    // Done: it stops asking.
    const polls = asked.filter((a) => a.path === '/v1/exports/e1').length
    vi.advanceTimersByTime(6000)
    await flushPromises()
    expect(asked.filter((a) => a.path === '/v1/exports/e1').length).toBe(polls)
  })

  it('says why an export failed', async () => {
    capabilities = ['exports']
    exportStates = [exportOf('failed', { error: 'the tenant export quota is used up' })]
    const { w } = await screen()
    await w.find('[data-start-export]').trigger('click')
    await flushPromises()
    expect(w.find('[data-export-state]').text()).toBe('Failed')
    expect(w.find('[data-export-current]').text()).toContain('the tenant export quota is used up')
  })

  it('says why an export could not start', async () => {
    capabilities = ['exports']
    startFails = true
    const { w } = await screen()
    await w.find('[data-start-export]').trigger('click')
    await flushPromises()
    expect(w.find('[data-export-problem]').text()).toContain('no export storage')
    expect(w.find('[data-export-current]').exists()).toBe(false)
  })
})
