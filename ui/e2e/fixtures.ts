import { test as base, expect } from '@playwright/test'

/** The dev stack's editor token (deploy/dev/api.yaml), unless another is given. */
export const TOKEN = process.env.FLOWSVC_E2E_TOKEN ?? 'flowsvc-dev-token'

/**
 * `page` already signed in: the shell keeps the token in the tab's
 * sessionStorage, which it reads at start, so it is put there before any
 * page script runs. signin.spec.ts signs in through the form.
 */
export const test = base.extend({
  page: async ({ page }, use) => {
    await page.addInitScript((t) => sessionStorage.setItem('flowsvc.token', t), TOKEN)
    await use(page)
  },
})

export { expect }

/** A value shown as an AS: AS64496, or AS0 (unknown). */
export const AS = /^AS\d+( \(unknown\))?$/
