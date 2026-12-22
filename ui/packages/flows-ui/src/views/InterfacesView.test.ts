import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { PiniaColada } from '@pinia/colada'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { configureClient } from '../api/client'
import { routes } from '../routes'
import { decode } from '../lib/explorer'
import InterfacesView from './InterfacesView.vue'

const now = Date.now()
const iso = (secondsAgo: number) => new Date(now - secondsAgo * 1000).toISOString()
const range = { time_range: { from: iso(3600), to: iso(0) } }

const exporter = {
  data: {
    exporter_ip: '192.0.2.1', name: 'edge1-ams1', site: 'ams1', state: 'sending', flow_types: ['ipfix'], sampling_rates: [1000],
    flows_per_second: 18200, bytes_per_second: 1e9, last_seen: iso(1), collector_id: 'c1', last_datagram: iso(1),
    templates: 6, decode_errors: 0, template_misses: 0,
    series: { granularity: '1m', timestamps: [iso(120), iso(60)], flows_per_second: [18000, 18400] },
  },
  meta: { ...range, recent_range: { from: iso(600), to: iso(0) }, collectors: { configured: 1, answered: 1 } },
}
const iface = (if_index: number, over: Record<string, unknown> = {}) => ({
  if_index, name: '', description: '', speed_bps: null, in_bps: 1e8, out_bps: 2e8, in_bps_p95: 1.5e8, out_bps_p95: 3e8,
  in_utilization: null, out_utilization: null, ...over,
})
const interfaces = {
  data: [
    iface(531, { name: 'et-0/0/1', description: 'transit: AS64500', speed_bps: 1e11, in_bps: 6.1e10, in_bps_p95: 9.3e10, in_utilization: 0.93, out_utilization: 0.31 }),
    iface(532, { name: 'et-0/0/2', speed_bps: 1e10, in_utilization: 0.015, out_utilization: 0.72 }),
    iface(77),
  ],
  meta: { exporter_ip: '192.0.2.1', ...range },
}
const timeseries = (body: Record<string, unknown>) => ({
  data: {
    timestamps: [iso(120), iso(60)],
    series: [
      { key: { src_addr: '198.51.100.7' }, other: false, values: [4e9, 5e9] },
      { key: null, other: true, values: [1e9, 1e9] },
    ],
  },
  meta: { q: 'x', source: 'raw', granularity: body.granularity, metric: body.metric, dimensions: body.dimensions, time_range: body.time_range, complete_range: body.time_range },
})

let asked: { path: string; search: URLSearchParams; body?: Record<string, unknown> }[]
let silent: boolean
beforeEach(() => {
  asked = []
  silent = false
  vi.stubGlobal(
    'fetch',
    vi.fn(async (req: Request) => {
      const url = new URL(req.url)
      const body = req.method === 'POST' ? ((await req.json()) as Record<string, unknown>) : undefined
      asked.push({ path: url.pathname, search: url.searchParams, body })
      const json = (status: number, b: unknown) => new Response(JSON.stringify(b), { status, headers: { 'Content-Type': 'application/json' } })
      if (silent && url.pathname.startsWith('/v1/exporters/'))
        return json(404, { error: { code: 'not_found', message: 'exporter 192.0.2.1 sent no flows in the window' } })
      if (url.pathname === '/v1/exporters/192.0.2.1') return json(200, exporter)
      if (url.pathname === '/v1/exporters/192.0.2.1/interfaces') return json(200, interfaces)
      if (url.pathname === '/v1/query/timeseries') return json(200, timeseries(body!))
      return json(404, { error: { code: 'not_found', message: 'no' } })
    }),
  )
})
afterEach(() => vi.unstubAllGlobals())

async function screen(query: Record<string, string> = {}) {
  configureClient({ apiBase: window.location.origin, token: () => 't', onUnauthorized: () => {} })
  const router = createRouter({ history: createMemoryHistory(), routes })
  await router.push({ name: 'flows-exporter', params: { ip: '192.0.2.1' }, query })
  const w = mount(InterfacesView, { global: { plugins: [createPinia(), PiniaColada, router] } })
  await flushPromises()
  return { w, router }
}

