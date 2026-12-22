import type { RouteRecordRaw } from 'vue-router'
import type { NavGroup } from './components/AppShell.vue'

// The module contract: what a module's UI package exports, and what a host
// -- the standalone shell today, the multi-module console later -- hands it.
// It lives in the kit because every module and every host share it, and no
// module may import another.

/**
 * The current credential, or undefined when there is none. The host owns
 * login; a module asks for the token on each request and never learns how
 * it was obtained, stores it, or shows it.
 */
export type TokenProvider = () => string | undefined

/** What a host gives a module when it mounts. */
export interface ModuleContext {
  /**
   * Where the module's API is, relative to this origin. '' when the module's
   * own service serves the page (its /v1 paths at this origin); the gateway's
   * prefix, such as '/api/flows', inside the console.
   */
  apiBase: string
  token: TokenProvider
  /**
   * The API refused the credential. The host decides what follows -- the
   * standalone shell asks for a token again -- so a module never draws its
   * own sign-in.
   */
  onUnauthorized: () => void
}

/**
 * A setting the host can offer for a module, in its own settings screen.
 * Values are the host's to keep; the module reads them through its context.
 */
export interface ModuleSetting {
  key: string
  label: string
  description: string
  options: { value: string; label: string }[]
  default: string
}

/** What a module's UI package exports. */
export interface ModuleDefinition {
  /** The id its API's GET /v1/module answers, so a host can match the two. */
  id: string
  title: string
  /**
   * Every screen, each under the module's own prefix (/flows/...), the
   * prefix the cross-module URL contract links to. A route's `meta.title`
   * names its browser tab: a string, or a function of the route.
   */
  routes: RouteRecordRaw[]
  nav: NavGroup[]
  settings: ModuleSetting[]
  /** Called once, before any of the module's screens renders. */
  configure: (ctx: ModuleContext) => void
}
