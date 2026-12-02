import type { RouteRecordRaw } from 'vue-router'
import type { NavGroup } from '@jp2195/ui-kit'

// Every screen lives under /flows: the prefix the cross-module URL contract
// links to (/flows/explore?q=...), whichever host mounts the module.
export const routes: RouteRecordRaw[] = [
  { path: '/flows', redirect: '/flows/explore' },
  { path: '/flows/explore', name: 'flows-explore', component: () => import('./views/explorer/ExplorerView.vue') },
  { path: '/flows/about', name: 'flows-about', component: () => import('./views/AboutView.vue') },
]

export const nav: NavGroup[] = [
  {
    label: 'Flows',
    items: [
      { to: '/flows/explore', label: 'Explorer', icon: 'M1.5 12.5l3.5-4 3 2.5 5.5-7' },
      { to: '/flows/about', label: 'About', icon: 'M2 8a6 6 0 1 0 12 0a6 6 0 1 0-12 0M8 7.2V11M8 5h.01' },
    ],
  },
]
