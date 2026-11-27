import { chromium, expect, test, type Browser, type BrowserContext, type Page, type Request } from '@playwright/test'
import { execFileSync, spawn, spawnSync, type ChildProcess } from 'node:child_process'
import crypto from 'node:crypto'
import fs from 'node:fs'
import http from 'node:http'
import https from 'node:https'
import net from 'node:net'
import os from 'node:os'
import path from 'node:path'
import { MODULE, stateDir, token } from './env'

// N-5: the signed deployment pins https origins while both servers listen
// over plain HTTP on loopback. The local TLS front (odys-local-tls-proxy)
// terminates TLS on one loopback port for two .test hostnames, each routed
// to one backend with the browser's Host intact. This spec drives real
// Chromium through it: the browser trusts the disposable test authority
// through its own NSS store (certutil), never by ignoring certificate
// errors, so what is observed is real certificate validation, real Host
// routing, a real Secure __Host- cookie, sign-out, and cross-host
// isolation. The backends run in synthetic mode (release mode needs the
// TEST authority of the tagged Go worlds, which cover the same front with
// release-mode servers); the Host policy, Origin check and cookie mode
// exercised here are the ones release mode uses.
//
// Nothing here is a hosted deployment: the front listens on 127.0.0.1 only
// and the names resolve to loopback by a resolver rule (an operator uses
// /etc/hosts). Hosted serving stays BLOCKED (D-7).

const PROXY_PORT = 8759
const BRAIN_HOST = 'brain.odys.test'
const EVAL_HOST = 'eval.odys.test'
const BRAIN = `https://${BRAIN_HOST}:${PROXY_PORT}`
const EVAL = `https://${EVAL_HOST}:${PROXY_PORT}`
const BRAIN_BACKEND = 'http://127.0.0.1:8760'
const EVAL_BACKEND = 'http://127.0.0.2:8761'
const CA_NAME = 'ODYS LOCAL TEST CA - NOT FOR PRODUCTION'

test.describe.configure({ mode: 'serial' })

type Sent = { url: string; method: string; headers: Record<string, string>; status: number }
type Raw = { status: number; body: string; headers: http.IncomingHttpHeaders }

let root = ''
let certs = ''
let caPem: Buffer
let trusted: Browser | undefined
let untrusted: Browser | undefined
let ctx: BrowserContext | undefined
let page: Page
const children: ChildProcess[] = []
const sent: Promise<Sent>[] = []

const bin = (n: string) => path.join(stateDir(), 'bin', n)
const sha256 = (b: Buffer) => crypto.createHash('sha256').update(b).digest('hex')

function stopAll() {
  for (const p of children) {
    try {
      p.kill()
    } catch {
      /* already gone */
    }
  }
}

/** rawTLS sends one request to the front over TLS with the given server name (SNI, also the name the certificate is
 *  checked against) and Host header, trusting the test authority (ca: caPem) unless `ca` is null (system roots only).
 *  The connection goes to the loopback listener directly, as the operator's /etc/hosts entry would send it. */
function rawTLS(o: { servername: string; host?: string; path?: string; method?: string; headers?: Record<string, string>; ca?: Buffer | null; maxVersion?: 'TLSv1.2' | 'TLSv1.3' }): Promise<Raw> {
  return new Promise((resolve, reject) => {
    const headers = { Host: o.host ?? `${o.servername}:${PROXY_PORT}`, ...(o.headers ?? {}) }
    const req = https.request(
      { host: '127.0.0.1', servername: o.servername, port: PROXY_PORT, path: o.path ?? '/api/v1/meta', method: o.method ?? 'GET', headers, ca: o.ca === null ? undefined : [o.ca ?? caPem], maxVersion: o.maxVersion, agent: false },
      (res) => {
        let body = ''
        res.setEncoding('utf8')
        res.on('data', (c) => (body += c))
        res.on('end', () => resolve({ status: res.statusCode ?? 0, body, headers: res.headers }))
      },
    )
    req.on('error', reject)
    req.setTimeout(10_000, () => req.destroy(new Error(`rawTLS ${o.servername}${o.path ?? ''}: no answer within 10 s`))) // bounded (F-11)
    req.end()
  })
}

