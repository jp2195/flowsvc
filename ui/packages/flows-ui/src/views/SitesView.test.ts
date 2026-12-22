import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { PiniaColada } from '@pinia/colada'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { configureClient } from '../api/client'
import { routes } from '../routes'
import { decode, encode, type ExplorerQuery } from '../lib/explorer'
import SitesView from './SitesView.vue'

const catalog = {
  dimensions: [{ name: 'proto', type: 'integer', ops: ['in', 'not_in'], rollup: true, description: 'Protocol.' }],
  metrics: ['bps'],
  granularities: [{ name: '1m', seconds: 60 }],
  max_raw_range_seconds: 604800,
}

let pairs: [string, string, number][]
let failing: boolean
let asked: { path: string; body?: Record<string, unknown> }[]
beforeEach(() => {
  pairs = [
    ['', '', 9e9],
    ['ams1', 'fra1', 3e8],
    ['fra1', 'ams1', 1e8],
    ['ams1', 'ams1', 2e8],
    ['', 'ams1', 5e7],
  ]
  failing = false
  asked = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (req: Request) => {
      const url = new URL(req.url)
      const body = req.method === 'POST' ? ((await req.json()) as Record<string, unknown>) : undefined
      asked.push({ path: url.pathname, body })
      const json = (status: number, b: unknown) => new Response(JSON.stringify(b), { status, headers: { 'Content-Type': 'application/json' } })
      if (url.pathname === '/v1/dimensions') return json(200, catalog)
      if (url.pathname === '/v1/query/topn') {
        if (failing) return json(422, { error: { code: 'limit_exceeded', message: 'the query read too many rows' } })
        const rows = pairs.map(([src_site, dst_site, value]) => ({ key: { src_site, dst_site }, value }))
        return json(200, {
          data: { rows, other: null, total: pairs.reduce((s, p) => s + p[2], 0) },
          meta: { q: 'x', source: 'rollup_1m', metric: body!.metric, dimensions: body!.dimensions, time_range: body!.time_range, complete_range: body!.time_range },
        })
      }
      return json(404, { error: { code: 'not_found', message: 'no' } })
    }),
  )
})
afterEach(() => vi.unstubAllGlobals())

async function screen(query: Record<string, string> = {}, q?: Partial<ExplorerQuery>) {
  configureClient({ apiBase: window.location.origin, token: () => 't', onUnauthorized: () => {} })
  const router = createRouter({ history: createMemoryHistory(), routes })
  const full = q ? { ...query, q: encode({ metric: 'bps', dimensions: [], limit: 6, ...q }) } : query
  await router.push({ name: 'flows-sites', query: full })
  const w = mount(SitesView, { global: { plugins: [createPinia(), PiniaColada, router] } })
  await flushPromises()
  return { w, router }
}

const topn = () => asked.filter((a) => a.path === '/v1/query/topn')
const text = (els: { text(): string }[]) => els.map((e) => e.text())

