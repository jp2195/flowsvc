import type { Metric } from '../api/generated'

// Values in the units an operator reads them in: bits per second with
// decimal prefixes (a 10G port is 10 Gb/s, not 9.31 Gib/s), bytes with
// decimal prefixes too, so the two agree.

const PREFIXES = ['', 'k', 'M', 'G', 'T', 'P']

/** `n` with a decimal prefix and three significant figures: 12.4 G, 980 k, 7. */
export function si(n: number): string {
  if (!Number.isFinite(n)) return '—'
  if (n === 0) return '0'
  const sign = n < 0 ? '-' : ''
  let v = Math.abs(n)
  let i = 0
  while (v >= 999.5 && i < PREFIXES.length - 1) {
    v /= 1000
    i++
  }
  const digits = v >= 100 || (i === 0 && Number.isInteger(v)) ? 0 : v >= 10 ? 1 : 2
  return `${sign}${v.toFixed(digits)}${PREFIXES[i] ? ` ${PREFIXES[i]}` : ''}`
}

const UNIT: Record<Metric, string> = { bps: 'b/s', pps: 'p/s', bytes: 'B', packets: 'packets', flows: 'flows' }

/** A value of `metric`, with its unit: "12.4 Gb/s", "3.10 MB", "950 flows". */
export function formatValue(n: number, metric: Metric): string {
  const s = si(n)
  const unit = UNIT[metric]
  // A prefix joins its unit (Gb/s); a bare number takes a space (950 flows).
  return /[kMGTP]$/.test(s) ? `${s}${unit}` : `${s} ${unit}`
}

/** "13:42" in UTC: the Explorer reads time in UTC throughout, and says so. */
export function utcClock(iso: string | number | Date): string {
  const d = new Date(iso)
  return `${String(d.getUTCHours()).padStart(2, '0')}:${String(d.getUTCMinutes()).padStart(2, '0')}`
}

/** "1 Dec 13:42 UTC". */
export function utcMoment(iso: string): string {
  const d = new Date(iso)
  return `${d.getUTCDate()} ${d.toLocaleDateString('en-GB', { month: 'short', timeZone: 'UTC' })} ${utcClock(d)} UTC`
}

/** "Tue 1 Dec, 13:00–14:00 UTC", or with both dates when the range crosses midnight. */
export function utcRange(from: string, to: string): string {
  const a = new Date(from)
  const b = new Date(to)
  const day = (d: Date) =>
    `${d.toLocaleDateString('en-GB', { weekday: 'short', timeZone: 'UTC' })} ${d.getUTCDate()} ${d.toLocaleDateString('en-GB', { month: 'short', timeZone: 'UTC' })}`
  const sameDay = a.toISOString().slice(0, 10) === new Date(b.getTime() - 1).toISOString().slice(0, 10)
  return sameDay
    ? `${day(a)}, ${utcClock(a)}–${utcClock(b)} UTC`
    : `${day(a)} ${utcClock(a)} – ${day(b)} ${utcClock(b)} UTC`
}
