import { expect, test } from '@playwright/test'
import fs from 'node:fs'
import path from 'node:path'
import { factoryCanaryTokens, MODULE, SERVERS } from './env'
import { scanLeaks, signIn } from './helpers'

// Unreleased part of the Factory V2 episode test: a LABELLED SYNTHETIC FACTORY_V2_EPISODE
// bundle, its ODYS records bound into the Brain partition and its evaluator
// sources carrying planted canaries, served by the two real server binaries
// (unreleased: a SEALED_EXPORT is served only under a root-owned
// deployment, which this host cannot create). Every perspective is opened on
// the Brain-safe origin; no canary may reach any response body, the DOM,
// storage, cookies or the shared JS/CSS bundle, and the Brain origin makes no
// evaluator or auth request. The authenticated evaluator origin shows them.

const wholeToken = (corpus: string, tok: string) => new RegExp(`(^|[^A-Za-z0-9])${tok}([^A-Za-z0-9]|$)`).test(corpus)

test('factory episode: Brain origin receives zero evaluator canaries in any perspective', async ({ page, context }) => {
  const { instance, short } = factoryCanaryTokens()
  expect(scanLeaks(`x ${instance[0]} y`, instance).length, 'scanner self-test').toBeGreaterThan(0)
  const bodies: string[] = []
  const requests: string[] = []
  page.on('request', (r) => requests.push(r.url()))
  page.on('response', async (r) => {
    if (r.url().includes('/assets/')) return
    try {
      bodies.push(await r.text())
    } catch {
      /* redirects have no body */
    }
  })
  await page.goto(`${SERVERS.factoryBrain}/?view=world&t=300`)
  await expect(page.locator('[data-node]').first()).toBeVisible()
  const dom: string[] = []
  for (const view of ['world', 'brain', 'aiobs', 'evaluator', 'replay']) {
    await page.goto(`${SERVERS.factoryBrain}/?view=${view}&t=300`)
    await expect(page.locator('[data-testid^="view-"]').first()).toBeVisible()
    await page.waitForTimeout(800)
    dom.push(await page.content())
  }
  // the Brain perspective lists the bundle-bound decisions; the replay view is labelled synthetic
  await page.goto(`${SERVERS.factoryBrain}/?view=brain&t=300`)
  await expect(page.getByText('dec-test-0').first()).toBeVisible()
  dom.push(await page.content())
  await page.goto(`${SERVERS.factoryBrain}/?view=replay`)
  await page.waitForTimeout(800)
  const replay = await page.content()
  dom.push(replay)
  expect(replay).not.toContain('REPLAY OF FRESH LIVE EXPERIMENT')
  const storage = await page.evaluate(() => JSON.stringify({ ...localStorage, ...sessionStorage }))
  const cookies = JSON.stringify(await context.cookies())
  const assets = fs
    .readdirSync(path.join(MODULE, 'web', 'dist', 'assets'))
    .filter((f) => f.endsWith('.js') || f.endsWith('.css'))
    .map((f) => fs.readFileSync(path.join(MODULE, 'web', 'dist', 'assets', f), 'utf8'))
  const data = [...bodies, ...dom, storage, cookies].join('\n')
  expect(bodies.length).toBeGreaterThan(20)
  expect(scanLeaks(data, instance)).toEqual([])
  for (const s of short) expect(wholeToken(data, s), `family code ${s} as a whole token`).toBe(false)
  expect(scanLeaks(assets.join('\n'), instance)).toEqual([])
  const brainOrigin = new URL(SERVERS.factoryBrain).origin
  const forbidden = requests.filter((u) => u.startsWith(brainOrigin) && (u.includes('/api/v1/evaluator') || u.includes('/api/v1/auth')))
  expect(forbidden).toEqual([])
})

test('factory episode: the authenticated evaluator origin shows the Factory V2 truth (positive control)', async ({ page }) => {
  const { instance } = factoryCanaryTokens()
  const bodies: string[] = []
  page.on('response', async (r) => {
    if (r.url().includes('/assets/')) return
    try {
      bodies.push(await r.text())
    } catch {
      /* no body */
    }
  })
  await signIn(page, '?view=evaluator&t=300', SERVERS.factoryEval)
  const panel = page.getByTestId('factory-episode')
  await expect(panel).toBeVisible()
  await expect(panel).toContainText('SYNTHETIC TEST FIXTURE')
  await expect(panel.getByTestId('factory-fault')).toContainText('CANARY-ACTUATOR-K2P8')
  await expect(panel.getByTestId('factory-verdict')).toContainText('NOT_ASSESSED')
  await expect(panel).toContainText('DAY9_CONSTRUCT_NOT_APPLICABLE_TO_FACTORY_V2_EPISODE')
  await expect(panel.getByTestId('factory-sequence-evaluation')).toContainText('BOUND')
  const data = [...bodies, await page.content()].join('\n')
  for (const tok of ['CANARY-SCENARIO-Q7X9', 'CANARY-ACTUATOR-K2P8', 'CANARY-COMPOUND-M4R2']) {
    expect(instance).toContain(tok)
    expect(scanLeaks(data, [tok]).length, `positive control ${tok}`).toBeGreaterThan(0)
  }
})
