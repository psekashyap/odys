import { execFileSync } from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

// The state directory is chosen by global-setup (a fresh mkdtemp directory,
// or a validated ODYS_E2E_STATE) and reaches the workers through the
// environment; nothing here guesses a shared path under /tmp (T-3).
export function stateDir(): string {
  const s = process.env.ODYS_E2E_STATE
  if (!s) throw new Error('ODYS_E2E_STATE is not set: global-setup did not run')
  return s
}
export const MODULE = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..', '..')
export const REPO = path.resolve(MODULE, '..', '..')
// The sealed C13 catalogue v0016 and its SHA256SUMS are private evaluator records, not in this repository: a host that
// holds them names their directory in ODYS_C13_CATALOGUE_DIR; without them the evaluator refuses the catalogue.
export const C13_CATALOGUE_DIR = process.env.ODYS_C13_CATALOGUE_DIR || path.join(REPO, 'c13-catalogue-not-provided')
// Evaluator servers live on their own loopback address (H-2): a browser
// sends a host-only cookie to every port of its host, so the evaluator
// session cookie must never share a host with a Brain-safe server.
export const EVALUATOR_HOST = '127.0.0.2'
export const SERVERS = {
  brain: 'http://127.0.0.1:8750',
  eval: `http://${EVALUATOR_HOST}:8751`,
  canary: 'http://127.0.0.1:8752',
  large: 'http://127.0.0.1:8753',
  // G2 pipeline: labelled synthetic evidence -> odys-export -> served bundle
  pipeline: `http://${EVALUATOR_HOST}:8754`,
  pipelineCanary: 'http://127.0.0.1:8755',
  // G4: streamed 200-service stress fixture (~100k logs, ~50k spans per episode)
  stress: 'http://127.0.0.1:8756',
  // ODYS Replay: verified SYNTHETIC revision-2 records (sequence, bound scores, governance) over the reduced P6 REPLAY
  // views; the evaluator one also serves canary-carrying SYNTHETIC evaluations (internal/odysrec/testdata)
  replayBrain: 'http://127.0.0.1:8764',
  replayEval: `http://${EVALUATOR_HOST}:8765`,
  // Phase H: a LABELLED SYNTHETIC FACTORY_V2_EPISODE bundle (testsrc/gen factory -> odys-export --factory-episode), its ODYS
  // records bound into the Brain partition, planted evaluator canaries; unreleased (a SEALED_EXPORT needs root)
  factoryBrain: 'http://127.0.0.1:8766',
  factoryEval: `http://${EVALUATOR_HOST}:8767`,
  // Governed live operations: the odys.live-operation.v1 TEST FIXTURE (internal/odysrec/testdata/liveops-test-fixture,
  // made by governance.py operations over test doubles: nothing executed) served LIVE_NOT_VERIFIED, read-only
  opsBrain: 'http://127.0.0.1:8768',
} as const

// The ODYS test records the replay servers load (internal/odysrec/testdata).
export const ODYS_TESTDATA = path.join(MODULE, 'internal', 'odysrec', 'testdata')
export const P6_INDEX = path.join(REPO, 'factory', 'tests', 'fixtures', 'brainview_episodes', 'PROVENANCE.json')

// A fresh evaluator session per sign-in: signing out revokes a session
// server-side, so a token is never reused across sign-ins.
export const token = () =>
  execFileSync(path.join(stateDir(), 'bin', 'odys-eval-server'), ['mint-session', '--key-file', path.join(stateDir(), 'eval.key'), '--ttl', '1h'])
    .toString()
    .trim()
export const canaryTokens = (): { instance: string[]; vocabulary: string[] } => JSON.parse(fs.readFileSync(path.join(stateDir(), 'canary-tokens.json'), 'utf8'))
export const shotDir = () => {
  const out = process.env.ODYS_E2E_OUT
  if (!out) throw new Error('ODYS_E2E_OUT is not set: playwright.config.ts did not run')
  const d = path.join(out, 'screenshots')
  fs.mkdirSync(d, { recursive: true })
  return d
}
export const factoryCanaryTokens = (): { instance: string[]; short: string[] } =>
  JSON.parse(fs.readFileSync(path.join(stateDir(), 'factory-canary-tokens.json'), 'utf8'))
