import { expect, test, type Request } from '@playwright/test'
import http from 'node:http'
import { EVALUATOR_HOST, SERVERS } from './env'
import { signIn } from './helpers'

// H-2: the evaluator session cookie must never reach a Brain-safe server.
// The two servers have distinct host identities (127.0.0.1 and
// EVALUATOR_HOST), and each answers its own Host only. Every assertion here
// inspects real HTTP: the headers Chromium actually sent, the Brain server's
// own response to them, and raw requests with forged Host headers.

const SESSION_COOKIE = /(^|;\s*)(__Host-)?odys_session=/

// raw sends one GET to base's listener with an arbitrary Host header.
function raw(base: string, path: string, host: string): Promise<{ status: number; body: string }> {
  const u = new URL(base)
  return new Promise((resolve, reject) => {
    const req = http.request({ host: u.hostname, port: Number(u.port), path, method: 'GET', headers: { Host: host } }, (res) => {
      let body = ''
      res.on('data', (c) => (body += c))
      res.on('end', () => resolve({ status: res.statusCode ?? 0, body }))
    })
    req.on('error', reject)
    req.end()
  })
}

test('the evaluator session cookie is never sent to the Brain-safe server', async ({ page, context }) => {
  // every request that completed on the wire, with the headers Chromium
  // actually sent (allHeaders includes the Cookie header)
  const sent: Promise<{ url: string; headers: Record<string, string>; status: number }>[] = []
  context.on('requestfinished', (r: Request) => {
    sent.push(Promise.all([r.allHeaders(), r.response()]).then(([headers, resp]) => ({ url: r.url(), headers, status: resp?.status() ?? 0 })))
  })

  // 1. authenticate to the evaluator: its cookie is host-only on the evaluator host
  await signIn(page, '?view=world&t=300')
  const evalCookies = await context.cookies(SERVERS.eval)
  const session = evalCookies.find((c) => c.name === 'odys_session')
  expect(session, 'evaluator session cookie').toBeTruthy()
  expect(session!.domain).toBe(EVALUATOR_HOST)
  expect((await context.cookies(SERVERS.brain)).filter((c) => /odys_session/.test(c.name))).toEqual([])

  // 2. in the same browser context, visit Brain views, API routes and assets
  for (const q of ['?view=world&t=300', '?view=brain&t=300', '?view=aiobs&t=300']) {
    await page.goto(`${SERVERS.brain}/${q}`)
    await expect(page.locator('[data-testid^="view-"]').first()).toBeVisible()
  }
  const brainResponses: { url: string; status: number; body: string }[] = []
  for (const p of ['/api/v1/meta', '/api/v1/brain/episodes', '/', '/no-such-page']) {
    const r = await page.request.get(`${SERVERS.brain}${p}`)
    brainResponses.push({ url: p, status: r.status(), body: await r.text() })
  }

  // 3. no request Chromium sent to the Brain host carried any cookie
  const toBrain = (await Promise.all(sent)).filter((r) => r.url.startsWith(SERVERS.brain))
  expect(toBrain.length, 'Brain requests observed').toBeGreaterThan(8)
  expect(toBrain.some((r) => new URL(r.url).pathname.startsWith('/assets/')), 'static assets requested').toBeTruthy()
  expect(toBrain.some((r) => new URL(r.url).pathname.startsWith('/api/')), 'API requested').toBeTruthy()
  for (const r of toBrain) {
    expect(r.headers['cookie'] ?? '', `cookie sent to ${r.url}`).not.toMatch(SESSION_COOKIE)
    expect(r.headers['cookie'], `any cookie sent to ${r.url}`).toBeUndefined()
    // and the Brain server never had to refuse one (400 credential_not_accepted)
    expect(r.status, `Brain response for ${r.url}`).not.toBe(400)
  }
  for (const r of brainResponses) {
    expect(r.body, `Brain response for ${r.url}`).not.toContain('credential_not_accepted')
    expect(r.status, `Brain response for ${r.url}`).not.toBe(421)
  }

  // 4. the evaluator's cookie host cannot reach the Brain listener, nor the reverse
  const brainPort = new URL(SERVERS.brain).port
  const evalPort = new URL(SERVERS.eval).port
  // Chromium rejects a refused navigation first and only then commits its
  // own error page (chrome-error://chromewebdata/) in that tab; an action
  // racing that commit (another goto, or close) can hang. So each refused
  // navigation runs in a probe tab and waits for the error page to commit.
  const probe = await context.newPage()
  for (const url of [`http://${EVALUATOR_HOST}:${brainPort}/`, `http://127.0.0.1:${evalPort}/`]) {
    await expect(probe.goto(url)).rejects.toThrow(/ERR_CONNECTION_REFUSED/)
    await probe.waitForURL((u) => u.protocol === 'chrome-error:')
    await probe.goto('about:blank')
  }
  await probe.close()

  // 5. evaluator authentication still works, and sign-out still ends it
  await page.goto(`${SERVERS.eval}/?view=evaluator&t=300`)
  await expect(page.getByTestId('role-badge')).toHaveText(/EVALUATOR/)
  expect((await page.request.get(`${SERVERS.eval}/api/v1/evaluator/cases`)).status()).toBe(200)
  await page.getByRole('button', { name: 'Sign out' }).click()
  await expect(page.getByTestId('token-input')).toBeVisible()
  expect((await page.request.get(`${SERVERS.eval}/api/v1/evaluator/cases`)).status()).toBe(401)
})

test('unexpected Host headers are refused before any content (no alias, no rebinding)', async () => {
  const brainPort = new URL(SERVERS.brain).port
  const evalPort = new URL(SERVERS.eval).port
  const cases: [string, string[]][] = [
    [SERVERS.eval, ['evil.example', `127.0.0.1:${brainPort}`, `localhost:${evalPort}`, `rebind.attacker.test:${evalPort}`, `${EVALUATOR_HOST}:${brainPort}`]],
    [SERVERS.brain, [`${EVALUATOR_HOST}:${evalPort}`, `localhost:${brainPort}`, `rebind.attacker.test:${brainPort}`, 'evil.example']],
  ]
  for (const [base, hosts] of cases) {
    for (const host of hosts) {
      for (const path of ['/', '/api/v1/meta', '/api/v1/brain/episodes', '/assets/']) {
        const r = await raw(base, path, host)
        expect(r.status, `${base} Host ${host} ${path}`).toBe(421)
        expect(r.body).toContain('misdirected_host')
        expect(r.body).not.toContain('<html')
        expect(r.body).not.toContain('bundle')
      }
    }
    // the server's own identity is served
    const own = await raw(base, '/api/v1/meta', new URL(base).host)
    expect(own.status, `${base} own Host`).toBe(200)
  }
})
