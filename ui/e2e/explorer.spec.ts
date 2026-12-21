import { test, expect, AS } from './fixtures'

test.describe('Explorer', () => {
  test('draws the last hour by source AS, and ranks the same keys on Top keys', async ({ page }) => {
    await page.goto('/flows/explore')
    const legend = page.getByRole('list', { name: 'Keys' })
    await expect(legend.getByRole('listitem').first()).toBeVisible()
    expect(await legend.getByRole('listitem').count()).toBeGreaterThan(1)

    await page.locator('[data-tab=top]').click()
    await expect(page).toHaveURL(/view=top/)
    const keys = page.locator('tbody tr td:first-child')
    await expect(keys.first()).toHaveText(AS)
    // The ranking's shares are of one total, so they add to all of it.
    const shares = await page.locator('tbody tr td:last-child').allInnerTexts()
    const sum = shares.reduce((s, t) => s + parseFloat(t), 0)
    expect(sum).toBeGreaterThan(99)
    expect(sum).toBeLessThan(101)
  })

  test('filters by a picked port, keeps the view in its link, and lists the flows it counts', async ({ page }) => {
    await page.goto('/flows/explore')
    await page.locator('[data-add-filter]').click()
    await page.locator('[data-dim]').selectOption('dst_port')
    const pick = page.locator('[data-pick]').first()
    await expect(pick).toBeVisible()
    const port = (await pick.locator('.mono').first().innerText()).trim()
    await pick.click()
    await page.locator('[data-filter-editor]').getByRole('button', { name: /add/i }).click()
    await expect(page.locator('[data-condition]')).toContainText(`Destination port is ${port}`)

    // The link carries the filter: opened afresh, it is the same view.
    const link = page.url()
    expect(link).toContain('q=')
    await page.goto(link)
    await expect(page.locator('[data-condition]')).toContainText(`Destination port is ${port}`)

    await page.locator('[data-tab=flows]').click()
    const rows = page.locator('[data-flows] tbody tr')
    await expect(rows.first()).toBeVisible()
    for (const dest of await page.locator('[data-flows] tbody tr td:nth-child(4)').allInnerTexts()) expect(dest).toMatch(new RegExp(`:${port}$`))
  })
})
