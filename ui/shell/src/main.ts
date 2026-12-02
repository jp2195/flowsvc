import { createApp } from 'vue'
import { createPinia } from 'pinia'
import { PiniaColada } from '@pinia/colada'
import '@jp2195/ui-kit/styles/tokens.css'
import '@jp2195/ui-kit/styles/controls.css'
import App from './App.vue'
import { modules } from './modules'
import { buildRouter } from './router'
import { refuse, session } from './session'

// Each module is told where its API is and how to get the token, before any
// of its screens renders. Standalone, flow-api serves the page and the API
// both, so the base is this origin.
for (const m of modules) {
  m.configure({ apiBase: '', token: () => session.token, onUnauthorized: refuse })
}

const app = createApp(App)
app.use(createPinia())
// One query cache for every module's generated calls.
app.use(PiniaColada)
app.use(buildRouter(modules))
app.mount('#app')
