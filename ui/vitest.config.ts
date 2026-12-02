// vitest/config rather than plain vite: it carries the `test` block's types,
// which vue-tsc would otherwise reject.
import { defineConfig } from 'vitest/config'
import vue from '@vitejs/plugin-vue'

// One run over every package, as one tsconfig covers them: the packages
// import each other by name, through the workspace links.
export default defineConfig({
  plugins: [vue()],
  test: {
    environment: 'jsdom',
    include: ['packages/*/src/**/*.test.ts', 'shell/src/**/*.test.ts'],
    // A pinned zone with an offset, so a test that asserts a rendered clock
    // means the same thing on a laptop and in CI, and code that confuses
    // local and UTC time cannot pass by coincidence.
    env: { TZ: 'America/New_York' },
    setupFiles: ['./vitest.setup.ts'],
  },
})
