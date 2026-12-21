import type { Export, Filter, Flow, TimeRange } from '../api/generated'
import { rangeOf, type ExplorerQuery } from './explorer'
import { valueLabel } from './dimensions'
import { si } from './format'

// Raw flows as the search screen and the Explorer's Matching flows tab show
// them, and the exports that write the same flows to a file.

/** What GET /v1/flows and POST /v1/exports are asked for: a range and a filter. */
export interface FlowsRequest {
  time_range: TimeRange
  filter: Filter | null
}

/** The flows behind an Explorer view: its range and filter. The measure and split do not narrow them. */
export function flowsRequest(q: ExplorerQuery, now: Date): FlowsRequest {
  return { time_range: rangeOf(q, now), filter: q.filter ?? null }
}

/** Flows per page: enough to scan, few enough that each page is quick. */
export const FLOWS_PAGE = 100

/**
 * "2026-12-03 23:44:26.201": a flow's receive time in UTC, to the
 * millisecond. Read from the string, not through Date, which keeps only
 * milliseconds anyway and would turn a malformed value into "Invalid Date".
 */
export function flowTime(iso: string): string {
  const m = /^(\d{4}-\d{2}-\d{2})T(\d{2}:\d{2}:\d{2})(?:\.(\d{1,9}))?Z$/.exec(iso)
  if (!m) return iso
  return `${m[1]} ${m[2]}.${(m[3] ?? '').padEnd(3, '0').slice(0, 3)}`
}

/**
 * A flow's receive time for a table row: "02:07:40.955", with the day in
 * front ("21 Dec 02:07:40.955") when the range covers more than one.
 */
export function flowClock(iso: string, withDay: boolean): string {
  const t = flowTime(iso)
  if (t === iso) return iso
  const clock = t.slice(11)
  if (!withDay) return clock
  const d = new Date(iso.slice(0, 10) + 'T00:00:00Z')
  return `${d.getUTCDate()} ${d.toLocaleDateString('en-US', { month: 'short', timeZone: 'UTC' })} ${clock}`
}

/** Whether a range covers more than one UTC day. */
export const spansDays = (r: TimeRange) => r.from.slice(0, 10) !== new Date(Date.parse(r.to) - 1).toISOString().slice(0, 10)

/** An address and port the way a client is written: 192.0.2.1:443, [2001:db8::1]:443; no port for ICMP and the like. */
export function endpoint(addr: string, port: number, proto: number): string {
  const ported = proto === 6 || proto === 17 || proto === 132
  if (!ported) return addr
  return addr.includes(':') ? `[${addr}]:${port}` : `${addr}:${port}`
}

const TCP_FLAGS: [number, string][] = [
  [0x02, 'SYN'],
  [0x10, 'ACK'],
  [0x08, 'PSH'],
  [0x01, 'FIN'],
  [0x04, 'RST'],
  [0x20, 'URG'],
  [0x40, 'ECE'],
  [0x80, 'CWR'],
]

/** TCP flags as their names, the order a capture prints them: "SYN ACK". "" for none or not TCP. */
export function tcpFlags(flags: number, proto: number): string {
  if (proto !== 6 || !flags) return ''
  return TCP_FLAGS.filter(([bit]) => flags & bit)
    .map(([, name]) => name)
    .join(' ')
}

/** The protocol, by name where it has one: TCP, UDP, ICMP; else its number. */
export const protocol = (f: Pick<Flow, 'proto'>) => valueLabel('proto', f.proto)

/** An AS as the flow carries it: AS64496; "" when neither the exporter nor the RIB knew. */
export const asLabel = (asn: number) => (asn ? `AS${asn}` : '')

/** Interfaces in and out, as ifIndex: "531 → 532". */
export const interfaces = (f: Pick<Flow, 'in_if' | 'out_if'>) => `${f.in_if || '—'} → ${f.out_if || '—'}`

/** A byte count: "1.25 MB", "640 B". */
export function bytes(n: number): string {
  const s = si(n)
  return /[kMGTP]$/.test(s) ? `${s}B` : `${s} B`
}

/** "1:1000"; "not sent" for a flow stored unscaled. */
export const samplingRate = (r: number) => (r ? `1:${r}` : 'not sent')

export const EXPORT_STATES: Record<Export['state'], { label: string; tone: 'good' | 'warn' | 'bad' | 'info' }> = {
  queued: { label: 'Queued', tone: 'info' },
  running: { label: 'Running', tone: 'info' },
  done: { label: 'Done', tone: 'good' },
  failed: { label: 'Failed', tone: 'bad' },
}

/** Whether an export has finished, one way or the other. */
export const settled = (e: Pick<Export, 'state'>) => e.state === 'done' || e.state === 'failed'
