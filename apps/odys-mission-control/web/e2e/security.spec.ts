import { expect, test } from '@playwright/test'
import { SERVERS, token } from './env'
import { signIn } from './helpers'

// G3 session and request hardening, exercised through real Chromium
// against the running evaluator server (labelled synthetic bundle).

test.describe('evaluator session hardening', () => {
  test('sign-in page discloses no bundle identity before authentication', async ({ page }) => {
    const meta = await (await page.request.get(`${SERVERS.eval}/api/v1/meta`)).json()
    expect(meta.authenticated).toBe(false)
    expect(meta.bundle_id).toBeUndefined()
    expect(meta.bundle_kind).toBeUndefined()
    expect(meta.synthetic).toBe(true)
    await page.goto(`${SERVERS.eval}/`)
    await expect(page.getByTestId('signin-meta')).toContainText('identity shown after sign-in')
  })

  test('sign-out revokes the session server-side, not only in this browser', async ({ page, context }) => {
    await signIn(page)
    const cookie = (await context.cookies(SERVERS.eval)).find((c) => c.name === 'odys_session')
    expect(cookie?.httpOnly).toBe(true)
    expect(cookie?.sameSite).toBe('Strict')
    await page.getByRole('button', { name: 'Sign out' }).click()
    await expect(page.getByRole('heading', { name: 'Evaluator service' })).toBeVisible()
    // replay the copied cookie from a different client
    const replay = await page.request.get(`${SERVERS.eval}/api/v1/evaluator/cases`, { headers: { Cookie: `odys_session=${cookie?.value}` } })
    expect(replay.status()).toBe(401)
  })

  test('auth POSTs refuse a missing or foreign Origin and non-JSON bodies', async ({ request }) => {
    const data = JSON.stringify({ token: token() })
    const noOrigin = await request.post(`${SERVERS.eval}/api/v1/auth/session`, { headers: { 'Content-Type': 'application/json' }, data })
    expect(noOrigin.status()).toBe(403)
    const foreign = await request.post(`${SERVERS.eval}/api/v1/auth/session`, {
      headers: { 'Content-Type': 'application/json', Origin: 'http://evil.test' },
      data,
    })
    expect(foreign.status()).toBe(403)
    const form = await request.post(`${SERVERS.eval}/api/v1/auth/session`, {
      headers: { 'Content-Type': 'application/x-www-form-urlencoded', Origin: SERVERS.eval },
      data,
    })
    expect(form.status()).toBe(415)
    const ok = await request.post(`${SERVERS.eval}/api/v1/auth/session`, { headers: { 'Content-Type': 'application/json', Origin: SERVERS.eval }, data })
    expect(ok.status()).toBe(204)
  })

  test('the UI still works end to end after sign-in', async ({ page }) => {
    await signIn(page, '?view=evaluator')
    await expect(page.getByTestId('view-evaluator')).toBeVisible()
    await expect(page.getByTestId('role-badge')).toHaveText(/EVALUATOR/)
  })
})
