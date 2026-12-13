import { expect, test, type Page } from '@playwright/test'
import path from 'node:path'
import { canaryTokens, SERVERS, shotDir } from './env'
import { checkProvenance, scanLeaks, signIn } from './helpers'

// G2 pipeline: a LABELLED SYNTHETIC Day 9-layout evidence tree, exported by
// the real odys-export, served by the evaluator server. Every panel must say
// SYNTHETIC; nothing here is Day 9 evidence or a scientific result.

async function episodes(page: Page): Promise<{ fault: string; healthy: string }> {
  const r = await page.request.get(`${SERVERS.pipeline}/api/v1/evaluator/cases`)
  expect(r.ok()).toBeTruthy()
  const eps: { episode_id: string; arm: string }[] = (await r.json()).data.cases[0].episodes
  const fault = eps.find((e) => e.arm === 'CONTROLLED_FAULT')!.episode_id
  const healthy = eps.find((e) => e.arm === 'HEALTHY')!.episode_id
  return { fault, healthy }
}

test.describe('G2 evaluator integration (exported synthetic bundle)', () => {
  test('Q01, DQ, case, metrics and export provenance render as recorded', async ({ page }) => {
    await signIn(page, '?view=evaluator&t=300', SERVERS.pipeline)
    const { fault } = await episodes(page)
    await page.goto(`${SERVERS.pipeline}/?view=evaluator&ep=${fault}&t=300`)
    const q01 = page.getByTestId('q01')
    await expect(q01).toHaveAttribute('data-panel-state', 'SYNTHETIC')
    await expect(q01).toContainText('arena.d9.q01.v2')
    await expect(q01.locator('tbody tr')).toHaveCount(15)
    await expect(q01).toContainText('SYNTHETIC FIXTURE: not a Q01 evaluation')
    await expect(q01.locator('.verdict-head [data-status="PASS"]')).toHaveCount(1)
    const dq = page.getByTestId('dq')
    await expect(dq).toHaveAttribute('data-panel-state', 'SYNTHETIC')
    await expect(dq).toContainText('ELIGIBLE')
    await expect(dq.locator('details.dq-group')).toHaveCount(5)
    const cr = page.getByTestId('case-record')
    await expect(cr).toHaveAttribute('data-panel-state', 'SYNTHETIC')
    await expect(cr).toContainText('LOCAL RESEARCH TRAINABLE')
    await expect(page.getByTestId('canonical-admission')).toContainText('never inferred from LOCAL_RESEARCH_TRAINABLE')
    const m = page.getByTestId('sci-metrics')
    await expect(m).toHaveAttribute('data-panel-state', 'SYNTHETIC')
    await expect(m.locator('.uplot')).toHaveCount(1)
    const prov = page.getByTestId('export-provenance')
    await expect(prov).toContainText('SYNTHETIC_TEST')
    await expect(prov).toContainText('never upgraded to SEALED_EXPORT')
    await expect(prov).toContainText('PENDING (B-1)')
    // every rendered record number (Q01 values, DQ status counts) resolves to its served value
    expect(await checkProvenance(page)).toBeGreaterThanOrEqual(2)
    await page.screenshot({ path: path.join(shotDir(), 'g2-eval-science.png'), fullPage: true })
  })

  test('the healthy episode has no Q01 record, and says so', async ({ page }) => {
    await signIn(page, '?view=evaluator&t=300', SERVERS.pipeline)
    const { healthy } = await episodes(page)
    await page.goto(`${SERVERS.pipeline}/?view=evaluator&ep=${healthy}&t=300`)
    await expect(page.getByTestId('q01')).toHaveAttribute('data-panel-state', 'UNAVAILABLE')
    await expect(page.getByTestId('q01')).toContainText('NOT_RECORDED_FOR_EPISODE')
    await expect(page.getByTestId('dq')).toHaveAttribute('data-panel-state', 'SYNTHETIC')
  })

  test('Chronostrip shows measured effect, labelled harness restoration and absolute time', async ({ page }) => {
    await signIn(page, '?view=world&t=300', SERVERS.pipeline)
    const { fault } = await episodes(page)
    await page.goto(`${SERVERS.pipeline}/?view=world&ep=${fault}&t=300`)
    await expect(page.locator('[data-band="effect"]')).toHaveCount(1)
    const restoration = page.locator('[data-band="restoration"]')
    await expect(restoration).toHaveCount(1)
    await expect(restoration.locator('title')).toHaveText(/^Experiment restoration \(harness\):/)
    await expect(page.getByTestId('cursor-abs')).toContainText('UTC')
    await expect(page.locator('.res-node, [data-node]').first()).toBeVisible()
    await page.screenshot({ path: path.join(shotDir(), 'g2-world-phases.png') })
  })
})

test('canary on export: the exported Brain plane carries zero evaluator tokens', async ({ page }) => {
  const { instance, vocabulary } = canaryTokens()
  const all = [...instance, ...vocabulary]
  const bodies: string[] = []
  page.on('response', async (r) => {
    if (!r.url().startsWith(SERVERS.pipelineCanary) || r.url().includes('/assets/')) return
    try {
      bodies.push(await r.text())
    } catch {
      /* no body */
    }
  })
  await page.goto(`${SERVERS.pipelineCanary}/?view=world&t=300`)
  await expect(page.locator('[data-node]').first()).toBeVisible()
  const dom: string[] = []
  for (const key of ['1', '2', '3', '4']) {
    await page.keyboard.press(key)
    await page.waitForTimeout(400)
    dom.push(await page.content())
  }
  const eps: { episode_id: string }[] = (await (await page.request.get(`${SERVERS.pipelineCanary}/api/v1/brain/episodes`)).json()).data.episodes
  for (const e of eps) {
    for (const r of ['/summary', '/topology', '/health', '/quality', '/kubernetes', '/logs?from_s=0&to_s=720&limit=1000', '/spans?from_s=0&to_s=720&limit=2000']) {
      bodies.push(await (await page.request.get(`${SERVERS.pipelineCanary}/api/v1/brain/episodes/${e.episode_id}${r}`)).text())
    }
  }
  const storage = await page.evaluate(() => JSON.stringify({ ...localStorage, ...sessionStorage }))
  expect(bodies.length).toBeGreaterThan(10)
  expect(scanLeaks([...bodies, ...dom, storage].join('\n'), all)).toEqual([])
})