/** rawPlain sends one plain-HTTP GET to base's listener with an explicit Host header. */
function rawPlain(base: string, p: string, host: string): Promise<Raw> {
  const u = new URL(base)
  return new Promise((resolve, reject) => {
    const req = http.request({ host: u.hostname, port: Number(u.port), path: p, method: 'GET', headers: { Host: host }, agent: false }, (res) => {
      let body = ''
      res.setEncoding('utf8')
      res.on('data', (c) => (body += c))
      res.on('end', () => resolve({ status: res.statusCode ?? 0, body, headers: res.headers }))
    })
    req.on('error', reject)
    req.setTimeout(10_000, () => req.destroy(new Error(`rawPlain ${p}: no answer within 10 s`))) // bounded (F-11)
    req.end()
  })
}

function answers(host: string, port: number): Promise<boolean> {
  return new Promise((resolve) => {
    const s = net.connect({ host, port })
    s.once('connect', () => {
      s.destroy()
      resolve(true)
    })
    s.once('error', () => resolve(false))
    s.setTimeout(500, () => {
      s.destroy()
      resolve(false)
    })
  })
}

async function waitFor(child: ChildProcess, what: string, probe: () => Promise<Raw>, want: string) {
  for (let i = 0; i < 200; i++) {
    if (child.exitCode !== null) throw new Error(`${what} exited with ${child.exitCode} before it was ready`)
    try {
      const r = await probe()
      if (r.status === 200 && r.body.includes(want)) return
    } catch {
      /* not up yet */
    }
    await new Promise((r) => setTimeout(r, 100))
  }
  throw new Error(`${what} did not become ready`)
}

async function launch(home: string): Promise<Browser> {
  // The trust decision belongs to the browser's own certificate store (the NSS database under this HOME): nothing
  // here may bypass certificate validation. The full Chromium build (channel 'chromium') reads that store; the
  // headless shell does not link NSS and cannot. --no-proxy-server keeps the container's proxy environment out of the
  // way; the resolver rule stands in for the operator's /etc/hosts entries.
  const env: Record<string, string> = {}
  for (const [k, v] of Object.entries(process.env)) if (v !== undefined) env[k] = v
  env.HOME = home
  const opts = {
    ...(process.env.ODYS_CHROMIUM ? { executablePath: process.env.ODYS_CHROMIUM } : { channel: 'chromium' as const }),
    env,
    args: [`--host-resolver-rules=MAP ${BRAIN_HOST} 127.0.0.1,MAP ${EVAL_HOST} 127.0.0.1`, '--no-proxy-server'],
  }
  expect(Object.keys(opts)).not.toContain('ignoreHTTPSErrors')
  for (const a of opts.args) expect(a).not.toMatch(/ignore-certificate|allow-insecure|unsafely-treat-insecure/)
  return chromium.launch(opts)
}

