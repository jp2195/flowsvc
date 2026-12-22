import { describe, expect, it } from 'vitest'
import type { TimeseriesResponse } from '../api/generated'
import { firstWhole, missing, settled } from './complete'

const at = (min: number) => new Date(Date.UTC(2026, 11, 21, 12, min)).toISOString()
const answer = (minutes: number[]): TimeseriesResponse => ({
  data: { timestamps: minutes.map(at), series: [{ key: {}, other: false, values: minutes.map((m) => m + 1) }] },
  meta: {
    q: 'x', source: 'rollup_1m', granularity: '1m', metric: 'bps', dimensions: [],
    time_range: { from: at(0), to: at(minutes.length) }, complete_range: { from: at(0), to: at(minutes.length) },
  },
})

describe('settled', () => {
  it('leaves out the bucket still filling', () => {
    const a = settled(answer([0, 1, 2]), new Date(Date.parse(at(2)) + 30_000))
    expect(a.data.timestamps).toEqual([at(0), at(1)])
    expect(a.data.series[0].values).toEqual([1, 2])
  })
  it('keeps every bucket that is over, and always one', () => {
    expect(settled(answer([0, 1, 2]), new Date(at(3))).data.timestamps).toHaveLength(3)
    expect(settled(answer([0, 1, 2]), new Date(at(0))).data.timestamps).toHaveLength(1)
  })
  it('keeps the bucket still filling when it is the first with any traffic', () => {
    const first = answer([0, 1, 2])
    first.data.series[0].values = [0, 0, 5]
    expect(settled(first, new Date(Date.parse(at(2)) + 30_000)).data.series[0].values).toEqual([0, 0, 5])
  })
})

describe('missing', () => {
  const range = { from: at(0), to: at(60) }
  const say = (from: number, to: number, now = 60) => missing({ time_range: range, complete_range: { from: at(from), to: at(to) } }, new Date(at(now)))
  it('says nothing when only the newest minutes are still arriving', () => {
    expect(say(0, 60)).toBeUndefined()
    expect(say(0, 58)).toBeUndefined()
    expect(say(0, 29, 30)).toBeUndefined()
  })
  it('says where the stored flows begin and end', () => {
    expect(say(20, 59)).toBe('Flows are stored from 21 Dec 12:20 UTC, so this range is missing what came before.')
    expect(say(0, 30)).toBe('The newest stored flow is from 21 Dec 12:30 UTC; anything sent since has not been stored.')
    expect(say(0, 0)).toBe('No flow has been stored since this range began.')
  })
  it('says when the whole range is gone', () => {
    expect(say(60, 60)).toContain('No flow from this range is stored')
  })
})

describe('firstWhole', () => {
  it('skips the buckets from before flows were stored, and the one they began in', () => {
    const a = answer([0, 1, 2, 3])
    a.meta.complete_range.from = new Date(Date.parse(at(1)) + 20_000).toISOString()
    expect(firstWhole(a)).toBe(2)
    expect(firstWhole(answer([0, 1]))).toBe(0)
  })
})

it('takes an answer with no complete_range, from an older flow-api, as whole', () => {
  const old = answer([0, 1])
  delete (old.meta as { complete_range?: unknown }).complete_range
  expect(missing(old.meta, new Date(at(2)))).toBeUndefined()
  expect(firstWhole(old)).toBe(0)
})
