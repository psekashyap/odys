import { useMemo, useState, type FormEvent } from 'react'
import { createSession, endSession, type Meta, type Schemas } from '../api/client'
import { useEpisodes, useODYS } from '../api/hooks'
import { useProjections } from '../api/projections'
import { useApp } from '../app/context'
import { cadenceLabel, cadenceTitle, CadenceSwitch } from './Cadence'
import { ProvChip, provenanceOf, qualification } from './Provenance'
import { shortSha } from '../lib/format'
import { setMission, useMission, type Perspective } from '../state/mission'
import { IconBrain, IconCatalog, IconEvaluator, IconModel, IconSeal, IconWorld, OdysMark } from './Icons'

export const PERSPECTIVES: { id: Perspective; label: string; key: string; Icon: typeof IconWorld }[] = [
  { id: 'world', label: 'World', key: '1', Icon: IconWorld },
  { id: 'brain', label: 'Brain', key: '2', Icon: IconBrain },
  { id: 'aiobs', label: 'AI Observability', key: '3', Icon: IconModel },
  { id: 'evaluator', label: 'Evaluator', key: '4', Icon: IconEvaluator },
  { id: 'replay', label: 'ODYS Replay', key: '5', Icon: IconSeal },
  { id: 'catalog', label: 'Fault Catalog', key: '6', Icon: IconCatalog },
  { id: 'live', label: 'Live episode', key: '0', Icon: IconBrain },
]

export function Rail() {
  const view = useMission((m) => m.view)
  const liveEp = useMission((m) => m.live)
  const { evaluator } = useApp()
  // live mode (a live episode named by ?live=): only the live episode and the verified replay; the labelled synthetic
  // perspectives belong to `odys demo` / `odys ui synthetic`
  const shownPerspectives = PERSPECTIVES.filter((p) => (liveEp ? p.id === 'live' || p.id === 'replay' : p.id !== 'live'))
  return (
    <nav className="rail" aria-label="Perspectives">
      <div className="rail-mark">
        <OdysMark size={28} />
      </div>
      <ul>
        {shownPerspectives.map(({ id, label, key, Icon }) => (
          <li key={id}>
            <button
              type="button"
              className={`rail-btn rail-${id} ${view === id ? 'on' : ''}`}
              aria-current={view === id ? 'page' : undefined}
              aria-label={`${label} (${key})`}
              onClick={() => setMission({ view: id })}
              data-testid={`rail-${id}`}
            >
              <Icon width={20} height={20} />
              <span className="rail-label">{label}</span>
              {id === 'evaluator' && !evaluator ? <span className="rail-lock" aria-hidden /> : null}
            </button>
          </li>
        ))}
      </ul>
    </nav>
  )
}

// DEMO_AUTHORITY is set only by a build made with VITE_ODYS_DEMO_AUTHORITY=TEST
// for a harness that serves nothing but a TEST-authority sealed export; no
// launcher in this repository sets it (the offline demo launcher that did was
// removed), so the chip only ever labels such a hand-made build. A server cannot
// state the approval authority on the Brain origin (the Brain partition does
// not carry it), so the committed default build never shows this chip.
const DEMO_AUTHORITY = import.meta.env.VITE_ODYS_DEMO_AUTHORITY === 'TEST'

