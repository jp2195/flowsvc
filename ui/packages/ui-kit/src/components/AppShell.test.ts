import { describe, expect, it } from 'vitest'
import { RouterLinkStub, mount } from '@vue/test-utils'
import AppShell, { type NavGroup } from './AppShell.vue'

const groups: NavGroup[] = [
  { label: 'Traffic', items: [{ to: '/explore', label: 'Explorer', icon: 'M2 2h12' }] },
  { label: 'Sources', items: [{ to: '/exporters', label: 'Exporters', icon: 'M2 2h12' }] },
]

function shell(slots: Record<string, string> = {}) {
  return mount(AppShell, {
    props: { brand: { mark: 'F', name: 'Flows', to: '/explore' }, groups },
    slots: { default: '<p data-screen>screen</p>', ...slots },
    global: { stubs: { RouterLink: RouterLinkStub } },
  })
}

describe('AppShell', () => {
  it('names the product it was given and links its mark home', () => {
    const w = shell()
    expect(w.find('.wordmark').text()).toBe('Flows')
    expect(w.find('.mark').text()).toBe('F')
    expect(w.findComponent(RouterLinkStub).props('to')).toBe('/explore')
  })

  it('renders every group and screen it was given, in order', () => {
    const w = shell()
    expect(w.findAll('.group-label').map((g) => g.text())).toEqual(['Traffic', 'Sources'])
    expect(w.findAll('nav .nav-item .label').map((l) => l.text())).toEqual(['Explorer', 'Exporters'])
  })

  it('puts the screen in main, and the badge and foot slots in the chrome', () => {
    const w = shell({ badge: '<span data-badge>open</span>', foot: '<span data-foot>v1</span>' })
    expect(w.find('main [data-screen]').exists()).toBe(true)
    expect(w.find('.brand-row [data-badge]').exists()).toBe(true)
    expect(w.find('.foot [data-foot]').exists()).toBe(true)
  })
})
