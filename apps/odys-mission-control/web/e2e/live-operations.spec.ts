import { expect, test } from '@playwright/test'
import path from 'node:path'
import { SERVERS, shotDir } from './env'
import { openBrain } from './helpers'

// The ops-brain server reads internal/odysrec/testdata/liveops-test-fixture: a TEST
// FIXTURE written by governance.py operations over test doubles (nothing was executed
// on any cluster). It shows the operational view of governed LIVE decisions: served
// LIVE_NOT_VERIFIED, never LIVE, read-only, and never crediting the Brain.
test.describe('Governed live operations (test fixture)', () => {
  test('links observation, decision, verdict, connector answer, outcome and attribution', async ({ page }) => {
    await openBrain(page, '?view=brain&t=300', SERVERS.opsBrain)
    const panel = page.getByTestId('odys-live-operations')
    await expect(panel).toHaveAttribute('data-panel-state', 'LIVE_OBSERVED')
    await expect(panel).toContainText('not proof')
    const rows = panel.locator('tr[data-op-seq]')
    await expect(rows).toHaveCount(2)

    const done = rows.nth(0)
    await expect(done).toHaveAttribute('data-executed', 'true')
    await expect(done).toHaveAttribute('data-outcome', 'MEASURED')
    await expect(done).toHaveAttribute('data-attribution', 'NOT_ESTABLISHED_NO_COUNTERFACTUAL')
    await expect(done).toContainText('dec-live-0001')
    await expect(done).toContainText('deployment/checkout')
    await expect(done).toContainText('ALLOWED')
    await expect(done).toContainText('test-fixture-operator')
    await expect(done).toContainText('ACCEPTED')
    await expect(done).toContainText('RECOVERED')
    await expect(done).toContainText('90 s')

    const rejected = rows.nth(1)
    await expect(rejected).toHaveAttribute('data-executed', 'false')
    await expect(rejected).toHaveAttribute('data-outcome', 'NOT_APPLICABLE')
    await expect(rejected).toHaveAttribute('data-attribution', 'NOT_APPLICABLE_NOT_EXECUTED')
    await expect(rejected).toContainText('REJECTED')
    await expect(rejected).toContainText('ACTION_ALLOWED')

    await expect(panel).toContainText('the Brain is not credited')
    // read-only: no control can authorize or execute anything, and nothing is served LIVE
    await expect(panel.locator('button, input, select, textarea, form')).toHaveCount(0)
    await expect(page.locator('[data-panel-state=LIVE], .state-chip[data-state=LIVE]')).toHaveCount(0)
    await panel.scrollIntoViewIfNeeded()
    await panel.screenshot({ path: path.join(shotDir(), 'live-operations.png') })
  })

  // internal/odysrec/testdata/liveloop-test-fixture (gen_liveloop.py): the live loop's per-episode records of a
  // campaign, written by hand in the producers' shapes (nothing was executed anywhere). Without a connector journal on
  // this server, the executed restart is shown executed as its record states, labelled LIVE_NOT_VERIFIED, never LIVE.
  test('shows the live loop of each episode and its executed decision, not verified without a connector journal', async ({ page }) => {
    await openBrain(page, '?view=brain&t=300', SERVERS.opsBrain)
    const panel = page.getByTestId('odys-live')
    await expect(panel).toHaveAttribute('data-panel-state', 'LIVE_OBSERVED')
    await expect(panel).not.toContainText('Nothing was executed')
    await expect(panel.locator('[data-live-episode-id]')).toHaveCount(2)
    await expect(panel.locator('[data-live-episode-id="ep-0a0a0a0a0a0a0a0a0a0a"]')).toHaveAttribute('data-loop', 'ENDED')
    await expect(panel.locator('[data-live-episode-id="ep-0a0a0a0a0a0a0a0a0a0a"]')).toContainText('restart SUCCEEDED')
    await expect(panel.locator('[data-live-episode-id="ep-0b0b0b0b0b0b0b0b0b0b"]')).toContainText('running')
    await expect(panel.locator('tr[data-live-seq]')).toHaveCount(4)
    const executed = panel.locator('tr[data-live-episode="ep-0a0a0a0a0a0a0a0a0a0a"][data-live-seq="1"]')
    await expect(executed).toHaveAttribute('data-executed', 'true')
    await expect(executed).toHaveAttribute('data-execution-label', 'LIVE_NOT_VERIFIED')
    await expect(executed).toContainText('no connector journal')
    await expect(panel.locator('tr[data-execution-label="LIVE_NOT_VERIFIED"]')).toHaveCount(1)
    await expect(page.locator('[data-panel-state=LIVE], .state-chip[data-state=LIVE]')).toHaveCount(0)
    await panel.scrollIntoViewIfNeeded()
    await panel.screenshot({ path: path.join(shotDir(), 'live-loop.png') })
  })
})
