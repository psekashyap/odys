// ODYS Replay: the operator demonstration over verified ODYS records only.
// Every panel is backed by a served, server-verified answer and carries the
// data state the server derived: REPLAY (post-seal replay of a sealed
// Factory Brain-safe view), SHADOW (frozen-model output that never drives
// an action) or SYNTHETIC (labelled test data). LIVE is never shown here:
// nothing in this perspective is live. Nothing is computed from evaluator
// truth; the independent evaluation tab exists only on the evaluator
// service, behind its session.
import { useMemo, useState } from 'react'
import type { Envelope, Schemas } from '../api/client'
import { useODYS } from '../api/hooks'
import { useApp } from '../app/context'
import { useProjections } from '../api/projections'
import { cadenceLabel, cadenceTitle } from '../components/Cadence'
import { setMission } from '../state/mission'
import { Loading, Panel, StateChip } from '../components/DataState'
import { DecisionEvaluations, OdysRefusals, OdysReplays, OdysStreams, ScienceRecords, viewCadence } from '../components/Odys'
import ReplayWorld from '../components/ReplayWorld'
import { Governance, Investigation, OutcomeBadge } from '../components/ReplayInvestigation'
import { shortSha, streamKind } from '../lib/format'

const data = <T,>(e: Envelope<T> | undefined): T | undefined => (e && 'data' in e ? e.data : undefined)

type Tab = 'world' | 'investigation' | 'models' | 'governance' | 'evaluation' | 'records'
const TABS: { id: Tab; label: string }[] = [
  { id: 'world', label: 'World and symptoms' },
  { id: 'investigation', label: 'Incidents and investigation' },
  { id: 'models', label: 'Model streams' },
  { id: 'governance', label: 'Governance' },
  { id: 'evaluation', label: 'Independent evaluation' },
  { id: 'records', label: 'Records and provenance' },
]

