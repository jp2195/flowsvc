import { createRouter, createWebHistory, type RouteRecordRaw, type Router, type RouterHistory } from 'vue-router'
import type { ModuleDefinition } from '@jp2195/ui-kit'
import { tallEnough } from './scroll'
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
    { path: '/:pathMatch(.*)*', name: 'not-found', component: NotFound, meta: { title: 'Nothing here' } },
  ]
}

export function buildRouter(modules: ModuleDefinition[], history: RouterHistory = createWebHistory()) {
  const router: Router = createRouter({
    history,
    routes: buildRoutes(modules),
    // Back returns to where the reader was; a new screen starts at its top.
    // A change to the query alone is the same screen, so it stays put.
    scrollBehavior: async (to, from, saved) => {
      if (to.path === from.path) return false
      if (!saved?.top) return { top: 0 }
      return (await tallEnough(saved.top, () => router.currentRoute.value.fullPath === to.fullPath)) && saved
    },
  })
  router.afterEach((to, _from, failure) => {
    if (failure) return
    const t = to.meta.title
    const title = typeof t === 'function' ? t(to) : t
    document.title = title ? `${title} · Flows` : 'Flows'
  })
  return router
}
