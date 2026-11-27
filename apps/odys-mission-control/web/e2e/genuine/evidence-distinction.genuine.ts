import { expect, test } from '@playwright/test'
import fs from 'node:fs'
import path from 'node:path'

// One place that fails if a GENUINE installed-release episode is ever shown
// as anything but what it is, on the Brain origin of the same harness as the
// other genuine specs (cmd/odys-eval-server TestGenuineFactoryBundleServeForBrowser):
//
//   REAL REPLAY        sealed views of a real episode, shown after sealing:
//                      labelled with its evidence source, never LIVE, never
//                      synthetic, never the reshaped-store class
//   SHADOW EVALUATION  frozen-model scores and the Brain's own claims on
//                      those views: both M5 streams abstain and name the
//                      parity gate; the diagnosis is an unverified Brain
//                      claim, with no evaluator verdict on this origin
//   NEVER AN OPERATION governance verdicts say what would be allowed;
//                      every one of them states that nothing is executed
//
// It holds no truth value and records no corpus (dual-cadence.genuine.ts
// does that): only counts and labels go to $ODYS_GENUINE_OUT/evidence-distinction.json.
//
//   ODYS_GENUINE_OUT             private 0700 output directory (playwright.genuine.config.ts)
//   ODYS_GENUINE_SERVE           the serve harness directory (READY)
//   ODYS_GENUINE_BUNDLE_ID       the expected bundle id (sha256 of BUNDLE.json)
//   ODYS_GENUINE_EVIDENCE_CLASS  must be INSTALLED_RELEASE (no export evidence class)
//   ODYS_GENUINE_EVIDENCE_LABEL  the bundle's evidence label (odys-export --evidence-label)
const OUT = process.env.ODYS_GENUINE_OUT!
const SERVE = process.env.ODYS_GENUINE_SERVE ?? ''
const BUNDLE_ID = process.env.ODYS_GENUINE_BUNDLE_ID ?? ''
const BRAIN = process.env.ODYS_GENUINE_BRAIN ?? 'http://127.0.0.1:8776'
const EVIDENCE = process.env.ODYS_GENUINE_EVIDENCE_LABEL ?? ''
const FRESH_LABEL = 'REPLAY OF FRESH LIVE EXPERIMENT'
const RESHAPED_LABEL = 'REPLAY OF RESHAPED EPISODES (NOT AN INSTALLED RELEASE)'
const SYNTHETIC_LABEL = 'SYNTHETIC TEST FIXTURE'
// a served envelope or record that states a live data state (never emitted in v1)
const LIVE_STATE = /"(state|data_state)"\s*:\s*"LIVE"/

interface ViewRef {
  episode_id: string
  data_state: string
  display_label: string
  evidence_label?: string
}
interface Stream {
  stream_id: string
  status: string
  reason: string
  records: number
  scored: number
}
interface Verdict {
  decision_id: string
  data_state: string
  execution: string
}

test.beforeAll(() => {
  if (!SERVE || !fs.existsSync(path.join(SERVE, 'READY'))) throw new Error('ODYS_GENUINE_SERVE: the serve harness is not ready')
  if (!/^[0-9a-f]{64}$/.test(BUNDLE_ID)) throw new Error('ODYS_GENUINE_BUNDLE_ID must be the bundle id')
  if (process.env.ODYS_GENUINE_EVIDENCE_CLASS !== 'INSTALLED_RELEASE' || !EVIDENCE)
    throw new Error('this spec is for installed-release episodes: set ODYS_GENUINE_EVIDENCE_CLASS=INSTALLED_RELEASE and ODYS_GENUINE_EVIDENCE_LABEL')
})

