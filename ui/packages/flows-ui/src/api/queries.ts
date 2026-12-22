// Every server call this module makes goes through this file. Screens import
// a composable, never an SDK operation and never fetch, so there is one place
// where a query key or an error shape is decided.
import { useInfiniteQuery, useQuery } from '@pinia/colada'
import { computed, type Ref } from 'vue'
import { deleteSavedQuery, getDimensionValues, getDimensions, getExport, getExporter, getExporterInterfaces, getExporters, getExports, getFlows, getModule, getSavedQueries, querySankey, queryTimeseries, queryTopN, saveQuery, startExport, updateSavedQuery } from './generated'
import type { DimensionName, ExportRequest, FlowsResponse, SankeyRequest, SavedQueryRequest, TimeseriesRequest, TopNRequest } from './generated'
import { FLOWS_PAGE, type FlowsRequest } from '../lib/flows'
import { routingLinks } from '../lib/links'

/** A refusal from flow-api: its sentence, and the code it files it under. */
export class ApiError extends Error {
  constructor(
    message: string,
    readonly code?: string,
  ) {
    super(message)
  }
}

export const errorCode = (e: unknown) => (e instanceof ApiError ? e.code : undefined)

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
    throw new ApiError(message, typeof e === 'string' ? undefined : e?.error?.code)
  }
  return res.data
}

/** GET /v1/module: what this flow-api is and can do. */
export function useModule() {
  return useQuery({ key: ['flows', 'module'], query: async () => unwrap(await getModule()) })
}

/** The links to the routing module, while /v1/module lists it; see lib/links. */
export function useRoutingLinks() {
  const module = useModule()
  return computed(() => routingLinks(module.data.value))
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

/**
 * GET /v1/flows for the request, a page at a time, newest first. Each next
 * page passes the last one's cursor with the same range and filter, which
 * is the only way the API takes one.
 *
 * The filter goes as JSON in one query parameter, as the API reads it; the
 * generated client would otherwise spell an object out key by key.
 */
export function useFlows(req: Ref<FlowsRequest | undefined>) {
  return useInfiniteQuery({
    key: () => ['flows', 'flows', JSON.stringify(req.value)],
    query: async ({ pageParam }: { pageParam: string | null }): Promise<FlowsResponse> => {
      const r = req.value!
      return unwrap(
        await getFlows({
          query: {
            from: r.time_range.from,
            to: r.time_range.to,
            limit: FLOWS_PAGE,
            ...(pageParam ? { cursor: pageParam } : {}),
            ...(r.filter ? { filter: JSON.stringify(r.filter) as never } : {}),
          },
        }),
      )
    },
    initialPageParam: null as string | null,
    getNextPageParam: (last: FlowsResponse) => last.meta.next_cursor,
    enabled: () => req.value !== undefined,
    // The range is fixed per request, so its flows do not change; asking
    // again on focus would walk every page loaded so far.
    refetchOnWindowFocus: false,
  })
}

/** POST /v1/exports: queue one, and answer the export as it stands. */
export async function requestExport(body: ExportRequest) {
  return unwrap(await startExport({ body })).data
}

/** GET /v1/exports/{id} while there is an id: one export and where it stands. */
export function useExport(id: Ref<string | undefined>) {
  return useQuery({
    key: () => ['flows', 'export', id.value ?? ''],
    query: async () => unwrap(await getExport({ path: { id: id.value! } })).data,
    enabled: () => id.value !== undefined,
  })
}

/** GET /v1/exports: this tenant's recent exports, newest first. */
export function useExports() {
  return useQuery({ key: ['flows', 'exports'], query: async () => unwrap(await getExports({ query: { limit: 10 } })).data })
}

/** The key every saved-query read is under, invalidated by every change. */
export const SAVED_KEY = ['flows', 'saved-queries']

/** GET /v1/saved-queries: this tenant's saved views, by name. */
export function useSavedQueries() {
  return useQuery({ key: SAVED_KEY, query: async () => unwrap(await getSavedQueries()).data })
}

/** POST /v1/saved-queries. */
export async function createSavedQuery(body: SavedQueryRequest) {
  return unwrap(await saveQuery({ body })).data
}

/** PUT /v1/saved-queries/{id}. */
export async function changeSavedQuery(id: string, body: SavedQueryRequest) {
  return unwrap(await updateSavedQuery({ path: { id }, body })).data
}

/** DELETE /v1/saved-queries/{id}: the query as it was. */
export async function removeSavedQuery(id: string) {
  return unwrap(await deleteSavedQuery({ path: { id } })).data
}
