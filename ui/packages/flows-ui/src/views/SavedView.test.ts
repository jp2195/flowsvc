import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { PiniaColada } from '@pinia/colada'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { configureClient } from '../api/client'
import { routes } from '../routes'
import SavedView from './SavedView.vue'
import SaveView from '../components/SaveView.vue'

interface Saved { id: string; name: string; link: string; created_by: string; created_at: string; updated_by: string; updated_at: string }
const row = (id: string, name: string, link: string): Saved => ({
  id, name, link, created_by: 'alice', created_at: '2026-12-20T09:00:00.000Z', updated_by: 'alice', updated_at: '2026-12-20T09:30:00.000Z',
})

let store: Saved[]
let refuse: string | undefined
let asked: { method: string; path: string; body?: Record<string, unknown> }[]
beforeEach(() => {
  store = [row('a1', 'all sites', '/flows/sites'), row('b2', 'Web, last day', '/flows/search?q=eyJ3aW5kb3ciOiIyNGgifQ')]
  refuse = undefined
  asked = []
  let n = 0
  vi.stubGlobal(
    'fetch',
    vi.fn(async (req: Request) => {
      const url = new URL(req.url)
      const body = ['POST', 'PUT'].includes(req.method) ? ((await req.json()) as Record<string, unknown>) : undefined
      asked.push({ method: req.method, path: url.pathname, body })
      const json = (status: number, b: unknown) => new Response(JSON.stringify(b), { status, headers: { 'Content-Type': 'application/json' } })
      if (refuse && req.method !== 'GET') return json(403, { error: { code: 'forbidden', message: refuse } })
      if (url.pathname === '/v1/saved-queries' && req.method === 'GET') return json(200, { data: store })
      if (url.pathname === '/v1/saved-queries' && req.method === 'POST') {
        const q = row(`n${++n}`, body!.name as string, body!.link as string)
        store = [...store, q]
        return json(201, { data: q })
      }
      const id = url.pathname.split('/').pop()!
      const q = store.find((x) => x.id === id)
      if (!q) return json(404, { error: { code: 'not_found', message: 'no' } })
      if (req.method === 'PUT') {
        Object.assign(q, { name: body!.name, link: body!.link, updated_by: 'lead' })
        return json(200, { data: q })
      }
      store = store.filter((x) => x !== q)
      return json(200, { data: q })
    }),
  )
})
afterEach(() => vi.unstubAllGlobals())

async function mountAt<T>(component: T, path: string) {
  configureClient({ apiBase: window.location.origin, token: () => 't', onUnauthorized: () => {} })
  const router = createRouter({ history: createMemoryHistory(), routes })
  await router.push(path)
  const w = mount(component as never, { global: { plugins: [createPinia(), PiniaColada, router] }, attachTo: document.body })
  await flushPromises()
  return { w, router }
}

