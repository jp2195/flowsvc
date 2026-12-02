import { describe, expect, it } from 'vitest'
import { ticks } from './ticks'

describe('ticks', () => {
  it('steps by 1, 2 or 5 times a power of ten, reaching the maximum', () => {
    expect(ticks(16e9)).toEqual([0, 5e9, 10e9, 15e9, 20e9])
    expect(ticks(7)).toEqual([0, 2, 4, 6, 8])
    expect(ticks(100)).toEqual([0, 50, 100])
  })
  it('has a scale for an empty chart', () => expect(ticks(0)).toEqual([0, 1]))
})