async function setUp() {
  // the browser trust step needs NSS's certutil; a missing tool fails the spec (a skip would leave the gate green
  // without the browser evidence)
  if (spawnSync('certutil', ['-H']).error) throw new Error('certutil (libnss3-tools) is required to trust the disposable test authority in Chromium; it is not installed')
  for (const [host, port] of [['127.0.0.1', PROXY_PORT], ['127.0.0.1', 8760], ['127.0.0.2', 8761]] as const) {
    if (await answers(host, port)) throw new Error(`${host}:${port} already answers before setup; a stale or foreign server holds the port`)
  }
  root = fs.mkdtempSync(path.join(os.tmpdir(), 'odys-tls-'))
  certs = path.join(root, 'certs')
  const homeTrusted = path.join(root, 'home-trusted')
  const homeUntrusted = path.join(root, 'home-untrusted')
  fs.mkdirSync(homeTrusted, { mode: 0o700 })
  fs.mkdirSync(homeUntrusted, { mode: 0o700 })

  // 1. the disposable authority and one certificate per hostname (the real binary; the authority key is never written)
  const issued = execFileSync(bin('odys-local-tls-proxy'), ['issue', '--out', certs, '--host', BRAIN_HOST, '--host', EVAL_HOST, '--validity', '2h']).toString()
  expect(issued).toContain('DISPOSABLE LOCAL TEST CA (NOT FOR PRODUCTION')
  expect(issued).toContain('ca-key discarded')
  const fingerprint = /^ca-sha256 ([0-9a-f]{64})$/m.exec(issued)?.[1]
  expect(fingerprint).toBeTruthy()
  caPem = fs.readFileSync(path.join(certs, 'ca.pem'))
  expect(fs.readdirSync(certs).sort()).toEqual([`${BRAIN_HOST}-key.pem`, `${BRAIN_HOST}.pem`, 'ca.pem', `${EVAL_HOST}-key.pem`, `${EVAL_HOST}.pem`])

  // 2. the browser's trust store: a fresh NSS database holding exactly the issued authority
  const nssdb = path.join(homeTrusted, '.pki', 'nssdb')
  fs.mkdirSync(nssdb, { recursive: true, mode: 0o700 })
  execFileSync('certutil', ['-N', '-d', `sql:${nssdb}`, '--empty-password'])
  execFileSync('certutil', ['-A', '-d', `sql:${nssdb}`, '-t', 'C,,', '-n', 'odys-local-test-ca', '-i', path.join(certs, 'ca.pem')])
  const listed = execFileSync('certutil', ['-L', '-d', `sql:${nssdb}`, '-n', 'odys-local-test-ca', '-a']).toString()
  const der = Buffer.from(listed.replace(/-----(BEGIN|END) CERTIFICATE-----/g, '').replace(/\s+/g, ''), 'base64')
  expect(sha256(der), 'the trusted anchor is exactly the issued authority').toBe(fingerprint)

  // 3. the two backends (synthetic mode, https external origins with the front's port, each naming the other as peer) and the front
  const web = path.join(MODULE, 'web', 'dist')
  const bundle = path.join(stateDir(), 'data', 'synthetic-v1')
  const key = path.join(stateDir(), 'eval.key')
  const start = (name: string, cmd: string, args: string[]) => {
    const log = fs.openSync(path.join(root, `${name}.log`), 'wx', 0o600)
    const p = spawn(cmd, args, { stdio: ['ignore', log, log] })
    fs.closeSync(log)
    children.push(p)
    return p
  }
  const brain = start('brain', bin('odys-brain-server'), ['--bundle', bundle, '--web-dir', web, '--addr', '127.0.0.1:8760', '--allow-synthetic', '--external-origin', BRAIN, '--peer-origin', EVAL])
  const evalSrv = start('eval', bin('odys-eval-server'), ['serve', '--bundle', bundle, '--web-dir', web, '--addr', '127.0.0.2:8761', '--allow-synthetic', '--key-file', key, '--external-origin', EVAL, '--peer-origin', BRAIN])
  await waitFor(brain, 'brain backend', () => rawPlain(BRAIN_BACKEND, '/api/v1/meta', `${BRAIN_HOST}:${PROXY_PORT}`), '"server_kind":"BRAIN"')
  await waitFor(evalSrv, 'evaluator backend', () => rawPlain(EVAL_BACKEND, '/api/v1/meta', `${EVAL_HOST}:${PROXY_PORT}`), '"server_kind":"EVALUATOR"')
  const front = start('proxy', bin('odys-local-tls-proxy'), ['serve', '--listen', `127.0.0.1:${PROXY_PORT}`, '--cert-dir', certs, '--route', `${BRAIN_HOST}=${BRAIN_BACKEND}`, '--route', `${EVAL_HOST}=${EVAL_BACKEND}`])
  await waitFor(front, 'front (brain)', () => rawTLS({ servername: BRAIN_HOST }), '"server_kind":"BRAIN"')
  await waitFor(front, 'front (eval)', () => rawTLS({ servername: EVAL_HOST }), '"server_kind":"EVALUATOR"')

  // 4. two browsers: one whose store trusts the authority, one whose store does not
  trusted = await launch(homeTrusted)
  untrusted = await launch(homeUntrusted)
  ctx = await trusted.newContext()
  ctx.on('requestfinished', (r: Request) => {
    sent.push(Promise.all([r.allHeaders(), r.response()]).then(([headers, resp]) => ({ url: r.url(), method: r.method(), headers, status: resp?.status() ?? 0 })))
  })
  page = await ctx.newPage()
}

test.beforeAll(async () => {
  try {
    await setUp()
  } catch (e) {
    stopAll()
    await trusted?.close()
    await untrusted?.close()
    throw e
  }
})

test.afterAll(async () => {
  await ctx?.close()
  await trusted?.close()
  await untrusted?.close()
  stopAll()
  if (root && path.basename(root).startsWith('odys-tls-')) fs.rmSync(root, { recursive: true, force: true })
})

