// Every server call this module makes goes through this file. Screens import
// a composable, never an SDK operation and never fetch, so there is one place
// where a query key or an error shape is decided.
import { useQuery } from '@pinia/colada'
import type { Ref } from 'vue'
import { getDimensionValues, getDimensions, getExporter, getExporterInterfaces, getExporters, getModule, querySankey, queryTimeseries, queryTopN } from './generated'
import type { DimensionName, SankeyRequest, TimeseriesRequest, TopNRequest } from './generated'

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

/**
 * POST /v1/query/timeseries for the request, while there is one. The key is
 * the request itself, so the same view asked twice is answered from the
 * cache, and a changed one is a new query.
 */
export function useTimeseries(req: Ref<TimeseriesRequest | undefined>) {
  return useQuery({
    key: () => ['flows', 'timeseries', JSON.stringify(req.value)],
    query: async () => unwrap(await queryTimeseries({ body: req.value! })),
    enabled: () => req.value !== undefined,
  })
}

/** POST /v1/query/topn for the request, while there is one. */
export function useTopN(req: Ref<TopNRequest | undefined>) {
  return useQuery({
    key: () => ['flows', 'topn', JSON.stringify(req.value)],
    query: async () => unwrap(await queryTopN({ body: req.value! })),
    enabled: () => req.value !== undefined,
  })
}

/** POST /v1/query/sankey for the request, while there is one. */
export function useSankey(req: Ref<SankeyRequest | undefined>) {
  return useQuery({
    key: () => ['flows', 'sankey', JSON.stringify(req.value)],
    query: async () => unwrap(await querySankey({ body: req.value! })),
    enabled: () => req.value !== undefined,
  })
}

/** GET /v1/dimensions/{dim}/values: the busiest values matching what was typed. */
export function useDimensionValues(dim: Ref<DimensionName | undefined>, typed: Ref<string>) {
  return useQuery({
    key: () => ['flows', 'values', dim.value ?? '', typed.value],
    query: async () =>
      unwrap(await getDimensionValues({ path: { dim: dim.value! }, query: typed.value ? { q: typed.value, limit: 10 } : { limit: 10 } })),
    enabled: () => dim.value !== undefined,
  })
}

/** GET /v1/exporters over a window. The screen asks again while it is open. */
export function useExporters(window: Ref<string>) {
  return useQuery({
    key: () => ['flows', 'exporters', window.value],
    query: async () => unwrap(await getExporters({ query: { window: window.value } })),
  })
}

/** GET /v1/exporters/{ip}: one exporter, with its flows per second over the window. */
export function useExporter(ip: Ref<string>, window: Ref<string>) {
  return useQuery({
    key: () => ['flows', 'exporter', ip.value, window.value],
    query: async () => unwrap(await getExporter({ path: { ip: ip.value }, query: { window: window.value } })),
  })
}

/** GET /v1/exporters/{ip}/interfaces: the interfaces its flows used, busiest first. */
export function useExporterInterfaces(ip: Ref<string>, window: Ref<string>) {
  return useQuery({
    key: () => ['flows', 'interfaces', ip.value, window.value],
    query: async () => unwrap(await getExporterInterfaces({ path: { ip: ip.value }, query: { window: window.value } })),
  })
}
