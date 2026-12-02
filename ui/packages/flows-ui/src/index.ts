import type { ModuleDefinition } from '@jp2195/ui-kit'
import { configureClient } from './api/client'
import { nav, routes } from './routes'

/**
 * The flows module, as a host mounts it. Its id matches what flow-api's
 * GET /v1/module answers.
 */
export const flowsModule: ModuleDefinition = {
  id: 'flows',
  title: 'Flows',
  routes,
  nav,
  // None yet. Display preferences (bits or bytes, say) arrive with the
  // screens that would read them.
  settings: [],
  configure: configureClient,
}
