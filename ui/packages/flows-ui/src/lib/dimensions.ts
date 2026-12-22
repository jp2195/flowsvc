import type { DimensionName } from '../api/generated'

// What each dimension is called on screen, and how its values read.

export const DIMENSION_LABELS: Record<DimensionName, string> = {
  exporter_ip: 'Exporter',
  exporter_name: 'Exporter name',
  exporter_site: 'Exporter site',
  in_if: 'Input interface',
  out_if: 'Output interface',
  src_as: 'Source AS',
  dst_as: 'Destination AS',
  src_site: 'Source site',
  dst_site: 'Destination site',
  src_role: 'Source role',
  dst_role: 'Destination role',
  src_addr: 'Source address',
  dst_addr: 'Destination address',
  src_port: 'Source port',
  dst_port: 'Destination port',
  src_vlan: 'Source VLAN',
  dst_vlan: 'Destination VLAN',
  proto: 'Protocol',
  etype: 'EtherType',
  flow_direction: 'Flow direction',
  flow_type: 'Flow type',
}

export function dimensionLabel(d: string): string {
  return DIMENSION_LABELS[d as DimensionName] ?? d
}

const PROTOCOLS: Record<number, string> = { 1: 'ICMP', 6: 'TCP', 17: 'UDP', 47: 'GRE', 50: 'ESP', 58: 'ICMPv6', 132: 'SCTP' }
const ETHERTYPES: Record<number, string> = { 2048: 'IPv4', 2054: 'ARP', 34525: 'IPv6', 33024: '802.1Q', 34887: 'MPLS' }

/** One value of a dimension as it reads: AS64496, TCP, IPv6; "none" for an empty one. */
export function valueLabel(d: string, v: number | string): string {
  if (v === '' || v === null || v === undefined) return 'none'
  if ((d === 'src_as' || d === 'dst_as') && typeof v === 'number') return v === 0 ? 'AS0 (unknown)' : `AS${v}`
  if (d === 'proto' && typeof v === 'number') return PROTOCOLS[v] ?? String(v)
  if (d === 'etype' && typeof v === 'number') return ETHERTYPES[v] ?? `0x${v.toString(16).padStart(4, '0')}`
  if (d === 'flow_direction') return v === 1 ? 'Egress' : 'Ingress'
  return String(v)
}

/** A key of several dimensions as one line: "AS64496 · ams1". */
export function keyLabel(key: Record<string, number | string> | null, dims: string[]): string {
  if (!key) return 'Other'
  return dims.map((d) => valueLabel(d, key[d])).join(' · ')
}

/** How many series have a color of their own; tokens.css says why no more. */
export const SERIES_COLORS = 8

/** The color of the i-th series by rank; past the last of them, Other's. */
export function seriesColor(i: number): string {
  return i < SERIES_COLORS ? `var(--s${i + 1})` : 'var(--s-other)'
}
