import type { DimensionName, ExporterInterface, Filter } from '../api/generated'

// How an exporter's interfaces read on screen, and the queries that look
// inside one.

/** Its name from reference data, else its ifIndex as exported. */
export function ifName(i: Pick<ExporterInterface, 'name' | 'if_index'>): string {
  return i.name || `ifIndex ${i.if_index}`
}

/** A line rate as it is spoken: "10G", "400G", "100M"; "—" with none. */
export function speed(bps: number | null): string {
  if (!bps) return '—'
  for (const [div, unit] of [
    [1e12, 'T'],
    [1e9, 'G'],
    [1e6, 'M'],
    [1e3, 'k'],
  ] as const) {
    if (bps >= div) return `${+(bps / div).toFixed(1)}${unit}`
  }
  return `${bps}`
}

/** A 95th percentile against line rate: warn from 70%, bad from 90%. */
export function utilTone(u: number | null): '' | 'warn' | 'bad' {
  if (u === null) return ''
  return u >= 0.9 ? 'bad' : u >= 0.7 ? 'warn' : ''
}

export function percent(u: number | null): string {
  return u === null ? '—' : `${(100 * u).toFixed(u < 0.1 ? 1 : 0)}%`
}

/** The interface's busier direction, by its 95th percentile. */
export function peakUtil(i: ExporterInterface): number | null {
  if (i.in_utilization === null && i.out_utilization === null) return null
  return Math.max(i.in_utilization ?? 0, i.out_utilization ?? 0)
}

/** Whether the text typed into the finder matches its name, ifIndex or description. */
export function matchesInterface(i: Pick<ExporterInterface, 'name' | 'if_index' | 'description'>, typed: string): boolean {
  const t = typed.trim().toLowerCase()
  return !t || String(i.if_index) === t || [i.name, i.description].some((s) => s.toLowerCase().includes(t))
}

export type Direction = 'in' | 'out'

/**
 * The flows through one interface in one direction: in, the flows that
 * entered on it (in_if); out, the flows that left by it (out_if).
 */
export function interfaceFilter(exporter: string, ifIndex: number, dir: Direction): Filter {
  return {
    and: [
      { dimension: 'exporter_ip', op: 'in', values: [exporter] },
      { dimension: dir === 'in' ? 'in_if' : 'out_if', op: 'in', values: [ifIndex] },
    ],
  }
}

/** What an interface's traffic can be split by to find who is sending it. */
export const TALKERS: DimensionName[] = ['src_addr', 'dst_addr', 'src_as', 'dst_as', 'proto', 'dst_port']
export const DEFAULT_TALKERS: DimensionName = 'src_addr'
