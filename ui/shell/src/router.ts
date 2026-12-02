import { createRouter, createWebHistory, type RouteRecordRaw, type RouterHistory } from 'vue-router'
import type { ModuleDefinition } from '@jp2195/ui-kit'
import NotFound from './views/NotFound.vue'

/**
 * Every module's routes, '/' sent to the first module's first screen, and
 * anything else to a page that says so. History mode: flow-api answers every
 * path outside /v1 with the app, so a deep link loads.
 */
export function buildRoutes(modules: ModuleDefinition[]): RouteRecordRaw[] {
  const home = modules[0]?.nav[0]?.items[0]?.to
  return [
    ...modules.flatMap((m) => m.routes),
    ...(home ? [{ path: '/', redirect: home }] : []),
    { path: '/:pathMatch(.*)*', name: 'not-found', component: NotFound },
  ]
}

export function buildRouter(modules: ModuleDefinition[], history: RouterHistory = createWebHistory()) {
  return createRouter({ history, routes: buildRoutes(modules) })
}