// ContextBar: two rows. The top row says where the data on screen comes from
// (provenance: LIVE / REPLAY / SYNTHETIC, TEST authority, qualification, the
// evidence source label) and who is looking (role). The bottom row holds the
// context of the current perspective: the episode projection and its cadence,
// the Factory episode it was exported from, and the bundle.
export function ContextBar({ onSignOut }: { onSignOut: () => void }) {
  const { meta, scope, episode, episodes, evaluator, caseEpisode, cadence, dualCadence } = useApp()
  // the evidence source's provenance label, when the bundle carries one
  // (odys-export --evidence-label): shown in every perspective
  const replays = useODYS<Schemas['ODYSBrainViewRef'][]>(scope, '/api/v1/brain/odys/replays')
  // the ODYS records the Replay perspective renders: their state, not only the BrainViews they cite, labels the
  // perspective (synthetic records over REPLAY views are a DEMO, never a replay of a real episode)
  const index = useODYS<unknown>(scope, '/api/v1/brain/odys/index')
  const evidence = replays.data && 'data' in replays.data ? replays.data.data.find((v) => v.evidence_label)?.evidence_label : undefined
  const eps = useEpisodes(scope)
  // only the selected projection's summary is needed here
  const selectedIds = useMemo(() => (episode ? [episode] : []), [episode])
  const projections = useProjections(scope, selectedIds)
  const view = useMission((m) => m.view)
  const label = PERSPECTIVES.find((p) => p.id === view)?.label ?? ''
  const factory = episode ? (projections.get(episode)?.factoryEpisode ?? null) : null
  // the provenance of what this perspective renders, from the served state
  const replayState = index.data?.state === 'SYNTHETIC' ? 'SYNTHETIC' : replays.data?.state
  const origin = view === 'catalog' ? null : view === 'replay' ? provenanceOf(replayState) : provenanceOf(eps.data?.state)
  const q = qualification()
  return (
    <header className="contextbar">
      <div className="ctx-row ctx-top">
        <div className="brand">
          <span className="wordmark">ODYS</span>
          <span className="brand-sub">Mission Control</span>
          <span className="crumb">/ {label}</span>
        </div>
        <div className="ctx-chips prov-group" data-testid="provenance-bar">
          {view === 'catalog' ? (
            <span className="ctx-chip" title="A static product data file shipped with this web build: the same on every origin and for every episode">
              STATIC PRODUCT CATALOGUE
            </span>
          ) : null}
          {view === 'live' ? (
            <span className="ctx-chip live-chip" data-testid="live-chip" title="The live episode: Brain-safe live views and the live loop's own records, read while the episode runs; no fault or evaluator truth">
              {evaluator ? 'POST-SEAL · EVALUATOR' : 'LIVE EPISODE · BRAIN-SAFE'}
            </span>
          ) : origin === 'SYNTHETIC' && view !== 'replay' ? (
            <span className="ctx-chip synthetic prov-chip prov-synthetic" data-provenance="SYNTHETIC" data-testid="synthetic-chip" title="DEMO mode: labeled synthetic interaction fixture, not scientific evidence. Nothing here is live, replayed from a real episode or qualified">
              DEMO · SYNTHETIC TEST DATA
            </span>
          ) : origin ? (
            <ProvChip
              kind={origin}
              testId="origin-chip"
              label={origin === 'REPLAY' ? (view === 'replay' ? 'REPLAY · VERIFIED RECORDS' : 'SEALED REPLAY · NOT LIVE') : origin === 'SYNTHETIC' ? 'DEMO · SYNTHETIC TEST DATA' : undefined}
            />
          ) : null}
          {DEMO_AUTHORITY && !meta.synthetic && meta.bundle_kind === 'SEALED_EXPORT' ? <ProvChip kind="TEST" testId="demo-authority-chip" /> : null}
          {q && view !== 'catalog' ? <ProvChip kind={q} testId="qualification-chip" label={q === 'NOT_QUALIFIED' ? 'DATASETS NOT SCIENTIFICALLY QUALIFIED' : undefined} /> : null}
          {evidence ? (
            <span className="ctx-chip evidence" data-testid="evidence-chip" title={`Evidence source (the operator's provenance label): ${evidence}`}>
              {evidence}
            </span>
          ) : null}
        </div>
        <div className="ctx-right">
          <span className={`role-badge ${evaluator ? 'evaluator' : 'brain'}`} data-testid="role-badge">
            {evaluator ? 'EVALUATOR · PRIVILEGED' : 'BRAIN-SAFE'}
          </span>
          {evaluator ? (
            <button
              type="button"
              className="btn ghost small"
              onClick={async () => {
                await endSession()
                onSignOut()
              }}
            >
              Sign out
            </button>
          ) : null}
        </div>
      </div>
      <div className="ctx-row ctx-sub">
        {view === 'live' ? (
          <span className="ctx-note">The live episode: only its own live views and records (no synthetic bundle, no projection)</span>
        ) : view === 'catalog' ? (
          <span className="ctx-note">Release-level product facts: not tied to the loaded episode, identical on the Brain-safe and the evaluator origin.</span>
        ) : view === 'replay' ? (
          <>
            <span className="ctx-chip replay" data-testid="replay-chip" title="Verified ODYS records: each panel states REPLAY, SHADOW or SYNTHETIC">
              ODYS VERIFIED RECORDS
            </span>
            <span className="ctx-chip mono" title={`bundle ${meta.bundle_id}`}>
              start bundle {meta.synthetic ? 'SYNTHETIC' : 'SEALED'} · not used in this view
            </span>
          </>
        ) : (
          <>
            <label className="episode-select">
              <span>Projection</span>
              <select
                value={episode ?? ''}
                onChange={(e) => setMission({ episode: e.target.value, selection: null, cursor: 0, playing: false })}
                aria-label="Episode"
                data-testid="episode-select"
                title="The exported projection of the Factory episode that this bundle lists (one per cadence)"
              >
                {episodes.map((id) => {
                  const ce = evaluator ? caseEpisode(id) : null
                  return (
                    <option key={id} value={id} title={cadenceTitle(cadence(id))}>
                      {dualCadence ? `${cadenceLabel(cadence(id))}  ·  ` : ''}
                      {id}
                      {ce ? `  ·  ${ce.slot} ${ce.arm === 'CONTROLLED_FAULT' ? 'fault' : 'healthy'}` : ''}
                    </option>
                  )
                })}
              </select>
            </label>
            {dualCadence ? <CadenceSwitch /> : null}
            {factory ? (
              <span
                className="ctx-chip mono factory-ep"
                data-testid="factory-episode-chip"
                title={`Factory episode ${factory}: the verified ODYS records and the ODYS Replay perspective name it. This projection's sealed BrainView (sha256 ${projections.get(episode ?? '')?.brainviewSha ?? ''}) is one of its verified REPLAY views.`}
              >
                Factory episode {factory}
              </span>
            ) : null}
            <span className="ctx-chip bundle mono" title={`bundle ${meta.bundle_id}`}>
              bundle {shortSha(meta.bundle_id)}
            </span>
          </>
        )}
      </div>
    </header>
  )
}

