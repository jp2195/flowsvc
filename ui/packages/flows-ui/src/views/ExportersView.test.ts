import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { PiniaColada } from '@pinia/colada'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { configureClient } from '../api/client'
import { routes } from '../routes'
import { decode } from '../lib/explorer'
import ExportersView from './ExportersView.vue'

const now = Date.now()
const iso = (secondsAgo: number) => new Date(now - secondsAgo * 1000).toISOString()
const exporter = (ip: string, over: Record<string, unknown> = {}) => ({
  exporter_ip: ip, name: '', site: '', state: 'sending', flow_types: ['ipfix'], sampling_rates: [1000],
  flows_per_second: 1000, bytes_per_second: 1e9, last_seen: iso(1), collector_id: 'c1', last_datagram: iso(1),
  templates: 6, decode_errors: 0, template_misses: 0, ...over,
})
const answer = {
  data: [
    exporter('192.0.2.1', { name: 'edge1-ams1', site: 'ams1', flows_per_second: 18200 }),
    exporter('192.0.2.34', { name: 'edge2-lon2', site: 'lon2', state: 'silent', flows_per_second: 3, last_datagram: iso(840), flow_types: [], sampling_rates: [] }),
    exporter('192.0.2.97', { state: 'no_sampling_rate', sampling_rates: [0, 512], flows_per_second: 3100 }),
    exporter('198.51.100.1', { name: 'edge1-sfo1', site: 'sfo1', state: 'missing_templates', decode_errors: 1203, templates: null }),
  ],
  meta: {
    time_range: { from: iso(3600), to: iso(0) },
    recent_range: { from: iso(600), to: iso(0) },
    collectors: { configured: 2, answered: 1 },
  },
}

let asked: URL[]
beforeEach(() => {
  asked = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (req: Request) => {
      const url = new URL(req.url)
      asked.push(url)
      return new Response(JSON.stringify(answer), { status: 200, headers: { 'Content-Type': 'application/json' } })
    }),
  )
})
afterEach(() => vi.unstubAllGlobals())

async function screen(query: Record<string, string> = {}) {
  configureClient({ apiBase: window.location.origin, token: () => 't', onUnauthorized: () => {} })
  const router = createRouter({ history: createMemoryHistory(), routes })
  await router.push({ path: '/flows/exporters', query })
  const w = mount(ExportersView, { global: { plugins: [createPinia(), PiniaColada, router] } })
  await flushPromises()
  return { w, router }
}

const names = (w: Awaited<ReturnType<typeof screen>>['w']) => w.findAll('tbody tr').map((tr) => tr.find('.ip').text())

describe('ExportersView', () => {
  it('sums the fleet up: who is sending, how fast, which collectors answered, what is unscaled', async () => {
    const { w } = await screen()
    const tiles = w.findAll('.tile-grid > *').map((t) => t.text())
    expect(tiles[0]).toContain('3 / 4')
    expect(tiles[0]).toContain('1 silent')
    expect(tiles[2]).toContain('1 / 2')
    expect(tiles[2]).toContain('missing for the rest')
    expect(tiles[3]).toContain('1')
  })

  it('claims nothing about the fleet before the first answer', async () => {
    vi.stubGlobal('fetch', vi.fn(() => new Promise(() => {})))
    const { w } = await screen()
    expect(w.find('.tile-grid').text()).not.toContain('0 / 0')
    expect(w.find('.tile-grid').text()).not.toContain('none silent')
  })

  it('lists the exporters that need attention first: silent, then the warnings', async () => {
    const { w } = await screen()
    expect(names(w)).toEqual(['192.0.2.34', '198.51.100.1', '192.0.2.97', '192.0.2.1'])
    expect(w.findAll('[data-state]').map((s) => s.text())).toEqual(['Silent', 'Missing templates', 'No sampling rate', 'Sending'])
    expect(w.findAll('tbody tr')[0].text()).toContain('14 min ago')
  })

  it('reads a row the way an operator does', async () => {
    const { w } = await screen()
    const unscaled = w.findAll('tbody tr')[2].text()
    expect(unscaled).toContain('no name')
    expect(unscaled).toContain('not sent, 1:512')
    expect(w.findAll('tbody tr')[1].text()).toContain('1,203')
  })

  it('keeps the window, the filter and the finder in the URL', async () => {
    const { w, router } = await screen()
    await w.find('[data-range] button[value="24h"]').trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.query.window).toBe('24h')
    expect(asked.at(-1)!.searchParams.get('window')).toBe('24h')
    await w.find('[data-show=attention]').trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.query.show).toBe('attention')
    expect(names(w)).not.toContain('192.0.2.1')
    await w.find('[data-find]').setValue('sfo')
    await flushPromises()
    expect(names(w)).toEqual(['198.51.100.1'])
  })

  it('says the filter emptied the table, not the network', async () => {
    const { w } = await screen({ find: 'nowhere' })
    expect(w.find('[data-filtered-empty]').text()).toContain('hiding 4 rows')
  })

  it("opens an exporter in the Explorer, split by its input interfaces", async () => {
    const { w } = await screen({ window: '6h' })
    const href = w.find('tbody tr a').attributes('href')!
    const q = decode(new URL(href, 'http://x').searchParams.get('q')).query
    expect(q).toMatchObject({ window: '6h', dimensions: ['in_if'], filter: { dimension: 'exporter_ip', op: 'in', values: ['192.0.2.34'] } })
  })
})
