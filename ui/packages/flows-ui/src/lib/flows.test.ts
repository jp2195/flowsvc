import { describe, expect, it } from 'vitest'
import {
  asLabel,
  bytes,
  endpoint,
  flowClock,
  flowTime,
  flowsRequest,
  interfaces,
  samplingRate,
  settled,
  spansDays,
  tcpFlags,
} from './flows'

describe('flowTime', () => {
  it('reads the time to the millisecond, in UTC, from the nanosecond string', () => {
    expect(flowTime('2026-12-21T02:07:04.705137089Z')).toBe('2026-12-21 02:07:04.705')
  })
  it('pads a time with fewer digits and gives one with none zeros', () => {
    expect(flowTime('2026-12-21T02:07:04.7Z')).toBe('2026-12-21 02:07:04.700')
    expect(flowTime('2026-12-21T02:07:04Z')).toBe('2026-12-21 02:07:04.000')
  })
  it('shows anything else as it came', () => {
    expect(flowTime('soon')).toBe('soon')
  })
})

describe('flowClock', () => {
  it('is the clock alone within a day, with the day in front across days', () => {
    expect(flowClock('2026-12-21T02:07:04.705137089Z', false)).toBe('02:07:04.705')
    expect(flowClock('2026-12-21T02:07:04.705137089Z', true)).toBe('21 Dec 02:07:04.705')
  })
})

describe('spansDays', () => {
  it('is false for a range inside one UTC day, ending at midnight included', () => {
    expect(spansDays({ from: '2026-12-21T01:00:00Z', to: '2026-12-21T02:00:00Z' })).toBe(false)
    expect(spansDays({ from: '2026-12-20T23:00:00Z', to: '2026-12-21T00:00:00Z' })).toBe(false)
  })
  it('is true once it crosses midnight', () => {
    expect(spansDays({ from: '2026-12-20T23:00:00Z', to: '2026-12-21T00:00:01Z' })).toBe(true)
  })
})

describe('endpoint', () => {
  it('writes ports the way a client is written, bracketing IPv6', () => {
    expect(endpoint('192.0.2.1', 443, 6)).toBe('192.0.2.1:443')
    expect(endpoint('2001:db8::1', 53, 17)).toBe('[2001:db8::1]:53')
    expect(endpoint('192.0.2.1', 9899, 132)).toBe('192.0.2.1:9899')
  })
  it('leaves the port off for protocols without one', () => {
    expect(endpoint('192.0.2.1', 0, 1)).toBe('192.0.2.1')
    expect(endpoint('2001:db8::1', 0, 58)).toBe('2001:db8::1')
  })
})

describe('tcpFlags', () => {
  it('names the flags set, SYN first', () => {
    expect(tcpFlags(0x12, 6)).toBe('SYN ACK')
    expect(tcpFlags(27, 6)).toBe('SYN ACK PSH FIN')
  })
  it('is empty with none, or when the flow is not TCP', () => {
    expect(tcpFlags(0, 6)).toBe('')
    expect(tcpFlags(0x12, 17)).toBe('')
  })
})

describe('small labels', () => {
  it('reads AS, interfaces, bytes and sampling', () => {
    expect(asLabel(64496)).toBe('AS64496')
    expect(asLabel(0)).toBe('')
    expect(interfaces({ in_if: 531, out_if: 0 })).toBe('531 → —')
    expect(bytes(4_522_000)).toBe('4.52 MB')
    expect(bytes(640)).toBe('640 B')
    expect(samplingRate(1000)).toBe('1:1000')
    expect(samplingRate(0)).toBe('not sent')
  })
  it('calls an export settled once done or failed', () => {
    expect(settled({ state: 'queued' })).toBe(false)
    expect(settled({ state: 'running' })).toBe(false)
    expect(settled({ state: 'done' })).toBe(true)
    expect(settled({ state: 'failed' })).toBe(true)
  })
})

describe('flowsRequest', () => {
  const now = new Date('2026-12-21T02:00:00.400Z')
  it('takes the window and filter, and nothing of the measure or split', () => {
    const filter = { dimension: 'dst_port' as const, op: 'in' as const, values: [443] }
    expect(flowsRequest({ window: '1h', metric: 'pps', dimensions: ['src_as'], limit: 6, filter }, now)).toEqual({
      time_range: { from: '2026-12-21T01:00:00.000Z', to: '2026-12-21T02:00:00.000Z' },
      filter,
    })
  })
  it('keeps a pinned range, and sends no filter as null', () => {
    const time_range = { from: '2026-12-01T00:00:00Z', to: '2026-12-02T00:00:00Z' }
    expect(flowsRequest({ time_range, metric: 'bps', dimensions: [], limit: 6 }, now)).toEqual({ time_range, filter: null })
  })
})
