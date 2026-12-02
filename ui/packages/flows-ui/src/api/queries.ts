// Every server call this module makes goes through this file. Screens import
// a composable, never an SDK operation and never fetch, so there is one place
// where a query key or an error shape is decided.
import { useQuery } from '@pinia/colada'
import { getDimensions, getModule } from './generated'

/**
 * A generated operation's result as data, or a thrown Error carrying
 * flow-api's own sentence.
 *
 * The client resolves with `{ data }` or `{ error }` rather than rejecting,
 * so without this a caller that forgets to check renders an empty table,
 * and an empty table reads as "no traffic". The message is two levels down:
 * ErrorResponse is `{ error: { code, message } }`. A proxy in front of
 * flow-api can answer in plain text, which is the string branch.
 */
export function unwrap<T>(res: { data?: T; error?: unknown }): T {
  if (res.error !== undefined || res.data === undefined) {
    const e = res.error as { error?: { code?: string; message?: string }; message?: string } | string | undefined
    const message =
      typeof e === 'string' ? e : (e?.error?.message ?? e?.message ?? 'flow-api returned no data and no error message')
    throw new Error(message)
  }
  return res.data
}

/** GET /v1/module: what this flow-api is and can do. */
export function useModule() {
  return useQuery({ key: ['flows', 'module'], query: async () => unwrap(await getModule()) })
}

/** GET /v1/dimensions: the dimensions, metrics and granularities queries take. */
export function useCatalog() {
  return useQuery({ key: ['flows', 'catalog'], query: async () => unwrap(await getDimensions()) })
}
