import { describe, expect, it } from 'vitest'
import { formatValue, si, utcClock, utcRange } from './format'

describe('si', () => {
  it.each([
    [0, '0'],
    [7, '7'],
    [950, '950'],
    [999.6, '1.00 k'],
    [12_400, '12.4 k'],
    [12_400_000_000, '12.4 G'],
    [3_100_000, '3.10 M'],
    [0.5, '0.50'],
  ])('%d is %s', (n, want) => expect(si(n)).toBe(want))
})

describe('formatValue', () => {
  it('joins a prefix to its unit, and spaces a bare number from it', () => {
    expect(formatValue(12_400_000_000, 'bps')).toBe('12.4 Gb/s')
    expect(formatValue(3_100_000, 'bytes')).toBe('3.10 MB')
    expect(formatValue(950, 'flows')).toBe('950 flows')
    expect(formatValue(0, 'pps')).toBe('0 p/s')
  })
})

describe('utc', () => {
  it('reads clock times in UTC whatever the machine zone', () => {
    expect(utcClock('2026-12-01T13:42:00Z')).toBe('13:42')
  })
  it('names one day once, and both when the range crosses midnight', () => {
    expect(utcRange('2026-12-01T13:00:00Z', '2026-12-01T14:00:00Z')).toBe('Tue 1 Dec, 13:00–14:00 UTC')
    expect(utcRange('2026-12-01T00:00:00Z', '2026-12-02T00:00:00Z')).toBe('Tue 1 Dec, 00:00–00:00 UTC')
    expect(utcRange('2026-11-30T18:00:00Z', '2026-12-01T06:00:00Z')).toBe('Mon 30 Nov 18:00 – Tue 1 Dec 06:00 UTC')
  })
})
