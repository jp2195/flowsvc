import { describe, expect, it } from 'vitest'
import { keyLabel, seriesColor, valueLabel } from './dimensions'

describe('valueLabel', () => {
  it.each([
    ['src_as', 64496, 'AS64496'],
    ['dst_as', 0, 'AS0 (unknown)'],
    ['proto', 6, 'TCP'],
    ['proto', 253, '253'],
    ['etype', 34525, 'IPv6'],
    ['etype', 35020, '0x88cc'],
    ['flow_direction', 0, 'Ingress'],
    ['flow_direction', 1, 'Egress'],
    ['dst_site', '', 'none'],
    ['dst_addr', '2001:db8::1', '2001:db8::1'],
  ] as const)('%s %s reads %s', (d, v, want) => expect(valueLabel(d, v)).toBe(want))
})

describe('keyLabel', () => {
  it('joins a key in the order of the dimensions, and names the remainder Other', () => {
    expect(keyLabel({ dst_site: 'ams1', src_as: 64496 }, ['src_as', 'dst_site'])).toBe('AS64496 · ams1')
    expect(keyLabel(null, ['src_as'])).toBe('Other')
  })
})

it('colors series by rank, and never two alike', () => {
  expect([0, 7, 8, 49].map(seriesColor)).toEqual(['var(--s1)', 'var(--s8)', 'var(--s-other)', 'var(--s-other)'])
})
