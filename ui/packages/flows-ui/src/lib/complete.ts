import type { TimeRange, TimeseriesResponse } from '../api/generated'
import { utcMoment } from './format'

// An answer covers its whole range whether or not every flow of it is
// stored. These read what is missing from the answer's complete_range.

/** How far behind now the newest stored flow may be before it is worth saying. */
const LATE_MS = 3 * 60_000

/**
 * The answer without the bucket still filling, which would draw as a drop.
 * It stays when nothing came before it, as in a new deployment's first
 * minute: there is no drop to draw, and it is all there is to show.
 */
export function settled(answer: TimeseriesResponse, now: Date): TimeseriesResponse {
  const { timestamps, series } = answer.data
  if (timestamps.length < 2) return answer
  const step = Date.parse(timestamps[1]) - Date.parse(timestamps[0])
  let n = timestamps.length
  while (n > 1 && Date.parse(timestamps[n - 1]) + step > now.getTime()) n--
  if (n === timestamps.length || !series.some((s) => s.values.slice(0, n).some((v) => v))) return answer
  return {
    ...answer,
    data: { timestamps: timestamps.slice(0, n), series: series.map((s) => ({ ...s, values: s.values.slice(0, n) })) },
  }
}

/** Which flows of the range are missing from the answer, or undefined when none are. */
export function missing(meta: { time_range: TimeRange; complete_range?: TimeRange }, now: Date): string | undefined {
  // An older flow-api does not say: nothing is known to be missing.
  if (!meta.complete_range) return undefined
  const [from, to] = [Date.parse(meta.time_range.from), Date.parse(meta.time_range.to)]
  const [first, last] = [Date.parse(meta.complete_range.from), Date.parse(meta.complete_range.to)]
  if (first >= to) return 'No flow from this range is stored: they have expired, or none had been collected yet.'
  const parts: string[] = []
  if (first > from) parts.push(`Flows are stored from ${utcMoment(meta.complete_range.from)}, so this range is missing what came before.`)
  if (last + LATE_MS < Math.min(to, now.getTime())) {
    parts.push(
      last <= from
        ? 'No flow has been stored since this range began.'
        : `The newest stored flow is from ${utcMoment(meta.complete_range.to)}; anything sent since has not been stored.`,
    )
  }
  return parts.join(' ') || undefined
}

/**
 * The first bucket that began with its flows being stored. The ones before
 * it hold nothing or a part, and would pull an average down.
 */
export function firstWhole(answer: TimeseriesResponse): number {
  const from = Date.parse(answer.meta.complete_range?.from ?? '')
  if (isNaN(from)) return 0
  const i = answer.data.timestamps.findIndex((t) => Date.parse(t) >= from)
  return i < 0 ? 0 : i
}
