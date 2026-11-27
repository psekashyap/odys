import { expect, test } from '@playwright/test'
import path from 'node:path'
import { SERVERS, shotDir } from './env'
import { checkProvenance, checkValueFreePanels, cursorText, signIn } from './helpers'

test.describe('Evaluator service', () => {
  test('requires a session; refuses a bad token', async ({ page }) => {
    await page.goto(`${SERVERS.eval}/`)
    await expect(page.getByRole('heading', { name: 'Evaluator service' })).toBeVisible()
    const r = await page.request.get(`${SERVERS.eval}/api/v1/evaluator/catalogue`)
    expect(r.status()).toBe(401)
    await page.getByTestId('token-input').fill('x'.repeat(40))
    await page.getByTestId('signin-submit').click()
    await expect(page.getByRole('alert')).toContainText('refused')
  })

  test('fault overlay, declared world and the experiment lane follow the cursor', async ({ page }) => {
    await signIn(page, '?view=world&t=300')
    const target = page.locator('[data-node].target')
    await expect(target).toHaveCount(1)
    await expect(page.locator('.fault-banner')).toContainText('active at cursor')
    await page.goto(`${SERVERS.eval}/?view=world&t=100`)
    await expect(page.locator('.fault-banner')).toContainText('inactive at cursor')
    await page.getByRole('radio', { name: '+ Declared' }).click()
    await expect(page.locator('.res-node')).not.toHaveCount(0)
    await expect(page.locator('.res-node').first()).toBeVisible()
    expect((await page.locator('.kpi-band').boundingBox())?.height ?? 0, 'KPI band height').toBeGreaterThan(50)
    await page.locator('.stage-marker').nth(2).dispatchEvent('pointerdown')
    await expect(cursorText(page)).toHaveText('T+04:00.0')
    await page.screenshot({ path: path.join(shotDir(), 'g1-eval-world-declared.png') })
  })

  test('evaluator studio shows the genuine sealed catalogue and honest Q01/DQ state', async ({ page }) => {
    await signIn(page, '?view=evaluator&t=300')
    const cat = page.getByTestId('catalogue')
    await expect(cat).toHaveAttribute('data-panel-state', 'REPLAY')
    await expect(cat).toContainText('seal verified')
    await expect(cat).toContainText('96a13f60')
    await expect(cat).toContainText('CANONICAL_ADMITTED = 0')
    await expect(cat.locator('.fam-row', { hasText: 'F03' })).toContainText('Error rate')
    await expect(cat.locator('.fam-row', { hasText: 'F03' })).toContainText('F-ERROR-RATE')
    await expect(cat.locator('.fam-row', { hasText: 'F04' })).toContainText('BLOCKED')
    await expect(page.getByTestId('q01')).toHaveAttribute('data-panel-state', 'UNAVAILABLE')
    await expect(page.getByTestId('q01')).toContainText('REQUIRES_SEALED_EVIDENCE')
    await expect(page.getByTestId('dq')).toHaveAttribute('data-panel-state', 'UNAVAILABLE')
    await expect(page.getByTestId('episode-truth')).toHaveAttribute('data-panel-state', 'SYNTHETIC')
    await expect(page.getByTestId('episode-truth')).toContainText('EXPERIMENT_RESTORATION')
    expect(await checkValueFreePanels(page)).toBeGreaterThanOrEqual(6)
    expect(await checkProvenance(page)).toBeGreaterThan(10)
    await page.screenshot({ path: path.join(shotDir(), 'g1-eval-studio.png'), fullPage: true })
  })

  test('host paths never reach the browser', async ({ page }) => {
    await signIn(page, '?view=evaluator')
    for (const route of ['/api/v1/evaluator/catalogue', '/api/v1/evaluator/provenance']) {
      const body = await (await page.request.get(`${SERVERS.eval}${route}`)).text()
      expect(body).not.toContain('/home/')
    }
    expect(await page.content()).not.toContain('/home/')
  })

  test('sign out returns to the sign-in gate', async ({ page }) => {
    await signIn(page)
    await page.getByRole('button', { name: 'Sign out' }).click()
    await expect(page.getByRole('heading', { name: 'Evaluator service' })).toBeVisible()
    expect((await page.request.get(`${SERVERS.eval}/api/v1/evaluator/cases`)).status()).toBe(401)
  })
})
