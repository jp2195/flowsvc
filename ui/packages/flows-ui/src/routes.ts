import type { RouteLocationNormalized, RouteRecordRaw } from 'vue-router'
import type { NavGroup } from '@jp2195/ui-kit'

// Every screen lives under /flows: the prefix the cross-module URL contract
// links to (/flows/explore?q=...), whichever host mounts the module.
export const routes: RouteRecordRaw[] = [
  { path: '/flows', redirect: '/flows/explore' },
  { path: '/flows/explore', name: 'flows-explore', component: () => import('./views/explorer/ExplorerView.vue'), meta: { title: 'Explorer' } },
  { path: '/flows/search', name: 'flows-search', component: () => import('./views/FlowSearchView.vue'), meta: { title: 'Flow search' } },
  { path: '/flows/sites', name: 'flows-sites', component: () => import('./views/SitesView.vue'), meta: { title: 'Site to site' } },
  { path: '/flows/exporters', name: 'flows-exporters', component: () => import('./views/ExportersView.vue'), meta: { title: 'Exporters' } },
  { path: '/flows/exporters/:ip', name: 'flows-exporter', component: () => import('./views/InterfacesView.vue'), meta: { title: (r: RouteLocationNormalized) => `${String(r.params.ip)} · Exporters` } },
  { path: '/flows/saved', name: 'flows-saved', component: () => import('./views/SavedView.vue'), meta: { title: 'Saved queries' } },
  { path: '/flows/about', name: 'flows-about', component: () => import('./views/AboutView.vue'), meta: { title: 'About' } },
]

export const nav: NavGroup[] = [
  {
    label: 'Flows',
    items: [
      { to: '/flows/explore', label: 'Explorer', icon: 'M1.5 12.5l3.5-4 3 2.5 5.5-7' },
      { to: '/flows/search', label: 'Flow search', icon: 'M2 3.5h7M2 7h5M2 10.5h4M11.5 12.5a2.5 2.5 0 1 0 0-5a2.5 2.5 0 1 0 0 5M13.3 12.3l1.7 1.7' },
      { to: '/flows/sites', label: 'Site to site', icon: 'M2 2h4v4H2zM10 10h4v4h-4zM6 4h4.5a1.5 1.5 0 0 1 1.5 1.5V10' },
      {
        to: '/flows/exporters',
        label: 'Exporters',
        icon: 'M2 2.5h12v4.5H2zM2 9h12v4.5H2zM4.5 4.75h.1M4.5 11.25h.1',
      },
      { to: '/flows/saved', label: 'Saved queries', icon: 'M4 2h8v12l-4-3-4 3z' },
      { to: '/flows/about', label: 'About', icon: 'M2 8a6 6 0 1 0 12 0a6 6 0 1 0-12 0M8 7.2V11M8 5h.01' },
    ],
  },
]
