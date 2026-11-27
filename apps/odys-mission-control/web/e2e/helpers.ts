import { expect, type Page } from '@playwright/test'
import { SERVERS, token } from './env'

export async function openBrain(page: Page, query = '?view=world&t=300', base: string = SERVERS.brain) {
  await page.goto(`${base}/${query}`)
  await expect(page.locator('[data-testid^="view-"]').first()).toBeVisible()
  if (query.includes('view=world')) await expect(page.locator('[data-node]').first()).toBeVisible()
}

export async function signIn(page: Page, query = '?view=world&t=300', base: string = SERVERS.eval) {
  await page.goto(`${base}/${query}`)
  await page.getByTestId('token-input').fill(token())
  await page.getByTestId('signin-submit').click()
  await expect(page.getByTestId('role-badge')).toHaveText(/EVALUATOR/)
  await expect(page.locator('[data-testid^="view-"]').first()).toBeVisible()
  if (query.includes('view=world')) await expect(page.locator('[data-node]').first()).toBeVisible()
}

// renderAllPanels makes every panel render, also those scrolled out of
// view (the Brain view skips them with content-visibility: auto), so an axe
// scan or a text read covers the whole page, not just the viewport.
export async function renderAllPanels(page: Page) {
  await page.addStyleTag({ content: '.panel { content-visibility: visible !important; }' })
}

export const cursorText = (page: Page) => page.locator('[data-testid=cursor-time] .big')

export async function setCursorViaSlider(page: Page, key: string, times = 1) {
  const s = page.getByTestId('chronostrip-svg')
  await s.focus()
  for (let i = 0; i < times; i++) await s.press(key)
}

/** Resolve every [data-src] on the page against the served JSON and check the
 *  displayed text agrees with the backing value's presence. */
export async function checkProvenance(page: Page): Promise<number> {
  const items = await page.$$eval('[data-src]', (els) =>
    els
      .filter((e) => (e as HTMLElement).offsetParent !== null || e.closest('svg'))
      // own text only: a <title> tooltip or nested unit label is not the displayed value
      .map((e) => ({ src: e.getAttribute('data-src')!, text: [...e.childNodes].filter((n) => n.nodeType === 3).map((n) => n.textContent ?? '').join('').trim() })),
  )
  const cache = new Map<string, unknown>()
  let checked = 0
  for (const { src, text } of items) {
    const [route, pointer] = src.split('#')
    if (!route || !pointer || !route.startsWith('/api/')) throw new Error(`malformed data-src ${src}`)
    if (!cache.has(route)) {
      const r = await page.request.get(new URL(route, page.url()).toString())
      expect(r.ok(), `GET ${route}`).toBeTruthy()
      cache.set(route, await r.json())
    }
    let v: unknown = cache.get(route)
    for (const part of pointer.split('/').slice(1)) {
      v = v === null || v === undefined ? undefined : (v as Record<string, unknown>)[decodeURIComponent(part)]
    }
    expect(v, `${src} must resolve to a served value`).not.toBeUndefined()
    // elements that encode the value visually (e.g. matrix cells) carry no text
    if (text !== '') {
      if (v === null) expect(text, `${src} is null and must render as a dash`).toBe('—')
      else expect(text, `${src} has a value and must not render as a dash`).not.toBe('—')
    }
    checked++
  }
  return checked
}

export function leakForms(tok: string): string[] {
  const forms = new Set([tok, tok.toLowerCase(), Buffer.from(tok).toString('base64'), Buffer.from(tok).toString('base64url'), Buffer.from(tok).toString('hex'), encodeURIComponent(tok)])
  return [...forms].filter((f) => f.length >= 4)
}

export function scanLeaks(corpus: string, tokens: string[]): string[] {
  const lower = corpus.toLowerCase()
  const hits: string[] = []
  for (const t of tokens) for (const f of leakForms(t)) if (corpus.includes(f) || lower.includes(f.toLowerCase())) hits.push(`${t} as ${f}`)
  return hits
}

/** Value-free panels may hold icons, SVG glyphs, contract versions and
 *  labels such as "Day 9" or "B-1", but never a measured value, a score, a
 *  chart or a provenance-bearing number. */
export const MEASUREMENT = /\d+(\.\d+)?\s?(%|ms\b|rps\b|s\b)|\b\d+\.\d+\b|\b(score|confidence|probability|accuracy)\b\s*[:=]?\s*\d/i

export async function checkValueFreePanels(page: Page): Promise<number> {
  const panels = page.locator('[data-panel-state=NOT_IMPLEMENTED], [data-panel-state=UNAVAILABLE], [data-panel-state=LIVE_NOT_VERIFIED]')
  const n = await panels.count()
  for (let i = 0; i < n; i++) {
    const p = panels.nth(i)
    await expect(p.locator('[data-src], canvas, [data-chart]')).toHaveCount(0)
    const body = await p.locator('.value-free').evaluateAll((els) =>
      els.map((el) => [...el.querySelectorAll('.vf-title, .vf-text')].map((x) => x.textContent ?? '').join(' ')).join(' '),
    )
    expect(body, 'value-free text must not contain a measurement').not.toMatch(MEASUREMENT)
  }
  return n
}
