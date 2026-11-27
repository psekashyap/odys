import { expect, test, type Page } from '@playwright/test'
import fs from 'node:fs'
import path from 'node:path'

// SI3 decision 3 (docs/DUAL-CADENCE-INGEST.md): the five perspectives (World,
// Brain, AI Observability, Independent Evaluator, ODYS Replay) on a GENUINE
// dual-cadence FACTORY_V2_EPISODE bundle exported under TEST authority from
// the reshaped exact-stage qualification store (not an installed release),
// in a real browser, through the servers' handlers
// (cmd/odys-eval-server TestGenuineFactoryBundleServeForBrowser). Like
// genuine-episode.genuine.ts it holds no truth value: it records every
// response body, DOM snapshot, storage and cookie jar into
// $ODYS_GENUINE_OUT/corpus for TestGenuineBrowserCorpus, and checks
// structure: both cadences listed and labelled, each panel says which
// cadence it renders, the real 5 s SHADOW scores and explicit abstentions,
// no evaluator or auth request from the Brain origin.
//
//   ODYS_GENUINE_OUT        private 0700 output directory (playwright.genuine.config.ts)
//   ODYS_GENUINE_SERVE      the serve harness directory (READY, token)
//   ODYS_GENUINE_BUNDLE_ID  the expected bundle id (sha256 of BUNDLE.json)
const OUT = process.env.ODYS_GENUINE_OUT!
const SERVE = process.env.ODYS_GENUINE_SERVE ?? ''
const BUNDLE_ID = process.env.ODYS_GENUINE_BUNDLE_ID ?? ''
const BRAIN = process.env.ODYS_GENUINE_BRAIN ?? 'http://127.0.0.1:8776'
const EVAL = process.env.ODYS_GENUINE_EVAL ?? 'http://127.0.0.2:8777'
// the evidence source's provenance label, when the bundle carries one (odys-export --evidence-label)
const EVIDENCE = process.env.ODYS_GENUINE_EVIDENCE_LABEL ?? ''
// the evidence source's class: RESHAPED_QUALIFICATION_STORE (odys-export --evidence-class; the default whenever an
// evidence label is set, as before) or INSTALLED_RELEASE (a genuine episode of an installed release: no export class)
const EVIDENCE_CLASS = process.env.ODYS_GENUINE_EVIDENCE_CLASS ?? (EVIDENCE ? 'RESHAPED_QUALIFICATION_STORE' : '')
const RESHAPED_LABEL = 'REPLAY OF RESHAPED EPISODES (NOT AN INSTALLED RELEASE)'
const FRESH_LABEL = 'REPLAY OF FRESH LIVE EXPERIMENT'
const DISPLAY = EVIDENCE_CLASS === 'INSTALLED_RELEASE' ? FRESH_LABEL : RESHAPED_LABEL
const NOT_DISPLAY = EVIDENCE_CLASS === 'INSTALLED_RELEASE' ? RESHAPED_LABEL : FRESH_LABEL
const corpus = path.join(OUT, 'corpus')
const shots = path.join(OUT, 'screenshots')
// How many catalog rows are excluded is a fact of the shipped catalog's release, not a constant of this spec
// (f38adc38 excluded F06 and IC-1; 3f5b8d5f excludes none). Playwright runs with web/ as its working directory.
const CATALOG = JSON.parse(fs.readFileSync(path.resolve(process.cwd(), 'src/data/fault-catalog.json'), 'utf8')) as {
  families: { release_status: string }[]
  compounds: { release_status: string }[]
}
const EXCLUDED = [...CATALOG.families, ...CATALOG.compounds].filter((r) => r.release_status === 'EXCLUDED').length

function write(dir: string, name: string, data: string | Buffer) {
  fs.mkdirSync(dir, { recursive: true, mode: 0o700 })
  fs.writeFileSync(path.join(dir, name), data, { mode: 0o600 })
}

