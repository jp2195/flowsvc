import { defineConfig, devices } from '@playwright/test'

// End-to-end tests of the flow UI as flow-api serves it, against the dev
// compose stack (docker-compose.dev.yml): its synthetic exporters supply the
// traffic, so every screen has something real to show. `make e2e` runs them;
// FLOWSVC_E2E_URL and FLOWSVC_E2E_TOKEN point them at another flow-api.
export const BASE_URL = process.env.FLOWSVC_E2E_URL ?? 'http://127.0.0.1:9482'

export default defineConfig({
  testDir: '.',
  globalSetup: './setup.ts',
  // Saved queries are per tenant, so tests that write them would see each
  // other's: one worker keeps the run in order.
  workers: 1,
  fullyParallel: false,
  forbidOnly: !!process.env.CI,
  retries: process.env.CI ? 1 : 0,
  reporter: process.env.CI ? [['list'], ['html', { open: 'never', outputFolder: 'report' }]] : 'list',
  outputDir: 'results',
  use: {
    baseURL: BASE_URL,
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
    // A Chromium already on this machine, when the one this release pins
    // is not installed.
    launchOptions: process.env.FLOWSVC_E2E_CHROMIUM ? { executablePath: process.env.FLOWSVC_E2E_CHROMIUM } : {},
  },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'], viewport: { width: 1440, height: 900 } } }],
})