export function SignIn({ meta, onSignedIn }: { meta: Meta; onSignedIn: () => void }) {
  const [token, setToken] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError(null)
    try {
      await createSession(token)
      setToken('')
      onSignedIn()
    } catch {
      setError('The session token was refused (invalid, expired or wrong role).')
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="signin" data-perspective="evaluator">
      <form className="signin-card" onSubmit={submit}>
        <OdysMark size={40} />
        <h1>Evaluator service</h1>
        <p>
          This server holds evaluator-privileged scientific truth. Paste a session token minted by the operator with <code>odys-eval-server mint-session</code>.
          It is stored only as an HttpOnly cookie.
        </p>
        <label>
          <span>Session token</span>
          <input type="password" autoComplete="off" spellCheck={false} value={token} onChange={(e) => setToken(e.target.value)} required data-testid="token-input" />
        </label>
        {error ? (
          <div className="failure" role="alert">
            {error}
          </div>
        ) : null}
        <button className="btn primary" type="submit" disabled={busy || token.length < 20} data-testid="signin-submit">
          {busy ? 'Verifying…' : 'Open evaluator session'}
        </button>
        <div className="signin-meta mono dim" data-testid="signin-meta">
          {meta.synthetic ? 'synthetic test bundle' : 'evaluator bundle'} · identity shown after sign-in
        </div>
      </form>
    </div>
  )
}
