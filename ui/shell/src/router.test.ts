import { describe, expect, it } from 'vitest'
import { createMemoryHistory } from 'vue-router'
import { defineComponent } from 'vue'
import type { ModuleDefinition } from '@jp2195/ui-kit'
import { modules } from './modules'
import { buildRouter } from './router'

const Screen = defineComponent({ template: '<p>screen</p>' })
const mod: ModuleDefinition = {
  id: 'flows',
  title: 'Flows',
  routes: [{ path: '/flows/about', name: 'about', component: Screen }],
  nav: [{ label: 'Flows', items: [{ to: '/flows/about', label: 'About', icon: '' }] }],
  settings: [],
  configure: () => {},
}

describe('buildRouter', () => {
  it("sends / to the first module's first screen", async () => {
    const r = buildRouter([mod], createMemoryHistory())
    await r.push('/')
    expect(r.currentRoute.value.path).toBe('/flows/about')
  })

  it('answers any other path with the not-found page, keeping the address', async () => {
    const r = buildRouter([mod], createMemoryHistory())
    await r.push('/routing/as/64496')
    expect(r.currentRoute.value.name).toBe('not-found')
    expect(r.currentRoute.value.fullPath).toBe('/routing/as/64496')
  })

  it('names each screen in the browser tab', async () => {
    const r = buildRouter(modules, createMemoryHistory())
    for (const [to, title] of [
      ['/flows/sites', 'Site to site · Flows'],
      ['/flows/exporters/192.0.2.1', '192.0.2.1 · Exporters · Flows'],
      ['/nowhere', 'Nothing here · Flows'],
    ]) {
      await r.push(to)
      expect(document.title).toBe(title)
    }
  })
})