test('a genuine installed-release episode is a labelled replay with shadow evaluation: never live, synthetic, reshaped or executed', async ({ page }) => {
  // every Brain-origin data body the page or this test receives (the shipped JS/CSS names every label it can render)
  const bodies: string[] = []
  const pending: Promise<void>[] = []
  page.on('response', (r) => {
    if (!r.url().startsWith(BRAIN) || r.url().includes('/assets/')) return
    pending.push(
      r
        .text()
        .then((t) => {
          bodies.push(t)
        })
        .catch(() => undefined),
    )
  })
  const api = async (route: string) => {
    const r = await page.request.get(`${BRAIN}${route}`)
    expect(r.status(), route).toBe(200)
    const t = await r.text()
    bodies.push(t)
    return JSON.parse(t)
  }
  // the pattern itself: it must see a live state when one is served
  expect('{"state":"LIVE"}').toMatch(LIVE_STATE)
  expect('{"data_state": "LIVE"}').toMatch(LIVE_STATE)

  const meta = await api('/api/v1/meta')
  expect(meta.bundle_id, 'the served bundle is the genuine export').toBe(BUNDLE_ID)
  expect(meta.bundle_kind).toBe('SEALED_EXPORT')
  expect(meta.synthetic, 'a genuine bundle is not synthetic').toBe(false)

  // REAL REPLAY: every verified view is a replay with this evidence class's label and the evidence source's own label
  const views = (await api('/api/v1/brain/odys/replays')).data as ViewRef[]
  expect(views.length, 'the bundle carries verified replay views').toBeGreaterThan(0)
  for (const v of views) {
    expect(v.data_state, `${v.episode_id} is a replay`).toBe('REPLAY')
    expect(v.display_label, `${v.episode_id}: an installed-release episode`).toBe(FRESH_LABEL)
    expect(v.evidence_label, `${v.episode_id}: the evidence source is named`).toBe(EVIDENCE)
  }
  await page.goto(`${BRAIN}/?view=replay`)
  await expect(page.getByTestId('view-replay')).toBeVisible()
  await expect(page.getByTestId('replay-origin')).toContainText('No view in this perspective is LIVE')
  await expect(page.getByTestId('replay-display-label').first()).toBeVisible()
  for (const l of await page.getByTestId('replay-display-label').all()) await expect(l).toHaveText(FRESH_LABEL)
  await expect(page.getByTestId('replay-evidence-label').first()).toHaveText(EVIDENCE)
  await expect(page.getByTestId('evidence-chip')).toHaveText(EVIDENCE)

  // SHADOW EVALUATION: both M5 streams abstain and name the parity gate
  const streams = (await api('/api/v1/brain/odys/observability')).data.streams as Stream[]
  const m5 = streams.filter((s) => s.stream_id.startsWith('M5'))
  expect(m5.map((s) => s.stream_id).sort(), 'both M5 streams are listed').toEqual(['M5-D01', 'M5-D02'])
  for (const s of m5) {
    expect(s.scored, `${s.stream_id} is never scored without reference parity`).toBe(0)
    expect(s.reason, `${s.stream_id} names the parity gate`).toMatch(/PARITY/)
  }
  // the Brain's diagnosis is its own, unverified claim; no evaluator verdict exists on this origin
  await page.getByTestId('replay-tab-investigation').click()
  await expect(page.getByTestId('replay-tab-investigation')).toHaveAttribute('aria-selected', 'true')
  await expect(page.getByTestId('replay-diagnosis-label')).toContainText('UNVERIFIED BRAIN CLAIM')
  await expect(page.getByTestId('replay-evaluator-verdict')).toHaveCount(0)

  // NEVER AN OPERATION: every served governance verdict states that nothing is executed, and the page says so
  const verdicts = (await api('/api/v1/brain/odys/governance')).data.verdicts as Verdict[]
  for (const v of verdicts) {
    expect(v.execution, `verdict of ${v.decision_id}`).toMatch(/^NEVER/)
    expect(v.data_state, `verdict of ${v.decision_id} is a replayed record`).toBe('REPLAY')
  }
  await page.getByTestId('replay-tab-governance').click()
  await expect(page.getByTestId('replay-tab-governance')).toHaveAttribute('aria-selected', 'true')
  await expect(page.getByTestId('replay-execution-never')).toContainText('Execution: NEVER')
  await page.waitForLoadState('networkidle')
  if (verdicts.length > 0) {
    await expect(page.getByTestId('replay-governance-item').first()).toBeVisible()
    for (const item of await page.getByTestId('replay-governance-item').all()) await expect(item).toContainText('Execution: NEVER')
  } else test.info().annotations.push({ type: 'note', description: 'no governance verdict in this bundle: only the execution line of the perspective is asserted' })

  // no chip on screen states live data, and nothing served as data claims LIVE, synthetic or the other evidence class
  await expect(page.locator('[data-provenance="LIVE_DATA"]')).toHaveCount(0)
  await expect(page.locator('[data-state="LIVE"]')).toHaveCount(0)
  await page.waitForLoadState('networkidle')
  await Promise.race([Promise.all(pending), new Promise((r) => setTimeout(r, 30_000))])
  expect(bodies.length, 'Brain-origin data bodies were read').toBeGreaterThan(5)
  const data = bodies.join('\n')
  expect(data).not.toMatch(LIVE_STATE)
  expect(data).not.toContain(SYNTHETIC_LABEL)
  expect(data, 'an installed-release episode makes no reshaped-store claim').not.toContain(RESHAPED_LABEL)
  fs.writeFileSync(
    path.join(OUT, 'evidence-distinction.json'),
    JSON.stringify(
      {
        bundle: BUNDLE_ID,
        views: views.map((v) => ({ data_state: v.data_state, display_label: v.display_label, evidence_label: v.evidence_label })),
        m5: m5.map((s) => ({ stream: s.stream_id, status: s.status, reason: s.reason, records: s.records, scored: s.scored })),
        governance_verdicts: verdicts.length,
        executions: [...new Set(verdicts.map((v) => v.execution))],
        data_bodies_checked: bodies.length,
      },
      null,
      1,
    ),
    { mode: 0o600 },
  )
})