test('certificate validation is live: an untrusted store refuses, the trusting store sees TLS 1.3 from the test authority', async () => {
  const probeCtx = await untrusted!.newContext()
  const probe = await probeCtx.newPage()
  await expect(probe.goto(`${EVAL}/`)).rejects.toThrow(/ERR_CERT_AUTHORITY_INVALID/)
  await probe.waitForURL((u) => u.protocol === 'chrome-error:')
  await probeCtx.close()
  for (const [url, host] of [[EVAL, EVAL_HOST], [BRAIN, BRAIN_HOST]] as const) {
    const r = await page.goto(`${url}/?view=world&t=300`)
    expect(r?.status(), url).toBe(200)
    const sd = await r!.securityDetails()
    expect(sd?.protocol).toBe('TLS 1.3')
    expect(sd?.issuer).toBe(CA_NAME)
    expect(sd?.subjectName).toBe(host)
    expect(await page.evaluate(() => [location.protocol, window.isSecureContext])).toEqual(['https:', true])
  }
})

test('sign-in over https sets exactly one Secure __Host- cookie on the evaluator host', async () => {
  await page.goto(`${EVAL}/?view=evaluator&t=300`)
  await page.getByTestId('token-input').fill(token())
  const [signin] = await Promise.all([
    page.waitForResponse((r) => r.url() === `${EVAL}/api/v1/auth/session` && r.request().method() === 'POST'),
    page.getByTestId('signin-submit').click(),
  ])
  await expect(page.getByTestId('role-badge')).toHaveText(/EVALUATOR/)
  expect((await signin.request().allHeaders())['origin']).toBe(EVAL)
  expect(signin.status()).toBe(204)
  const cookies = (await ctx!.cookies(EVAL)).map((c) => ({ name: c.name, secure: c.secure, httpOnly: c.httpOnly, sameSite: c.sameSite, domain: c.domain, path: c.path }))
  expect(cookies).toEqual([{ name: '__Host-odys_session', secure: true, httpOnly: true, sameSite: 'Strict', domain: EVAL_HOST, path: '/' }])
  expect(await ctx!.cookies(BRAIN)).toEqual([])
  expect(await page.evaluate(() => fetch('/api/v1/evaluator/cases').then((r) => r.status))).toBe(200)
})

