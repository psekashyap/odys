import AxeBuilder from '@axe-core/playwright'
import { expect, test } from '@playwright/test'
import path from 'node:path'
import { SERVERS, shotDir } from './env'
import { checkProvenance, checkValueFreePanels, cursorText, openBrain, renderAllPanels, setCursorViaSlider } from './helpers'

test.describe('Brain-safe service', () => {
  test('labels synthetic data and the Brain-safe role everywhere', async ({ page }) => {
    await openBrain(page)
    await expect(page.getByTestId('synthetic-chip')).toBeVisible()
    await expect(page.getByTestId('synthetic-banner')).toContainText('not scientific evidence')
    await expect(page.getByTestId('role-badge')).toHaveText('BRAIN-SAFE')
    await expect(page.locator('.state-chip[data-state=REPLAY]')).toHaveCount(0)
    await page.screenshot({ path: path.join(shotDir(), 'g1-brain-world.png') })
  })

  test('topology: search, select, zoom, fit, filter, keyboard', async ({ page }) => {
    await openBrain(page)
    await expect(page.locator('[data-node]')).toHaveCount(21)
    const zoom = page.locator('.zoom-level')
    const fitted = await zoom.textContent()
    const search = page.getByRole('searchbox', { name: 'Find service' })
    await search.fill('svc-008')
    await search.press('Enter')
    await expect(page.locator('[data-node="svc-008"]')).toHaveAttribute('aria-pressed', 'true')
    await expect(page.getByTestId('service-card')).toContainText('svc-008')
    const centred = await zoom.textContent()
    await page.getByRole('button', { name: 'Zoom in' }).click()
    await expect(zoom).not.toHaveText(centred ?? '')
    await page.getByRole('button', { name: 'Fit graph' }).click()
    await expect(zoom).toHaveText(fitted ?? '')
    const visible = () => page.locator('[data-node]:not(.hidden)').count()
    const all = await visible()
    await page.getByRole('button', { name: 'Leaf', exact: true }).click()
    expect(await visible()).toBeLessThan(all)
    await page.getByRole('button', { name: 'Leaf', exact: true }).click()
    expect(await visible()).toBe(all)
    await page.keyboard.press('Escape')
    await expect(page.locator('[data-node="svc-008"]')).toHaveAttribute('aria-pressed', 'false')
    const first = page.locator('[data-node="svc-001"]')
    await first.focus()
    await page.keyboard.press('Enter')
    await expect(first).toHaveAttribute('aria-pressed', 'true')
  })

  test('chronostrip: keyboard scrub, playback and node state follow the cursor', async ({ page }) => {
    await openBrain(page, '?view=world&t=60')
    await expect(cursorText(page)).toHaveText('T+01:00.0')
    await expect(page.locator('[data-node="svc-000"]')).toHaveAttribute('data-status', 'ok')
    await setCursorViaSlider(page, 'PageUp', 4)
    await expect(cursorText(page)).toHaveText('T+05:00.0')
    await expect(page.locator('[data-node="svc-000"]')).toHaveAttribute('data-status', 'critical')
    await setCursorViaSlider(page, 'End')
    await expect(cursorText(page)).toHaveText('T+12:00.0')
    await setCursorViaSlider(page, 'Home')
    await setCursorViaSlider(page, 'ArrowRight')
    await expect(cursorText(page)).toHaveText('T+00:15.0')
    await page.getByTestId('play').click()
    await page.waitForTimeout(1200)
    await page.getByTestId('play').click()
    const t = await cursorText(page).textContent()
    expect(t).not.toBe('T+00:15.0')
    await expect(page).toHaveURL(/[?&]t=/)
  })

  test('four perspectives share one context (selection, cursor, deep link)', async ({ page }) => {
    await openBrain(page, '?view=world&t=300')
    await page.locator('[data-node="svc-008"]').click()
    await page.keyboard.press('2')
    await expect(page.getByTestId('view-brain')).toBeVisible()
    await expect(page.getByTestId('logs-panel')).toContainText('Logs · svc-008')
    await expect(page.locator('.m-row.sel')).toContainText('svc-008')
    await expect(cursorText(page)).toHaveText('T+05:00.0')
    await page.keyboard.press('3')
    await expect(page.getByTestId('view-aiobs')).toBeVisible()
    await page.keyboard.press('1')
    await expect(page.locator('[data-node="svc-008"]')).toHaveAttribute('aria-pressed', 'true')
    await expect(page).toHaveURL(/view=world.*sel=service%3Asvc-008/)
    // a deep link reproduces the same state
    const url = page.url().replace('view=world', 'view=brain')
    const fresh = await page.context().newPage()
    await fresh.goto(url)
    await expect(fresh.getByTestId('logs-panel')).toContainText('Logs · svc-008')
    await expect(cursorText(fresh)).toHaveText('T+05:00.0')
    // a matrix cell moves the shared cursor
    await fresh.locator('.m-row').first().locator('rect').nth(8).click()
    await expect(cursorText(fresh)).toHaveText('T+02:00.0')
  })

  test('evaluator perspective is gated and never requested', async ({ page }) => {
    const evaluatorCalls: string[] = []
    page.on('request', (r) => r.url().includes('/api/v1/evaluator') && evaluatorCalls.push(r.url()))
    await openBrain(page)
    for (const v of ['2', '3', '4']) await page.keyboard.press(v)
    await expect(page.getByTestId('view-evaluator')).toContainText('Evaluator service required')
    await expect(page.getByTestId('catalogue')).toHaveCount(0)
    expect(evaluatorCalls).toEqual([])
  })

  test('future capabilities are NOT_IMPLEMENTED and value-free panels show no values', async ({ page }) => {
    await openBrain(page, '?view=brain&t=300')
    const caps = page.locator('.cap-card')
    // 1 Brain contract without a producer (incident clustering); the other 9 are served by implemented ODYS panels and
    // listed as such (Human approvals by the live Pending approvals panel since 3a0080ba)
    await expect(caps).toHaveCount(1)
    await expect(page.getByTestId('served-by-odys').locator('li')).toHaveCount(9)
    for (const c of await caps.all()) await expect(c).toHaveAttribute('data-panel-state', 'NOT_IMPLEMENTED')
    // the generic decision card is retired: decisions are served by the ODYS Investigation panel and listed as such
    await expect(page.locator('[data-contract-ref="odys.decision.v1"]')).toHaveCount(0)
    await expect(page.getByTestId('served-by-odys')).toContainText('Candidate decisions')
    // approvals: served by the live Pending approvals panel, so listed with the served capabilities
    await expect(page.getByTestId('served-by-odys').locator('[data-capability="approvals"]')).toBeAttached()
    // 1 capability card plus the three ODYS record panels (decisions, replays, index), value-free
    // (UNAVAILABLE NOT_CONFIGURED) on a server started without an ODYS record source
    // plus the live observation panel (odys-live-v1), UNAVAILABLE NOT_CONFIGURED without --live-observations
    // and the governed live operations panel (odys.live-operation.v1), UNAVAILABLE NOT_CONFIGURED without --live-operations
    await expect(page.getByTestId('odys-live')).toHaveAttribute('data-panel-state', 'UNAVAILABLE')
    await expect(page.getByTestId('odys-live-operations')).toHaveAttribute('data-panel-state', 'UNAVAILABLE')
    // and the Brain health panel (odys.self-telemetry.v1), UNAVAILABLE NOT_CONFIGURED without --self-telemetry
    await expect(page.getByTestId('brain-health')).toHaveAttribute('data-panel-state', 'UNAVAILABLE')
    // and the pending approvals and live episode panels (3a0080ba), UNAVAILABLE without their sources: 9 in all
    await expect(page.getByTestId('odys-approvals')).toHaveAttribute('data-panel-state', 'UNAVAILABLE')
    await expect(page.getByTestId('odys-live-episode')).toHaveAttribute('data-panel-state', 'UNAVAILABLE')
    expect(await checkValueFreePanels(page)).toBe(9)
    await page.keyboard.press('3')
    await expect(page.getByTestId('feature-quality')).toHaveAttribute('data-panel-state', 'SYNTHETIC')
    // AI Observability: the six model panels of ODYS self-telemetry (UNAVAILABLE NOT_CONFIGURED without --self-telemetry) plus its other value-free panels
    expect(await checkValueFreePanels(page)).toBeGreaterThanOrEqual(9)
    await page.screenshot({ path: path.join(shotDir(), 'g1-brain-aiobs.png'), fullPage: true })
  })

  test('every rendered number resolves to a served value (provenance)', async ({ page }) => {
    await openBrain(page, '?view=world&t=300')
    await page.locator('[data-node="svc-008"]').click()
    expect(await checkProvenance(page)).toBeGreaterThan(60)
    await page.keyboard.press('2')
    await expect(page.getByTestId('matrix')).toBeVisible()
    expect(await checkProvenance(page)).toBeGreaterThan(1000)
  })

  test('accessibility: no serious or critical axe violations in any perspective', async ({ page }) => {
    await openBrain(page, '?view=world&t=300')
    for (const key of ['1', '2', '3', '4']) {
      await page.keyboard.press(key)
      await page.waitForTimeout(300)
      // @axe-core/playwright bundles older playwright-core typings; the runtime Page is compatible.
      await renderAllPanels(page)
      const r = await new AxeBuilder({ page: page as unknown as ConstructorParameters<typeof AxeBuilder>[0]['page'] }).analyze()
      const bad = r.violations.filter((v) => v.impact === 'serious' || v.impact === 'critical')
      expect(bad.map((v) => `${v.id}: ${v.nodes.length} × ${v.nodes[0]?.target}`), `view ${key}`).toEqual([])
    }
  })
})

