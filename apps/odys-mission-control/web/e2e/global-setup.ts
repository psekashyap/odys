import { execFileSync, spawn, type ChildProcess } from 'node:child_process'
import crypto from 'node:crypto'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { C13_CATALOGUE_DIR, MODULE, ODYS_TESTDATA, P6_INDEX, REPO, SERVERS } from './env'

// T-3: the state directory is private to this run. Without ODYS_E2E_STATE a
// fresh mkdtemp directory is used (and exported, so the test workers see the
// same one); an override must be absolute, resolve outside the repository,
// and be absent or an empty directory owned by this uid. Nothing that was
// not created by this run is ever removed.
function prepareState(): string {
  const want = process.env.ODYS_E2E_STATE
  if (!want) {
    const d = fs.mkdtempSync(path.join(os.tmpdir(), 'odys-e2e-'))
    process.env.ODYS_E2E_STATE = d
    return d
  }
  if (!path.isAbsolute(want)) throw new Error('ODYS_E2E_STATE must be an absolute path')
  const parent = fs.realpathSync(path.dirname(want))
  const repo = fs.realpathSync(REPO) // both sides physical (review F4)
  if ((parent + path.sep).startsWith(repo + path.sep) || parent === repo) throw new Error('ODYS_E2E_STATE must be outside the repository')
  if (fs.existsSync(want)) {
    const st = fs.lstatSync(want)
    if (!st.isDirectory()) throw new Error(`ODYS_E2E_STATE ${want} is not a directory (or is a symlink)`)
    if (st.uid !== os.userInfo().uid) throw new Error(`ODYS_E2E_STATE ${want} is owned by uid ${st.uid}`)
    if (fs.readdirSync(want).length) throw new Error(`ODYS_E2E_STATE ${want} is not empty; a stale state is never removed`)
  } else {
    fs.mkdirSync(want, { mode: 0o700 })
  }
  return want
}

const sha256 = (p: string) => crypto.createHash('sha256').update(fs.readFileSync(p)).digest('hex')

// answering reports whether something already answers on url (T-5, review
// F3): the fixtures are deterministic, so a bundle id alone cannot tell this
// run's server from a stale or hostile one on the same port. Readiness
// therefore means: nothing answered before we started our server, our child
// is still alive (a bind on an occupied port makes it exit), and the server
// names the bundle this run generated.
async function answering(url: string): Promise<boolean> {
  try {
    await fetch(`${url}/api/v1/meta`)
    return true
  } catch {
    return false
  }
}

async function waitFor(url: string, child: ChildProcess, bundleId: string, cookie?: string) {
  for (let i = 0; i < 100; i++) {
    if (child.exitCode !== null) throw new Error(`server ${url} exited with ${child.exitCode} before it was ready (port taken?)`)
    try {
      const r = await fetch(`${url}/api/v1/meta`, cookie ? { headers: { Cookie: `odys_session=${cookie}` } } : undefined)
      if (r.ok) {
        const m = (await r.json()) as { bundle_id?: string }
        if (m.bundle_id === bundleId) return
        throw new Error(`server ${url} serves bundle ${m.bundle_id ?? '?'}, expected ${bundleId}`)
      }
    } catch (e) {
      if (e instanceof Error && e.message.startsWith('server ')) throw e
      /* not up yet */
    }
    await new Promise((r) => setTimeout(r, 150))
  }
  throw new Error(`server ${url} did not start`)
}

export default async function globalSetup() {
  // the servers are retained as process handles: the teardown kills exactly
  // these children, never a pid read from a file (T-3); on any failure
  // below they are killed before the error propagates (review F3)
  const children: ChildProcess[] = []
  const stop = () => {
    for (const p of children) {
      try {
        p.kill()
      } catch {
        /* already gone */
      }
    }
  }
  try {
    await setUp(children)
  } catch (e) {
    stop()
    throw e
  }

  return async () => stop()
}

