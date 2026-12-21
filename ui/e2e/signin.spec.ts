import { test, expect } from '@playwright/test'
import { TOKEN } from './fixtures'

// The one spec that does not start signed in: it signs in through the form.
test('refuses a wrong token, signs in with a current one, and keeps it for the tab', async ({ page }) => {
  await page.goto('/flows/explore')
  await expect(page.getByRole('heading', { name: 'Sign in with an API token' })).toBeVisible()

  await page.getByLabel('API token').fill('not-a-token')
  await page.getByRole('button', { name: 'Continue' }).click()
  await expect(page.getByRole('alert')).toContainText('flow-api refused that token')

  await page.getByLabel('API token').fill(TOKEN)
  await page.getByRole('button', { name: 'Continue' }).click()
  await expect(page.getByRole('heading', { name: 'Explorer', level: 1 })).toBeVisible()

  await page.reload()
  await expect(page.getByRole('heading', { name: 'Explorer', level: 1 })).toBeVisible()
  await page.getByRole('button', { name: 'Sign out' }).click()
  await expect(page.getByRole('heading', { name: 'Sign in with an API token' })).toBeVisible()
})
