import { describe, expect, it } from 'vitest'
import { ifName, matchesInterface, percent, peakUtil, speed, utilTone } from './interfaces'

describe('interfaces', () => {
  it('names an interface by reference data, else by its ifIndex', () => {
    expect(ifName({ name: 'et-0/0/1', if_index: 531 })).toBe('et-0/0/1')
    expect(ifName({ name: '', if_index: 77 })).toBe('ifIndex 77')
  })

  it('says a line rate the way it is spoken', () => {
    expect(speed(1e11)).toBe('100G')
    expect(speed(2.5e9)).toBe('2.5G')
    expect(speed(1e8)).toBe('100M')
    expect(speed(null)).toBe('—')
  })

  it('reads utilization to a tenth under 10%, whole above, and tones it', () => {
    expect(percent(0.015)).toBe('1.5%')
    expect(percent(0.934)).toBe('93%')
    expect(percent(null)).toBe('—')
    expect([utilTone(0.5), utilTone(0.7), utilTone(0.9), utilTone(null)]).toEqual(['', 'warn', 'bad', ''])
  })

  it('takes the busier direction, and nothing when neither has a rate', () => {
    const i = { in_utilization: 0.2, out_utilization: 0.6 }
    expect(peakUtil(i as never)).toBe(0.6)
    expect(peakUtil({ in_utilization: null, out_utilization: null } as never)).toBeNull()
  })

  it('finds by name or description in part, and by ifIndex whole', () => {
    const i = { name: 'et-0/0/1', if_index: 531, description: 'transit: AS64500' }
    expect(['', 'ET-0/0', 'as645', '531'].map((t) => matchesInterface(i, t))).toEqual([true, true, true, true])
    expect(['53', 'peering'].map((t) => matchesInterface(i, t))).toEqual([false, false])
  })
})
