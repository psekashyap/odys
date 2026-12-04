import { expect, test, type Page } from '@playwright/test'
import fs from 'node:fs'
import path from 'node:path'
import { MODULE, ODYS_TESTDATA, SERVERS, shotDir } from './env'
import { checkProvenance, renderAllPanels, scanLeaks, signIn } from './helpers'

// ODYS Replay perspective over the verified SYNTHETIC revision-2 records
// (internal/odysrec/testdata): an incident investigated in three sealed
// decisions, bound per-service scores and the admission gate, governance
// (the rollback REFUSED: APPROVAL_REQUIRED) and, on the evaluator server
// only, canary-carrying SYNTHETIC evaluations. The Brain-safe server must
// never deliver an evaluator value; the evaluator server must (positive
// control: otherwise the scan would prove nothing).

const EP = 'ep-5e0000045e5e5e5e5e5e'
const TABS = ['world', 'investigation', 'models', 'governance', 'evaluation', 'records'] as const

// evaluator-only values: everything the SYNTHETIC evaluations carry, plus
// the planted canary of the invalid record set
function truthTokens(): string[] {
  const dir = path.join(ODYS_TESTDATA, 'evaluations', 'rev2-synthetic')
  const out = new Set<string>(['ODYS-CANARY-EVAL-7f3a91c2', 'ODYS-CANARY-VERDICT-7d1e', 'odys_canary_measure_7d1e'])
  for (const f of fs.readdirSync(dir)) {
    const e = JSON.parse(fs.readFileSync(path.join(dir, f), 'utf8')) as { truth_seal: string; verdict: string; evaluator_tool_sha256: string }
    out.add(e.truth_seal.replace('sha256:', ''))
    out.add(e.verdict)
    out.add(e.evaluator_tool_sha256)
  }
  return [...out]
}

// response bodies are kept as promises and awaited before a scan
function collect(page: Page, base: string) {
  const pending: Promise<string>[] = []
  const urls: string[] = []
  page.on('response', (r) => {
    if (!r.url().startsWith(base)) return
    urls.push(new URL(r.url()).pathname)
    if (r.url().includes('/assets/')) return
    pending.push(r.text().catch(() => ''))
  })
  return { bodies: () => Promise.all(pending), urls }
}

// the app scrolls inside <main>: let the page grow so a full-page screenshot shows the whole view
const tall = (page: Page) => page.addStyleTag({ content: '.app { height: auto !important; min-height: 100vh; } .main { overflow: visible !important; }' })

const shots = () => {
  const d = process.env.ODYS_SHOT_DIR ?? shotDir()
  fs.mkdirSync(d, { recursive: true })
  return d
}

async function openTab(page: Page, tab: (typeof TABS)[number]) {
  await page.getByTestId(`replay-tab-${tab}`).click()
  await expect(page.getByTestId(`replay-tab-${tab}`)).toHaveAttribute('aria-selected', 'true')
  await page.waitForLoadState('networkidle')
}

