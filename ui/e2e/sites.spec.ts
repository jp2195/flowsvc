import { test, expect } from './fixtures'

test('Site to site draws its matrix, and a cell opens the traffic between the pair', async ({ page }) => {
  await page.goto('/flows/sites')
  const matrix = page.locator('[data-matrix]')
  await expect(matrix).toBeVisible()
  // With no prefixes loaded every address is "No site", so there is always
  // at least that cell.
  const cell = matrix.locator('button[data-cell]').first()
  await expect(cell).toBeVisible()
  await cell.click()
  await expect(page.locator('[data-pair-detail]')).toBeVisible()
  await expect(page).toHaveURL(/src=.*dst=|dst=.*src=/)
})
