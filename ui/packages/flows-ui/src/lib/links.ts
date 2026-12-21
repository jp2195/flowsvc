import type { Module } from '../api/generated'

// Links to other modules, by the cross-module URL contract: the routing
// module answers /routing/as/<asn> and /routing/prefix/<prefix>. A link is
// drawn only for a module /v1/module lists, which flow-api does only while
// that module's own discovery confirms it, so none points at a module that
// is off.

/** The routing module's id, as its discovery gives it. */
export const ROUTING = 'routing'

export interface RoutingLinks {
  /** The routing module's page for an AS, or undefined: none for AS0, which is no AS. */
  as(asn: number | string | null | undefined): string | undefined
  /** Its page for a prefix such as 192.0.2.0/24, or undefined for anything else. */
  prefix(p: string | null | undefined): string | undefined
}

const PREFIX = /^(?:\d{1,3}(?:\.\d{1,3}){3}|[0-9a-fA-F:]*:[0-9a-fA-F:.]*)\/\d{1,3}$/

/** The links module lists, or none: every method answers undefined while routing is not listed. */
export function routingLinks(module: Module | undefined): RoutingLinks {
  const base = module?.links?.find((l) => l.id === ROUTING)?.url
  return {
    as(asn) {
      const n = typeof asn === 'string' ? Number(asn) : asn
      if (!base || typeof n !== 'number' || !Number.isInteger(n) || n <= 0 || n > 4294967295) return undefined
      return `${base}/routing/as/${n}`
    },
    prefix(p) {
      if (!base || !p || !PREFIX.test(p)) return undefined
      return `${base}/routing/prefix/${p}`
    },
  }
}