export default function ReplayView() {
  const { scope, evaluator, meta, episodes: bundleEpisodes, cadence } = useApp()
  const projections = useProjections(scope, bundleEpisodes)
  const replays = useODYS<Schemas['ODYSBrainViewRef'][]>(scope, '/api/v1/brain/odys/replays')
  const decisions = useODYS<Schemas['ODYSDecisionSummary'][]>(scope, '/api/v1/brain/odys/decisions')
  const sequences = useODYS<Schemas['ODYSSequenceSummary'][]>(scope, '/api/v1/brain/odys/sequences')
  const views = useMemo(() => data(replays.data) ?? [], [replays.data])
  const decs = useMemo(() => data(decisions.data) ?? [], [decisions.data])
  const seqs = useMemo(() => data(sequences.data) ?? [], [sequences.data])
  // episodes: every verified REPLAY view, plus any episode a decision names
  const episodes = useMemo(() => {
    // a dual-cadence episode has two views (15 s and BRAIN_5S); the one
    // shown is the one its sequences bind, and both cadences are listed
    const bound = new Set(seqs.map((q) => q.brainview_sha256))
    const m = new Map<string, { view: Schemas['ODYSBrainViewRef'] | null; cadences: string[]; decisions: number; sequences: number; outcomes: string[] }>()
    for (const v of views) {
      const e = m.get(v.episode_id)
      if (!e) m.set(v.episode_id, { view: v, cadences: [viewCadence(v.shape)], decisions: 0, sequences: 0, outcomes: [] })
      else {
        e.cadences.push(viewCadence(v.shape))
        if (bound.has(v.sha256) && !(e.view && bound.has(e.view.sha256))) e.view = v
      }
    }
    for (const d of decs) {
      const e = m.get(d.episode_ref) ?? { view: null, cadences: [], decisions: 0, sequences: 0, outcomes: [] }
      e.decisions++
      e.outcomes.push(d.outcome)
      m.set(d.episode_ref, e)
    }
    for (const s of seqs) {
      const e = m.get(s.episode_ref) ?? { view: null, cadences: [], decisions: 0, sequences: 0, outcomes: [] }
      e.sequences++
      m.set(s.episode_ref, e)
    }
    return [...m.entries()].sort((a, b) => a[0].localeCompare(b[0]))
  }, [views, decs, seqs])
  const [picked, setPicked] = useState<string | null>(null)
  const [tab, setTab] = useState<Tab>('investigation')
  const episode = picked && episodes.some(([id]) => id === picked) ? picked : (episodes.find(([, e]) => e.sequences > 0)?.[0] ?? episodes[0]?.[0] ?? null)
  const cur = episodes.find(([id]) => id === episode)?.[1]
  const epDecisions = decs.filter((d) => d.episode_ref === episode)
  const epSequences = seqs.filter((s) => s.episode_ref === episode)

  return (
    <div className="view view-replay" data-testid="view-replay">
      <div className="view-head">
        <div>
          <h1>ODYS Replay</h1>
          <p className="view-sub">
            Post-seal replay of verified ODYS records: the Brain-safe view of each world, the frozen model streams, the Brain&apos;s time-ordered
            investigation, governance and, on the evaluator service only, the independent evaluation. Every record was schema-, rule- and seal-checked by
            this server before it is shown.
          </p>
        </div>
      </div>

      <OriginLegend server={meta.server_kind} synthetic={Boolean(meta.synthetic) || meta.bundle_kind !== 'SEALED_EXPORT'} />

      <div className="replay-layout">
        <aside className="replay-episodes" aria-label="Replayed episodes" data-testid="replay-episodes">
          <div className="replay-episodes-head">
            <b>Episodes</b> <span className="dim">{episodes.length}</span>
          </div>
          {replays.isLoading || decisions.isLoading ? <Loading /> : null}
          {episodes.length === 0 && !replays.isLoading ? <p className="note">No verified ODYS record or REPLAY view is loaded.</p> : null}
          <ul>
            {episodes.map(([id, e]) => (
              <li key={id}>
                <button type="button" className={`replay-ep ${id === episode ? 'on' : ''}`} onClick={() => setPicked(id)} data-testid="replay-episode" data-episode={id}>
                  <code>{id}</code>
                  <span className="replay-ep-meta">
                    {e.view ? <StateChip state={e.view.data_state} compact /> : <span className="dim">view not loaded</span>}
                    {e.view ? (
                      <span
                        className={`tag ${e.view.display_label === 'REPLAY OF FRESH LIVE EXPERIMENT' ? 'fresh' : e.view.display_label === 'REPLAY (development)' ? '' : 'warn'}`}
                        data-testid="replay-display-label"
                        data-label={e.view.display_label}
                      >
                        {e.view.display_label}
                      </span>
                    ) : null}
                    {e.view?.evidence_label ? (
                      <span className="tag" data-testid="replay-evidence-label" title="the operator's provenance label of the evidence source">
                        {e.view.evidence_label}
                      </span>
                    ) : null}
                    {e.view?.shape === 'RC_5S_EB3F29D7' ? (
                      <span className="tag" data-testid="replay-shape" title="verified under the release-candidate 5 s view shape (RC-1..RC-4)">
                        5 s candidate shape
                      </span>
                    ) : null}
                    {e.cadences.length > 1 ? (
                      <span className="tag" data-testid="replay-cadences" title="this episode has a verified view at each cadence">
                        {e.cadences.join(' + ')}
                      </span>
                    ) : null}
                    <span className="dim">
                      {e.decisions} decision{e.decisions === 1 ? '' : 's'}
                      {e.sequences ? ` · ${e.sequences} sequence${e.sequences === 1 ? '' : 's'}` : ''}
                    </span>
                  </span>
                  {e.outcomes.length ? <span className="replay-ep-outcomes">{[...new Set(e.outcomes)].map((o) => <OutcomeBadge key={o} outcome={o} small />)}</span> : null}
                </button>
              </li>
            ))}
          </ul>
        </aside>

        <div className="replay-main">
          {episode ? (
            <>
              <div className="replay-ep-head" data-testid="replay-episode-head">
                <h2>
                  <code>{episode}</code>
                </h2>
                {cur?.view ? (
                  <span className="dim mono" title={cur.view.sha256}>
                    BrainView {shortSha(cur.view.sha256)} ({viewCadence(cur.view.shape)}) · {cur.view.window.start} → {cur.view.window.end} · listed by{' '}
                    {cur.view.index.kind} ({cur.view.index.file})
                    {cur.view.reduced ? (cur.view.data_state === 'SYNTHETIC' ? ' · reduced synthetic test fixture' : ' · reduced test fixture of a sealed view') : ''}
                    {cur.view.origin === 'DAY9_CUSTODY_5S_FIXTURE'
                      ? ' · HISTORICAL FIXTURE: 5 s custody data from the earlier single-VM lab, projected to the BrainView metric plane; not a Factory episode, says nothing about detection accuracy'
                      : ''}
                    {cur.view.display_label === 'REPLAY OF FRESH LIVE EXPERIMENT'
                      ? ' · REPLAY OF FRESH LIVE EXPERIMENT: a sealed campaign episode replayed after sealing (not live now)'
                      : ''}
                    {cur.view.shape === 'RC_5S_EB3F29D7' ? ' · verified under the release-candidate 5 s view shape (retry-attempt counter, scrape timestamps, call-slot names, metric pre-roll of at most 15 s)' : ''}
                  </span>
                ) : (
                  <span className="dim">no verified REPLAY BrainView is loaded for this episode</span>
                )}
                {(() => {
                  // the bundle's projections of this Factory episode (joined by sealed view sha256)
                  const mine = [...projections.values()].filter((p) => p.factoryEpisode === episode)
                  return mine.length ? (
                    <div className="replay-projections" data-testid="replay-projections">
                      <span className="dim">Factory episode · exported as</span>
                      {mine.map((p) => (
                        <button
                          key={p.projection}
                          type="button"
                          className="ctx-chip mono"
                          title={`${cadenceTitle(cadence(p.projection))}. Projection id ${p.projection} names this episode in the World, Brain and AI Observability perspectives.`}
                          onClick={() => setMission({ view: 'world', episode: p.projection, selection: null })}
                        >
                          {cadenceLabel(cadence(p.projection)) || 'projection'} · {p.projection}
                        </button>
                      ))}
                    </div>
                  ) : null
                })()}
              </div>
              <div className="replay-tabs" role="tablist" aria-label="Replay views">
                {TABS.map((t) => (
                  <button
                    key={t.id}
                    type="button"
                    role="tab"
                    aria-selected={tab === t.id}
                    className={`replay-tab ${tab === t.id ? 'on' : ''}`}
                    onClick={() => setTab(t.id)}
                    data-testid={`replay-tab-${t.id}`}
                  >
                    {t.label}
                    {t.id === 'evaluation' && !evaluator ? <span className="rail-lock" aria-hidden /> : null}
                  </button>
                ))}
              </div>
              <div className="replay-body" role="tabpanel">
                {tab === 'world' ? <ReplayWorld scope={scope} episode={episode} hasView={Boolean(cur?.view)} decisions={epDecisions} /> : null}
                {tab === 'investigation' ? <Investigation scope={scope} decisions={epDecisions} sequences={epSequences} /> : null}
                {tab === 'models' ? <Models scope={scope} episode={episode} viewSha={cur?.view?.sha256 ?? null} /> : null}
                {tab === 'governance' ? <Governance scope={scope} decisions={epDecisions} /> : null}
                {tab === 'evaluation' ? <Evaluation evaluator={evaluator} /> : null}
                {tab === 'records' ? (
                  <>
                    <OdysReplays scope={scope} />
                    <OdysRefusals scope={scope} />
                  </>
                ) : null}
              </div>
            </>
          ) : (
            <>
              <p className="note" data-testid="replay-nothing-verified">
                No episode can be shown: no verified REPLAY view or decision is loaded. Everything the server refused is listed below with its code.
              </p>
              <OdysReplays scope={scope} />
              <OdysRefusals scope={scope} />
            </>
          )}
        </div>
      </div>
    </div>
  )
}

