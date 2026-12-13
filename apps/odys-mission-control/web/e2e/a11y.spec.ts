import AxeBuilder from '@axe-core/playwright'
import { expect, test, type Page } from '@playwright/test'
import path from 'node:path'
import { SERVERS, shotDir } from './env'
import { renderAllPanels, signIn } from './helpers'

// G4.6 accessibility: axe (serious and critical) over every perspective in
// the evaluator role, the G4.5 range and palette UI, and the 100k-record
// navigators on the stress fixture. The Brain role's four views are covered
// in brain.spec.ts. Each perspective is also captured at 1440 px.

async function violations(page: Page, include?: string) {
  await renderAllPanels(page)
  // @axe-core/playwright bundles older playwright-core typings; the runtime Page is compatible.
  let b = new AxeBuilder({ page: page as unknown as ConstructorParameters<typeof AxeBuilder>[0]['page'] })
  if (include) b = b.include(include)
  const r = await b.analyze()
  return r.violations.filter((v) => v.impact === 'serious' || v.impact === 'critical').map((v) => `${v.id}: ${v.nodes.length} × ${v.nodes[0]?.target}`)
}

test('evaluator role: every perspective, with a range selected', async ({ page }) => {
  await signIn(page, '?view=world&t=300&r=240-360')
  await expect(page.getByTestId('range-band')).toBeVisible()
  for (const [key, name] of [
    ['1', 'world'],
    ['2', 'brain'],
    ['3', 'aiobs'],
    ['4', 'evaluator'],
  ] as const) {
    await page.locator('main').focus()
    await page.keyboard.press(key)
    await expect(page.getByTestId(`view-${name}`)).toBeVisible()
    // the pointer rests off the graph: hovering a node deliberately dims
    // the rest of the graph to its neighbourhood
    await page.mouse.move(0, 0)
    await page.waitForTimeout(500)
    expect(await violations(page), `evaluator ${name}`).toEqual([])
    await page.screenshot({ path: path.join(shotDir(), `g4-eval-${name}-1440.png`) })
  }
  await page.keyboard.press('Control+k')
  await expect(page.getByRole('dialog', { name: 'Command palette' })).toBeVisible()
  expect(await violations(page), 'palette over the evaluator view').toEqual([])
})

test('stress fixture: Brain view navigators and the zoomed strip', async ({ page }) => {
  // axe over the full stress page (about 22,000 elements) takes about a minute
  test.setTimeout(180_000)
  await page.goto(`${SERVERS.stress}/?view=brain&t=300&r=240-360`)
  await expect(page.locator('.navigator[data-plane=logs]')).toBeVisible({ timeout: 30_000 })
  await expect(page.locator('.navigator[data-plane=spans]')).toBeVisible()
  await page.getByRole('button', { name: 'Zoom strip to range' }).click()
  expect(await violations(page)).toEqual([])
  await page.screenshot({ path: path.join(shotDir(), 'g4-stress-brain-1440.png') })
})