const rows = (w: Awaited<ReturnType<typeof screen>>['w']) => w.findAll('[data-interfaces] tbody tr')
const lastSeries = () => asked.filter((a) => a.path === '/v1/query/timeseries').at(-1)!.body!

describe('InterfacesView', () => {
  it('names the exporter and sums its interfaces up', async () => {
    const { w } = await screen()
    expect(w.find('h1').text()).toBe('edge1-ams1')
    expect(w.find('[data-facts]').text()).toContain('192.0.2.1')
    expect(w.find('[data-state]').text()).toBe('Sending')
    const tiles = w.findAll('.tile-grid > *').map((t) => t.text())
    expect(tiles[1]).toContain('3')
    expect(tiles[1]).toContain('2 named')
    expect(tiles[2]).toContain('93%')
    expect(tiles[2]).toContain('et-0/0/1')
    expect(tiles[3]).toContain('1')
  })

  it('reads each interface against its line rate, and says when it has none', async () => {
    const { w } = await screen()
    const list = rows(w)
    expect(list[0].text()).toContain('100G')
    expect(list[0].text()).toContain('transit: AS64500')
    expect(list[0].find('[data-util] .pct.bad').text()).toBe('93%')
    expect(list[1].find('[data-util] .pct.warn').text()).toBe('72%')
    expect(list[1].find('[data-util] .pct:not(.warn)').text()).toBe('1.5%')
    expect(list[2].text()).toContain('ifIndex 77')
    expect(list[2].text()).toContain('no line rate')
  })

  it('opens on the busiest interface: its traffic in, by source address', async () => {
    const { w } = await screen()
    expect(rows(w)[0].attributes('aria-selected')).toBe('true')
    expect(w.find('[data-detail] h2').text()).toContain('et-0/0/1')
    expect(lastSeries()).toMatchObject({
      metric: 'bps',
      dimensions: ['src_addr'],
      filter: { and: [{ dimension: 'exporter_ip', values: ['192.0.2.1'] }, { dimension: 'in_if', values: [531] }] },
    })
    expect(w.find('[data-detail]').text()).toContain('198.51.100.7')
  })

  it('keeps the interface, the direction and the split in the URL', async () => {
    const { w, router } = await screen()
    await w.findAll('[data-pick]')[1].trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.query.if).toBe('532')
    await w.find('[data-dir=out]').trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.query.dir).toBe('out')
    await w.find('[data-by]').setValue('dst_as')
    await flushPromises()
    expect(router.currentRoute.value.query.by).toBe('dst_as')
    expect(lastSeries()).toMatchObject({ dimensions: ['dst_as'], filter: { and: [{}, { dimension: 'out_if', values: [532] }] } })
    expect(rows(w)[1].attributes('aria-selected')).toBe('true')
  })

  it('asks for the window it shows, and opens the same view in the Explorer', async () => {
    const { w } = await screen({ window: '6h', if: '77', dir: 'out' })
    expect(asked.find((a) => a.path.endsWith('/interfaces'))!.search.get('window')).toBe('6h')
    const href = w.find('[data-explore]').attributes('href')!
    const q = decode(new URL(href, 'http://x').searchParams.get('q')).query
    expect(q).toMatchObject({ window: '6h', dimensions: ['src_addr'], filter: { and: [{}, { dimension: 'out_if', values: [77] }] } })
  })

  it('finds an interface by name, ifIndex or description, and says what the finder hid', async () => {
    const { w, router } = await screen()
    await w.find('[data-find]').setValue('transit')
    await flushPromises()
    expect(router.currentRoute.value.query.find).toBe('transit')
    expect(rows(w)).toHaveLength(1)
    await w.find('[data-find]').setValue('77')
    await flushPromises()
    expect(rows(w).map((r) => r.find('.name').text())).toEqual(['ifIndex 77'])
    await w.find('[data-find]').setValue('nowhere')
    await flushPromises()
    expect(w.text()).toContain('hiding 3 rows')
  })

  it("says an exporter sent nothing as an answer, not as a failure", async () => {
    silent = true
    const { w } = await screen()
    expect(w.find('[data-error]').exists()).toBe(false)
    expect(w.find('[data-absent]').text()).toContain('No flow from 192.0.2.1 in the last hour')
    expect(w.find('[data-interfaces]').exists()).toBe(false)
  })
})
