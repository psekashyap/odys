import AxeBuilder from '@axe-core/playwright'
import { expect, test, type Page } from '@playwright/test'
import path from 'node:path'
import { SERVERS, shotDir } from './env'
import { signIn } from './helpers'

// G4.5 command palette: keyboard only, ARIA combobox semantics, axe.

async function axe(page: Page, include: string) {
  // @axe-core/playwright bundles older playwright-core typings; the runtime Page is compatible.
  const r = await new AxeBuilder({ page: page as unknown as ConstructorParameters<typeof AxeBuilder>[0]['page'] }).include(include).analyze()
  return r.violations.filter((v) => v.impact === 'serious' || v.impact === 'critical').map((v) => `${v.id}: ${v.nodes.length} × ${v.nodes[0]?.target}`)
}

const palette = (page: Page) => page.getByRole('dialog', { name: 'Command palette' })
const param = (page: Page, k: string) => new URL(page.url()).searchParams.get(k)

test('keyboard-only palette: services, time, trace, views, focus return, axe', async ({ page }) => {
  const base = SERVERS.stress
  await page.goto(`${base}/?view=world&t=300`)
  await expect(page.locator('[data-node]')).toHaveCount(200, { timeout: 30_000 })
  const rail = page.getByTestId('rail-brain')
  await rail.focus()

  // open: dialog, combobox focused, listbox with options
  await page.keyboard.press('Control+k')
  await expect(palette(page)).toBeVisible()
  const box = palette(page).getByRole('combobox')
  await expect(box).toBeFocused()
  await expect(box).toHaveAttribute('aria-expanded', 'true')
  expect(await axe(page, '[data-testid=palette]')).toEqual([])
  await page.screenshot({ path: path.join(shotDir(), 'g4-palette.png') })

  // a fuzzy service query; arrows move the active option
  await page.keyboard.type('svc-15')
  const opts = palette(page).getByRole('option')
  await expect(opts.first()).toContainText('svc-15')
  await page.keyboard.press('ArrowDown')
  const active = await box.getAttribute('aria-activedescendant')
  await expect(page.locator(`[id="${active}"]`)).toHaveAttribute('aria-selected', 'true')
  const chosen = (await page.locator(`[id="${active}"] .palette-label`).innerText()).trim()
  await page.keyboard.press('Enter')
  await expect(palette(page)).toBeHidden()
  // focus returns where it was; the service is selected and brought into
  // view at the detail level (its cluster opens)
  await expect(rail).toBeFocused()
  await expect.poll(() => param(page, 'sel')).toBe(`service:${chosen}`)
  await expect.poll(() => page.locator('.topo-canvas').getAttribute('data-level')).toBe('detail')
  await expect(page.locator(`[data-node="${chosen}"]`)).toHaveAttribute('aria-pressed', 'true')
  await expect(page.locator(`[data-node="${chosen}"]`)).toBeInViewport()

  // a time
  await page.keyboard.press('Control+k')
  await page.keyboard.type('T+02:15')
  await expect(palette(page).getByRole('option').first()).toHaveText(/Go to T\+02:15/)
  await page.keyboard.press('Enter')
  await expect(page.getByTestId('cursor-time')).toContainText('T+02:15')

  // a trace by its id opens the trace in the inspector
  const ep = (await (await page.request.get(`${base}/api/v1/brain/episodes`)).json()).data.episodes[0].episode_id
  const sp = await (await page.request.get(`${base}/api/v1/brain/episodes/${ep}/spans?limit=1&at_s=200`)).json()
  const trace: string = sp.data.spans[0].trace_id
  await page.keyboard.press('Control+k')
  await page.keyboard.type(trace)
  await expect(palette(page).getByRole('option').first()).toContainText(`Open trace ${trace}`)
  await page.keyboard.press('Enter')
  await expect.poll(() => param(page, 'sel')).toBe(`trace:${trace}`)
  await expect(page.getByTestId('inspector').locator('.trace-id')).toHaveText(trace)

  // perspectives; the Brain role is never offered the Evaluator view
  await page.keyboard.press('Control+k')
  await page.keyboard.type('view')
  await expect.poll(() => palette(page).locator('.palette-label').allInnerTexts()).toEqual(expect.arrayContaining(['World view', 'Brain view', 'AI Observability view']))
  await expect(palette(page).getByRole('option').filter({ hasText: 'Evaluator' })).toHaveCount(0)
  await page.keyboard.type(' brain')
  await page.keyboard.press('Enter')
  await expect.poll(() => param(page, 'view')).toBe('brain')

  // Escape closes without acting; no match is announced
  await page.keyboard.press('Control+k')
  await page.keyboard.type('zzzzqq')
  await expect(palette(page).getByText('No match')).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(palette(page)).toBeHidden()
  await expect.poll(() => param(page, 'view')).toBe('brain')
})

test('slash focuses the topology search', async ({ page }) => {
  await page.goto(`${SERVERS.brain}/?view=world&t=300`)
  await expect(page.locator('[data-node]').first()).toBeVisible()
  await page.locator('main').focus()
  await page.keyboard.press('/')
  await expect(page.getByLabel('Find service')).toBeFocused()
})

test('evaluator palette offers the evaluator view and the declared overlay', async ({ page }) => {
  await signIn(page)
  await page.keyboard.press('Control+k')
  await page.keyboard.type('declared')
  await expect(palette(page).getByRole('option').first()).toContainText('Overlay declared world bindings')
  await page.keyboard.press('Enter')
  await expect.poll(() => param(page, 'declared')).toBe('1')
  await page.keyboard.press('Control+k')
  await page.keyboard.type('evaluator view')
  await page.keyboard.press('Enter')
  await expect.poll(() => param(page, 'view')).toBe('evaluator')
  // contrast is judged on the settled view, not halfway through its fade-in
  await page.getByTestId('view-evaluator').evaluate((el) => Promise.all(el.getAnimations().map((a) => a.finished)))
  expect(await axe(page, 'main')).toEqual([])
})