test('replay: every view renders on the Brain-safe server, labelled, with zero evaluator values', async ({ page }) => {
  const tokens = truthTokens()
  expect(scanLeaks(`x ${tokens[3]} y`, tokens).length, 'scanner self-test').toBeGreaterThan(0)
  const { bodies, urls } = collect(page, SERVERS.replayBrain)
  await page.setViewportSize({ width: 1600, height: 1000 })
  await page.goto(`${SERVERS.replayBrain}/?view=replay`)
  await expect(page.getByTestId('view-replay')).toBeVisible()
  await expect(page.getByTestId('replay-origin')).toContainText('No view in this perspective is LIVE')
  await expect(page.getByTestId('synthetic-banner')).toContainText('ODYS Replay perspective does not use it')
  await expect(page.getByTestId('replay-chip')).toBeVisible()
  await expect(page.getByTestId('inspector')).toHaveCount(0)
  await expect(page.locator(`[data-testid=replay-episode][data-episode=${EP}]`)).toHaveClass(/on/)
  const dom: string[] = []

  // incidents and investigation: three decisions in order, what changed, admission, governance
  await openTab(page, 'investigation')
  const steps = page.getByTestId('replay-timeline').getByTestId('replay-step')
  await expect(steps).toHaveCount(3)
  await expect(page.getByTestId('replay-sequence-binding')).toHaveText('BOUND')
  await expect(steps.nth(0)).toContainText('INSUFFICIENT EVIDENCE')
  await expect(steps.nth(0)).toContainText('2026-01-01T00:05:21Z')
  await expect(steps.nth(1)).toContainText('BAD_DEPLOY')
  await expect(steps.nth(1).getByTestId('replay-change')).toContainText('the svc-001 rollout event coincides with the error onset')
  await expect(steps.nth(1)).toContainText('governance REFUSED')
  await steps.nth(1).click()
  await expect(page.getByTestId('replay-cutoff')).toContainText('2026-01-01T00:05:51Z')
  await expect(page.getByTestId('replay-hypotheses')).toContainText('h-deploy')
  await expect(page.getByTestId('odys-evidence').locator('[data-resolution=RESOLVED]').first()).toBeVisible()
  await expect(page.getByTestId('replay-admission-disagreements')).toHaveText('0')
  const adm = page.getByTestId('replay-admission-table')
  await expect(adm.locator('[data-gate=FUTURE_DATA]').first()).toBeVisible()
  await expect(adm.locator('[data-gate=UNBOUND]').first()).toBeVisible()
  await expect(adm.locator('[data-gate=VIEW_MISMATCH]').first()).toBeVisible()
  await expect(adm.locator('[data-gate=ADMITTED][data-agreement=AGREES]').first()).toBeVisible()
  await expect(page.getByTestId('replay-governance').getByTestId('replay-approval')).toContainText('APPROVAL_REQUIRED')
  await renderAllPanels(page)
  expect(await checkProvenance(page)).toBeGreaterThan(5)
  await tall(page)
  await page.screenshot({ path: path.join(shots(), 'brain-investigation.png'), fullPage: true })
  dom.push(await page.content())

  for (const tab of TABS) {
    await openTab(page, tab)
    if (tab === 'world') {
      await expect(page.getByTestId('replay-graph').locator('g.rw-node').first()).toBeVisible()
      await expect(page.getByTestId('replay-graph').locator('g.rw-node.suspect[data-service=svc-001]')).toBeVisible()
      await expect(page.getByTestId('replay-symptom-table').locator('tr[data-service=svc-001]')).toContainText('Brain leading')
    }
    if (tab === 'models') {
      await expect(page.getByTestId('replay-stream-table')).toContainText('SERVICE svc-001')
      await expect(page.getByTestId('replay-stream-table')).toContainText('UNBOUND')
      await expect(page.getByTestId('replay-stream-table')).toContainText('GOLDEN_VECTOR_PARITY_UNVERIFIED')
    }
    if (tab === 'governance') {
      const items = page.getByTestId('replay-governance-item')
      await expect(items).toHaveCount(3)
      await expect(items.filter({ has: page.getByTestId('replay-approval') }).first()).toContainText('rollback deployment/svc-001')
      // the policy-rule table sits in a collapsed <details class="gov-rules-fold">: open the one that holds the row first
      const refusedRule = 'tr[data-rule=APPROVAL_REQUIRED][data-result=FAIL]'
      await page.locator('details.gov-rules-fold', { has: page.locator(refusedRule) }).first().locator('summary').click()
      await expect(page.locator(refusedRule).first()).toBeVisible()
    }
    if (tab === 'evaluation') await expect(page.getByTestId('replay-evaluation-lock')).toBeVisible()
    await renderAllPanels(page)
    await checkProvenance(page)
    await expect(page.locator('[data-state^=LIVE]')).toHaveCount(0)
    await tall(page)
    await page.screenshot({ path: path.join(shots(), `brain-${tab}.png`), fullPage: true })
    dom.push(await page.content())
  }
  // no evaluator route was even requested by the Brain-role page
  expect(urls.filter((u) => u.startsWith('/api/v1/evaluator') || u.startsWith('/api/v1/auth'))).toEqual([])
  const storage = await page.evaluate(() => JSON.stringify({ ...localStorage, ...sessionStorage }))
  const assets = fs
    .readdirSync(path.join(MODULE, 'web', 'dist', 'assets'))
    .filter((f) => f.endsWith('.js') || f.endsWith('.css'))
    .map((f) => fs.readFileSync(path.join(MODULE, 'web', 'dist', 'assets', f), 'utf8'))
  const all = await bodies()
  expect(all.length).toBeGreaterThan(8)
  expect(scanLeaks([...all, ...dom, storage].join('\n'), tokens), 'evaluator values on the Brain-safe server').toEqual([])
  expect(scanLeaks(assets.join('\n'), tokens), 'evaluator values in the shared UI bundle').toEqual([])
})

test('replay: the evaluator server shows the independent evaluation (positive control)', async ({ page }) => {
  const tokens = truthTokens()
  const { bodies } = collect(page, SERVERS.replayEval)
  await page.setViewportSize({ width: 1600, height: 1000 })
  await signIn(page, '?view=replay', SERVERS.replayEval)
  await expect(page.getByTestId('view-replay')).toBeVisible()
  for (const tab of TABS) {
    await openTab(page, tab)
    if (tab === 'evaluation') {
      await expect(page.getByTestId('odys-evaluations')).toContainText('ODYS-CANARY-VERDICT-7d1e')
      await expect(page.getByTestId('odys-evaluations')).toContainText('dec-test-rev2-d1')
    }
    await renderAllPanels(page)
    await checkProvenance(page)
    await tall(page)
    await page.screenshot({ path: path.join(shots(), `evaluator-${tab}.png`), fullPage: true })
  }
  // the same scan finds the evaluator values here: the Brain-side pass is meaningful
  expect(scanLeaks((await bodies()).join('\n'), tokens).length).toBeGreaterThan(0)
})
