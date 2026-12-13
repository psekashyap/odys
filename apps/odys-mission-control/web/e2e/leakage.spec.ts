import { expect, test } from '@playwright/test'
import fs from 'node:fs'
import path from 'node:path'
import { canaryTokens, MODULE, SERVERS } from './env'
import { scanLeaks } from './helpers'

// The canary bundle plants unique tokens only in its evaluator partition.
// A Brain-role browser session must never receive any of them, in any
// spelling, in any response, DOM text or storage entry. Static assets are UI
// code: they may name evaluator vocabulary but never an evaluator value.
test('canary: Brain-role browser session receives zero evaluator tokens', async ({ page }) => {
  const { instance, vocabulary } = canaryTokens()
  const all = [...instance, ...vocabulary]
  expect(scanLeaks(`x ${instance[0]} y`, all).length, 'scanner self-test').toBeGreaterThan(0)
  const bodies: string[] = []
  page.on('response', async (r) => {
    // API responses and the HTML document are data; /assets/* are UI code (scanned below)
    if (!r.url().startsWith(SERVERS.canary) || r.url().includes('/assets/')) return
    try {
      bodies.push(await r.text())
    } catch {
      /* redirects have no body */
    }
  })
  await page.goto(`${SERVERS.canary}/?view=world&t=300`)
  await expect(page.locator('[data-node]').first()).toBeVisible()
  const dom: string[] = []
  for (const key of ['1', '2', '3', '4']) {
    await page.keyboard.press(key)
    await page.waitForTimeout(400)
    dom.push(await page.content())
  }
  await page.keyboard.press('1')
  // a wide layered graph opens at a readable zoom from its left edge; Fit shows it all
  await page.getByRole('button', { name: 'Fit graph' }).click()
  await page.locator('[data-node]').nth(5).click()
  await page.keyboard.press('2')
  await page.locator('.trace-row').first().click()
  await expect(page.locator('.waterfall')).toBeVisible()
  dom.push(await page.content())
  // G4.5 surfaces: both record navigators scrolled both ways inside a range,
  // a log record card, and the palette's service and episode listing
  await page.goto(`${SERVERS.canary}/?view=brain&t=300&r=200-400`)
  await expect(page.locator('.navigator[data-plane=logs]')).toBeVisible()
  for (const id of ['logs-scroller', 'spans-scroller']) {
    const sc = page.getByTestId(id)
    await sc.evaluate((el) => (el.scrollTop = el.scrollHeight))
    await page.waitForTimeout(300)
    await sc.evaluate((el) => (el.scrollTop = 0))
    await page.waitForTimeout(300)
  }
  await page.getByTestId('logs-scroller').locator('[role=row]').nth(2).click()
  await expect(page.getByTestId('log-card')).toBeVisible()
  await page.keyboard.press('Control+k')
  await page.getByRole('dialog', { name: 'Command palette' }).getByRole('combobox').fill('e')
  dom.push(await page.content())
  await page.keyboard.press('Escape')
  const storage = await page.evaluate(() => JSON.stringify({ ...localStorage, ...sessionStorage }))
  const assets = fs
    .readdirSync(path.join(MODULE, 'web', 'dist', 'assets'))
    .filter((f) => f.endsWith('.js') || f.endsWith('.css'))
    .map((f) => fs.readFileSync(path.join(MODULE, 'web', 'dist', 'assets', f), 'utf8'))
  expect(bodies.length).toBeGreaterThan(20)
  // data the Brain role received: no token of any kind
  const data = [...bodies, ...dom, storage].join('\n')
  expect(data.length).toBeGreaterThan(500_000)
  expect(scanLeaks(data, all)).toEqual([])
  // shipped code may name evaluator vocabulary, never an evaluator value
  expect(scanLeaks(assets.join('\n'), instance)).toEqual([])
})

test('brain server answers no evaluator route at all', async ({ request }) => {
  for (const p of ['/api/v1/evaluator/catalogue', '/api/v1/evaluator/cases', '/api/v1/auth/session']) {
    const r = await request.get(`${SERVERS.canary}${p}`)
    expect(r.status(), p).toBe(404)
  }
})
