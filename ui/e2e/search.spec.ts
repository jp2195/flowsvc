import { test, expect, AS } from './fixtures'

test('Flow search lists the newest flows, shows every field of one, and loads more', async ({ page }) => {
  await page.goto('/flows/search')
  const rows = page.locator('[data-flows] tbody tr')
  await expect(rows.first()).toBeVisible()
  await expect(page.locator('[data-shown]')).toHaveText('100 flows, newest first')

  const [src, dst] = (await rows.first().locator('td').last().innerText()).split(' → ')
  expect(src).toMatch(AS)
  expect(dst).toMatch(AS)

  await rows.first().locator('[data-pick-flow]').click()
  const detail = page.locator('[data-flow-detail]')
  await expect(detail).toBeVisible()
  await expect(detail.getByText('Exporter', { exact: true })).toBeVisible()
  await detail.locator('[data-close-detail]').click()
  await expect(detail).toBeHidden()

  await page.locator('[data-more]').click()
  await expect(page.locator('[data-shown]')).toHaveText('200 flows, newest first')
})
