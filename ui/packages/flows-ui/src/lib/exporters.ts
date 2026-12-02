import type { Exporter, ExporterState } from '../api/generated'

// How an exporter reads on screen: its protocols, sampling, state, and
// when it was last heard from.

const FLOW_TYPES: Record<Exporter['flow_types'][number], string> = {
  ipfix: 'IPFIX',
  netflow_v9: 'NetFlow v9',
  netflow_v5: 'NetFlow v5',
  sflow_v5: 'sFlow v5',
  unspecified: 'unknown',
}

export function protocols(e: Exporter): string {
  return e.flow_types.length ? e.flow_types.map((t) => FLOW_TYPES[t]).join(', ') : '—'
}

/** "1:1000"; "not sent" for flows that came with no rate, stored unscaled. */
export function sampling(e: Exporter): string {
  if (!e.sampling_rates.length) return '—'
  return e.sampling_rates.map((r) => (r === 0 ? 'not sent' : `1:${r}`)).join(', ')
}

export const STATES: Record<ExporterState, { label: string; tone: 'good' | 'warn' | 'bad'; means: string }> = {
  sending: { label: 'Sending', tone: 'good', means: 'flows arrived in the last 10 minutes, scaled by a sampling rate' },
  no_sampling_rate: {
    label: 'No sampling rate',
    tone: 'warn',
    means: 'some flows came with no sampling rate, so their counts are stored as received, not scaled',
  },
  missing_templates: {
    label: 'Missing templates',
    tone: 'warn',
    means: 'records arrived before the template that describes them and were dropped',
  },
  silent: { label: 'Silent', tone: 'bad', means: 'no flows for 10 minutes or more' },
}

/** Sorted for attention: silent first, then the warnings, then the rest, each busiest first. */
export function byAttention(a: Exporter, b: Exporter): number {
  const rank = (s: ExporterState) => ({ silent: 0, missing_templates: 1, no_sampling_rate: 2, sending: 3 })[s]
  return rank(a.state) - rank(b.state) || b.flows_per_second - a.flows_per_second
}

/** Whether the text typed into the finder matches the exporter's name, address or site. */
export function matches(e: Exporter, typed: string): boolean {
  const t = typed.trim().toLowerCase()
  return !t || [e.name, e.exporter_ip, e.site].some((s) => s.toLowerCase().includes(t))
}

/** "4 s ago", "14 min ago", "3 h ago", "2 d ago": when a time was, from `now`. */
export function ago(iso: string | null, now: Date): string {
  if (!iso) return '—'
  const s = Math.max(0, Math.round((now.getTime() - Date.parse(iso)) / 1000))
  if (s < 60) return `${s} s ago`
  if (s < 3600) return `${Math.floor(s / 60)} min ago`
  if (s < 86400) return `${Math.floor(s / 3600)} h ago`
  return `${Math.floor(s / 86400)} d ago`
}