test('large synthetic graph (200 services) renders and scrubs within the G1 budget', async ({ page }) => {
  const t0 = Date.now()
  await page.goto(`${SERVERS.large}/?view=world&t=300`)
  await expect(page.locator('[data-node]')).toHaveCount(200, { timeout: 20_000 })
  const firstRender = Date.now() - t0
  const frames = await page.evaluate(async () => {
    const svg = document.querySelector('[data-testid=chronostrip-svg]') as SVGElement
    svg.focus()
    const times: number[] = []
    let last = performance.now()
    for (let i = 0; i < 30; i++) {
      svg.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true }))
      await new Promise((r) => requestAnimationFrame(() => r(null)))
      const now = performance.now()
      times.push(now - last)
      last = now
    }
    return times.sort((a, b) => a - b)
  })
  const p95 = frames[Math.floor(frames.length * 0.95)]!
  test.info().annotations.push({ type: 'perf', description: `first render ${firstRender} ms; scrub frame p95 ${p95.toFixed(1)} ms` })
  console.log(`PERF large-v1: first render ${firstRender} ms, scrub frame p95 ${p95.toFixed(1)} ms`)
  expect(firstRender).toBeLessThan(8000)
  expect(p95).toBeLessThan(250)
  await page.screenshot({ path: path.join(shotDir(), 'g1-large-graph.png') })
})