test('cross-host isolation in the browser: no cookie ever reaches the Brain host; a Brain-origin page can neither read nor act on the evaluator', async () => {
  const before = sent.length
  for (const q of ['?view=world&t=300', '?view=brain&t=300', '?view=aiobs&t=300']) {
    await page.goto(`${BRAIN}/${q}`)
    await expect(page.locator('[data-testid^="view-"]').first()).toBeVisible()
  }
  const toBrain = (await Promise.all(sent.slice(before))).filter((r) => r.url.startsWith(BRAIN))
  expect(toBrain.length, 'Brain requests observed').toBeGreaterThan(8)
  expect(toBrain.some((r) => new URL(r.url).pathname.startsWith('/assets/')), 'assets requested').toBeTruthy()
  expect(toBrain.some((r) => new URL(r.url).pathname.startsWith('/api/')), 'API requested').toBeTruthy()
  for (const r of toBrain) {
    expect(r.headers['cookie'], `cookie sent to ${r.url}`).toBeUndefined()
    expect([400, 421], `Brain answer for ${r.url}`).not.toContain(r.status)
  }
  expect(await ctx!.cookies(BRAIN)).toEqual([])
  // brain.odys.test and eval.odys.test are different origins of the same site, so SameSite=Strict alone does not keep
  // the evaluator's cookie off a Brain-origin request to the evaluator host. What protects the evaluator is that the
  // cookie is host-only (it never reaches the Brain host, above), that a cross-origin response is not readable (no
  // CORS reflection), and that the auth POSTs require the exact pinned Origin and Sec-Fetch-Site same-origin.
  // Transmission of the cookie and permission to read or act are distinct; both are checked here.
  // Layer 1, in the browser: a page of the Brain origin cannot even attempt the request. The Brain serves its
  // application under `connect-src 'self'`, so Chromium refuses the connection before any request exists (a CSP
  // violation on the console, no request event, a TypeError in the page).
  const issued: string[] = []
  const violations: string[] = []
  const onRequest = (r: Request) => {
    if (r.url().startsWith(EVAL)) issued.push(`${r.method()} ${r.url()}`)
  }
  const onConsole = (m: { text(): string }) => {
    if (/Content Security Policy/.test(m.text())) violations.push(m.text())
  }
  ctx!.on('request', onRequest)
  page.on('console', onConsole)
  const read = await page.evaluate((u) => fetch(`${u}/api/v1/evaluator/cases`, { credentials: 'include' }).then((r) => `readable:${r.status}`, (e: Error) => `unreadable:${e.name}`), EVAL)
  const act = await page.evaluate((u) => fetch(`${u}/api/v1/auth/logout`, { method: 'POST', credentials: 'include' }).then((r) => `readable:${r.status}`, (e: Error) => `unreadable:${e.name}`), EVAL)
  await page.waitForTimeout(300)
  ctx!.off('request', onRequest)
  page.off('console', onConsole)
  expect(read, 'a privileged evaluator response is not readable by a Brain-origin page').toMatch(/^unreadable:/)
  expect(act, 'a Brain-origin sign-out gets no readable answer').toMatch(/^unreadable:/)
  expect(violations.filter((v) => v.includes('/api/v1/evaluator/cases')).length, 'CSP blocked the GET').toBeGreaterThan(0)
  expect(violations.filter((v) => v.includes('/api/v1/auth/logout')).length, 'CSP blocked the POST').toBeGreaterThan(0)
  expect(issued, 'no request left the browser for the evaluator host').toEqual([])
  // Layer 2, at the evaluator: were such requests to arrive (another client, a page not under the Brain's CSP), the
  // server itself decides. Replayed with the headers a Brain-origin page would carry (its Origin, same-site Fetch
  // Metadata, the session cookie), the privileged GET is answered to the cookie (transmission is not what is
  // prevented; reading is, and the Brain-origin page could not read it: no CORS reflection), and the sign-out is
  // refused by the exact Origin check.
  const session = (await ctx!.cookies(EVAL)).find((c) => c.name === '__Host-odys_session')!
  const browserHeaders = { Origin: BRAIN, 'Sec-Fetch-Site': 'same-site', 'Sec-Fetch-Mode': 'cors', Cookie: `__Host-odys_session=${session.value}` }
  const replayedGet = await rawTLS({ servername: EVAL_HOST, path: '/api/v1/evaluator/cases', headers: browserHeaders })
  test.info().annotations.push({ type: 'same-site transmission', description: `Brain-origin GET replayed with the cookie: status ${replayedGet.status}; readable by the Brain-origin page: no` })
  // F-9: the status is asserted (the cookie is honoured: transmission happens), and so are the headers that keep the
  // answer unreadable by any cross-origin document: no CORS grant, Cross-Origin-Resource-Policy same-origin
  expect(replayedGet.status, 'the replayed GET is answered to the cookie (transmission, not reading)').toBe(200)
  expect(replayedGet.headers['access-control-allow-origin'], 'no CORS reflection').toBeUndefined()
  expect(replayedGet.headers['cross-origin-resource-policy'], 'CORP keeps the body from cross-origin readers').toBe('same-origin')
  const replayedLogout = await rawTLS({ servername: EVAL_HOST, path: '/api/v1/auth/logout', method: 'POST', headers: browserHeaders })
  expect(replayedLogout.status, 'a cross-origin sign-out is refused by the exact Origin check').toBe(403)
  expect(replayedLogout.body).toContain('forbidden_origin')
  expect(replayedLogout.headers['access-control-allow-origin'], 'no CORS reflection on the refusal').toBeUndefined()
  expect(replayedLogout.headers['cross-origin-resource-policy']).toBe('same-origin')
  // the session is intact: the Brain-origin page could neither read nor revoke it
  await page.goto(`${EVAL}/?view=evaluator&t=300`)
  await expect(page.getByTestId('role-badge')).toHaveText(/EVALUATOR/)
  expect(await page.evaluate(() => fetch('/api/v1/evaluator/cases').then((r) => r.status))).toBe(200)
})

test('the Secure cookie never travels over plain http, and the plain backend answers its https origin only', async () => {
  const before = sent.length
  const r = await page.goto(`http://${EVAL_HOST}:${PROXY_PORT}/`) // plaintext to the TLS listener
  expect(r?.status()).toBe(400)
  const plain = (await Promise.all(sent.slice(before))).filter((s) => s.url.startsWith(`http://${EVAL_HOST}:${PROXY_PORT}`))
  expect(plain.length).toBeGreaterThan(0)
  for (const s of plain) expect(s.headers['cookie'], `cookie sent over plain http to ${s.url}`).toBeUndefined()
  const direct = await rawPlain(EVAL_BACKEND, '/api/v1/meta', '127.0.0.2:8761')
  expect(direct.status).toBe(421)
  expect(direct.body).toContain('misdirected_host')
})

