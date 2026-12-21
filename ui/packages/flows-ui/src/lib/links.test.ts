import { describe, expect, it } from 'vitest'
import type { Module } from '../api/generated'
import { routingLinks } from './links'

const module = (links: Module['links']): Module => ({ id: 'flows', title: 'Flows', version: 'dev', api_base: '/v1', ui_entry: null, capabilities: [], links })

describe('routingLinks', () => {
  const on = routingLinks(module([{ id: 'routing', url: 'https://vantage.example.com/console' }]))

  it('writes the URL contract under the module the discovery document lists', () => {
    expect(on.as(64496)).toBe('https://vantage.example.com/console/routing/as/64496')
    expect(on.as('4200000000')).toBe('https://vantage.example.com/console/routing/as/4200000000')
    expect(on.prefix('192.0.2.0/24')).toBe('https://vantage.example.com/console/routing/prefix/192.0.2.0/24')
    expect(on.prefix('2001:db8::/32')).toBe('https://vantage.example.com/console/routing/prefix/2001:db8::/32')
  })

  it('links nothing that is not an AS or a prefix', () => {
    for (const v of [0, -1, 1.5, 4294967296, 'AS64496', '', null, undefined]) expect(on.as(v as number)).toBeUndefined()
    for (const v of ['192.0.2.1', 'ams1', '192.0.2.0/24/x', '../../x/24', '', null]) expect(on.prefix(v)).toBeUndefined()
  })

  it('links nothing while routing is not listed, or before the document arrives', () => {
    for (const m of [undefined, module([]), module([{ id: 'bmp', url: 'https://vantage.example.com' }])]) {
      expect(routingLinks(m).as(64496)).toBeUndefined()
      expect(routingLinks(m).prefix('192.0.2.0/24')).toBeUndefined()
    }
  })
})
