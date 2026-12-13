import { expect, test } from '@playwright/test'

// odys-live-v1 against a running demo whose Brain server has --live-observations (ODYS_LIVE_OBSERVATIONS):
// the live panel is labelled LIVE_NOT_VERIFIED (never LIVE), shows the Brain's decision and governance's verdict, and
// an execution only where its record or this host's verified connector journal shows one (labelled LIVE only from the
// journal; ODYS_EXPECT_EXECUTED=true|false pins the first row).
const BRAIN = process.env.ODYS_DEMO_BRAIN ?? 'http://127.0.0.1:8740'

test('live observations on the Brain-safe origin', async ({ page }) => {
  await page.goto(`${BRAIN}/?view=brain`)
  const panel = page.getByTestId('odys-live')
  await expect(panel).toBeVisible({ timeout: 30000 })
  await expect(panel).toHaveAttribute('data-panel-state', 'LIVE_OBSERVED')
  await expect(panel).toContainText('Live · not verified')
  const rows = panel.locator('tr[data-live-seq]')
  await expect(rows.first()).toBeVisible()
  await expect(rows.first()).toHaveAttribute('data-executed', process.env.ODYS_EXPECT_EXECUTED ?? /^(true|false)$/)
  // the recovery handoff column: ODYS's request or why not, never the executor's outcome (OFF without --handoff-dir)
  await expect(rows.first()).toHaveAttribute('data-handoff', /^(OFF|NOT_REQUESTED|REQUESTED)$/)
  if (process.env.ODYS_EXPECT_HANDOFF) await expect(rows.first()).toHaveAttribute('data-handoff', process.env.ODYS_EXPECT_HANDOFF)
  // which view the models and the Brain read: the live 5 s view, or the 15 s one ('' in a record from before the 5 s lane)
  await expect(rows.first().locator('td[data-view-used]')).toHaveAttribute('data-view-used', /^(5s|15s|)$/)
  if (process.env.ODYS_EXPECT_VIEW) await expect(rows.first().locator('td[data-view-used]')).toHaveAttribute('data-view-used', process.env.ODYS_EXPECT_VIEW)
  // the live panel itself is never LIVE; inside it only an execution found in the verified connector journal is
  await expect(panel.locator('.state-chip[data-state="LIVE"]')).toHaveCount(await panel.locator('[data-execution-label="LIVE"] .state-chip[data-state="LIVE"]').count())
  if (process.env.ODYS_SHOT_DIR) await panel.screenshot({ path: `${process.env.ODYS_SHOT_DIR}/live-panel.png` })
})
