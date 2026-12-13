import { expect, test, type Page } from '@playwright/test'
import fs from 'node:fs'
import path from 'node:path'

// Browser verification of the ODYS Replay perspective against running demo
// servers (scripts/demo-replay.sh up <run-dir>):
//
//   ODYS_DEMO_BRAIN   Brain-safe origin (default http://127.0.0.1:8740)
//   ODYS_DEMO_EVAL    evaluator origin (default http://127.0.0.2:8741)
//   ODYS_DEMO_TOKEN   an evaluator session token (scripts/demo-replay.sh token); without it the evaluator test fails
//   ODYS_DEMO_EVALDIR the staged evaluator projections (<stage>/eval): every value they carry is an evaluator token
//   ODYS_TRUTH_TOKENS optional JSON file: a list of further evaluator-only strings (scenario names, fault parameters)
//   ODYS_SHOT_DIR     where screenshots go
//
// Every episode and every view is opened on the Brain-safe server; no
// evaluator value may appear in any API response, the DOM or browser
// storage, and no evaluator route may even be requested. The same tokens
// must appear on the evaluator server (positive control).

const BRAIN = process.env.ODYS_DEMO_BRAIN ?? 'http://127.0.0.1:8740'
const EVAL = process.env.ODYS_DEMO_EVAL ?? 'http://127.0.0.2:8741'
const TABS = ['world', 'investigation', 'models', 'governance', 'evaluation', 'records'] as const
// fault family codes as the evaluator names them (never a Brain label)
const FAMILY = /\bF0[1-9]\b/

function tokens(): string[] {
  const out = new Set<string>()
  const dir = process.env.ODYS_DEMO_EVALDIR
  if (!dir) throw new Error('ODYS_DEMO_EVALDIR is required: the scan needs the evaluator values to look for')
  for (const f of fs.readdirSync(dir).filter((x) => x.endsWith('.json'))) {
    const e = JSON.parse(fs.readFileSync(path.join(dir, f), 'utf8')) as {
      truth_seal: string
      verdict: string
      evaluator_tool_sha256: string
      measures: { name: string }[]
    }
    out.add(e.truth_seal.replace('sha256:', ''))
    out.add(e.verdict)
    out.add(e.evaluator_tool_sha256)
    // measure names are evaluator vocabulary; plain words (detected, blind, recovered) are skipped as too common
    for (const m of e.measures) if (m.name.includes('_') && m.name.length >= 8) out.add(m.name)
  }
  if (process.env.ODYS_TRUTH_TOKENS) for (const t of JSON.parse(fs.readFileSync(process.env.ODYS_TRUTH_TOKENS, 'utf8')) as string[]) out.add(t)
  return [...out]
}

// a token matches as a whole word, in any case: a short code such as F01 is a hit as "F01" or "f01", but not inside a
// sha256 hex digest that happens to contain the letters f01
const esc = (t: string) => t.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
function scan(corpus: string, toks: string[]): string[] {
  const hits = toks.filter((t) => new RegExp(`(?<![0-9A-Za-z])${esc(t)}(?![0-9A-Za-z])`, 'i').test(corpus))
  const fam = FAMILY.exec(corpus)
  if (fam) hits.push(`family code ${fam[0]} at ${corpus.slice(Math.max(0, fam.index - 40), fam.index + 40)}`)
  return hits
}

// the app scrolls inside <main>: let the page grow so a full-page screenshot shows the whole view
const tall = (page: Page) => page.addStyleTag({ content: '.app { height: auto !important; min-height: 100vh; } .main { overflow: visible !important; }' })

const shots = () => {
  const d = process.env.ODYS_SHOT_DIR ?? path.join(process.env.ODYS_E2E_OUT ?? '.', 'screenshots')
  fs.mkdirSync(d, { recursive: true })
  return d
}

// every response body is kept as a promise and awaited before a scan, so a
// late body is never missed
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

async function tab(page: Page, t: (typeof TABS)[number]) {
  await page.getByTestId(`replay-tab-${t}`).click()
  await expect(page.getByTestId(`replay-tab-${t}`)).toHaveAttribute('aria-selected', 'true')
  await page.waitForLoadState('networkidle')
  await expect(page.locator('.replay-body .loading')).toHaveCount(0)
}

