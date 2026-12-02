import type { ModuleDefinition } from '@jp2195/ui-kit'
import { flowsModule } from '@jp2195/flows-ui'

// The modules this shell mounts: composed at build time, as the console will
// compose its enabled modules. Standalone, that is flows alone.
export const modules: ModuleDefinition[] = [flowsModule]
