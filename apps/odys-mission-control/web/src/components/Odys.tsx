// Verified ODYS contract records (odys.decision.v2, odys.investigation.trace.v1,
// odys.model.score.v1, odys.model.features.v1) and the sealed Factory
// BrainViews they cite. Every value shown is a served value (data-src names
// its route and JSON pointer); every panel carries the data state the server
// derived (REPLAY, SHADOW or SYNTHETIC). Nothing here is computed from truth.
import { useMemo, useState } from 'react'
import type { Envelope, Schemas } from '../api/client'
import { LIVE_OPS_ROUTE, LIVE_ROUTE, STATE_LIVE } from '../api/client'
import { useLiveRecords, useODYS } from '../api/hooks'
import { Loading, Panel, StateChip } from './DataState'
import { shortSha, streamKind } from '../lib/format'
import { scenarioAlias, scenarioName } from '../lib/scenarios'
import { ProvChip } from './Provenance'
import { DecisionExplanation } from './DecisionExplanation'
import { awaitingApproval, collapseHeld, heldText, heldWaitS, plainRefusal } from '../lib/liveWording'
import { OdysIncidentReport } from './IncidentReport'

type View = Schemas['ODYSDecisionView']

// The decision record is served exactly as sealed; these are the fields
// the Brain view reads from it (odys.decision.v2 / odys.investigation.trace.v1).
interface DecisionRecord {
  incident: { incident_id: string; episode_ref: string; opened_at: string; trigger_evidence_ids: string[] }
  hypotheses: {
    hypothesis_id: string
    mechanism: string
    statement: string
    status: string
    prior: number
    posterior: number
    suspected_component?: string
    supporting_evidence_ids: string[]
    contradicting_evidence_ids: string[]
  }[]
  candidate_actions: { action_id: string; kind: string; target: string; status: string; rejection_reason: string | null; reversible: boolean }[]
  outcome: { kind: string; selected_action_id: string | null; refusal_reason: string | null }
  confidence: { value: number; evidence_grade: string }
  policy: { policy_id: string; result: string; reasons: string[] }
  explanation: { summary: string; claims: { claim: string; evidence_ids: string[] }[] }
  mode: string
  decided_at: string
}

interface TraceRecord {
  budget: { max_rounds: number; max_queries: number; max_wall_s: number; read_only: boolean }
  termination: string
  rounds: {
    round: number
    started_at: string
    queries: { query_id: string; kind: string; target: string; read_only: boolean; result_summary: string; evidence_ids: string[] }[]
    hypothesis_updates: { hypothesis_id: string; prior: number; posterior: number; reason: string }[]
  }[]
}

const data = <T,>(e: Envelope<T> | undefined): T | undefined => (e && 'data' in e ? e.data : undefined)
const num = (v: number) => (Number.isInteger(v) ? String(v) : v.toFixed(3))