async function setUp(children: ChildProcess[]) {
  const STATE = prepareState()
  // nothing may answer on our ports before we start (a stale or hostile
  // server would otherwise pass as ready)
  for (const u of Object.values(SERVERS)) if (await answering(u)) throw new Error(`${u} already answers before setup; a stale or foreign server holds the port`)
  fs.mkdirSync(path.join(STATE, 'bin'), { recursive: true })
  const go = (...args: string[]) => execFileSync('go', args, { cwd: MODULE, stdio: ['ignore', 'pipe', 'inherit'] }).toString()
  go('build', '-trimpath', '-o', path.join(STATE, 'bin') + '/', './cmd/odys-brain-server', './cmd/odys-eval-server', './cmd/odys-export', './cmd/odys-local-tls-proxy')
  go('run', './testsrc/gen', path.join(STATE, 'data'))
  go('run', './testsrc/gen', 'large', path.join(STATE, 'data'))
  go('run', './testsrc/gen', 'stress', path.join(STATE, 'data'))
  fs.writeFileSync(path.join(STATE, 'canary-tokens.json'), go('run', './testsrc/gen', 'tokens'), { flag: 'wx' })
  const bin = (n: string) => path.join(STATE, 'bin', n)
  // G2 pipeline: labelled synthetic evidence trees exported by the real exporter
  for (const [name, variant] of [['pipeline-v1', 'default'], ['pipeline-canary-v1', 'canary']]) {
    const evd = path.join(STATE, 'evidence', name)
    go('run', './testsrc/gen', 'evidence', evd, ...(variant === 'canary' ? ['canary'] : []))
    execFileSync(bin('odys-export'), ['--evidence-root', evd, '--case', path.join(evd, 'case'), '--case-result', path.join(evd, 'records', 'CASE-RESULT.json'),
      '--out', path.join(STATE, 'data', name), '--allow-synthetic', '--classification', path.join(MODULE, 'CLASSIFICATION.json')], { cwd: MODULE, stdio: ['ignore', 'pipe', 'inherit'] })
  }
  // Phase H: a labelled synthetic Factory V2 episode exported as FACTORY_V2_EPISODE
  const fsrc = JSON.parse(go('run', './testsrc/gen', 'factory', path.join(STATE, 'evidence', 'factory-v1'))) as {
    Root: string; Factory: string; ODYS: string; Pack: string; EpisodeID: string
  }
  fs.writeFileSync(path.join(STATE, 'factory-canary-tokens.json'), go('run', './testsrc/gen', 'factory-tokens'), { flag: 'wx' })
  execFileSync(bin('odys-export'), ['--evidence-root', fsrc.Root, '--factory-episode', fsrc.Factory, '--odys-dir', fsrc.ODYS, '--evidence-pack', fsrc.Pack,
    '--episode', fsrc.EpisodeID, '--out', path.join(STATE, 'data', 'factory-v1'), '--allow-synthetic', '--classification', path.join(MODULE, 'CLASSIFICATION.json')],
  { cwd: MODULE, stdio: ['ignore', 'pipe', 'inherit'] })
  const web = path.join(MODULE, 'web', 'dist')
  if (!fs.existsSync(path.join(web, 'index.html'))) throw new Error('web/dist missing: run `npm run build` first')
  execFileSync(bin('odys-eval-server'), ['new-key', '--key-file', path.join(STATE, 'eval.key')])
  const data = (n: string) => path.join(STATE, 'data', n)
  const started: Record<string, ChildProcess> = {}
  const start = (name: string, cmd: string, args: string[]) => {
    const log = fs.openSync(path.join(STATE, `${name}.log`), 'wx', 0o600)
    const p = spawn(cmd, args, { stdio: ['ignore', log, log], detached: false })
    fs.closeSync(log)
    children.push(p)
    started[name] = p
  }
  const addr = (u: string) => u.replace('http://', '')
  start('brain', bin('odys-brain-server'), ['--bundle', data('synthetic-v1'), '--web-dir', web, '--addr', addr(SERVERS.brain), '--allow-synthetic'])
  start('canary', bin('odys-brain-server'), ['--bundle', data('canary-v1'), '--web-dir', web, '--addr', addr(SERVERS.canary), '--allow-synthetic'])
  start('large', bin('odys-brain-server'), ['--bundle', data('large-v1'), '--web-dir', web, '--addr', addr(SERVERS.large), '--allow-synthetic'])
  start('stress', bin('odys-brain-server'), ['--bundle', data('stress-v1'), '--web-dir', web, '--addr', addr(SERVERS.stress), '--allow-synthetic'])
  start('eval', bin('odys-eval-server'), [
    'serve', '--bundle', data('synthetic-v1'), '--web-dir', web, '--addr', addr(SERVERS.eval), '--allow-synthetic',
    '--key-file', path.join(STATE, 'eval.key'),
    '--catalogue', path.join(C13_CATALOGUE_DIR, 'CATALOGUE-v0016.json'),
    '--catalogue-sums', path.join(C13_CATALOGUE_DIR, 'SHA256SUMS'),
    '--catalogue-repo-path', 'c13-sealing/CATALOGUE-v0016.json',
  ])
  start('pipeline', bin('odys-eval-server'), [
    'serve', '--bundle', data('pipeline-v1'), '--web-dir', web, '--addr', addr(SERVERS.pipeline), '--allow-synthetic',
    '--key-file', path.join(STATE, 'eval.key'),
  ])
  const odys = [
    '--odys-records', path.join(ODYS_TESTDATA, 'records', 'synthetic-incident'),
    '--governance', path.join(ODYS_TESTDATA, 'governance', 'synthetic-incident'),
    '--replay-index', P6_INDEX,
  ]
  start('replay-brain', bin('odys-brain-server'), ['--bundle', data('synthetic-v1'), '--web-dir', web, '--addr', addr(SERVERS.replayBrain), '--allow-synthetic',
    '--peer-origin', SERVERS.replayEval, ...odys])
  start('replay-eval', bin('odys-eval-server'), ['serve', '--bundle', data('synthetic-v1'), '--web-dir', web, '--addr', addr(SERVERS.replayEval), '--allow-synthetic',
    '--key-file', path.join(STATE, 'eval.key'), '--peer-origin', SERVERS.replayBrain, ...odys,
    '--eval-records', path.join(ODYS_TESTDATA, 'evaluations', 'synthetic-incident')])
  start('factory-brain', bin('odys-brain-server'), ['--bundle', data('factory-v1'), '--web-dir', web, '--addr', addr(SERVERS.factoryBrain), '--allow-synthetic',
    '--peer-origin', SERVERS.factoryEval])
  start('factory-eval', bin('odys-eval-server'), ['serve', '--bundle', data('factory-v1'), '--web-dir', web, '--addr', addr(SERVERS.factoryEval), '--allow-synthetic',
    '--key-file', path.join(STATE, 'eval.key'), '--peer-origin', SERVERS.factoryBrain])
  start('ops-brain', bin('odys-brain-server'), ['--bundle', data('synthetic-v1'), '--web-dir', web, '--addr', addr(SERVERS.opsBrain), '--allow-synthetic',
    '--live-operations', path.join(ODYS_TESTDATA, 'liveops-test-fixture'),
    // the live remediation loop's records of a campaign (TEST FIXTURE), without a connector journal: an executed
    // decision is labelled LIVE_NOT_VERIFIED
    '--live-observations', path.join(ODYS_TESTDATA, 'liveloop-test-fixture', 'live')])
  start('pipeline-canary', bin('odys-brain-server'), ['--bundle', data('pipeline-canary-v1'), '--web-dir', web, '--addr', addr(SERVERS.pipelineCanary), '--allow-synthetic'])
  const bundleOf: Record<keyof typeof SERVERS, string> = {
    brain: 'synthetic-v1', eval: 'synthetic-v1', canary: 'canary-v1', large: 'large-v1', pipeline: 'pipeline-v1',
    pipelineCanary: 'pipeline-canary-v1', stress: 'stress-v1', replayBrain: 'synthetic-v1', replayEval: 'synthetic-v1',
    factoryBrain: 'factory-v1', factoryEval: 'factory-v1', opsBrain: 'synthetic-v1',
  }
  const evaluators: (keyof typeof SERVERS)[] = ['eval', 'pipeline', 'replayEval', 'factoryEval']
  const childOf: Record<keyof typeof SERVERS, string> = {
    brain: 'brain', eval: 'eval', canary: 'canary', large: 'large', pipeline: 'pipeline', pipelineCanary: 'pipeline-canary', stress: 'stress',
    replayBrain: 'replay-brain', replayEval: 'replay-eval', factoryBrain: 'factory-brain', factoryEval: 'factory-eval', opsBrain: 'ops-brain',
  }
  // an evaluator server revokes every session issued before it started: the
  // readiness token is minted only once each evaluator answers at all (the
  // replay evaluator verifies its ODYS records first and starts later)
  for (const k of evaluators) {
    for (let i = 0; ; i++) {
      if (started[childOf[k]]!.exitCode !== null) throw new Error(`server ${SERVERS[k]} exited before it was ready`)
      if (await answering(SERVERS[k])) break
      if (i > 200) throw new Error(`server ${SERVERS[k]} did not start`)
      await new Promise((r) => setTimeout(r, 150))
    }
  }
  const tok = execFileSync(bin('odys-eval-server'), ['mint-session', '--key-file', path.join(STATE, 'eval.key'), '--ttl', '1h']).toString().trim()
  fs.writeFileSync(path.join(STATE, 'token'), tok, { mode: 0o600, flag: 'wx' })
  await Promise.all((Object.keys(SERVERS) as (keyof typeof SERVERS)[]).map((k) =>
    waitFor(SERVERS[k], started[childOf[k]], sha256(path.join(data(bundleOf[k]), 'BUNDLE.json')), evaluators.includes(k) ? tok : undefined)))
}
