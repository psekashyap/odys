import { expect, test, type Page } from '@playwright/test'
import fs from 'node:fs'
import path from 'node:path'
import { SERVERS, shotDir } from './env'

// G4.5/G4.6 virtualized record navigation on the stress fixture (labelled
// synthetic, ~100k logs and ~50k spans per episode). Frame intervals are
// sampled with requestAnimationFrame while the log list scrolls through
// pages loaded in both directions from the cursor.

// measured spec: no Playwright trace recorder (see perf.spec.ts)
test.use({ trace: 'off' })

const nav = (page: Page) => page.locator('.navigator[data-plane=logs]')
const rows = async (page: Page) => Number(await nav(page).getAttribute('data-rows'))

async function firstEpisode(page: Page, base: string): Promise<string> {
  const r = await page.request.get(`${base}/api/v1/brain/episodes`)
  return (await r.json()).data.episodes[0].episode_id
}

test('100k-log navigation: both directions, scroll frame p95, jump to time, range filter', async ({ page }) => {
  test.setTimeout(180_000)
  const base = SERVERS.stress
  await page.goto(`${base}/?view=brain&t=300`)
  await expect(nav(page)).toBeVisible({ timeout: 30_000 })
  const total = Number(await nav(page).getAttribute('data-total'))
  expect(total, 'records in the episode').toBeGreaterThanOrEqual(100_000)
  // the list is anchored at the cursor and fills backwards as well
  await expect.poll(() => rows(page), { timeout: 20_000 }).toBeGreaterThan(400)
  await expect(nav(page).locator('.nav-foot')).toContainText('anchored at T+05:00')

  // scroll frame intervals: 150 scroll steps down then 150 up (about 30k
  // rows of travel), each step one frame apart, loading pages as it goes
  const scroller = page.getByTestId('logs-scroller')
  await scroller.evaluate(async (el) => {
    const w = window as unknown as { __frames: number[] }
    w.__frames = []
    let last = performance.now()
    let on = true
    const tick = (t: number) => {
      w.__frames.push(t - last)
      last = t
      if (on) requestAnimationFrame(tick)
    }
    requestAnimationFrame(tick)
    const frame = () => new Promise((r) => requestAnimationFrame(r))
    for (let i = 0; i < 150; i++) {
      el.scrollTop += 2600
      await frame()
    }
    for (let i = 0; i < 300; i++) {
      el.scrollTop -= 2600
      await frame()
    }
    on = false
  })
  const frames: number[] = await page.evaluate(() => (window as unknown as { __frames: number[] }).__frames.slice(3))
  const s = [...frames].sort((a, b) => a - b)
  const q = (p: number) => s[Math.min(s.length - 1, Math.floor(p * s.length))]!
  const loaded = await rows(page)
  const line = `PERF stress-v1 log scroll: frame p50 ${q(0.5).toFixed(1)} / p95 ${q(0.95).toFixed(1)} / p99 ${q(0.99).toFixed(1)} ms over ${s.length} frames; ${loaded} of ${total} rows loaded`
  console.log(line)
  test.info().annotations.push({ type: 'perf', description: line })
  // 60 fps is one frame per 16.7 ms; p95 under 20 ms allows timer jitter only
  expect(q(0.95), 'scroll frame p95').toBeLessThan(20)
  expect(loaded, 'pages loaded both ways while scrolling').toBeGreaterThan(2000)
  // only the visible window is mounted
  expect(await scroller.locator('[role=row]').count()).toBeLessThan(80)
  fs.writeFileSync(path.join(path.dirname(shotDir()), 'perf-stress-v1-scroll.json'), JSON.stringify({ p50: q(0.5), p95: q(0.95), p99: q(0.99), frames: s.length, loaded, total }, null, 1))

  // jump to a time with the palette: the list re-anchors at the cursor
  await page.keyboard.press('Control+k')
  await page.getByRole('dialog', { name: 'Command palette' }).getByRole('combobox').fill('T+08:00')
  await page.keyboard.press('Enter')
  await expect(page.getByTestId('cursor-time')).toContainText('T+08:00')
  await expect(nav(page).locator('.nav-foot')).toContainText('anchored at T+08:00')
  // the cursor bar marks the last record at or before the cursor (the list
  // is scrolled into view first: panels out of view are not rendered)
  await scroller.scrollIntoViewIfNeeded()
  const bar = scroller.locator('.nav-cursor')
  await expect(bar).toBeAttached()
  const row = scroller.locator(`[role=row][data-index="${await bar.getAttribute('data-row')}"]`)
  await expect(row).toBeVisible()
  // rendered once on screen (the next frame after scrolling into view)
  await expect(row.locator('[role=cell]').first()).toHaveText(/\S/, { useInnerText: true })
  const t = await row.locator('[role=cell]').first().innerText()
  expect(t).toMatch(/^T\+0[78]:/)
  await page.screenshot({ path: path.join(shotDir(), 'g4-navigation-100k.png') })

  // a range filters the plane: the total is the range's, every row is in it
  const ep = await firstEpisode(page, base)
  await page.goto(`${base}/?view=brain&ep=${ep}&t=150&r=120-180`)
  await expect(nav(page)).toBeVisible({ timeout: 30_000 })
  const api = await (await page.request.get(`${base}/api/v1/brain/episodes/${ep}/logs?from_s=120.000&to_s=180.000&limit=1`)).json()
  await expect(nav(page)).toHaveAttribute('data-total', String(api.data.total))
  await expect.poll(() => rows(page)).toBeGreaterThan(100)
  await scroller.scrollIntoViewIfNeeded()
  await expect(scroller.locator('[role=row] [role=cell]:first-child').first()).toHaveText(/\S/, { useInnerText: true })
  const times = await scroller.locator('[role=row] [role=cell]:first-child').allInnerTexts()
  expect(times.length).toBeGreaterThan(10)
  for (const x of times) expect(x, 'row inside the range').toMatch(/^T\+0(2:|3:00\.0)/)
})

test('spans navigator: status filter over 50k spans', async ({ page }) => {
  const base = SERVERS.stress
  await page.goto(`${base}/?view=brain&t=300`)
  const spans = page.locator('.navigator[data-plane=spans]')
  await expect(spans).toBeVisible({ timeout: 30_000 })
  expect(Number(await spans.getAttribute('data-total'))).toBeGreaterThanOrEqual(50_000)
  await page.getByLabel('Span status').selectOption('ERROR')
  await expect.poll(async () => Number(await spans.getAttribute('data-rows')), { timeout: 20_000 }).toBeGreaterThan(0)
  await page.getByTestId('spans-scroller').scrollIntoViewIfNeeded()
  await expect(page.getByTestId('spans-scroller').locator('[role=row]').first()).toHaveText(/\S/, { useInnerText: true })
  const st = await page.getByTestId('spans-scroller').locator('[role=row]').allInnerTexts()
  for (const r of st.slice(0, 20)) expect(r).toContain('ERROR')
})
