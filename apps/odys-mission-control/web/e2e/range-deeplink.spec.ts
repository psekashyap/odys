import { expect, test, type Page } from '@playwright/test'
import path from 'node:path'
import { SERVERS, shotDir } from './env'

// G4.5 time range (keyboard and shift-drag), strip zoom, and deep links that
// round-trip every piece of the mission context, including a log record.

const param = (page: Page, k: string) => new URL(page.url()).searchParams.get(k)
const strip = (page: Page) => page.getByTestId('chronostrip-svg')

test('range by keyboard, zoom, clear, and round trip through a reload', async ({ page }) => {
  await page.goto(`${SERVERS.brain}/?view=world&t=300`)
  await expect(page.locator('[data-node]').first()).toBeVisible()
  await strip(page).focus()
  // { sets the start at the cursor, ] steps, } sets the end at the cursor
  await page.keyboard.press('{')
  for (let i = 0; i < 4; i++) await page.keyboard.press('ArrowRight')
  await page.keyboard.press('}')
  await expect.poll(() => param(page, 'r')).toBe('300-360')
  await expect(page.getByTestId('range-band')).toBeVisible()
  await expect(page.getByTestId('strip-range')).toContainText('T+05:00.0 – T+06:00.0')

  // zoom the strip to the range: the axis now labels 15 s ticks inside it
  await page.keyboard.press('z')
  await expect(page.getByRole('button', { name: 'Show whole window' })).toHaveAttribute('aria-pressed', 'true')
  const ticks = await page.locator('[data-testid=chronostrip-svg] .axis-label').allTextContents()
  expect(ticks).toContain('05:15')
  expect(ticks).not.toContain('08:00')
  await page.screenshot({ path: path.join(shotDir(), 'g4-range-zoom.png') })

  // the deep link restores the range after a reload
  const url = page.url()
  await page.goto(url)
  await expect(page.getByTestId('strip-range')).toContainText('T+05:00.0 – T+06:00.0')
  await expect.poll(() => param(page, 'r')).toBe('300-360')

  // R clears it everywhere
  await strip(page).focus()
  await page.keyboard.press('r')
  await expect(page.getByTestId('range-band')).toHaveCount(0)
  await expect.poll(() => param(page, 'r')).toBeNull()
})

test('shift-drag on the strip selects a range; a plain drag only scrubs', async ({ page }) => {
  await page.goto(`${SERVERS.brain}/?view=world&t=100`)
  await expect(page.locator('[data-node]').first()).toBeVisible()
  const box = (await strip(page).boundingBox())!
  const y = box.y + box.height / 2
  await page.keyboard.down('Shift')
  await page.mouse.move(box.x + box.width * 0.4, y)
  await page.mouse.down()
  await page.mouse.move(box.x + box.width * 0.55, y, { steps: 6 })
  await page.mouse.up()
  await page.keyboard.up('Shift')
  await expect(page.getByTestId('range-band')).toBeVisible()
  await expect.poll(() => param(page, 'r')).toMatch(/^\d+(\.\d)?-\d+(\.\d)?$/)
  const [from, to] = param(page, 'r')!.split('-').map(Number)
  expect(to! - from!).toBeGreaterThan(30)
  // the cursor did not move with the range drag
  expect(param(page, 't')).toBe('100')
  await page.screenshot({ path: path.join(shotDir(), 'g4-range.png') })
})

test('a log deep link reopens the same record with range, cursor and view', async ({ page }) => {
  const base = SERVERS.brain
  const ep = (await (await page.request.get(`${base}/api/v1/brain/episodes`)).json()).data.episodes[1].episode_id
  const pg = await (await page.request.get(`${base}/api/v1/brain/episodes/${ep}/logs?limit=1&at_s=200`)).json()
  const r = pg.data.records[0]
  const id = `${r.t_s.toFixed(6)}:${r.service}:${r.span_id ?? r.event}`
  const q = new URLSearchParams({ view: 'brain', ep, t: '200', r: '180-240', sel: `log:${id}` })
  await page.goto(`${base}/?${q}`)
  const card = page.getByTestId('log-card')
  await expect(card).toBeVisible({ timeout: 20_000 })
  await expect(card).toContainText(r.service)
  await expect(card).toContainText(r.event)
  await expect(page.getByTestId('strip-range')).toContainText('T+03:00.0 – T+04:00.0')
  // every parameter survives the app's own URL rewrite
  await page.waitForTimeout(300)
  const after = new URL(page.url()).searchParams
  for (const [k, v] of q) expect(after.get(k), k).toBe(v)
  // the selected row is marked in the list
  await expect(page.locator('.lt-row.selected')).toHaveCount(1)
})

test('malformed deep links fall back safely', async ({ page }) => {
  for (const bad of ['r=360-300', 'r=abc', 'r=1-2-3', 'sel=log:<script>', 'sel=nope:x', 't=-5', 'view=admin']) {
    await page.goto(`${SERVERS.brain}/?view=world&t=300&${bad}`)
    await expect(page.locator('[data-node]').first()).toBeVisible()
    await expect(page.getByTestId('range-band')).toHaveCount(0)
    await expect(page.getByTestId('log-card')).toHaveCount(0)
  }
})