describe('SitesView', () => {
  it('asks for src_site by dst_site over the last hour and draws the matrix, No site last', async () => {
    const { w } = await screen()
    expect(topn()).toHaveLength(1)
    expect(topn()[0].body).toMatchObject({ metric: 'bps', dimensions: ['src_site', 'dst_site'], limit: 1000, filter: null })
    expect(text(w.findAll('[data-source]'))).toEqual(['ams1', 'fra1', 'No site'])
    expect(text(w.findAll('[data-dest]'))).toEqual(['ams1', 'fra1', 'No site'])
    expect(w.get('[data-cell="ams1>fra1"]').text()).toBe('300 Mb/s')
    expect(w.get('[data-total]').text()).toBe('9.65 Gb/s')
    expect(text(w.findAll('[data-row-total]'))).toEqual(['500 Mb/s', '100 Mb/s', '9.05 Gb/s'])
    // The shade is set by the busiest pair of known sites, not by No site.
    expect(w.get('[data-matrix-note]').text()).toContain('The darkest shade is 300 Mb/s, the busiest pair of two known sites')
    expect(w.find('[data-no-sites]').exists()).toBe(false)
  })

  it('opens a cell: what it sent, what came back, and links to chart and list the pair', async () => {
    const { w, router } = await screen()
    await w.get('[data-cell="ams1>fra1"]').trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.query).toMatchObject({ src: 'ams1', dst: 'fra1' })
    expect(w.get('[data-cell="ams1>fra1"]').attributes('aria-pressed')).toBe('true')
    expect(w.get('[data-pair-value]').text()).toBe('300 Mb/s')
    expect(w.get('[data-pair-back]').text()).toBe('100 Mb/s')

    const over = new URL(w.get('[data-pair-over-time]').attributes('href')!, 'http://x')
    expect(over.pathname).toBe('/flows/explore')
    expect(over.searchParams.get('view')).toBe('time')
    const q = decode(over.searchParams.get('q')).query
    expect(q.dimensions).toEqual([])
    expect(q.filter).toEqual({
      and: [
        { dimension: 'src_site', op: 'in', values: ['ams1'] },
        { dimension: 'dst_site', op: 'in', values: ['fra1'] },
      ],
    })
    const flows = new URL(w.get('[data-pair-flows]').attributes('href')!, 'http://x')
    expect(flows.pathname).toBe('/flows/search')
    expect(decode(flows.searchParams.get('q')).query.filter).toEqual(q.filter)

    // Picking it again, or Close, puts it away.
    await w.get('[data-cell="ams1>fra1"]').trigger('click')
    await flushPromises()
    expect(w.find('[data-pair-detail]').exists()).toBe(false)
    expect(router.currentRoute.value.query.src).toBeUndefined()
  })

  it('opens a picked cell from a link, No site included, and a site to itself reads as within', async () => {
    let { w } = await screen({ src: '', dst: 'ams1' })
    expect(w.get('[data-pair-detail] h3').text()).toBe('No site → ams1')
    expect(w.get('[data-pair-value]').text()).toBe('50.0 Mb/s')
    expect(w.get('[data-pair-back]').text()).toBe('nothing')
    w.unmount()
    ;({ w } = await screen({ src: 'ams1', dst: 'ams1' }))
    expect(w.find('[data-pair-back]').exists()).toBe(false)
    expect(w.get('[data-pair-detail]').text()).toContain('traffic that stayed inside the site')
  })

  it('keeps the range, measure and filter from q, and adds the pair to the filter it hands on', async () => {
    const tcp = { dimension: 'proto' as const, op: 'in' as const, values: [6] }
    const time_range = { from: '2026-12-20T00:00:00Z', to: '2026-12-21T00:00:00Z' }
    const { w } = await screen({ src: 'ams1', dst: 'fra1' }, { time_range, metric: 'bytes', filter: tcp })
    expect(topn()[0].body).toMatchObject({ time_range, metric: 'bytes', filter: tcp })
    expect(w.find('[data-pinned]').exists()).toBe(true)
    const q = decode(new URL(w.get('[data-pair-flows]').attributes('href')!, 'http://x').searchParams.get('q')).query
    expect(q.time_range).toEqual(time_range)
    expect(q.metric).toBe('bytes')
    expect((q.filter as { and: unknown[] }).and[0]).toEqual(tcp)
  })

  it('changes the measure through the URL', async () => {
    const { w, router } = await screen()
    await w.findAll('[data-metric] button').find((b) => b.text() === 'Packets/s')!.trigger('click')
    await flushPromises()
    expect(decode(router.currentRoute.value.query.q as string).query.metric).toBe('pps')
    expect(topn().at(-1)!.body!.metric).toBe('pps')
  })

  it('says so when no traffic has a site, and when nothing was sent', async () => {
    pairs = [['', '', 9e9]]
    let { w } = await screen()
    expect(w.get('[data-no-sites]').text()).toContain('No flow in this range came from or went to a known site')
    w.unmount()
    pairs = []
    ;({ w } = await screen())
    expect(w.get('[data-empty]').text()).toBe('Nothing was sent in this range.')
    expect(w.find('[data-matrix]').exists()).toBe(false)
  })

  it("shows flow-api's sentence when the query fails", async () => {
    failing = true
    const { w } = await screen()
    expect(w.get('[data-problem]').text()).toBe('the query read too many rows')
  })
})