test('the front routes by the connection name: foreign Host, unknown name, TLS 1.2, untrusted roots and upgrades are refused', async () => {
  const cross = await rawTLS({ servername: EVAL_HOST, host: `${BRAIN_HOST}:${PROXY_PORT}` })
  expect(cross.status).toBe(421)
  expect(cross.body).toContain('odys-local-tls-proxy')
  const addr = await rawTLS({ servername: BRAIN_HOST, host: `127.0.0.1:${PROXY_PORT}` })
  expect(addr.status).toBe(421)
  // the pinned origin carries the port: the name without it, or with 443, is another origin
  for (const host of [EVAL_HOST, `${EVAL_HOST}:443`, `${EVAL_HOST}:8444`]) {
    const r = await rawTLS({ servername: EVAL_HOST, host })
    expect(r.status, `Host ${host}`).toBe(421)
    expect(r.body).toContain('odys-local-tls-proxy')
  }
  await expect(rawTLS({ servername: 'other.odys.test' })).rejects.toThrow()
  await expect(rawTLS({ servername: EVAL_HOST, maxVersion: 'TLSv1.2' })).rejects.toThrow()
  await expect(rawTLS({ servername: EVAL_HOST, ca: null })).rejects.toThrow(/self.signed|unable to verify|certificate/i)
  const up = await rawTLS({ servername: EVAL_HOST, headers: { Connection: 'Upgrade', Upgrade: 'websocket' } })
  expect(up.status).toBe(400)
  expect(up.body).toContain('upgrade_not_supported')
})

test('credential refusals of the Brain server pass through the front unchanged', async () => {
  const forged: Record<string, string>[] = [{ Cookie: '__Host-odys_session=forged' }, { Cookie: 'odys_session=forged' }, { Authorization: 'Bearer forged' }]
  for (const headers of forged) {
    const r = await rawTLS({ servername: BRAIN_HOST, headers })
    expect(r.status, JSON.stringify(headers)).toBe(400)
    expect(r.body).toContain('credential_not_accepted')
    expect(r.body).not.toContain('forged')
  }
  const clean = await rawTLS({ servername: BRAIN_HOST })
  expect(clean.status).toBe(200)
  expect(JSON.parse(clean.body).server_kind).toBe('BRAIN')
  // forwarding headers are stripped by the front (the Go tests show what the backend receives); the Brain never reads them
  const fwd = await rawTLS({ servername: BRAIN_HOST, headers: { 'X-Forwarded-For': '203.0.113.9', Forwarded: 'for=203.0.113.9', 'X-Real-IP': '203.0.113.9', 'X-Forwarded-Host': 'evil.example' } })
  expect(fwd.status).toBe(200)
})

test('each plain backend answers the https origin the front presents and refuses its own address', async () => {
  expect((await rawPlain(BRAIN_BACKEND, '/api/v1/meta', `${BRAIN_HOST}:${PROXY_PORT}`)).status).toBe(200)
  expect((await rawPlain(BRAIN_BACKEND, '/api/v1/meta', '127.0.0.1:8760')).status).toBe(421)
  expect((await rawPlain(EVAL_BACKEND, '/api/v1/meta', `${EVAL_HOST}:${PROXY_PORT}`)).status).toBe(200)
  expect((await rawPlain(EVAL_BACKEND, '/api/v1/meta', `${BRAIN_HOST}:${PROXY_PORT}`)).status).toBe(421)
})

test('sign-out over https ends the session server-side and clears the Secure cookie', async () => {
  await page.goto(`${EVAL}/?view=evaluator&t=300`)
  await expect(page.getByTestId('role-badge')).toHaveText(/EVALUATOR/)
  const [logout] = await Promise.all([
    page.waitForResponse((r) => r.url() === `${EVAL}/api/v1/auth/logout` && r.request().method() === 'POST'),
    page.getByRole('button', { name: 'Sign out' }).click(),
  ])
  await expect(page.getByTestId('token-input')).toBeVisible()
  expect(logout.status()).toBe(204)
  expect((await logout.request().allHeaders())['origin']).toBe(EVAL)
  expect(await page.evaluate(() => fetch('/api/v1/evaluator/cases').then((r) => r.status))).toBe(401)
  expect(await ctx!.cookies(EVAL)).toEqual([])
})