function collect(page: Page, origin: string, side: 'brain' | 'evaluator') {
  const urls: string[] = []
  const pending: Promise<void>[] = []
  let n = 0
  let captured = 0
  const missed = new Map<number, string>()
  page.on('request', (r) => urls.push(r.url()))
  page.on('response', (r) => {
    if (!r.url().startsWith(origin)) return
    const i = n++
    missed.set(i, `${r.status()} ${r.url().replace(origin, '')}`)
    pending.push(
      r
        .body()
        .then((b) => {
          write(path.join(corpus, side), `resp-${String(i).padStart(5, '0')}.txt`, Buffer.concat([Buffer.from(r.url() + '\n'), b]))
          captured++
          missed.delete(i)
        })
        .catch(() => undefined),
    )
  })
  // a body that never resolves (a response abandoned by a navigation) would
  // hang the test: wait at most 60 s, then record how many were not captured
  const done = async () => {
    await Promise.race([Promise.all(pending), new Promise((r) => setTimeout(r, 60_000))])
    write(path.join(corpus, side), 'uncaptured.txt', `${n - captured} of ${n} response bodies not captured\n${[...missed.values()].join('\n')}\n`)
    return n - captured
  }
  return { urls, done, count: () => n }
}

const tall = (page: Page) => page.addStyleTag({ content: '.app { height: auto !important; min-height: 100vh; } .main { overflow: visible !important; } .panel { content-visibility: visible !important; }' })

async function snap(page: Page, side: 'brain' | 'evaluator', name: string) {
  await tall(page)
  write(path.join(corpus, side), `dom-${name}.html`, await page.content())
  await page.screenshot({ path: path.join(shots, `${side}-${name}.png`), fullPage: true })
  fs.chmodSync(path.join(shots, `${side}-${name}.png`), 0o600)
}

interface Ep {
  episode_id: string
  window: { step_s: number; duration_s: number; profile?: string; metrics_from_s?: number }
  twin_episode_id?: string
}

// two cadences of a large episode, full-page screenshots of each: more than
// the config's 180 s per test
test.describe.configure({ timeout: 600_000 })

test.beforeAll(() => {
  if (!SERVE || !fs.existsSync(path.join(SERVE, 'READY'))) throw new Error('ODYS_GENUINE_SERVE: the serve harness is not ready')
  if (!/^[0-9a-f]{64}$/.test(BUNDLE_ID)) throw new Error('ODYS_GENUINE_BUNDLE_ID must be the bundle id')
})