describe('SavedView', () => {
  it('lists the saved queries, each a link to its view, with what it shows', async () => {
    const { w } = await mountAt(SavedView, '/flows/saved')
    const links = w.findAll('[data-open]')
    expect(links.map((l) => l.text())).toEqual(['all sites', 'Web, last day'])
    expect(links[1].attributes('href')).toBe('/flows/search?q=eyJ3aW5kb3ciOiIyNGgifQ')
    expect(w.text()).toContain('Flow search')
    expect(w.text()).toContain('last 24 hours')
    expect(w.text()).toContain('2 saved queries')
    w.unmount()
  })

  it('renames in place', async () => {
    const { w } = await mountAt(SavedView, '/flows/saved')
    await w.findAll('[data-rename]')[0].trigger('click')
    await w.get('[data-rename-input]').setValue('Every site')
    await w.get('form.rename').trigger('submit')
    await flushPromises()
    expect(asked.at(-2)).toMatchObject({ method: 'PUT', path: '/v1/saved-queries/a1', body: { name: 'Every site', link: '/flows/sites' } })
    expect(w.findAll('[data-open]')[0].text()).toBe('Every site')
    expect(w.find('[data-rename-input]').exists()).toBe(false)
    w.unmount()
  })

  it('deletes after asking, and undoes by saving the same name and link again', async () => {
    const { w } = await mountAt(SavedView, '/flows/saved')
    await w.findAll('[data-delete]')[1].trigger('click')
    expect(w.get('[data-confirm]').text()).toContain('Delete?')
    expect(asked.some((a) => a.method === 'DELETE')).toBe(false)
    await w.get('[data-delete-yes]').trigger('click')
    await flushPromises()
    expect(asked.some((a) => a.method === 'DELETE' && a.path === '/v1/saved-queries/b2')).toBe(true)
    expect(w.get('[data-deleted]').text()).toContain('Deleted “Web, last day”.')
    expect(w.findAll('[data-open]').map((l) => l.text())).toEqual(['all sites'])

    await w.get('[data-undo]').trigger('click')
    await flushPromises()
    expect(asked.find((a) => a.method === 'POST')?.body).toEqual({ name: 'Web, last day', link: '/flows/search?q=eyJ3aW5kb3ciOiIyNGgifQ' })
    expect(w.find('[data-deleted]').exists()).toBe(false)
    expect(w.findAll('[data-open]')).toHaveLength(2)
    w.unmount()
  })

  it("shows flow-api's reason when this token may not change one", async () => {
    refuse = 'only the token that saved this query, or one with role editor, may change or delete it'
    const { w } = await mountAt(SavedView, '/flows/saved')
    await w.findAll('[data-delete]')[0].trigger('click')
    await w.get('[data-delete-yes]').trigger('click')
    await flushPromises()
    expect(w.get('[data-action-problem]').text()).toBe(refuse)
    expect(w.findAll('[data-open]')).toHaveLength(2)
    w.unmount()
  })

  it('says how to save one when there are none', async () => {
    store = []
    const { w } = await mountAt(SavedView, '/flows/saved')
    expect(w.get('[data-none]').text()).toContain('Nothing saved yet')
    expect(w.find('[data-saved]').exists()).toBe(false)
    w.unmount()
  })
})

describe('SaveView', () => {
  it("saves the view's link under the suggested name, or one typed", async () => {
    const { w } = await mountAt(SaveView, '/flows/sites?src=lon1&dst=ams1')
    expect(w.get('[data-save-view]').text()).toBe('Save view')
    await w.get('[data-save-view]').trigger('click')
    expect((w.get('[data-save-name]').element as HTMLInputElement).value).toBe('Site to site: Bits/s, lon1 → ams1, last hour')
    expect(w.get('[data-save-hint]').text()).toContain('shows the latest each time')
    await w.get('[data-save-name]').setValue('  lon1 to ams1 ')
    await w.get('[data-save-form]').trigger('submit')
    await flushPromises()
    expect(asked.find((a) => a.method === 'POST')?.body).toEqual({ name: 'lon1 to ams1', link: '/flows/sites?src=lon1&dst=ams1' })
    expect(w.find('[data-save-form]').exists()).toBe(false)
    // The list is read again, and this view is in it.
    expect(w.get('[data-save-view]').text()).toBe('Saved')
    w.unmount()
  })

  it('says when this view is already saved, and shows why saving failed', async () => {
    refuse = 'this tenant keeps 500 saved queries, the most it may; delete one first'
    const { w } = await mountAt(SaveView, '/flows/sites')
    expect(w.get('[data-save-view]').text()).toBe('Saved')
    await w.get('[data-save-view]').trigger('click')
    expect(w.get('[data-save-hint]').text()).toContain('Already saved as “all sites”')
    await w.get('[data-save-form]').trigger('submit')
    await flushPromises()
    expect(w.get('[data-save-problem]').text()).toBe(refuse)
    expect(w.find('[data-save-form]').exists()).toBe(true)
    w.unmount()
  })
})
