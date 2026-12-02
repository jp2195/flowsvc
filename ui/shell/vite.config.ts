import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import { fileURLToPath, URL } from 'node:url'

export default defineConfig({
  plugins: [vue()],
  build: {
    // Straight into the Go package that embeds it: go:embed cannot reach
    // outside its own directory, so the output has to land there rather
    // than be copied in by a step someone can forget. emptyOutDir wipes
    // webui/dist/.gitkeep; public/.gitkeep is copied back in after it.
    outDir: fileURLToPath(new URL('../../webui/dist', import.meta.url)),
    emptyOutDir: true,
  },
  server: {
    // Same origin in development too, so the API needs no CORS: flow-api
    // serves both in production. 9482 is the dev stack's flow-api.
    proxy: { '/v1': 'http://127.0.0.1:9482' },
  },
})
