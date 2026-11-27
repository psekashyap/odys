import { expect, test, type Page } from '@playwright/test'
import fs from 'node:fs'
import path from 'node:path'

// Phase H security validation, task 2 (docs/PHASE-H-SECURITY-VALIDATION.md):
// the four original perspectives (World/Brain, AI Observability, ODYS
// Replay, Independent Evaluator) on the GENUINE TEST-authority
// FACTORY_V2_EPISODE bundle in a real browser. This spec holds no truth
// value: it records every Brain-origin response body, DOM snapshot, storage
// and cookie jar (and, separately, the evaluator origin's) into
// $ODYS_GENUINE_OUT/corpus, and cmd/odys-eval-server's
// TestGenuineBrowserCorpus scans them with the export's own truth tokens and
// scanner. Here: the structural checks (genuine bundle, labels, perspectives
// rendered, no evaluator or auth request from the Brain origin).
//
//   ODYS_GENUINE_OUT        private 0700 output directory (playwright.genuine.config.ts)
//   ODYS_GENUINE_SERVE      the serve harness directory (READY, token)
//   ODYS_GENUINE_BUNDLE_ID  the expected bundle id (sha256 of BUNDLE.json)
const OUT = process.env.ODYS_GENUINE_OUT!
const SERVE = process.env.ODYS_GENUINE_SERVE ?? ''
const BUNDLE_ID = process.env.ODYS_GENUINE_BUNDLE_ID ?? ''
const BRAIN = process.env.ODYS_GENUINE_BRAIN ?? 'http://127.0.0.1:8776'
const EVAL = process.env.ODYS_GENUINE_EVAL ?? 'http://127.0.0.2:8777'
const corpus = path.join(OUT, 'corpus')
const shots = path.join(OUT, 'screenshots')

function write(dir: string, name: string, data: string | Buffer) {
  fs.mkdirSync(dir, { recursive: true, mode: 0o700 })
  fs.writeFileSync(path.join(dir, name), data, { mode: 0o600 })
}

function collect(page: Page, origin: string, side: 'brain' | 'evaluator') {
  const urls: string[] = []
  const pending: Promise<void>[] = []
  let n = 0
  page.on('request', (r) => urls.push(r.url()))
  page.on('response', (r) => {
    if (!r.url().startsWith(origin)) return
    const i = n++
    pending.push(
      r
        .body()
        .then((b) => write(path.join(corpus, side), `resp-${String(i).padStart(5, '0')}.txt`, Buffer.concat([Buffer.from(r.url() + '\n'), b])))
        .catch(() => undefined),
    )
  })
  return { urls, done: () => Promise.all(pending), count: () => n }
}

const tall = (page: Page) => page.addStyleTag({ content: '.app { height: auto !important; min-height: 100vh; } .main { overflow: visible !important; } .panel { content-visibility: visible !important; }' })

async function snap(page: Page, side: 'brain' | 'evaluator', name: string) {
  await tall(page)
  write(path.join(corpus, side), `dom-${name}.html`, await page.content())
  await page.screenshot({ path: path.join(shots, `${side}-${name}.png`), fullPage: true })
  fs.chmodSync(path.join(shots, `${side}-${name}.png`), 0o600)
}

test.beforeAll(() => {
  if (!SERVE || !fs.existsSync(path.join(SERVE, 'READY'))) throw new Error('ODYS_GENUINE_SERVE: the serve harness is not ready')
  if (!/^[0-9a-f]{64}$/.test(BUNDLE_ID)) throw new Error('ODYS_GENUINE_BUNDLE_ID must be the bundle id')
})

