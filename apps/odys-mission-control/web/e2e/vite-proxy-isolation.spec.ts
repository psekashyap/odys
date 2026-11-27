import { expect, test, type Request } from '@playwright/test'
import http from 'node:http'
import path from 'node:path'
import { createServer, type ViteDevServer } from 'vite'
import { MODULE, SERVERS } from './env'
import { signIn } from './helpers'

// H-2: the Vite development proxy must never carry a credential to the
// Brain-safe server. It targets the Brain server only, rewrites Host to the
// target (each server answers its own origin only) and strips Cookie and
// Authorization. The real vite.config.ts is used; a test-only instance
// without the stripping hook is the negative control, proving the
// assertions detect a forwarding leak. The Brain server refuses any request
// carrying an evaluator session cookie with 400 credential_not_accepted, so
// its answer shows whether a cookie reached the Brain process.

const WEB = path.join(MODULE, 'web')
const VITE = 'http://127.0.0.1:8757'
const LEAKY = 'http://127.0.0.1:8758'
const CREDENTIALS = { Cookie: 'odys_session=forged-evaluator-session; __Host-odys_session=forged', Authorization: 'Bearer forged' }

let vite: ViteDevServer
let leaky: ViteDevServer

test.beforeAll(async () => {
  process.env.ODYS_API = SERVERS.brain // read by vite.config.ts
  vite = await createServer({ configFile: path.join(WEB, 'vite.config.ts'), root: WEB, logLevel: 'silent', server: { port: 8757, strictPort: true } })
  await vite.listen()
  leaky = await createServer({
    configFile: false,
    root: WEB,
    appType: 'custom',
    logLevel: 'silent',
    optimizeDeps: { noDiscovery: true, include: [] },
    server: { host: '127.0.0.1', port: 8758, strictPort: true, proxy: { '/api': { target: SERVERS.brain, changeOrigin: true } } },
  })
  await leaky.listen()
})

test.afterAll(async () => {
  await vite?.close()
  await leaky?.close()
})

// get sends one GET with explicit headers to base and returns status and body.
function get(base: string, p: string, headers: Record<string, string>): Promise<{ status: number; body: string }> {
  const u = new URL(base)
  return new Promise((resolve, reject) => {
    const req = http.request({ host: u.hostname, port: Number(u.port), path: p, method: 'GET', headers }, (res) => {
      let body = ''
      res.on('data', (c) => (body += c))
      res.on('end', () => resolve({ status: res.statusCode ?? 0, body }))
    })
    req.on('error', reject)
    req.end()
  })
}

test('after evaluator sign-in, the app served through Vite never sends the evaluator session', async ({ page, context }) => {
  const sent: Promise<{ url: string; headers: Record<string, string>; status: number }>[] = []
  context.on('requestfinished', (r: Request) => {
    sent.push(Promise.all([r.allHeaders(), r.response()]).then(([headers, resp]) => ({ url: r.url(), headers, status: resp?.status() ?? 0 })))
  })
  await signIn(page, '?view=world&t=300')
  expect((await context.cookies(SERVERS.eval)).some((c) => c.name === 'odys_session')).toBeTruthy()

  await page.goto(`${VITE}/?view=world&t=300`)
  await expect(page.getByTestId('role-badge')).toHaveText('BRAIN-SAFE')
  await expect(page.locator('[data-node]').first()).toBeVisible()

  const viaVite = (await Promise.all(sent)).filter((r) => r.url.startsWith(VITE))
  const api = viaVite.filter((r) => new URL(r.url).pathname.startsWith('/api/'))
  expect(api.length, 'API requests through the proxy').toBeGreaterThan(3)
  for (const r of viaVite) expect(r.headers['cookie'], `cookie sent to ${r.url}`).toBeUndefined()
  // the Brain server answered every proxied request: no credential refusal, no Host refusal
  for (const r of api) expect([400, 421], `Brain answer for ${r.url}`).not.toContain(r.status)
})

test('credentials sent to the proxy are stripped before the Brain server, whose Host check still passes', async () => {
  for (const p of ['/api/v1/meta', '/api/v1/brain/episodes']) {
    const r = await get(VITE, p, CREDENTIALS)
    expect(r.status, `${p} through the proxy`).toBe(200)
    expect(r.body).not.toContain('credential_not_accepted')
  }
  const meta = JSON.parse((await get(VITE, '/api/v1/meta', CREDENTIALS)).body)
  expect(meta.server_kind).toBe('BRAIN')
  // the proxy's Host rewrite is what lets the request in: sent directly with
  // the proxy's Host, the Brain server refuses it
  const direct = await get(SERVERS.brain, '/api/v1/meta', { Host: new URL(VITE).host })
  expect(direct.status).toBe(421)
})

test('negative control: a proxy without the stripping hook leaks the cookie and the Brain server refuses it', async () => {
  const r = await get(LEAKY, '/api/v1/meta', CREDENTIALS)
  expect(r.status).toBe(400)
  expect(r.body).toContain('credential_not_accepted')
  expect(r.body).not.toContain('forged')
  // the same proxy without credentials is served normally
  expect((await get(LEAKY, '/api/v1/meta', {})).status).toBe(200)
})

// B-4: an Expect: 100-continue request takes another path through http-proxy; the incoming middleware strips the
// credentials before any proxy path. B-3: the Brain server now refuses Authorization too, so an Authorization-only
// leak is observable. The leaky control shows both leaks.
test('credentials are stripped on the Expect: 100-continue path and for Authorization alone', async () => {
  const cases: Record<string, string>[] = [
    { ...CREDENTIALS, Expect: '100-continue', 'Content-Length': '0' },
    { Authorization: 'Bearer forged' },
    { 'Proxy-Authorization': 'Basic forged' },
    { Cookie: 'ODYS_SESSION=forged' },
  ]
  for (const headers of cases) {
    const r = await get(VITE, '/api/v1/meta', headers)
    expect(r.status, JSON.stringify(headers)).toBe(200)
    expect(r.body).not.toContain('credential_not_accepted')
    const leak = await get(LEAKY, '/api/v1/meta', headers)
    expect(leak.status, `leaky control for ${JSON.stringify(headers)}`).toBe(400)
    expect(leak.body).not.toContain('forged')
  }
})

// B-10: no CORS reflection: a request from a foreign origin gets no Access-Control-Allow-Origin header.
test('the dev server reflects no foreign origin (cors off)', async () => {
  const u = new URL(VITE)
  const headers = await new Promise<Record<string, string | string[] | undefined>>((resolve, reject) => {
    const req = http.request({ host: u.hostname, port: Number(u.port), path: '/api/v1/meta', method: 'OPTIONS',
      headers: { Origin: 'http://evil.example', 'Access-Control-Request-Method': 'GET' } }, (res) => { res.resume(); res.on('end', () => resolve(res.headers)) })
    req.on('error', reject)
    req.end()
  })
  expect(headers['access-control-allow-origin']).toBeUndefined()
  const r = await get(VITE, '/api/v1/meta', { Origin: 'http://evil.example' })
  expect(r.status).toBe(200)
})