test('dual-cadence episode: five perspectives on the Brain origin, each cadence labelled, no evaluator request', async ({ page, context }) => {
  const c = collect(page, BRAIN, 'brain')
  const meta = await (await page.request.get(`${BRAIN}/api/v1/meta`)).json()
  write(path.join(corpus, 'brain'), 'meta.json', JSON.stringify(meta))
  expect(meta.bundle_id, 'the served bundle is the genuine export').toBe(BUNDLE_ID)
  expect(meta.bundle_kind).toBe('SEALED_EXPORT')

  // both projections of the one Factory episode, each on its own cadence
  const eps = (await (await page.request.get(`${BRAIN}/api/v1/brain/episodes`)).json()).data.episodes as Ep[]
  expect(eps, 'a dual-cadence bundle lists its 15 s and its BRAIN_5S projection').toHaveLength(2)
  const e5 = eps.find((e) => e.window.profile === 'BRAIN_5S')!
  const e15 = eps.find((e) => !e.window.profile)!
  expect(e5.window.step_s).toBe(5)
  expect(e15.window.step_s).toBe(15)
  expect(e5.twin_episode_id).toBe(e15.episode_id)
  expect(e15.twin_episode_id).toBe(e5.episode_id)
  const measurements: Record<string, unknown> = {}
  for (const e of [e15, e5]) {
    const health = await (await page.request.get(`${BRAIN}/api/v1/brain/episodes/${e.episode_id}/health`)).json()
    const quality = await (await page.request.get(`${BRAIN}/api/v1/brain/episodes/${e.episode_id}/quality`)).json()
    type Svc = { rps: (number | null)[]; error_ratio: (number | null)[]; p95_ms: (number | null)[] }
    const defined = (k: keyof Svc) => (health.data.services as Svc[]).reduce((n, sv) => n + sv[k].filter((v) => v !== null).length, 0)
    const m = { cadence: e.window.profile ?? 'FACTORY_72427B7', step_s: health.data.step_s, services: health.data.services.length, steps: health.data.t_s.length,
      rps: defined('rps'), error_ratio: defined('error_ratio'), p95_ms: defined('p95_ms'), series: quality.data.series, series_complete: quality.data.series_complete,
      series_step_conformant: quality.data.series_step_conformant, expected_samples_per_series: quality.data.expected_samples_per_series }
    measurements[m.cadence] = m
    expect(m.step_s).toBe(e.window.step_s)
    expect(m.rps, `${m.cadence}: World health shows measured request rates`).toBeGreaterThan(0)
    expect(m.p95_ms, `${m.cadence}: World health shows measured p95 latency`).toBeGreaterThan(0)
    expect(m.series_complete, `${m.cadence}: complete series`).toBeGreaterThan(0)
    expect(m.series_step_conformant, `${m.cadence}: every series on its step`).toBe(m.series)
  }
  write(OUT, 'measurements.json', JSON.stringify(measurements, null, 1))

  for (const [e, tag] of [
    [e5, '5s'],
    [e15, '15s'],
  ] as const) {
    // World
    await page.goto(`${BRAIN}/?view=world&t=300&ep=${e.episode_id}`)
    await expect(page.getByTestId('view-world')).toBeVisible()
    await expect(page.getByTestId('view-world').getByTestId('cadence-tag')).toHaveAttribute('data-cadence', e.window.profile ?? 'FACTORY_72427B7')
    await expect(page.getByTestId('cadence-switch')).toBeVisible()
    if (EVIDENCE) await expect(page.getByTestId('evidence-chip')).toHaveText(EVIDENCE)
    await expect(page.locator('[data-node]').first()).toBeVisible()
    // a wide layered graph opens at a readable zoom from its left edge (some
    // nodes outside the canvas); Fit shows the whole graph, as before
    await page.getByRole('button', { name: 'Fit graph' }).click()
    await page.locator('[data-node]').nth(1).click()
    await page.waitForLoadState('networkidle')
    await snap(page, 'brain', `world-${tag}`)
    // Brain
    await page.goto(`${BRAIN}/?view=brain&t=300&r=240-420&ep=${e.episode_id}`)
    await expect(page.getByTestId('view-brain')).toBeVisible()
    await expect(page.getByTestId('view-brain').getByTestId('cadence-tag')).toHaveAttribute('data-cadence', e.window.profile ?? 'FACTORY_72427B7')
    if (EVIDENCE) await expect(page.getByTestId('evidence-chip')).toHaveText(EVIDENCE)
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
    await expect(page.getByTestId('odys-replays').getByTestId('view-cadence').first()).toBeVisible()
    await snap(page, 'brain', `brain-${tag}`)
    // AI Observability
    await page.goto(`${BRAIN}/?view=aiobs&t=300&ep=${e.episode_id}`)
    await expect(page.getByTestId('view-aiobs')).toBeVisible()
    await page.waitForLoadState('networkidle')
    await expect(page.getByTestId('view-aiobs').getByTestId('cadence-tag')).toHaveAttribute('data-cadence', e.window.profile ?? 'FACTORY_72427B7')
    if (EVIDENCE) await expect(page.getByTestId('evidence-chip')).toHaveText(EVIDENCE)
    await expect(page.getByTestId('feature-quality')).toContainText('Series complete')
    await expect(page.getByTestId('feature-quality')).not.toContainText(/Series complete\s*0\s*\//)
    await snap(page, 'brain', `aiobs-${tag}`)
  }

  // the real 5 s SHADOW scores and their explicit abstentions (M5 included)
  const obs = (await (await page.request.get(`${BRAIN}/api/v1/brain/odys/observability`)).json()).data
  type Stream = { stream_id: string; status: string; reason: string; records: number; scored: number; not_scoreable: number }
  const streams = obs.streams as Stream[]
  write(
    OUT,
    'streams.json',
    JSON.stringify(
      streams.map((s) => ({ stream: s.stream_id, status: s.status, reason: s.reason, records: s.records, scored: s.scored, not_scoreable: s.not_scoreable })),
      null,
      1,
    ),
  )
  expect(streams.reduce((n, s) => n + s.scored, 0), 'some 5 s window is scored').toBeGreaterThan(0)
  for (const s of streams.filter((x) => x.stream_id.startsWith('M5'))) {
    expect(s.scored, `${s.stream_id} abstains`).toBe(0)
    expect(s.reason, `${s.stream_id} states why`).not.toBe('')
  }
  const streamsPanel = page.getByTestId('odys-streams')
  await expect(streamsPanel.getByTestId('stream-subjects')).toBeVisible()
  await expect(streamsPanel.locator('tr[data-stream^="M5"]').first()).toContainText('abstains')
  await expect(streamsPanel.locator('tr[data-status="SCORED"]').first()).toBeVisible()

  // Independent Evaluator on the Brain origin: a gate, never data
  await page.goto(`${BRAIN}/?view=evaluator&t=300&ep=${e5.episode_id}`)
  await expect(page.getByTestId('view-evaluator')).toBeVisible()
  await page.waitForLoadState('networkidle')
  if (EVIDENCE) await expect(page.getByTestId('evidence-chip')).toHaveText(EVIDENCE)
  await snap(page, 'brain', 'evaluator-gate')
  // ODYS Replay: every tab; both cadences of the episode are listed, never LIVE
  await page.goto(`${BRAIN}/?view=replay`)
  await expect(page.getByTestId('view-replay')).toBeVisible()
  await expect(page.getByTestId('replay-origin')).toContainText('No view in this perspective is LIVE')
  if (EVIDENCE) {
    await expect(page.getByTestId('replay-evidence-label').first()).toHaveText(EVIDENCE)
    // a reshaped source is never labelled a fresh live experiment; an installed-release episode is never labelled reshaped
    await expect(page.getByTestId('replay-display-label').first()).toHaveText(DISPLAY)
  }
  const seqs = (await (await page.request.get(`${BRAIN}/api/v1/brain/odys/sequences`)).json()).data as { decisions: number }[]
  for (const tab of ['world', 'investigation', 'models', 'governance', 'evaluation', 'records']) {
    await page.getByTestId(`replay-tab-${tab}`).click()
    await expect(page.getByTestId(`replay-tab-${tab}`)).toHaveAttribute('aria-selected', 'true')
    await page.waitForLoadState('networkidle')
    if (tab === 'investigation' && seqs.length === 1) {
      await expect(page.getByTestId('replay-timeline').getByTestId('replay-step')).toHaveCount(seqs[0].decisions)
      await expect(page.getByTestId('replay-sequence-binding')).toHaveText('BOUND')
    }
    await snap(page, 'brain', `replay-${tab}`)
  }
  // the replay investigation's new panels: ranked hypotheses with an honest
  // (unverified) label, and the evidence timeline
  await page.getByTestId('replay-tab-investigation').click()
  await expect(page.getByTestId('replay-diagnosis-label')).toContainText('UNVERIFIED BRAIN CLAIM')
  await expect(page.getByTestId('replay-evidence-timeline')).toBeVisible()
  await expect(page.getByTestId('replay-evaluator-verdict')).toHaveCount(0)
  // Fault Catalog on the Brain origin: static release facts, the same for
  // every episode, no shadow-episode id and no row tied to the replayed
  // episode. It lists every family code, so its DOM goes to $OUT/catalog
  // (checked here), not to the truth-token corpus: a family code is a short
  // truth token of any one episode, whichever family it is.
  const replayed = ((await (await page.request.get(`${BRAIN}/api/v1/brain/odys/replays`)).json()).data as { episode_id: string }[]).map((v) => v.episode_id)
  for (const e of [e5, e15]) {
    await page.goto(`${BRAIN}/?view=catalog&ep=${e.episode_id}`)
    await expect(page.getByTestId('view-catalog')).toBeVisible()
    await expect(page.locator('tr[data-release="EXCLUDED"]')).toHaveCount(EXCLUDED)
    await expect(page.getByTestId('catalog-qualified-total')).toHaveText('0')
    const text = (await page.getByTestId('view-catalog').textContent()) ?? ''
    for (const id of [...replayed, e5.episode_id, e15.episode_id]) expect(text, 'the catalog names no replayed or loaded episode').not.toContain(id)
    expect(await page.getByTestId('view-catalog').innerHTML()).not.toContain('evaluator_only')
    write(path.join(OUT, 'catalog'), `dom-catalog-${e === e5 ? '5s' : '15s'}.html`, await page.getByTestId('view-catalog').innerHTML())
  }
  const [c5, c15] = ['5s', '15s'].map((t) => fs.readFileSync(path.join(OUT, 'catalog', `dom-catalog-${t}.html`), 'utf8'))
  expect(c5, 'the catalog is identical whatever episode is loaded').toBe(c15)
  await tall(page)
  await page.screenshot({ path: path.join(shots, 'brain-catalog.png'), fullPage: true })
  fs.chmodSync(path.join(shots, 'brain-catalog.png'), 0o600)
  const storage = await page.evaluate(() => JSON.stringify({ local: { ...localStorage }, session: { ...sessionStorage } }))
  write(path.join(corpus, 'brain'), 'storage.json', storage)
  write(path.join(corpus, 'brain'), 'cookies.json', JSON.stringify(await context.cookies()))
  await c.done() // bodies not captured (abandoned responses) are counted in corpus/brain/uncaptured.txt
  write(path.join(corpus, 'brain'), 'requests.txt', c.urls.join('\n'))
  expect(c.count()).toBeGreaterThan(30)
  const all = fs.readdirSync(path.join(corpus, 'brain')).map((f) => fs.readFileSync(path.join(corpus, 'brain', f), 'utf8')).join('\n')
  expect(all).not.toContain('SYNTHETIC TEST FIXTURE')
  if (EVIDENCE) {
    // data only: the shipped JS names every label it can render
    const data = fs
      .readdirSync(path.join(corpus, 'brain'))
      .map((f) => fs.readFileSync(path.join(corpus, 'brain', f), 'utf8'))
      .filter((t) => !t.split('\n', 1)[0].includes('/assets/'))
      .join('\n')
    // a reshaped source makes no fresh-live claim; an installed-release episode makes no reshaped claim
    expect(data, `no "${NOT_DISPLAY}" claim for a ${EVIDENCE_CLASS} source`).not.toContain(NOT_DISPLAY)
  }
  expect(all).not.toMatch(/"(state|data_state)":"LIVE"/)
  const brainOrigin = new URL(BRAIN).origin
  const forbidden = c.urls.filter((u) => u.startsWith(brainOrigin) && (u.includes('/api/v1/evaluator') || u.includes('/api/v1/auth')))
  expect(forbidden, 'no evaluator or auth request from the Brain origin').toEqual([])
  const foreign = c.urls.filter((u) => !u.startsWith(brainOrigin) && !u.startsWith('data:') && !u.startsWith('blob:'))
  expect(foreign, 'the Brain origin page talks to no other origin').toEqual([])
})

test('dual-cadence episode: the signed-in evaluator origin (positive control), both projections resolve to the one Factory episode', async ({ page }) => {
  const c = collect(page, EVAL, 'evaluator')
  await page.goto(`${EVAL}/?view=evaluator&t=300`)
  await page.getByTestId('token-input').fill(fs.readFileSync(path.join(SERVE, 'token'), 'utf8').trim())
  await page.getByTestId('signin-submit').click()
  await expect(page.getByTestId('role-badge')).toHaveText(/EVALUATOR/)
  const eps = (await (await page.request.get(`${EVAL}/api/v1/brain/episodes`)).json()).data.episodes as Ep[]
  for (const e of eps) {
    const tag = e.window.profile === 'BRAIN_5S' ? '5s' : '15s'
    await page.goto(`${EVAL}/?view=evaluator&t=300&ep=${e.episode_id}`)
    const panel = page.getByTestId('factory-episode')
    await expect(panel).toBeVisible()
    await expect(panel).not.toContainText('SYNTHETIC TEST FIXTURE')
    await expect(panel.getByTestId('factory-verdict')).toContainText('NOT_ASSESSED')
    await expect(panel).toContainText('DAY9_CONSTRUCT_NOT_APPLICABLE_TO_FACTORY_V2_EPISODE')
    await expect(panel.getByTestId('factory-plane-5s')).toHaveAttribute('data-status', 'ARCHIVED')
    if (EVIDENCE) {
      await expect(panel.getByTestId('factory-evidence-label')).toHaveText(EVIDENCE)
      await expect(panel).toContainText(DISPLAY)
      await expect(panel).not.toContainText(NOT_DISPLAY)
      await expect(page.getByTestId('evidence-chip')).toHaveText(EVIDENCE)
    }
    // the evaluator version that produced the sequence evaluation, when one was exported
    if ((await panel.getByTestId('factory-sequence-evaluation').count()) > 0)
      await expect(panel.getByTestId('factory-sequence-evaluation-version')).toContainText('on the 5s view')
    // MINOR-1: the Case result panel states not-applicable, it does not spin
    await expect(page.getByTestId('case-record')).toContainText('NOT_APPLICABLE_TO_FACTORY_V2_EPISODE')
    await expect(page.getByTestId('case-record').locator('.loading')).toHaveCount(0)
    await page.waitForLoadState('networkidle')
    await snap(page, 'evaluator', `evaluator-${tag}`)
  }
  await page.goto(`${EVAL}/?view=replay`)
  await expect(page.getByTestId('view-replay')).toBeVisible()
  await page.getByTestId('replay-tab-evaluation').click()
  await page.waitForLoadState('networkidle')
  await snap(page, 'evaluator', 'replay-evaluation')
  await c.done() // the evaluator corpus is the positive control: a missing body is recorded, not fatal
  expect(c.count()).toBeGreaterThan(5)
})
