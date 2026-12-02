import { describe, expect, it } from 'vitest'
import type { Exporter } from '../api/generated'
import { ago, byAttention, matches, protocols, sampling } from './exporters'

const base: Exporter = {
  exporter_ip: '192.0.2.1', name: 'edge1-ams1', site: 'ams1', state: 'sending', flow_types: ['ipfix'], sampling_rates: [1000],
  flows_per_second: 100, bytes_per_second: 1e9, last_seen: '2026-12-01T14:00:00Z', collector_id: 'c1',
  last_datagram: '2026-12-01T14:00:00Z', templates: 6, decode_errors: 0, template_misses: 0,
}

describe('exporters', () => {
  it('names protocols and sampling the way an operator reads them', () => {
    expect(protocols({ ...base, flow_types: ['ipfix', 'netflow_v9'] })).toBe('IPFIX, NetFlow v9')
    expect(protocols({ ...base, flow_types: [] })).toBe('—')
    expect(sampling({ ...base, sampling_rates: [0, 512] })).toBe('not sent, 1:512')
  })

  it('puts the exporters that need attention first, busiest first within a state', () => {
    const list = [
      { ...base, exporter_ip: 'a', flows_per_second: 1 },
      { ...base, exporter_ip: 'b', state: 'silent' as const },
      { ...base, exporter_ip: 'c', flows_per_second: 9 },
      { ...base, exporter_ip: 'd', state: 'no_sampling_rate' as const },
    ]
    expect(list.sort(byAttention).map((e) => e.exporter_ip)).toEqual(['b', 'd', 'c', 'a'])
  })

  it('finds by name, address or site, ignoring case', () => {
    expect(matches(base, 'AMS')).toBe(true)
    expect(matches(base, '192.0.2')).toBe(true)
    expect(matches(base, 'fra')).toBe(false)
    expect(matches(base, '  ')).toBe(true)
  })

  it('says how long ago, in the largest whole unit', () => {
    const now = new Date('2026-12-01T14:00:00Z')
    expect(ago('2026-12-01T13:59:56Z', now)).toBe('4 s ago')
    expect(ago('2026-12-01T13:46:00Z', now)).toBe('14 min ago')
    expect(ago('2026-12-01T11:00:00Z', now)).toBe('3 h ago')
    expect(ago(null, now)).toBe('—')
  })
})
