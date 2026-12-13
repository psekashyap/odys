import { expect, test } from '@playwright/test'
import path from 'node:path'

// Browser verification of the Q1/Q2 (episode science) panel against running servers (`odys ui up <post-seal dir>` or
// `odys demo`). The records are evaluator-only: the Brain-safe origin must never request them, and the evaluator shows
// them as recorded, with NOT QUALIFIED unless the record itself says QUALIFIED.
//
//   ODYS_DEMO_BRAIN   Brain-safe origin (default http://127.0.0.1:8740)
//   ODYS_DEMO_EVAL    evaluator origin (default http://127.0.0.2:8741)
//   ODYS_DEMO_TOKEN   an evaluator session token (`odys ui token`)
//   ODYS_EXPECT_MODE  DEMO (the labelled synthetic demo) or REPLAY (sealed evidence)
//   ODYS_EXPECT_Q     optional "Q1/Q2" every served episode row must show, for example VALID/REFUSE
//   ODYS_EXPECT_MISSING  1 when a failed (MISSING) recorded step must be shown as such
//   ODYS_SHOT_DIR     where screenshots go

const BRAIN = process.env.ODYS_DEMO_BRAIN ?? 'http://127.0.0.1:8740'
const EVAL = process.env.ODYS_DEMO_EVAL ?? 'http://127.0.0.2:8741'
const MODE = process.env.ODYS_EXPECT_MODE ?? 'REPLAY'

test('Brain-safe origin: no science record is requested and the mode is labelled', async ({ page }) => {
  const asked: string[] = []
  page.on('request', (r) => r.url().includes('/evaluator/') && asked.push(r.url()))
  await page.goto(`${BRAIN}/?view=replay`)
  await expect(page.getByTestId('view-replay')).toBeVisible()
  const bar = page.getByTestId('provenance-bar')
  if (MODE === 'DEMO') await expect(bar).toContainText('DEMO · SYNTHETIC TEST DATA')
  else await expect(bar).toContainText('REPLAY')
  await expect(bar).toContainText('NOT QUALIFIED')
  await page.getByTestId('replay-episode').first().click()
  await page.getByTestId('replay-tab-evaluation').click()
  await expect(page.getByTestId('replay-evaluation-lock')).toBeVisible()
  await expect(page.getByTestId('odys-science')).toHaveCount(0)
  expect(asked, 'the Brain-safe origin requests no evaluator route').toEqual([])
  expect((await page.request.get(`${BRAIN}/api/v1/evaluator/odys/science`)).status()).toBe(404)
})

test('evaluator: Q1/Q2 as recorded, NOT QUALIFIED, with refusals visible', async ({ page }) => {
  const tok = process.env.ODYS_DEMO_TOKEN
  expect(tok, 'ODYS_DEMO_TOKEN').toBeTruthy()
  await page.goto(`${EVAL}/?view=replay`)
  await page.getByTestId('token-input').fill(tok as string)
  await page.getByTestId('signin-submit').click()
  await expect(page.getByTestId('role-badge')).toHaveText(/EVALUATOR/)
  await page.getByTestId('replay-episode').first().click()
  await page.getByTestId('replay-tab-evaluation').click()
  const panel = page.getByTestId('odys-science')
  await expect(panel).toBeVisible()
  const rows = panel.locator('tr[data-episode]')
  await expect(rows.first()).toBeVisible()
  const n = await rows.count()
  for (let i = 0; i < n; i++) {
    const r = rows.nth(i)
    if (process.env.ODYS_EXPECT_Q) {
      const [q1, q2] = process.env.ODYS_EXPECT_Q.split('/')
      await expect(r).toHaveAttribute('data-q1', q1)
      await expect(r).toHaveAttribute('data-q2', q2)
    }
    await expect(r.getByTestId('science-qualification')).toHaveText('NOT QUALIFIED')
  }
  await expect(panel.locator('[data-provenance=QUALIFIED]')).toHaveCount(0)
  if (process.env.ODYS_EXPECT_MISSING === '1') await expect(panel.getByTestId('science-step-missing')).toContainText('Q1 MISSING · Q2 MISSING')
  if (process.env.ODYS_SHOT_DIR) await panel.screenshot({ path: path.join(process.env.ODYS_SHOT_DIR, `science-${MODE.toLowerCase()}.png`) })
})
