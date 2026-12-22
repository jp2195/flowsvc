import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { PiniaColada } from '@pinia/colada'
import { afterEach, describe, expect, it, vi } from 'vitest'
import AboutView from './AboutView.vue'
import { configureClient } from '../api/client'

const catalog = {
  dimensions: [
    { name: 'src_as', type: 'integer', ops: ['in', 'not_in'], rollup: true, description: 'Source AS.' },
    { name: 'src_port', type: 'integer', ops: ['in', 'not_in'], rollup: false, description: 'Source port.' },
  ],
  metrics: ['bytes'],
  granularities: [{ name: '1m', seconds: 60 }],
  max_raw_range_seconds: 604800,
}
const module = { id: 'flows', title: 'Flows', version: 'v0.4.0', api_base: '/v1', ui_entry: '/flows', capabilities: ['exports'] }

function serve(answers: Record<string, [number, unknown]>) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (req: Request) => {
      const [status, body] = answers[new URL(req.url).pathname] ?? [404, { error: { code: 'not_found', message: 'no' } }]
      return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
    }),
  )
}

async function about() {
  configureClient({ apiBase: window.location.origin, token: () => 't', onUnauthorized: () => {} })
  const w = mount(AboutView, { global: { plugins: [createPinia(), PiniaColada] } })
  await flushPromises()
  return w
}

afterEach(() => vi.unstubAllGlobals())

describe('AboutView', () => {
  it('lists the catalog and the module facts', async () => {
    serve({ '/v1/module': [200, module], '/v1/dimensions': [200, catalog] })
    const w = await about()
    expect(w.findAll('tbody tr').map((tr) => tr.find('td').text())).toEqual(['Source AS', 'Source port'])
    expect(w.findAll('tbody tr')[1].text()).toContain('src_port')
    expect(w.findAll('tbody tr')[1].text()).toContain('raw only')
    expect(w.find('[data-count-version] dd').text()).toBe('v0.4.0')
    expect(w.find('[data-count-raw-range] dd').text()).toBe('7 d')
    expect(w.find('[data-capabilities]').text()).toContain('exports')
  })

  it("shows flow-api's own sentence when the catalog fails, not an empty table", async () => {
    serve({
      '/v1/module': [200, module],
      '/v1/dimensions': [429, { error: { code: 'rate_limited', message: 'this tenant is over its request limit' } }],
    })
    const w = await about()
    expect(w.find('[role=alert]').text()).toBe('this tenant is over its request limit')
    expect(w.find('[data-empty]').exists()).toBe(false)
  })
})