test('genuine episode: four perspectives on the Brain origin, labelled, no evaluator request', async ({ page, context }) => {
  const c = collect(page, BRAIN, 'brain')
  const meta = await (await page.request.get(`${BRAIN}/api/v1/meta`)).json()
  write(path.join(corpus, 'brain'), 'meta.json', JSON.stringify(meta))
  expect(meta.bundle_id, 'the served bundle is the genuine export').toBe(BUNDLE_ID)
  expect(meta.bundle_kind).toBe('SEALED_EXPORT')

  // measurements (docs/PHASE-H-FIX.md, item 1): World health and the
  // feature-quality counts are derived from the genuine samples, which sit
  // just before the 15 s grid (millisecond sample timestamps)
  const eps = await (await page.request.get(`${BRAIN}/api/v1/brain/episodes`)).json()
  const ep = eps.data.episodes[0].episode_id
  const health = await (await page.request.get(`${BRAIN}/api/v1/brain/episodes/${ep}/health`)).json()
  const quality = await (await page.request.get(`${BRAIN}/api/v1/brain/episodes/${ep}/quality`)).json()
  write(path.join(corpus, 'brain'), 'health.json', JSON.stringify(health))
  write(path.join(corpus, 'brain'), 'quality.json', JSON.stringify(quality))
  type Svc = { rps: (number | null)[]; error_ratio: (number | null)[]; p95_ms: (number | null)[] }
  const defined = (k: keyof Svc) => (health.data.services as Svc[]).reduce((n, sv) => n + sv[k].filter((v) => v !== null).length, 0)
  const counts = { services: health.data.services.length, steps: health.data.t_s.length, rps: defined('rps'), error_ratio: defined('error_ratio'),
    p95_ms: defined('p95_ms'), series: quality.data.series, series_complete: quality.data.series_complete,
    series_step_conformant: quality.data.series_step_conformant, expected_samples_per_series: quality.data.expected_samples_per_series }
  write(OUT, 'measurements.json', JSON.stringify(counts, null, 1))
  expect(counts.rps, 'World health shows measured request rates').toBeGreaterThan(0)
  expect(counts.p95_ms, 'World health shows measured p95 latency').toBeGreaterThan(0)
  expect(counts.series_complete, 'AI Observability counts complete series').toBeGreaterThan(0)

  // World
  await page.goto(`${BRAIN}/?view=world&t=300`)
  await expect(page.getByTestId('view-world')).toBeVisible()
  await expect(page.locator('[data-node]').first()).toBeVisible()
  // a wide layered graph opens at a readable zoom from its left edge; Fit shows it all
  await page.getByRole('button', { name: 'Fit graph' }).click()
  await page.locator('[data-node]').nth(1).click()
  await page.waitForLoadState('networkidle')
  await snap(page, 'brain', 'world')
  // Brain: the record navigators scrolled, a log card, a trace waterfall
  await page.goto(`${BRAIN}/?view=brain&t=300&r=240-420`)
  await expect(page.getByTestId('view-brain')).toBeVisible()
  await expect(page.locator('.navigator[data-plane=logs]')).toBeVisible()
  for (const id of ['logs-scroller', 'spans-scroller']) {
    const sc = page.getByTestId(id)
    await sc.evaluate((el) => (el.scrollTop = el.scrollHeight))
    await page.waitForTimeout(300)
    await sc.evaluate((el) => (el.scrollTop = 0))
    await page.waitForTimeout(300)
  }
  await page.getByTestId('logs-scroller').locator('[role=row]').nth(2).click()
  await expect(page.getByTestId('log-card')).toBeVisible()
  await page.waitForLoadState('networkidle')
  await snap(page, 'brain', 'brain')
  // AI Observability
  await page.goto(`${BRAIN}/?view=aiobs&t=300`)
  await expect(page.getByTestId('view-aiobs')).toBeVisible()
  await page.waitForLoadState('networkidle')
  await expect(page.getByTestId('feature-quality')).toContainText('Series complete')
  await expect(page.getByTestId('feature-quality')).not.toContainText(/Series complete\s*0\s*\//)
  await snap(page, 'brain', 'aiobs')
  // Independent Evaluator perspective on the Brain origin: a gate, never data
  await page.goto(`${BRAIN}/?view=evaluator&t=300`)
  await expect(page.getByTestId('view-evaluator')).toBeVisible()
  await page.waitForLoadState('networkidle')
  await snap(page, 'brain', 'evaluator-gate')
  // ODYS Replay: every tab; the genuine view is a REPLAY OF FRESH LIVE EXPERIMENT, never LIVE
  await page.goto(`${BRAIN}/?view=replay`)
  await expect(page.getByTestId('view-replay')).toBeVisible()
  await expect(page.getByTestId('replay-origin')).toContainText('No view in this perspective is LIVE')
  await expect(page.getByTestId('view-replay')).toContainText('REPLAY OF FRESH LIVE EXPERIMENT')
  // How many decisions the bundle's one sealed sequence holds is a fact of the exported episode, not a constant of
  // this spec (the first genuine export, ep-<withheld>, held 6): the timeline shows what the server serves.
  const seqs = (await (await page.request.get(`${BRAIN}/api/v1/brain/odys/sequences`)).json()).data as { decisions: number }[]
  expect(seqs, 'the bundle carries one sealed decision sequence').toHaveLength(1)
  for (const tab of ['world', 'investigation', 'models', 'governance', 'evaluation', 'records']) {
    await page.getByTestId(`replay-tab-${tab}`).click()
    await expect(page.getByTestId(`replay-tab-${tab}`)).toHaveAttribute('aria-selected', 'true')
    await page.waitForLoadState('networkidle')
    if (tab === 'investigation') {
      await expect(page.getByTestId('replay-timeline').getByTestId('replay-step')).toHaveCount(seqs[0].decisions)
      await expect(page.getByTestId('replay-sequence-binding')).toHaveText('BOUND')
    }
    await snap(page, 'brain', `replay-${tab}`)
  }
  const storage = await page.evaluate(() => JSON.stringify({ local: { ...localStorage }, session: { ...sessionStorage } }))
  write(path.join(corpus, 'brain'), 'storage.json', storage)
  write(path.join(corpus, 'brain'), 'cookies.json', JSON.stringify(await context.cookies()))
  await c.done()
  write(path.join(corpus, 'brain'), 'requests.txt', c.urls.join('\n'))
  expect(c.count()).toBeGreaterThan(30)
  const all = fs.readdirSync(path.join(corpus, 'brain')).map((f) => fs.readFileSync(path.join(corpus, 'brain', f), 'utf8')).join('\n')
  expect(all).not.toContain('SYNTHETIC TEST FIXTURE')
  expect(all).not.toMatch(/"(state|data_state)":"LIVE"/)
  const brainOrigin = new URL(BRAIN).origin
  const forbidden = c.urls.filter((u) => u.startsWith(brainOrigin) && (u.includes('/api/v1/evaluator') || u.includes('/api/v1/auth')))
  expect(forbidden, 'no evaluator or auth request from the Brain origin').toEqual([])
  const foreign = c.urls.filter((u) => !u.startsWith(brainOrigin) && !u.startsWith('data:') && !u.startsWith('blob:'))
  expect(foreign, 'the Brain origin page talks to no other origin').toEqual([])
})

test('genuine episode: the signed-in evaluator origin shows the Factory V2 truth (positive control)', async ({ page }) => {
  const c = collect(page, EVAL, 'evaluator')
  await page.goto(`${EVAL}/?view=evaluator&t=300`)
  await page.getByTestId('token-input').fill(fs.readFileSync(path.join(SERVE, 'token'), 'utf8').trim())
  await page.getByTestId('signin-submit').click()
  await expect(page.getByTestId('role-badge')).toHaveText(/EVALUATOR/)
  const panel = page.getByTestId('factory-episode')
  await expect(panel).toBeVisible()
  await expect(panel).toContainText('REPLAY OF FRESH LIVE EXPERIMENT')
  await expect(panel).not.toContainText('SYNTHETIC TEST FIXTURE')
  await expect(panel.getByTestId('factory-verdict')).toContainText('NOT_ASSESSED')
  await expect(panel).toContainText('DAY9_CONSTRUCT_NOT_APPLICABLE_TO_FACTORY_V2_EPISODE')
  await expect(panel.getByTestId('factory-sequence-evaluation')).toContainText('BOUND')
  await page.waitForLoadState('networkidle')
  await snap(page, 'evaluator', 'evaluator')
  await page.goto(`${EVAL}/?view=replay`)
  await expect(page.getByTestId('view-replay')).toBeVisible()
  await page.getByTestId('replay-tab-evaluation').click()
  await page.waitForLoadState('networkidle')
  await snap(page, 'evaluator', 'replay-evaluation')
  await c.done()
  expect(c.count()).toBeGreaterThan(5)
})