test('demo: every episode and view on the Brain-safe server, zero evaluator values', async ({ page }) => {
  const toks = tokens()
  expect(toks.length).toBeGreaterThan(10)
  const { bodies, urls } = collect(page, BRAIN)
  await page.goto(`${BRAIN}/?view=replay`)
  await expect(page.getByTestId('view-replay')).toBeVisible()
  const eps = page.getByTestId('replay-episode')
  await expect(eps.first()).toBeVisible()
  const n = await eps.count()
  const dom: string[] = []
  let approval = 0
  for (let i = 0; i < n; i++) {
    const ep = (await eps.nth(i).getAttribute('data-episode')) ?? `episode-${i}`
    await eps.nth(i).click()
    for (const t of TABS) {
      await tab(page, t)
      await expect(page.locator('[data-state^=LIVE]')).toHaveCount(0)
      if (t === 'governance') approval += await page.getByTestId('replay-governance-list').locator('.gov-approval.missing').count()
      if (i < 2 || t === 'governance') {
        await tall(page)
        await page.screenshot({ path: path.join(shots(), `demo-brain-${ep}-${t}.png`), fullPage: true })
      }
      dom.push(await page.content())
    }
  }
  // Whether an action lacks a human approval is a fact of the records served, not of this spec: the page must show a
  // missing approval exactly when the governance verdicts hold one (an integrated run with rollbacks has some; a single
  // episode whose only action needs no approval has none).
  const served = ((await (await page.request.get(`${BRAIN}/api/v1/brain/odys/governance`)).json()).data?.verdicts ?? []) as {
    approval_required?: boolean
    approval_supplied?: boolean
  }[]
  const lacking = served.filter((v) => v.approval_required === true && v.approval_supplied !== true).length
  test.info().annotations.push({ type: 'governance', description: `${served.length} verdicts served, ${lacking} lacking a human approval, ${approval} shown as missing` })
  expect(served.length, 'governance verdicts are served').toBeGreaterThan(0)
  expect(approval > 0, 'a missing human approval is shown exactly when a served verdict lacks one').toBe(lacking > 0)
  expect(urls.filter((u) => u.startsWith('/api/v1/evaluator') || u.startsWith('/api/v1/auth'))).toEqual([])
  const storage = await page.evaluate(() => JSON.stringify({ ...localStorage, ...sessionStorage }))
  const all = await bodies()
  // the UI bundle both servers serve: no evaluator value may be compiled into it
  const dist = path.resolve('dist', 'assets')
  const assets = fs.readdirSync(dist).filter((f) => f.endsWith('.js') || f.endsWith('.css')).map((f) => fs.readFileSync(path.join(dist, f), 'utf8'))
  const bundleHits = toks.filter((t) => assets.some((a) => a.includes(t)))
  fs.writeFileSync(path.join(shots(), 'demo-bundle-scan.json'), JSON.stringify({ assets: assets.length, tokens: toks.length, hits: bundleHits }, null, 1))
  expect(bundleHits, 'evaluator values in the shared UI bundle').toEqual([])
  const hits = scan([...all, ...dom, storage].join('\n'), toks)
  fs.writeFileSync(path.join(shots(), 'demo-brain-scan.json'), JSON.stringify({ episodes: n, responses: all.length, dom_snapshots: dom.length, tokens: toks.length, hits }, null, 1))
  expect(hits, 'evaluator values reached the Brain-safe server').toEqual([])
})

test('demo: the evaluator server shows the independent evaluation (positive control)', async ({ page }) => {
  const tok = process.env.ODYS_DEMO_TOKEN
  if (!tok) throw new Error('ODYS_DEMO_TOKEN is required (scripts/demo-replay.sh token)')
  const toks = tokens()
  const { bodies } = collect(page, EVAL)
  await page.goto(`${EVAL}/?view=replay`)
  await page.getByTestId('token-input').fill(tok)
  await page.getByTestId('signin-submit').click()
  await expect(page.getByTestId('role-badge')).toHaveText(/EVALUATOR/)
  await expect(page.getByTestId('view-replay')).toBeVisible()
  const eps = page.getByTestId('replay-episode')
  await expect(eps.first()).toBeVisible()
  for (const t of TABS) {
    await tab(page, t)
    if (t === 'evaluation') await expect(page.getByTestId('odys-evaluations')).toBeVisible()
    await tall(page)
    await page.screenshot({ path: path.join(shots(), `demo-evaluator-${t}.png`), fullPage: true })
  }
  // positive control on values only (not the family pattern): a truth seal and a verdict are found here
  const corpus = (await bodies()).join('\n')
  const values = toks.filter((t) => /^[0-9a-f]{64}$/.test(t) || t.includes(':'))
  const found = values.filter((t) => corpus.includes(t))
  fs.writeFileSync(path.join(shots(), 'demo-evaluator-scan.json'), JSON.stringify({ value_tokens: values.length, found: found.length }, null, 1))
  expect(found.some((t) => /^[0-9a-f]{64}$/.test(t)), 'a truth seal or tool digest is served to the evaluator').toBe(true)
  expect(found.some((t) => t.includes(':')), 'an evaluation verdict is served to the evaluator').toBe(true)
})