export function OdysDecisions({ scope }: { scope: string }) {
  const list = useODYS<Schemas['ODYSDecisionSummary'][]>(scope, '/api/v1/brain/odys/decisions')
  const [picked, setPicked] = useState<string | null>(null)
  const rows = data(list.data)
  const id = picked ?? rows?.[0]?.decision_id ?? null
  return (
    <>
      <Panel title="Brain decisions" subtitle="Verified odys.decision.v2 records (schema, contract rules and seal re-checked by the server)" env={list.data} testId="odys-decisions">
        {rows ? (
          rows.length === 0 ? (
            <p className="note">No verified decision is loaded.</p>
          ) : (
            <table className="odys-table">
              <thead>
                <tr>
                  <th>Decision</th>
                  <th>State</th>
                  <th>Outcome</th>
                  <th>Confidence</th>
                  <th>Policy</th>
                  <th>Trace</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((d, i) => (
                  <tr key={d.decision_id} className={d.decision_id === id ? 'selected' : ''}>
                    <td>
                      <button type="button" className="link" onClick={() => setPicked(d.decision_id)} data-testid="odys-decision-pick">
                        {d.decision_id}
                      </button>
                    </td>
                    <td>
                      <StateChip state={d.data_state} />
                    </td>
                    <td data-src={`${list.data?.route}#/data/${i}/outcome`}>
                      {d.outcome}
                      {d.selected_action ? <span className="dim"> · {d.selected_action}</span> : null}
                    </td>
                    <td className="mono" data-src={`${list.data?.route}#/data/${i}/confidence`}>
                      {num(d.confidence)} <span className="dim">{d.evidence_grade}</span>
                    </td>
                    <td>{d.policy_result}</td>
                    <td>{d.trace_binding}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )
        ) : (
          <Loading />
        )}
      </Panel>
      {id ? <OdysDecision scope={scope} id={id} /> : null}
    </>
  )
}

// compact: the ODYS Replay investigation shows the hypotheses and actions in
// their own ranked panels, so this card leaves them out
export function OdysDecision({ scope, id, compact = false }: { scope: string; id: string; compact?: boolean }) {
  const q = useODYS<View>(scope, `/api/v1/brain/odys/decisions/${encodeURIComponent(id)}`)
  const v = data(q.data)
  const route = q.data?.route ?? ''
  const rec = v?.record as unknown as DecisionRecord | undefined
  const trace = v?.trace.record as unknown as TraceRecord | null | undefined
  const ev = new Map((v?.evidence ?? []).map((e, i) => [e.evidence_id, { e, i }]))
  return (
    <Panel
      title={`Decision ${id}`}
      subtitle="Incident, competing hypotheses, bounded read-only investigation, evidence links, actions and outcome"
      env={q.data}
      testId="odys-decision"
    >
      {v && rec ? (
        <div className="odys-decision">
          <div className="odys-kv">
            <span>Incident</span>
            <code>{rec.incident.incident_id}</code>
            <span>Episode</span>
            <code>{rec.incident.episode_ref}</code>
            <span>Opened · decided</span>
            <span className="mono">
              {rec.incident.opened_at} · {rec.decided_at}
            </span>
            <span>Mode</span>
            <b>{rec.mode}</b>
            <span>Seal</span>
            <code title={v.summary.content_sha256}>{shortSha(v.summary.content_sha256)}</code>
          </div>

          <h4>Outcome</h4>
          <div className={`odys-outcome outcome-${rec.outcome.kind.toLowerCase()}`} data-testid="odys-outcome">
            <b>{rec.outcome.kind}</b>
            {rec.outcome.refusal_reason ? <span> · {rec.outcome.refusal_reason}</span> : null}
            <span className="mono" data-src={`${route}#/data/record/confidence/value`}>
              {' '}
              · confidence {num(rec.confidence.value)} ({rec.confidence.evidence_grade})
            </span>
            <span>
              {' '}
              · policy {rec.policy.result}
              {rec.policy.reasons.length ? `: ${rec.policy.reasons.join('; ')}` : ''}
            </span>
          </div>
          <p className="note">{rec.explanation.summary}</p>

          <h4>Incident report</h4>
          <OdysIncidentReport scope={scope} id={id} />

          {compact ? null : (
            <>
          <h4>Explanation</h4>
          <DecisionExplanation explanation={v.explanation} route={route} />

          <h4>Hypotheses</h4>
          <table className="odys-table" data-testid="odys-hypotheses">
            <thead>
              <tr>
                <th>Hypothesis</th>
                <th>Mechanism</th>
                <th>Status</th>
                <th>Prior → posterior</th>
                <th>Supporting · contradicting</th>
              </tr>
            </thead>
            <tbody>
              {rec.hypotheses.map((h, i) => (
                <tr key={h.hypothesis_id}>
                  <td>
                    <code>{h.hypothesis_id}</code> {h.statement}
                  </td>
                  <td>{h.mechanism}</td>
                  <td>{h.status}</td>
                  <td className="mono">
                    <span data-src={`${route}#/data/record/hypotheses/${i}/prior`}>{num(h.prior)}</span> →{' '}
                    <b data-src={`${route}#/data/record/hypotheses/${i}/posterior`}>{num(h.posterior)}</b>
                  </td>
                  <td className="mono">
                    {h.supporting_evidence_ids.join(', ') || '—'} · {h.contradicting_evidence_ids.join(', ') || '—'}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
            </>
          )}

          <h4>
            Investigation <span className="dim">trace {v.trace.status}</span>
          </h4>
          {v.trace.problems.length ? (
            <ul className="odys-problems">
              {v.trace.problems.map((p) => (
                <li key={p}>{p}</li>
              ))}
            </ul>
          ) : null}
          {trace ? (
            <div className="odys-rounds" data-testid="odys-rounds">
              <p className="note dim">
                Budget: {trace.budget.max_rounds} rounds, {trace.budget.max_queries} queries, {trace.budget.max_wall_s} s, read-only {String(trace.budget.read_only)} ·
                termination {trace.termination}
              </p>
              {trace.rounds.map((r) => (
                <div className="odys-round" key={r.round}>
                  <b>Round {r.round}</b> <span className="mono dim">{r.started_at}</span>
                  <ul>
                    {r.queries.map((x) => (
                      <li key={x.query_id}>
                        <code>{x.query_id}</code> {x.kind} <span className="mono">{x.target}</span> → {x.result_summary}{' '}
                        <span className="dim">[{x.evidence_ids.join(', ')}]</span>
                      </li>
                    ))}
                    {r.hypothesis_updates.map((u) => (
                      <li key={u.hypothesis_id} className="dim">
                        {u.hypothesis_id}: {num(u.prior)} → {num(u.posterior)} ({u.reason})
                      </li>
                    ))}
                  </ul>
                </div>
              ))}
            </div>
          ) : (
            <p className="note">No bound investigation trace is loaded.</p>
          )}

          <h4>Evidence links</h4>
          <table className="odys-table" data-testid="odys-evidence">
            <thead>
              <tr>
                <th>Claim</th>
                <th>Evidence</th>
                <th>Source · pointer</th>
                <th>Resolution</th>
              </tr>
            </thead>
            <tbody>
              {rec.explanation.claims.flatMap((c, ci) =>
                c.evidence_ids.map((eid) => {
                  const hit = ev.get(eid)
                  return (
                    <tr key={`${ci}-${eid}`}>
                      <td>{c.claim}</td>
                      <td>
                        <code>{eid}</code> {hit?.e.summary}
                      </td>
                      <td className="mono">
                        {hit ? `${hit.e.source_kind || 'not loaded'} ${shortSha(hit.e.source_sha256)} ${hit.e.json_pointer}` : '—'}
                      </td>
                      <td>{hit ? <Resolution link={hit.e} src={`${route}#/data/evidence/${hit.i}/value`} /> : 'unknown evidence'}</td>
                    </tr>
                  )
                }),
              )}
            </tbody>
          </table>
          <details>
            <summary>All evidence ({v.evidence.length})</summary>
            <ul className="odys-evidence-all">
              {v.evidence.map((e, i) => (
                <li key={e.evidence_id}>
                  <code>{e.evidence_id}</code> {e.kind} · {e.summary} · <span className="mono">{e.json_pointer}</span> · <Resolution link={e} src={`${route}#/data/evidence/${i}/value`} />
                </li>
              ))}
            </ul>
          </details>

          {compact ? null : (
            <>
          <h4>Actions</h4>
          <table className="odys-table" data-testid="odys-actions">
            <thead>
              <tr>
                <th>Action</th>
                <th>Status</th>
                <th>Reason</th>
              </tr>
            </thead>
            <tbody>
              {rec.candidate_actions.map((a) => (
                <tr key={a.action_id} className={a.status === 'SELECTED' ? 'selected' : ''}>
                  <td>
                    {a.kind} <span className="mono">{a.target}</span>
                  </td>
                  <td>{a.status}</td>
                  <td>{a.rejection_reason ?? (a.status === 'SELECTED' ? 'recommended (SHADOW: never executed)' : '')}</td>
                </tr>
              ))}
            </tbody>
          </table>
            </>
          )}

          <h4>Inputs</h4>
          <ul className="odys-inputs">
            <li>
              BrainView {shortSha(v.inputs.brainview.sha256)}: {v.inputs.brainview.status} {v.inputs.brainview.record_id}{' '}
              {v.inputs.brainview.data_state ? <StateChip state={v.inputs.brainview.data_state as Schemas['State']} compact /> : null}
            </li>
            {v.inputs.features.map((b) => (
              <li key={b.sha256}>
                Features {shortSha(b.sha256)}: {b.status} {b.record_id}
              </li>
            ))}
            {v.inputs.scores.map((b) => (
              <li key={b.sha256}>
                Score {shortSha(b.sha256)}: {b.status} {b.record_id}
              </li>
            ))}
          </ul>
        </div>
      ) : (
        <Loading />
      )}
    </Panel>
  )
}

function Resolution({ link, src }: { link: Schemas['ODYSEvidenceLink']; src: string }) {
  if (link.status !== 'RESOLVED') {
    return (
      <span className="odys-unresolved" data-resolution={link.status}>
        {link.status}
        {link.status === 'TOO_LARGE' ? ` (${link.bytes} bytes)` : ''}
      </span>
    )
  }
  const text = JSON.stringify(link.value)
  return (
    <span data-resolution="RESOLVED">
      <StateChip state={link.source_state as Schemas['State']} compact />{' '}
      <code className="odys-excerpt" data-src={src} title={text}>
        {text.length > 160 ? `${text.slice(0, 160)}…` : text}
      </code>
    </span>
  )
}

/** The cadence a verified BrainView was verified under (its shape), named plainly. */
export function viewCadence(shape: string): string {
  return shape === 'RC_5S_EB3F29D7' ? '5 s cadence' : '15 s cadence'
}

/** The projection identity behind viewCadence, for a tooltip. */
export function viewCadenceTitle(shape: string): string {
  return shape === 'RC_5S_EB3F29D7'
    ? 'BRAIN_5S projection, verified under the release-candidate 5 s view shape RC_5S_EB3F29D7'
    : 'FACTORY_72427B7 projection, verified under the Factory release view shape ARENA_72427B7'
}

export function OdysReplays({ scope, viewSha, dual }: { scope: string; viewSha?: string | null; dual?: boolean }) {
  const q = useODYS<Schemas['ODYSBrainViewRef'][]>(scope, '/api/v1/brain/odys/replays')
  const rows = data(q.data)
  const bound = rows && viewSha ? rows.some((b) => b.sha256 === viewSha) : null
  return (
    <Panel title="Sealed Factory BrainViews" subtitle="Brain-safe views listed by a replay index and re-hashed on load" env={q.data} testId="odys-replays">
      {rows?.[0]?.evidence_label ? (
        <p className="note" data-testid="evidence-label">
          Evidence source: <b>{rows[0].evidence_label}</b>
        </p>
      ) : null}
      {rows && dual && bound === false ? (
        <p className="note" data-testid="binding-note">
          The ODYS records of this bundle bind the {rows.map((b) => viewCadence(b.shape)).join(' and ')} view; the planes above are this episode&apos;s other
          projection. Use the cadence switch to see the bound projection.
        </p>
      ) : null}
      {rows ? (
        <table className="odys-table">
          <thead>
            <tr>
              <th>Episode</th>
              <th>Cadence</th>
              <th>sha256</th>
              <th>Window</th>
              <th>Metrics · spans · logs · events</th>
              <th>Arena check</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((b, i) => (
              <tr key={b.sha256}>
                <td>
                  <code>{b.episode_id}</code> {b.reduced ? <span className="dim">reduced fixture</span> : null}
                </td>
                <td className="mono" data-testid="view-cadence" data-shape={b.shape} title={viewCadenceTitle(b.shape)}>
                  {viewCadence(b.shape)}
                  {viewSha === b.sha256 ? <span className="dim"> · selected projection</span> : null}
                </td>
                <td className="mono">{shortSha(b.sha256)}</td>
                <td className="mono">
                  {b.window.start} → {b.window.end}
                </td>
                <td className="mono" data-src={`${q.data?.route}#/data/${i}/counts`}>
                  {b.counts.metrics} · {b.counts.spans} · {b.counts.logs} · {b.counts.events}
                </td>
                <td title={b.arena_detail}>{b.arena_check}</td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : (
        <Loading />
      )}
    </Panel>
  )
}

export function OdysRefusals({ scope }: { scope: string }) {
  const q = useODYS<Schemas['ODYSRecordIndex']>(scope, '/api/v1/brain/odys/index')
  const ix = data(q.data)
  return (
    <Panel title="Record index" subtitle="Everything loaded, and every record refused with its reason" env={q.data} testId="odys-index">
      {ix ? (
        <div>
          <p className="note">
            <b data-src={`${q.data?.route}#/data/records`}>{ix.records.length}</b> verified records ·{' '}
            <b data-src={`${q.data?.route}#/data/brainviews`}>{ix.brainviews.length}</b> REPLAY BrainViews ·{' '}
            <b data-src={`${q.data?.route}#/data/refusals`}>{ix.refusals.length}</b> refused
          </p>
          {ix.refusals.length ? (
            <table className="odys-table" data-testid="odys-refusals">
              <thead>
                <tr>
                  <th>Record</th>
                  <th>Contract</th>
                  <th>Code</th>
                  <th>Problems</th>
                </tr>
              </thead>
              <tbody>
                {ix.refusals.map((r, i) => (
                  <tr key={`${r.file_sha256}-${i}`}>
                    <td className="mono" title={r.file_sha256}>
                      {r.code === 'EVALUATOR_RECORD_REFUSED' ? '(evaluator-private: withheld)' : r.record_id || shortSha(r.file_sha256)}
                    </td>
                    <td>{r.contract}</td>
                    <td>
                      <b>{r.code}</b>
                    </td>
                    <td>{r.problems.slice(0, 4).join('; ')}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          ) : null}
        </div>
      ) : (
        <Loading />
      )}
    </Panel>
  )
}

// The one non-golden evidence class a stream can score under (contracts: odys.model.score.v1 parity_evidence).
export const SHADOW_COMPUTATIONAL = 'M5_SHADOW_COMPUTATIONAL_PARITY'

// ParityLabel never shows a shadow computational score as golden-attested: the class, a plain warning, and its
// limitations on hover (the stream detail carries them).
export function ParityLabel({ parity, detail }: { parity: string; detail: string }) {
  if (parity !== SHADOW_COMPUTATIONAL) return <>{parity}</>
  return (
    <span data-testid="parity-shadow-computational" title={detail}>
      {parity} <span className="dim">(SHADOW only · NOT historical golden-vector parity · synthetic computational evidence)</span>
    </span>
  )
}

export function OdysStreams({ scope }: { scope: string }) {
  const q = useODYS<Schemas['ODYSObservability']>(scope, '/api/v1/brain/odys/observability')
  const o = data(q.data)
  const route = q.data?.route ?? ''
  return (
    <Panel
      title="Six frozen SHADOW scoring streams"
      subtitle="Each stream scores Brain-safe features or reports NOT_SCOREABLE with its reason; no stream drives an action"
      env={q.data}
      testId="odys-streams"
    >
      {o ? (
        <div>
          <table className="odys-table">
            <thead>
              <tr>
                <th>Stream</th>
                <th>Status</th>
                <th>Reason</th>
                <th>Parity</th>
                <th>Score · threshold · verdict</th>
                <th>Missing</th>
                <th>Runtime</th>
              </tr>
            </thead>
            <tbody>
              {o.streams.map((s, i) => (
                <tr key={s.stream_id} data-stream={s.stream_id} data-status={s.status}>
                  <td>
                    <b>{s.stream_id}</b> <span className="dim">{s.records} rec</span>
                    {s.records > 1 ? (
                      <span className="dim" data-testid="stream-counts">
                        {' '}
                        · <span data-src={`${route}#/data/streams/${i}/scored`}>{s.scored}</span> scored ·{' '}
                        <span data-src={`${route}#/data/streams/${i}/not_scoreable`}>{s.not_scoreable}</span> abstained
                      </span>
                    ) : null}
                    {streamKind(s.stream_id) ? <div className="dim stream-kind">{streamKind(s.stream_id)}</div> : null}
                  </td>
                  <td>
                    {s.status}
                    {s.status === 'NOT_SCOREABLE' ? <span className="dim"> (abstains)</span> : null}
                  </td>
                  <td title={s.detail}>{s.reason || (s.status === 'SCORED' ? '—' : '')}</td>
                  <td>
                    <ParityLabel parity={s.parity} detail={s.detail} />
                  </td>
                  <td className="mono">
                    {s.score !== null ? <span data-src={`${route}#/data/streams/${i}/score`}>{num(s.score)}</span> : '—'} ·{' '}
                    {s.threshold !== null ? <span data-src={`${route}#/data/streams/${i}/threshold`}>{num(s.threshold)}</span> : 'none'} · {s.verdict || '—'}
                  </td>
                  <td className="mono">{s.missing_fraction !== null ? <span data-src={`${route}#/data/streams/${i}/missing_fraction`}>{num(s.missing_fraction)}</span> : '—'}</td>
                  <td className="mono">
                    {s.runtime ? (
                      <span data-src={`${route}#/data/streams/${i}/runtime/duration_ms`}>
                        {num(s.runtime.duration_ms)} ms · {s.runtime.platform}
                      </span>
                    ) : (
                      '—'
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          <p className="note">
            Disagreement: <b>{o.disagreement.status}</b>
            {o.disagreement.status === 'COMPUTED' ? (
              <span data-src={`${route}#/data/disagreement/windows_disagreeing`}>
                {' '}
                · {o.disagreement.windows_disagreeing} of {o.disagreement.windows_compared} windows
              </span>
            ) : (
              <span className="dim"> · {o.disagreement.reason}</span>
            )}
          </p>
          <StreamSubjects o={o} route={route} />
          {o.features.length > FEATURE_ROWS ? (
            <p className="note" data-testid="feature-records-summary">
              {o.features.length} verified feature records ({o.features.filter((f) => f.cadence_ok).length} cadence-conformant); the first {FEATURE_ROWS} are
              listed.
            </p>
          ) : null}
          {o.features.length ? (
            <table className="odys-table">
              <thead>
                <tr>
                  <th>Feature record</th>
                  <th>State</th>
                  <th>Missing</th>
                  <th>Cadence</th>
                </tr>
              </thead>
              <tbody>
                {o.features.slice(0, FEATURE_ROWS).map((f, i) => (
                  <tr key={f.content_sha256}>
                    <td>
                      <code>{f.feature_record_id}</code> <span className="dim">{f.contract_id}</span>
                    </td>
                    <td>
                      <StateChip state={f.data_state} compact />
                    </td>
                    <td className="mono" data-src={`${route}#/data/features/${i}/missing_fraction`}>
                      {f.n_missing}/{f.n_features} ({num(f.missing_fraction)})
                    </td>
                    <td className="mono">
                      {f.cadence_ok ? 'ok' : 'CADENCE_MISMATCH'} · {f.sample_interval_s} s vs {f.required_interval_s} s
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          ) : null}
        </div>
      ) : (
        <Loading />
      )}
    </Panel>
  )
}

// A 5 s episode carries one feature and one score record per stream,
// subject and window (thousands); the tables list a bounded head and say so.
const FEATURE_ROWS = 12
const SUBJECT_ROWS = 24

// StreamSubjects: the latest verified score of every (stream, subject), so
// the real per-subject scores and every abstention are visible, not only
// each stream's latest record.
function StreamSubjects({ o, route }: { o: Schemas['ODYSObservability']; route: string }) {
  const subjects = o.subjects ?? []
  if (!subjects.length) return null
  // a bounded head per stream, so every stream (and its abstentions) shows
  const perStream = new Map<string, number>()
  const rows = subjects
    .map((s, i) => ({ s, i }))
    .filter(({ s }) => {
      const n = perStream.get(s.stream_id) ?? 0
      perStream.set(s.stream_id, n + 1)
      return n < SUBJECT_ROWS / 6
    })
  return (
    <>
      <p className="note" data-testid="stream-subjects-summary">
        Latest score per stream and subject: {subjects.length} subjects, {subjects.filter((x) => x.status === 'SCORED').length} scored,{' '}
        {subjects.filter((x) => x.status !== 'SCORED').length} abstaining{subjects.length > rows.length ? `; the first ${SUBJECT_ROWS / 6} of each stream are listed` : ''}.
      </p>
      <table className="odys-table" data-testid="stream-subjects">
        <thead>
          <tr>
            <th>Stream</th>
            <th>Subject</th>
            <th>Status</th>
            <th>Score · threshold · verdict</th>
            <th>Top signals / why it abstained</th>
            <th>Records</th>
          </tr>
        </thead>
        <tbody>
          {rows.map(({ s, i }) => (
            <tr key={`${s.stream_id}/${s.subject_kind}/${s.subject_id}`} data-status={s.status} data-testid="stream-subject">
              <td>
                <b>{s.stream_id}</b>
                {streamKind(s.stream_id) ? <div className="dim stream-kind">{streamKind(s.stream_id)}</div> : null}
              </td>
              <td className="mono">
                {s.subject_kind ? `${s.subject_kind.toLowerCase()} ` : ''}
                {s.subject_id || '—'}
              </td>
              <td title={s.detail}>
                {s.status === 'SCORED' ? 'SCORED' : 'ABSTAIN'}
                {s.status !== 'SCORED' && s.reason ? <span className="dim"> · {s.reason}</span> : null}
              </td>
              <td className="mono">
                {s.score !== null ? <span data-src={`${route}#/data/subjects/${i}/score`}>{num(s.score)}</span> : '—'} ·{' '}
                {s.threshold !== null ? <span data-src={`${route}#/data/subjects/${i}/threshold`}>{num(s.threshold)}</span> : 'none'} · {s.verdict || '—'}
              </td>
              <td className="mono" data-testid="subject-signals">
                {s.status === 'SCORED' ? (
                  (s.top_signals ?? []).length ? (
                    <span data-src={`${route}#/data/subjects/${i}/top_signals`}>{(s.top_signals ?? []).map((g) => `${g.feature} ${num(g.contribution)}`).join(' · ')}</span>
                  ) : (
                    <span className="dim">no contributions recorded</span>
                  )
                ) : (
                  <span title={s.detail}>{s.detail || s.reason || 'reason not stated'}</span>
                )}
              </td>
              <td className="mono">
                {s.scored}/{s.records}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </>
  )
}

/** Q1/Q2 episode science records as recorded (post-seal step or requalification), evaluator only. QUALIFIED is shown
 * only where the served record says so (Q2 ADMIT with its qualification_protocol criterion PASS); everything else is
 * NOT QUALIFIED. Nothing is recomputed here. */
export function ScienceRecords({ enabled }: { enabled: boolean }) {
  const q = useODYS<Schemas['ODYSScienceSet']>(enabled ? 'evaluator' : 'none', enabled ? '/api/v1/evaluator/odys/science' : null)
  const set = data(q.data)
  if (!enabled) return null
  return (
    <Panel
      title="Scientific qualification (Q1 / Q2)"
      subtitle="Episode science records as recorded by the post-seal step or a requalification (evaluator only). Q1: did the experiment work? Q2: can the episode be used scientifically?"
      env={q.data}
      testId="odys-science"
    >
      {set ? (
        <div>
          {set.steps.length === 0 ? <p className="note dim">No episode science record for the episodes served here.</p> : null}
          {set.steps.map((s, si) => (
            <div key={s.file_sha256} className="science-step" data-origin={s.origin}>
              <p className="note">
                <b>{s.origin}</b> · step {s.status} · {s.finished_at} · {s.criteria ? 'criteria bound by records_sha256' : 'verdicts only (no records)'}{' '}
                <span className="mono dim">{shortSha(s.file_sha256)}</span>
              </p>
              {s.unidentified ? (
                <p className="note" data-testid="science-step-missing">
                  {s.unidentified} episode(s) <b>Q1 MISSING · Q2 MISSING</b>: this step failed{s.error_class ? ` (${s.error_class})` : ''} and recorded no verdict. A
                  requalification (<code>odys evaluate science</code>) writes new records; the recorded ones are never changed.
                </p>
              ) : null}
              <table className="odys-table">
                <thead>
                  <tr>
                    <th>Episode</th>
                    <th>State</th>
                    <th>Q1</th>
                    <th>Q2</th>
                    <th>Qualification</th>
                    <th>Reasons</th>
                  </tr>
                </thead>
                <tbody>
                  {s.episodes.map((e, ei) => (
                    <tr key={e.episode_id} data-episode={e.episode_id} data-q1={e.q1} data-q2={e.q2}>
                      <td>
                        <code>{e.episode_id}</code>
                        {e.scenario ? (
                          <span className="dim" title={scenarioAlias(e.scenario)} data-scenario={e.scenario}>
                            {' '}
                            {scenarioName(e.scenario)}
                          </span>
                        ) : null}
                      </td>
                      <td>
                        <StateChip state={e.data_state} compact />
                      </td>
                      <td data-src={`${q.data?.route}#/data/steps/${si}/episodes/${ei}/q1`}>{e.q1}</td>
                      <td data-src={`${q.data?.route}#/data/steps/${si}/episodes/${ei}/q2`}>{e.q2}</td>
                      <td>
                        <ProvChip kind={e.qualified ? 'QUALIFIED' : 'NOT_QUALIFIED'} testId="science-qualification" />
                      </td>
                      <td className="mono">
                        {[...e.q1_reasons, ...e.q2_reasons.filter((r) => r !== `Q1_${e.q1}`)].join(', ') || '-'}
                        {e.q2_criteria.length ? (
                          <details>
                            <summary className="dim">criteria</summary>
                            <ul className="odys-problems">
                              {[...e.q1_criteria, ...e.q2_criteria].map((c, ci) => (
                                <li key={`${c.id}-${ci}`}>
                                  <b>{c.id}</b> {c.status}
                                  {c.reason ? ` ${c.reason}` : ''} <span className="dim">({c.source})</span>
                                </li>
                              ))}
                            </ul>
                          </details>
                        ) : null}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ))}
          {set.refusals.length ? (
            <ul className="odys-problems">
              {set.refusals.map((r, i) => (
                <li key={`${r.file}-${r.episode ?? ''}-${i}`}>
                  <span className="mono">{r.file}</span>
                  {r.episode ? ` ${r.episode}` : ''}: <b>{r.code}</b> {r.detail}
                </li>
              ))}
            </ul>
          ) : null}
        </div>
      ) : (
        <Loading />
      )}
    </Panel>
  )
}

export function DecisionEvaluations({ enabled }: { enabled: boolean }) {
  const q = useODYS<Schemas['DecisionEvaluationSet']>(enabled ? 'evaluator' : 'none', enabled ? '/api/v1/evaluator/decision-evaluations' : null)
  const set = data(q.data)
  if (!enabled) return null
  return (
    <Panel
      title="Decision evaluations"
      subtitle="Independent odys.decision.evaluation.v1 records, each bound by subject_sha256 to a sealed decision (evaluator only)"
      env={q.data}
      testId="odys-evaluations"
    >
      {set ? (
        <div>
          <table className="odys-table">
            <thead>
              <tr>
                <th>Decision</th>
                <th>State</th>
                <th>Verdict</th>
                <th>Measures</th>
              </tr>
            </thead>
            <tbody>
              {set.evaluations.map((e, i) => (
                <tr key={e.file_sha256}>
                  <td>
                    <code>{e.subject_decision_id}</code>
                  </td>
                  <td>
                    <StateChip state={e.data_state} compact />
                  </td>
                  <td>{e.record.verdict}</td>
                  <td className="mono">
                    {e.record.measures.map((m, j) => (
                      <span key={m.name} data-src={`${q.data?.route}#/data/evaluations/${i}/record/measures/${j}/value`}>
                        {m.name}={num(m.value)}{' '}
                      </span>
                    ))}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          {set.refusals.length ? (
            <ul className="odys-problems">
              {set.refusals.map((r) => (
                <li key={r.file}>
                  <span className="mono">{r.file}</span>: <b>{r.code}</b> {r.detail}
                </li>
              ))}
            </ul>
          ) : null}
        </div>
      ) : (
        <Loading />
      )}
    </Panel>
  )
}

type LiveBrain = { outcome?: string; leading_hypothesis?: string; selected_action_id?: string | null; confidence?: { value?: number; evidence_grade?: string }; mode?: string }
type LiveGov = {
  result?: string
  disposition?: string
  effective_mode?: string
  executed?: boolean
  action?: { kind?: string; target?: string } | null
  refusals?: { rule?: string; detail?: string }[]
  tier?: string | null
  decision_hash?: string | null
  re_governed?: boolean
  approval_request?: { expires_at?: string } | null
}
type LiveHandoff = { requested?: boolean; refusal?: string | null; request?: { action?: string; target?: string; expires_at?: string } | null }
type LiveModels = { rc?: number; streams?: Record<string, { status_counts?: Record<string, number>; reasons?: Record<string, number> }> }

type LiveEpisodeRow = Schemas['ODYSLiveEpisode']
type LiveExecution = NonNullable<Schemas['ODYSLiveObservation']['execution']>

const UNVERIFIED_EXECUTION: Record<string, string> = {
  NO_CONNECTOR_JOURNAL: 'no connector journal is configured on this server',
  CONNECTOR_JOURNAL_DOES_NOT_VERIFY: 'the connector journal does not verify',
  NOT_EXECUTED_IN_CONNECTOR_JOURNAL: 'not in a verified connector journal of this host',
  EPISODE_MISMATCH: 'the connector journal executed it for another episode',
}

/** The execution of one record's decision: LIVE when the server found its executed answer in this host's verified
 * connector journal, LIVE_NOT_VERIFIED when only the record says it was executed. */
function ExecutionCell({ x }: { x: LiveExecution | undefined }) {
  if (!x) return <span className="dim">not executed</span>
  const verified = x.label === STATE_LIVE
  return (
    <span data-execution-label={x.label}>
      <StateChip state={verified ? STATE_LIVE : 'LIVE_NOT_VERIFIED'} /> <b>executed</b>
      {verified ? (
        <div className="dim">
          connector journal #{x.audit_seq} · {x.status}
          {x.final_outcome ? ` · ${x.final_outcome}` : ''} · execution {x.execution_ok ? 'ok' : 'failed'}
          {x.record_says_executed ? '' : ' (after this record was written)'}
        </div>
      ) : (
        <div className="dim">as the record states: {UNVERIFIED_EXECUTION[x.reason ?? ''] ?? x.reason}</div>
      )}
      <div className="dim">
        <code>{x.connector_decision_id}</code>
      </div>
    </span>
  )
}

/** The episodes of the live loop: running until its summary (LIVE-LOOP.json) is written, then its mode, end and
 * executions. */
function LiveEpisodes({ episodes }: { episodes: LiveEpisodeRow[] }) {
  if (episodes.length === 0) return null
  return (
    <ul className="odys-live-episodes">
      {episodes.map((e) => (
        <li key={e.episode_id} data-live-episode-id={e.episode_id} data-loop={e.loop}>
          <code>{e.episode_id}</code> <span className="dim">{e.observations} records</span>{' '}
          {e.loop === 'ENDED' && e.summary ? (
            <span>
              loop ended ({e.summary.ended_reason}) · mode {e.summary.mode} · {e.summary.decisions} decisions
              {e.summary.executions.map((x) => (
                <span key={x.decision_id}>
                  {' '}
                  · {x.action} {x.outcome}
                </span>
              ))}
              {e.summary.approvals.map((a) => (
                <span key={a.decision_hash} className="dim">
                  {' '}
                  · approval {a.answer.toLowerCase()}
                </span>
              ))}
            </span>
          ) : e.loop === 'LOOP_RECORD_REFUSED' ? (
            <span>
              loop summary not served: <code>{e.loop_refusal}</code>
            </span>
          ) : (
            <span>running (no loop summary yet)</span>
          )}
        </li>
      ))}
    </ul>
  )
}

/** odys-live-v1: what the ODYS Brain, the SHADOW models and governance said on the live Brain-safe views while the
 * episode ran (the live loop's or the live observer's records, each bound to its log by sha256), polled while the
 * episode runs. LIVE_NOT_VERIFIED; an executed decision is labelled LIVE only from the verified connector journal. */
export function LiveObservations({ scope, episode, latest, onPick }: { scope: string; episode?: string | null; latest?: number; onPick?: (seq: number) => void }) {
  const q = useLiveRecords<Schemas['ODYSLiveSet']>(scope, LIVE_ROUTE)
  const all = data(q.data)
  const [showAll, setShowAll] = useState(false)
  // the live episode view shows only its own episode's rows, newest first
  const [set, total] = useMemo(() => {
    if (!all || !episode) return [all, 0] as const
    // consecutive effect-confirmation holds of the same action collapse into one row (display only)
    const obs = collapseHeld(all.observations.filter((o) => o.episode_ref === episode))
    const shown = latest && !showAll ? obs.slice(-latest) : obs
    return [{ ...all, episodes: all.episodes.filter((e) => e.episode_id === episode), observations: latest ? shown.reverse() : shown }, obs.length] as const
  }, [all, episode, latest, showAll])
  return (
    <Panel
      title="Live remediation loop (during the episode)"
      subtitle={
        episode
          ? "The ODYS Brain on this episode's live views, the model streams, governance and what the connector executed, as stated by the records. Held: governance waits until the incident's effect is confirmed before it lets an action through."
          : "The real ODYS Brain on the executor's live Brain-safe views, the SHADOW model streams, governance and, in mode auto, what the connector executed. As stated by the records; an execution is labelled Live only when this host's verified connector journal holds it."
      }
      env={q.data}
      testId="odys-live"
      actions={
        episode && latest && total > latest ? (
          <button type="button" className="btn small ghost" data-testid="live-rows-toggle" onClick={() => setShowAll((v) => !v)}>
            {showAll ? `newest ${latest}` : `show all ${total}`}
          </button>
        ) : undefined
      }
    >
      {set ? (
        <div>
          {episode ? (
            <details className="note dim">
              <summary>About these records</summary>
              {set.statement}
            </details>
          ) : (
            <p className="note dim">{set.statement}</p>
          )}
          <p className="note dim">read {set.scanned_at}</p>
          <LiveEpisodes episodes={set.episodes} />
          {set.observations.length === 0 ? <p className="note dim">No live observation was recorded.</p> : null}
          <table className="odys-table">
            <thead>
              <tr>
                <th>#</th>
                <th>Window end</th>
                <th>View</th>
                <th>Models</th>
                <th>Brain</th>
                <th>Governance</th>
                <th>Execution</th>
                <th>Recovery handoff</th>
              </tr>
            </thead>
            <tbody>
              {set.observations.map((o) => {
                const b = (o.brain ?? {}) as LiveBrain
                const g = (o.governance ?? {}) as LiveGov
                const h = (o.handoff ?? null) as LiveHandoff | null
                const m = (o.models ?? {}) as LiveModels
                const held = episode ? heldWaitS(g) : null
                const awaiting = episode ? awaitingApproval(g as never) : null
                const heldN = (o as { held?: { n: number; from: number; to: number } }).held
                const scored = Object.values(m.streams ?? {}).reduce((n, s) => n + (s.status_counts?.SCORED ?? 0), 0)
                const ns = Object.values(m.streams ?? {}).reduce((n, s) => n + (s.status_counts?.NOT_SCOREABLE ?? 0), 0)
                return (
                  <tr
                    key={`${o.episode_ref}/${o.seq}`}
                    data-live-seq={o.seq}
                    data-live-episode={o.episode_ref}
                    data-live-status={o.status}
                    data-governance={g.result ?? ''}
                    data-executed={String(g.executed ?? false)}
                    data-execution-label={o.execution?.label ?? ''}
                    data-handoff={h ? (h.requested ? 'REQUESTED' : 'NOT_REQUESTED') : 'OFF'}
                    className={onPick ? 'pickable' : undefined}
                    onClick={onPick ? () => onPick(o.seq) : undefined}
                  >
                    <td>
                      {heldN && heldN.n > 1 ? `${heldN.from}–${heldN.to}` : o.seq}
                      {set.episodes.length > 1 ? <div className="dim mono">{o.episode_ref}</div> : null}
                    </td>
                    <td className="mono" data-freshness={o.timing?.freshness ?? ''}>
                      {o.window?.end ?? '-'}
                      {o.timing?.freshness === 'LATE' ? <div className="dim">late: processed {o.timing.lag_s} s after its cutoff</div> : null}
                    </td>
                    <td data-view-used={o.view_used ?? ''}>
                      {o.view_used === '5s' ? '5 s (BRAIN_5S)' : o.view_used === '15s' ? '15 s' : '-'}
                      {o.view_used === '15s' && o.view_5s?.status && o.view_5s.status !== 'OFF' ? (
                        <div className="dim">
                          5 s view {o.view_5s.status.toLowerCase()} {o.view_5s.reason ? <code>{o.view_5s.reason}</code> : null}
                        </div>
                      ) : null}
                    </td>
                    <td>{m.streams ? `${scored} scored · ${ns} not scoreable` : o.status === 'REFUSED' ? '-' : 'not run'}</td>
                    <td>
                      {o.status === 'OK' ? (
                        <>
                          <b>{b.outcome}</b> {b.leading_hypothesis ? <code>{b.leading_hypothesis}</code> : null}
                          {b.confidence?.value !== undefined ? <span className="dim"> {num(b.confidence.value)} {b.confidence.evidence_grade}</span> : null}
                          {b.selected_action_id ? <div className="dim">action considered: <code>{b.selected_action_id}</code></div> : null}
                        </>
                      ) : (
                        <span>
                          {o.status} {o.refusal ? <code>{o.refusal}</code> : null}
                        </span>
                      )}
                    </td>
                    <td data-held={held !== null ? String(heldN?.n ?? 1) : undefined} data-awaiting={awaiting ? 'true' : undefined}>
                      {awaiting ? (
                        <>
                          <b className="awaiting">Awaiting human approval</b>
                          {awaiting.expires_at ? <span className="dim"> · until {awaiting.expires_at.slice(11, 19)}Z</span> : null}
                          {g.action ? (
                            <div>
                              <b>{g.action.kind}</b> <code>{g.action.target}</code>
                              {g.tier ? <span className="dim"> · {g.tier}</span> : null}
                            </div>
                          ) : null}
                          {g.decision_hash ? (
                            <div className="dim" data-approval-request={g.decision_hash} title={`odys approve ${g.decision_hash}`}>
                              request {g.decision_hash.slice(0, 12)}…
                            </div>
                          ) : null}
                        </>
                      ) : held !== null ? (
                        <>
                          <b className="held">{heldText(held)}</b>
                          {heldN && heldN.n > 1 ? <span className="dim"> · held ×{heldN.n}</span> : null}
                          {g.action ? (
                            <div>
                              <b>{g.action.kind}</b> <code>{g.action.target}</code>
                              {g.tier ? <span className="dim"> · {g.tier}</span> : null}
                            </div>
                          ) : null}
                        </>
                      ) : g.result ? (
                        <>
                          <b>{g.result}</b>{' '}
                          {episode ? (
                            <span className="dim" title={`${g.disposition ?? ''} · mode ${g.effective_mode ?? '-'}`}>
                              {g.result === 'ALLOWED' && g.executed ? 'executed' : g.disposition === 'NO_ACTION' ? 'no action' : ''}
                            </span>
                          ) : (
                            <span className="dim">{g.disposition} · {g.effective_mode}</span>
                          )}
                          {g.action ? (
                            <div>
                              <b>{g.action.kind}</b> <code>{g.action.target}</code>
                              {g.tier ? <span className="dim"> · {g.tier}</span> : null}
                              {g.re_governed ? <span className="dim"> · re-governed</span> : null}
                            </div>
                          ) : null}
                          {g.approval_request && g.decision_hash ? (
                            <div className="dim" data-approval-request={g.decision_hash}>
                              approval requested until {g.approval_request.expires_at}: <code>odys approve {g.decision_hash}</code>
                            </div>
                          ) : null}
                          {g.refusals?.length ? (
                            <ul className="odys-problems">
                              {g.refusals.map((r, i) =>
                                episode ? (
                                  <li key={i} title={`${r.rule ?? ''}: ${r.detail ?? ''}`}>
                                    {plainRefusal(r)}
                                  </li>
                                ) : (
                                  <li key={i}>
                                    <b>{r.rule}</b> {r.detail}
                                  </li>
                                ),
                              )}
                            </ul>
                          ) : null}
                        </>
                      ) : (
                        '-'
                      )}
                    </td>
                    <td>
                      <ExecutionCell x={o.execution} />
                    </td>
                    <td>
                      {!h ? (
                        <span className="dim">off</span>
                      ) : h.requested ? (
                        <span>
                          <b>requested</b> <code>{h.request?.action}</code> on <code>{h.request?.target}</code>{' '}
                          <span className="dim">until {h.request?.expires_at} · the executor decides; its outcome is evaluator-side</span>
                        </span>
                      ) : (
                        <span>
                          <b>not requested</b> <span className="dim">{h.refusal}</span>
                        </span>
                      )}
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
          {set.refusals.length ? (
            <ul className="odys-problems">
              {set.refusals.map((r) => (
                <li key={`${r.episode ?? ''}/${r.seq}`}>
                  {r.episode ? `${r.episode} ` : ''}
                  {r.seq ? `record ${r.seq}` : 'records'} not served: <code>{r.code}</code>
                </li>
              ))}
            </ul>
          ) : null}
        </div>
      ) : null}
    </Panel>
  )
}

const ATTRIBUTION_TEXT: Record<string, string> = {
  NOT_ESTABLISHED_NO_COUNTERFACTUAL: 'not established: no counterfactual',
  UNDETERMINED_NO_TRUTH: 'undetermined: no truth',
  EXCLUDED_RECOVERED_BEFORE_ACTION: 'excluded: recovered before the action',
  NOT_APPLICABLE_NOT_RECOVERED: 'not applicable: not recovered',
  NOT_APPLICABLE_INCONCLUSIVE: 'not applicable: inconclusive',
  PENDING_MEASUREMENT: 'pending measurement',
  NOT_APPLICABLE_NOT_EXECUTED: 'not applicable: not executed',
}
const short = (sha: string | null | undefined) => (sha ? sha.slice(0, 12) : '-')

/** odys.live-operation.v1: governed LIVE decisions as their governance state records them, one row from the
 * observation to the attribution status. LIVE_NOT_VERIFIED, never LIVE; operational, never evaluator truth; a measured
 * recovery is not proof of causality. Display only: nothing here authorizes or executes. */
export function LiveOperations({ scope, episode }: { scope: string; episode?: string | null }) {
  const q = useLiveRecords<Schemas['ODYSLiveOperationSet']>(scope, LIVE_OPS_ROUTE)
  const all = data(q.data)
  const set = useMemo(() => (all && episode ? { ...all, operations: all.operations.filter((o) => o.observation.episode_ref === episode) } : all), [all, episode])
  return (
    <Panel
      title="Governed live operations"
      subtitle="Observation, decision, governance verdict, connector answer, outcome and attribution of each governed LIVE decision, as stated by its governance state. Operational, not evaluator truth: a recovery after an action is not proof the action caused it."
      env={q.data}
      testId="odys-live-operations"
    >
      {set ? (
        <div>
          <p className="note dim">{set.statement}</p>
          {set.operations.length === 0 ? <p className="note dim">No governed live operation was recorded.</p> : null}
          <table className="odys-table">
            <thead>
              <tr>
                <th>#</th>
                <th>Observation</th>
                <th>Decision</th>
                <th>Governance</th>
                <th>Execution</th>
                <th>Outcome</th>
                <th>Attribution</th>
              </tr>
            </thead>
            <tbody>
              {set.operations.map((o) => {
                const x = o.execution
                const out = o.outcome
                const executed = x.executed === null ? 'unknown' : String(x.executed)
                return (
                  <tr key={o.seq} data-op-seq={o.seq} data-executed={executed} data-outcome={out.state} data-attribution={o.attribution.status}>
                    <td>{o.seq}</td>
                    <td className="mono">
                      {o.observation.episode_ref ?? '-'} <span className="dim">{o.observation.file ?? ''}</span>
                      <div className="dim">
                        cutoff {o.observation.evidence_cutoff ?? '-'} · <code title={o.observation.sha256}>{short(o.observation.sha256)}</code>
                      </div>
                    </td>
                    <td>
                      <code>{o.decision.decision_id}</code>
                      {o.decision.action ? (
                        <div>
                          <b>{o.decision.action.kind}</b> <code>{o.decision.action.target}</code>
                        </div>
                      ) : null}
                      <div className="dim">{o.decision.incident_id ?? ''}</div>
                    </td>
                    <td>
                      <b>{o.governance.result}</b> <span className="dim">{o.governance.effective_mode}</span>
                      <div className="dim">
                        authorized by {o.governance.authorized_by ?? '-'} · {o.governance.cluster_context ?? '-'}/{o.governance.namespace ?? '-'}
                      </div>
                      <div className="dim">
                        verdict <code title={o.governance.verdict_sha256}>{short(o.governance.verdict_sha256)}</code> · ledger {o.governance.ledger.seq}
                      </div>
                    </td>
                    <td>
                      {x.state === 'ANSWERED' ? (
                        <>
                          <b>{x.status}</b> <span className="dim">{x.executed ? 'executed' : 'not executed'}</span>
                          {x.execution_receipt_sha256 ? (
                            <div className="dim">
                              receipt <code title={x.execution_receipt_sha256}>{short(x.execution_receipt_sha256)}</code>
                            </div>
                          ) : null}
                          {x.connector_rule_codes.length ? (
                            <div className="dim">
                              connector rules {x.connector_rule_codes.map((c) => <code key={c}>{c} </code>)}
                            </div>
                          ) : null}
                          {x.reconciled ? <div className="dim">recovered from the connector audit after an interruption</div> : null}
                        </>
                      ) : x.state === 'SUBMITTED_UNANSWERED' ? (
                        <span>
                          <b>submitted</b> <span className="dim">never answered to governance: unknown until reconciled; never resubmitted</span>
                        </span>
                      ) : (
                        <span>
                          <b>{x.state === 'REFUSED' ? 'refused' : x.state === 'INDETERMINATE' ? 'indeterminate' : 'not submitted'}</b>
                          {x.problems.length ? (
                            <ul className="odys-problems">
                              {x.problems.map((p, i) => (
                                <li key={i}>{p}</li>
                              ))}
                            </ul>
                          ) : null}
                        </span>
                      )}
                    </td>
                    <td>
                      {out.state === 'MEASURED' ? (
                        <>
                          <b>{out.outcome}</b>
                          {out.recovery_s !== null ? <span> in {num(out.recovery_s)} s</span> : null}
                          <div className="dim">
                            measurement <code title={out.measurement_sha256 ?? ''}>{short(out.measurement_sha256)}</code>
                            {out.evidence ? (
                              <>
                                {' '}
                                · stage <code title={out.evidence.stage_sums_sha256 ?? ''}>{short(out.evidence.stage_sums_sha256)}</code>
                              </>
                            ) : null}
                          </div>
                        </>
                      ) : out.state === 'PENDING' ? (
                        <span>
                          <b>pending</b> <span className="dim">not yet measured</span>
                        </span>
                      ) : (
                        <span className="dim">not applicable</span>
                      )}
                    </td>
                    <td>
                      <span>{ATTRIBUTION_TEXT[o.attribution.status] ?? o.attribution.status}</span>
                      <div className="dim">the Brain is not credited</div>
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
          {set.refusals.length ? (
            <ul className="odys-problems">
              {set.refusals.map((r) => (
                <li key={r.seq}>
                  operation {r.seq} not served: <code>{r.code}</code>
                </li>
              ))}
            </ul>
          ) : null}
        </div>
      ) : null}
    </Panel>
  )
}
