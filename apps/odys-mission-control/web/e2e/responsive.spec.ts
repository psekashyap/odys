import { expect, test } from '@playwright/test'
import path from 'node:path'
import { SERVERS, shotDir } from './env'

const SIZES = [
  { name: 'mobile', width: 390, height: 844 },
  { name: 'tablet', width: 834, height: 1194 },
  { name: 'laptop', width: 1280, height: 800 },
  { name: 'wide', width: 1920, height: 1080 },
]

for (const s of SIZES) {
  test(`${s.name} ${s.width}×${s.height}: every perspective fits without horizontal scroll`, async ({ page }) => {
    await page.setViewportSize({ width: s.width, height: s.height })
    await page.goto(`${SERVERS.brain}/?view=world&t=300`)
    await expect(page.locator('[data-node]').first()).toBeVisible()
    for (const v of ['world', 'brain', 'aiobs', 'evaluator']) {
      await page.getByTestId(`rail-${v}`).click()
      await expect(page.getByTestId(`view-${v}`)).toBeVisible()
      const overflow = await page.evaluate(() => {
        const main = document.querySelector('.main') as HTMLElement
        return { doc: document.documentElement.scrollWidth - window.innerWidth, main: main.scrollWidth - main.clientWidth }
      })
      expect(overflow.doc, `${v}: page overflow`).toBeLessThanOrEqual(0)
      expect(overflow.main, `${v}: main overflow`).toBeLessThanOrEqual(1)
      await expect(page.getByTestId('chronostrip')).toBeVisible()
      if (v === 'world') {
        // the KPI band must never be squeezed by the topology canvas
        const band = await page.locator('.kpi-band').boundingBox()
        expect(band?.height ?? 0, 'KPI band height').toBeGreaterThan(50)
      }
      await page.screenshot({ path: path.join(shotDir(), `g1-${s.name}-${v}.png`) })
    }
    // selection opens the inspector on every size: by search (which centres the service), then by a real tap on it, with
    // no forced click, so a control covering the node fails the test
    await page.getByTestId('rail-world').click()
    await page.getByLabel('Find service').fill('svc-008')
    await page.getByLabel('Find service').press('Enter')
    await expect(page.getByTestId('service-card')).toBeInViewport()
    await page.getByRole('button', { name: 'Clear selection' }).click()
    await expect(page.getByTestId('service-card')).toHaveCount(0)
    await page.getByLabel('Find service').fill('')
    await page.locator('[data-node="svc-008"]').click()
    await expect(page.getByTestId('service-card')).toBeInViewport()
  })
}
