import { test, expect } from './fixtures'

test('saves a view, opens it from Saved queries, renames it and deletes it', async ({ page }) => {
  const name = `e2e ${Date.now()}`
  await page.goto('/flows/explore?view=top')
  await expect(page.locator('tbody tr').first()).toBeVisible()
  const saved = page.url().replace(/^https?:\/\/[^/]+/, '')

  await page.locator('[data-save-view]').click()
  await page.locator('[data-save-name]').fill(name)
  await page.locator('[data-save-confirm]').click()
  await expect(page.locator('[data-save-view]')).toHaveText('Saved')

  await page.getByRole('link', { name: 'Saved queries' }).click()
  const row = page.locator('[data-saved] tbody tr', { hasText: name })
  await expect(row).toBeVisible()
  await expect(row.locator('[data-open]')).toHaveAttribute('href', saved)

  await row.locator('[data-rename]').click()
  await page.locator('[data-rename-input]').fill(`${name} renamed`)
  await page.locator('[data-rename-input]').press('Enter')
  const renamed = page.locator('[data-saved] tbody tr', { hasText: `${name} renamed` })
  await expect(renamed).toBeVisible()

  await renamed.locator('[data-open]').click()
  await expect(page).toHaveURL(new RegExp(`${saved.replace(/[?]/g, '\\?')}$`))
  await expect(page.locator('[data-save-view]')).toHaveText('Saved')

  await page.goto('/flows/saved')
  await page.locator('[data-saved] tbody tr', { hasText: `${name} renamed` }).locator('[data-delete]').click()
  await page.locator('[data-delete-yes]').click()
  await expect(page.locator('[data-deleted]')).toContainText(`Deleted “${name} renamed”`)
  await expect(page.getByText(`${name} renamed`, { exact: true })).toHaveCount(0)
})