function OriginLegend({ server, synthetic }: { server: string; synthetic: boolean }) {
  return (
    <div className="replay-origin" role="note" data-testid="replay-origin">
      <div>
        <b>Data origin.</b> <StateChip state="REPLAY" /> post-seal replay of sealed Factory Brain-safe views (not live) · <StateChip state="SHADOW" /> frozen-model
        output that never drives an action
        {synthetic ? (
          <>
            {' '}
            · <StateChip state="SYNTHETIC" /> labelled test data
          </>
        ) : null}
        . <b>No view in this perspective is LIVE.</b>
      </div>
      <div className="dim">
        Served by the {server === 'EVALUATOR' ? 'evaluator service (authenticated)' : 'Brain-safe service (no evaluator data exists on this server)'}.
        {synthetic
          ? ' The other perspectives (World, Brain, AI Observability, Evaluator) show the labelled synthetic interaction bundle this server was started with; this perspective does not use it.'
          : ''}
      </div>
    </div>
  )
}

function Models({ scope, episode, viewSha }: { scope: string; episode: string; viewSha: string | null }) {
  const q = useODYS<Schemas['ODYSObservability']>(scope, '/api/v1/brain/odys/observability')
  const o = data(q.data)
  const route = q.data?.route ?? ''
  const rows = (o?.subjects ?? []).map((s, i) => ({ s, i })).filter(({ s }) => s.episode_ref === episode || (viewSha !== null && s.brainview_sha256 === viewSha))
  const feats = (o?.features ?? []).map((f, i) => ({ f, i })).filter(({ f }) => viewSha !== null && f.source_sha256 === viewSha)
  return (
    <>
      <Panel
        title="Model streams for this episode"
        subtitle="Latest verified score per stream and subject: what it is bound to (subject, window, observed through), its score or its honest abstention"
        env={q.data}
        testId="replay-streams"
      >
        {o ? (
          rows.length ? (
            <table className="odys-table" data-testid="replay-stream-table">
              <thead>
                <tr>
                  <th>Stream</th>
                  <th>Subject</th>
                  <th>Binding · window · observed through</th>
                  <th>Status</th>
                  <th>Score · threshold · verdict, or reason</th>
                  <th>Input completeness</th>
                </tr>
              </thead>
              <tbody>
                {rows.map(({ s, i }) => (
                  <tr key={`${s.stream_id}-${s.subject_kind}-${s.subject_id}-${s.brainview_sha256}`} data-status={s.status}>
                    <td>
                      <b>{s.stream_id}</b> <span className="dim">{s.records} rec</span>
                      {streamKind(s.stream_id) ? <div className="dim stream-kind">{streamKind(s.stream_id)}</div> : null}
                    </td>
                    <td>{s.subject_kind === 'UNBOUND' ? <span className="tag warn">UNBOUND{s.subject_id ? ` (${s.subject_id})` : ''}</span> : `${s.subject_kind} ${s.subject_id}`}</td>
                    <td className="mono">
                      {s.bound ? 'bound' : 'no binding (revision 1): never admitted as evidence'}
                      <br />
                      <span data-src={`${route}#/data/subjects/${i}/window_to`}>
                        {s.window_from} → {s.window_to}
                      </span>
                      {s.observed_through ? <span className="dim"> · through {s.observed_through}</span> : null}
                    </td>
                    <td>{s.status}</td>
                    <td className="mono">
                      {s.status === 'SCORED' ? (
                        <span data-src={`${route}#/data/subjects/${i}/score`}>
                          {s.score} · {s.threshold ?? 'no threshold'} · {s.verdict}
                        </span>
                      ) : (
                        <span title={s.detail}>
                          {s.reason}
                          <span className="dim"> {s.detail.slice(0, 120)}</span>
                        </span>
                      )}
                    </td>
                    <td className="mono" data-src={`${route}#/data/subjects/${i}/missing_fraction`}>
                      missing {s.missing_fraction} · cadence {s.cadence_ok ? 'ok' : 'CADENCE_MISMATCH'}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          ) : (
            <p className="note">No verified score record describes this episode.</p>
          )
        ) : (
          <Loading />
        )}
      </Panel>
      {feats.length ? (
        <Panel title="Feature records for this episode" subtitle="Input completeness of each verified odys.model.features.v1 record over this view" env={q.data} testId="replay-features">
          <table className="odys-table">
            <thead>
              <tr>
                <th>Feature record</th>
                <th>Subject</th>
                <th>Window · observed through</th>
                <th>Missing</th>
                <th>Cadence</th>
              </tr>
            </thead>
            <tbody>
              {feats.slice(0, 200).map(({ f, i }) => (
                <tr key={f.content_sha256}>
                  <td>
                    <code>{f.feature_record_id}</code> <StateChip state={f.data_state} compact />
                  </td>
                  <td>{f.subject_kind ? `${f.subject_kind} ${f.subject_id}` : <span className="dim">not stated</span>}</td>
                  <td className="mono">
                    {f.window_from} → {f.window_to}
                    {f.observed_through ? <span className="dim"> · {f.observed_through}</span> : null}
                  </td>
                  <td className="mono" data-src={`${route}#/data/features/${i}/missing_fraction`}>
                    {f.n_missing}/{f.n_features}
                  </td>
                  <td className="mono">
                    {f.cadence_ok ? 'ok' : 'CADENCE_MISMATCH'} · {f.sample_interval_s} s vs {f.required_interval_s} s
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </Panel>
      ) : null}
      <OdysStreams scope={scope} />
    </>
  )
}

function Evaluation({ evaluator }: { evaluator: boolean }) {
  if (!evaluator) {
    return (
      <Panel title="Independent evaluation" subtitle="Evaluator-private" testId="replay-evaluation-locked">
        <p className="note" data-testid="replay-evaluation-lock">
          Independent evaluator results are served only by the evaluator service (its own origin), to an authenticated evaluator. This Brain-safe server
          has no evaluator route, no evaluator records and no session; nothing is requested here.
        </p>
      </Panel>
    )
  }
  return (
    <>
      <DecisionEvaluations enabled />
      <ScienceRecords enabled />
    </>
  )
}

