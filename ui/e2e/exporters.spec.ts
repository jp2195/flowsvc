import { test, expect } from './fixtures'

test("lists the synthetic exporters, and opens one's interfaces", async ({ page }) => {
  await page.goto('/flows/exporters')
  const links = page.locator('tbody tr a[href^="/flows/exporters/"]')
  await expect(links.first()).toBeVisible()
  // gen-ipfix, gen-nfv9 and gen-nfv5 are an exporter each.
  expect(await links.count()).toBeGreaterThanOrEqual(3)

  const ip = (await links.first().getAttribute('href'))!.split('/').pop()!
  await links.first().click()
  await expect(page).toHaveURL(new RegExp(`/flows/exporters/${ip.replace(/\./g, '\\.')}`))
  await expect(page.locator('[data-interfaces] tbody tr').first()).toBeVisible()
})
