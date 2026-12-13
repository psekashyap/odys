import { expect, test } from '@playwright/test'
import path from 'node:path'

// Browser verification of model-score provenance against running demo servers (scripts/demo-replay.sh up <run-dir>) on
// the records of a post-seal run that scored the 5 s view with the adopted M5 shadow class:
//
//   M1-M4   golden-vector parity: shown PRODUCER_ATTESTED
//   M5-D01/02  M5_SHADOW_COMPUTATIONAL_PARITY (Replay perspective, Model streams tab, stream panel): the class, "SHADOW only · NOT historical golden-vector parity", and the record's
//              limitations (including TRAINING_WINDOW_ALIGNMENT_UNVERIFIED) on the label; never PRODUCER_ATTESTED
//
//   ODYS_DEMO_BRAIN  Brain-safe origin (default http://127.0.0.1:8740)
//   ODYS_SHOT_DIR    where screenshots go

const BRAIN = process.env.ODYS_DEMO_BRAIN ?? 'http://127.0.0.1:8740'
const GOLDEN = ['M1', 'M2', 'M3', 'M4']
const SHADOW = ['M5-D01', 'M5-D02']

test('provenance: M1-M4 golden-attested, M5 labelled experimental shadow with its limitations', async ({ page }) => {
  const obs = (await (await page.request.get(`${BRAIN}/api/v1/brain/odys/observability`)).json()).data as {
    streams: { stream_id: string; parity: string; detail: string; scored: number }[]
  }
  const by = Object.fromEntries(obs.streams.map((s) => [s.stream_id, s]))
  for (const id of GOLDEN) expect(by[id].parity, id).toBe('PRODUCER_ATTESTED')
  for (const id of SHADOW) {
    expect(by[id].parity, id).toBe('M5_SHADOW_COMPUTATIONAL_PARITY')
    expect(by[id].scored, `${id} scored records served`).toBeGreaterThan(0)
    expect(by[id].detail).toContain('NOT historical golden-vector parity')
    expect(by[id].detail).toContain('TRAINING_WINDOW_ALIGNMENT_UNVERIFIED')
  }

  await page.goto(`${BRAIN}/?view=replay`)
  await expect(page.getByTestId('view-replay')).toBeVisible()
  await page.getByTestId('replay-episode').first().click()
  await page.getByTestId('replay-tab-models').click()
  await expect(page.getByTestId('replay-tab-models')).toHaveAttribute('aria-selected', 'true')
  await page.waitForLoadState('networkidle')
  // the Replay perspective's stream panel: one row per stream, its Parity column rendered by ParityLabel
  const streams = page.getByTestId('odys-streams')
  await expect(streams).toBeVisible()
  for (const id of SHADOW) {
    const card = streams.locator(`tr[data-stream="${id}"]`)
    await expect(card).toBeVisible()
    const label = card.getByTestId('parity-shadow-computational')
    await expect(label).toContainText('M5_SHADOW_COMPUTATIONAL_PARITY')
    await expect(label).toContainText('SHADOW only · NOT historical golden-vector parity · synthetic computational evidence')
    const title = (await label.getAttribute('title')) ?? ''
    expect(title).toContain('TRAINING_WINDOW_ALIGNMENT_UNVERIFIED')
    expect(title).toContain('SHADOW only: no verdict, decision authority, remediation or production use')
    await expect(card).not.toContainText('PRODUCER_ATTESTED')
  }
  for (const id of GOLDEN) {
    const card = streams.locator(`tr[data-stream="${id}"]`)
    await expect(card).toContainText('PRODUCER_ATTESTED')
    await expect(card.getByTestId('parity-shadow-computational')).toHaveCount(0)
  }
  await expect(page.locator('[data-state^=LIVE]')).toHaveCount(0)
  if (process.env.ODYS_SHOT_DIR) {
    await page.screenshot({ path: path.join(process.env.ODYS_SHOT_DIR, 'model-provenance.png'), fullPage: true })
    await streams.locator('table').first().screenshot({ path: path.join(process.env.ODYS_SHOT_DIR, 'model-provenance-streams.png') })
  }
})
