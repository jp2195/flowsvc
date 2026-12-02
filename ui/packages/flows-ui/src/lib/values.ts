import type { FilterCondition } from '../api/generated'
import { dimensionLabel } from './dimensions'

const PROTOCOLS: Record<string, number> = { icmp: 1, tcp: 6, udp: 17, gre: 47, esp: 50, icmpv6: 58, sctp: 132 }

/**
 * A typed filter value as the API takes it, or why it cannot be one. Read
 * the way an operator writes it: "AS64496" for an AS, "tcp" for a protocol,
 * an address or a prefix as text. The API checks again; this only catches
 * what would otherwise come back as a 400 after a round trip.
 */
export function parseValue(
  dim: string,
  type: 'ip' | 'integer' | 'string',
  op: FilterCondition['op'],
  raw: string,
): { value: number | string } | { problem: string } {
  const v = raw.trim().replace(/,$/, '')
  const name = dimensionLabel(dim)
  if (!v) return { problem: `${name}: type a value first.` }
  if (op === 'in_cidr' || op === 'not_in_cidr') {
    return /^[0-9a-fA-F:.]+\/\d{1,3}$/.test(v) ? { value: v } : { problem: `${name}: "${v}" is not a prefix, such as 10.0.0.0/8.` }
  }
  if (type === 'integer') {
    let s = v
    if ((dim === 'src_as' || dim === 'dst_as') && /^as\d+$/i.test(s)) s = s.slice(2)
    if (dim === 'proto' && PROTOCOLS[s.toLowerCase()] !== undefined) return { value: PROTOCOLS[s.toLowerCase()] }
    if (!/^\d+$/.test(s) || !Number.isSafeInteger(Number(s))) return { problem: `${name}: "${v}" is not a whole number.` }
    return { value: Number(s) }
  }
  if (type === 'ip') {
    return /^[0-9a-fA-F:.]+$/.test(v) && (v.includes('.') || v.includes(':'))
      ? { value: v }
      : { problem: `${name}: "${v}" is not an address. To match a block, choose "is in prefix".` }
  }
  return { value: v }
}
