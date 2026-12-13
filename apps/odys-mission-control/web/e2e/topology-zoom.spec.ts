import AxeBuilder from '@axe-core/playwright'
import { expect, test, type Page } from '@playwright/test'
import path from 'node:path'
import { SERVERS, shotDir } from './env'

// G4.4 semantic zoom on the 200-service stress fixture (labelled synthetic).

const level = (page: Page) => page.locator('.topo-canvas').getAttribute('data-level')

async function axe(page: Page, label: string) {
  // @axe-core/playwright bundles older playwright-core typings; the runtime Page is compatible.
  const r = await new AxeBuilder({ page: page as unknown as ConstructorParameters<typeof AxeBuilder>[0]['page'] }).include('.topology').analyze()
  const bad = r.violations.filter((v) => v.impact === 'serious' || v.impact === 'critical')
  expect(bad.map((v) => `${v.id}: ${v.nodes.length} × ${v.nodes[0]?.target}`), label).toEqual([])
}

test('overview, cluster zoom, detail, search and keyboard on 200 services', async ({ page }) => {
  await page.goto(`${SERVERS.stress}/?view=world&t=300`)
  await expect(page.locator('[data-node]')).toHaveCount(200, { timeout: 30_000 })
  // overview: every service is a status dot inside its cluster frame
  expect(await level(page)).toBe('overview')
  const clusters = Number(await page.locator('.topo-canvas').getAttribute('data-clusters'))
  expect(clusters).toBeGreaterThan(10)
  await expect(page.locator('[data-cluster]')).toHaveCount(clusters)
  await expect(page.locator('.dot[data-node]')).toHaveCount(200)
  await expect(page.locator('.node-stats')).toHaveCount(0)
  await axe(page, 'overview')
  await page.screenshot({ path: path.join(shotDir(), 'g4-zoom-overview.png') })

  // a cluster opens (keyboard) at the compact level or closer; members
  // outside the view are culled
  const first = page.locator('[data-cluster]').nth(3)
  const label = (await first.getAttribute('aria-label')) ?? ''
  const members = Number(/: (\d+) services/.exec(label)?.[1])
  await first.focus()
  await page.keyboard.press('Enter')
  await expect.poll(() => level(page)).toMatch(/compact|detail/)
  const shown = await page.locator('[data-node]').count()
  expect(shown).toBeGreaterThanOrEqual(members)
  expect(shown).toBeLessThan(200)
  await axe(page, 'compact')
  await page.screenshot({ path: path.join(shotDir(), 'g4-zoom-compact.png') })

  // search expands the target's cluster to the detail level and selects it
  await page.getByLabel('Find service').fill('svc-150')
  await page.getByLabel('Find service').press('Enter')
  await expect.poll(() => level(page)).toBe('detail')
  await expect(page.locator('[data-node="svc-150"]')).toHaveAttribute('aria-pressed', 'true')
  await expect(page.locator('[data-node="svc-150"] .node-stats')).toBeVisible()
  expect(await page.locator('[data-node]').count()).toBeLessThan(200)
  await axe(page, 'detail')
  await page.screenshot({ path: path.join(shotDir(), 'g4-zoom-detail.png') })

  // fit returns to the overview; a service dot opens its cluster and
  // selects the service
  await page.getByRole('button', { name: 'Fit graph' }).click()
  await expect.poll(() => level(page)).toBe('overview')
  await page.locator('[data-node="svc-120"]').click()
  await expect.poll(() => level(page)).not.toBe('overview')
  await expect(page.locator('[data-node="svc-120"]')).toHaveAttribute('aria-pressed', 'true')
})

test('edges above the SVG budget are painted on a canvas', async ({ page }) => {
  // rendering test only: the served topology is extended in the browser
  await page.route('**/api/v1/brain/episodes/*/topology', async (route) => {
    const resp = await route.fetch()
    const env = await resp.json()
    const nodes: { service: string }[] = env.data.nodes
    const have = new Set(env.data.edges.map((e: { from: string; to: string }) => `${e.from}>${e.to}`))
    for (let i = 0; env.data.edges.length < 1500 && i < 100_000; i++) {
      const a = nodes[i % nodes.length]!.service
      const b = nodes[(i + 1 + Math.floor(i / nodes.length) * 17) % nodes.length]!.service
      if (a === b || have.has(`${a}>${b}`)) continue
      have.add(`${a}>${b}`)
      env.data.edges.push({ from: a, to: b, spans: 1, error_spans: 0, p95_ms: null, bin_spans: env.data.edges[0].bin_spans.map(() => 0), bin_errors: env.data.edges[0].bin_errors.map(() => 0) })
    }
    await route.fulfill({ response: resp, json: env })
  })
  await page.goto(`${SERVERS.stress}/?view=world&t=300`)
  await expect(page.locator('[data-node]')).toHaveCount(200, { timeout: 30_000 })
  await expect(page.getByTestId('edge-canvas')).toHaveCount(0)
  await page.locator('[data-cluster]').nth(3).focus()
  await page.keyboard.press('Enter')
  await expect.poll(() => level(page)).toMatch(/compact|detail/)
  // zoom out (staying above the overview) until more than 400 edges are in view
  const inView = async () => Number(await page.locator('.topo-canvas').getAttribute('data-edges-in-view'))
  for (let i = 0; i < 8 && (await inView()) <= 400; i++) {
    await page.getByRole('button', { name: 'Zoom out' }).click()
    await page.waitForTimeout(100)
  }
  expect(await level(page)).toBe('compact')
  expect(await inView()).toBeGreaterThan(400)
  await expect(page.getByTestId('edge-canvas')).toHaveCount(1)
  await expect(page.locator('.edge-hit')).toHaveCount(0)
  await expect(page.locator('[data-node]').first()).toBeVisible()
})
