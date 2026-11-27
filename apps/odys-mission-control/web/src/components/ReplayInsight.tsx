// The Brain's reasoning for one sealed decision, read from fields the
// odys.decision.v2 record already holds (hypotheses with their supporting and
// contradicting evidence ids, confidence, evidence grade, investigation
// termination, outcome, candidate actions) and the server-resolved evidence
// links. Nothing is scored here: the leading hypothesis is the Brain's own
// claim. Whether it is right is decided only by the independent evaluator,
// whose served verdict is shown verbatim on the evaluator origin and nowhere
// else.
import { useQueries } from '@tanstack/react-query'
import { useMemo, useState } from 'react'
import { getEnvelope, type Envelope, type Schemas } from '../api/client'
import { useODYS } from '../api/hooks'
import { useProjections } from '../api/projections'
import { useApp } from '../app/context'
import { setMission } from '../state/mission'
import { shortSha, tplus } from '../lib/format'
import { Panel } from './DataState'

type View = Schemas['ODYSDecisionView']
type Link = Schemas['ODYSEvidenceLink']

export interface Hypothesis {
  hypothesis_id: string
  statement: string
  mechanism: string
  suspected_component: string
  prior: number
  posterior: number
  status: 'LEADING' | 'SUPPORTED' | 'UNRESOLVED' | 'REFUTED' | string
  supporting_evidence_ids: string[]
  contradicting_evidence_ids: string[]
}

export interface CandidateAction {
  action_id: string
  kind: string
  target: string
  params: Record<string, string | number | boolean>
  addresses_hypothesis_ids: string[]
  blast_radius: { services: number; pods: number }
  reversible: boolean
  status: 'SELECTED' | 'REJECTED' | 'CANDIDATE' | string
  rejection_reason: string | null
}

export interface DecisionRec {
  decision_id: string
  data_state: string
  mode: string
  incident: { incident_id: string; episode_ref: string; opened_at: string; trigger_evidence_ids: string[] }
  hypotheses: Hypothesis[]
  investigation: { rounds: number; queries: number; termination: string }
  candidate_actions: CandidateAction[]
  outcome: { kind: string; selected_action_id: string | null; refusal_reason: string | null }
  confidence: { value: number; evidence_grade: string }
  policy: { policy_id: string; result: string; reasons: string[] }
  decided_at: string
  data_cutoff?: string
  inputs: { brainview_sha256: string }
}

const data = <T,>(e: Envelope<T> | undefined): T | undefined => (e && 'data' in e ? e.data : undefined)
const num = (v: number) => (Number.isInteger(v) ? String(v) : v.toFixed(3))
const RANK: Record<string, number> = { LEADING: 0, SUPPORTED: 1, UNRESOLVED: 2, REFUTED: 3 }

/** Hypotheses ranked as the Brain left them: status (LEADING, SUPPORTED,
 * UNRESOLVED, REFUTED), then posterior, then id (stable). */
export function rankHypotheses(hs: Hypothesis[]): Hypothesis[] {
  return [...hs].sort((a, b) => (RANK[a.status] ?? 9) - (RANK[b.status] ?? 9) || b.posterior - a.posterior || a.hypothesis_id.localeCompare(b.hypothesis_id))
}

/** Every decision view of an episode (cached per route, shared with the
 * investigation). */
export function useDecisionViews(scope: string, ids: string[]) {
  return useQueries({
    queries: ids.map((id) => ({
      queryKey: [scope, `/api/v1/brain/odys/decisions/${encodeURIComponent(id)}`],
      queryFn: ({ signal }: { signal: AbortSignal }) => getEnvelope<View>(`/api/v1/brain/odys/decisions/${encodeURIComponent(id)}`, signal),
      staleTime: Infinity,
      gcTime: 30 * 60_000,
      retry: false,
    })),
  })
}

// ---------------------------------------------------------------- hypotheses

export function RankedHypotheses({ v, env }: { v: View; env: Envelope<unknown> | undefined }) {
  const { evaluator } = useApp()
  const rec = v.record as unknown as DecisionRec
  const route = env?.route ?? ''
  const ranked = useMemo(() => rankHypotheses(rec.hypotheses), [rec.hypotheses])
  const [all, setAll] = useState(false)
  const ev = useMemo(() => new Map(v.evidence.map((e) => [e.evidence_id, e])), [v.evidence])
  const lead = ranked.find((h) => h.status === 'LEADING') ?? null
  const alternatives = ranked.filter((h) => h.status === 'SUPPORTED' || h.status === 'UNRESOLVED')
  const refuted = ranked.filter((h) => h.status === 'REFUTED')
  const shown = all ? ranked : [...(lead ? [lead] : []), ...alternatives, ...refuted.slice(0, 3)]
  const runnerUp = ranked.filter((h) => h !== lead).sort((a, b) => b.posterior - a.posterior)[0] ?? null
  const counts = ['LEADING', 'SUPPORTED', 'UNRESOLVED', 'REFUTED'].map((s) => [s, rec.hypotheses.filter((h) => h.status === s).length] as const)
  const index = (h: Hypothesis) => rec.hypotheses.indexOf(h)
  return (
    <Panel
      title="Ranked hypotheses"
      subtitle="The Brain's competing explanations at this decision's observation cutoff, ranked by its own status and posterior, each with the evidence it cites for and against"
      env={env}
      testId="replay-hypotheses"
    >
      <div className="dx-banner" data-testid="replay-diagnosis">
        <div className="dx-main">
          <span className="dx-label">Leading hypothesis</span>
          {lead ? (
            <>
              <b>{lead.mechanism}</b> on <code>{lead.suspected_component}</code>{' '}
              <span className="mono" data-src={`${route}#/data/record/hypotheses/${index(lead)}/posterior`}>
                p={num(lead.posterior)}
              </span>
            </>
          ) : (
            <span className="dim">none: no hypothesis is LEADING</span>
          )}
        </div>
        <div className="dx-facts">
          <span>
            outcome <b>{rec.outcome.kind.replace(/_/g, ' ')}</b>
          </span>
          <span>
            confidence{' '}
            <b className="mono" data-src={`${route}#/data/record/confidence/value`}>
              {num(rec.confidence.value)}
            </b>{' '}
            · evidence grade <b className={`grade grade-${rec.confidence.evidence_grade.toLowerCase()}`}>{rec.confidence.evidence_grade}</b>
          </span>
          <span>
            investigation {rec.investigation.rounds} rounds · {rec.investigation.queries} queries · ended <b>{rec.investigation.termination}</b>
          </span>
        </div>
        <div className="dx-uncertainty" data-testid="replay-uncertainty">
          <b>Uncertainty.</b>{' '}
          {lead ? (
            <>
              {runnerUp ? (
                <>
                  The next most probable explanation, <code>{runnerUp.mechanism}</code> on <code>{runnerUp.suspected_component}</code>, has p={num(runnerUp.posterior)} (
                  {runnerUp.status}).{' '}
                </>
              ) : null}
              {counts
                .filter(([, n]) => n > 0)
                .map(([s, n]) => `${n} ${s.toLowerCase()}`)
                .join(' · ')}{' '}
              of {rec.hypotheses.length} hypotheses.{' '}
            </>
          ) : null}
          {rec.outcome.refusal_reason ? <span>The Brain&apos;s own statement: “{rec.outcome.refusal_reason}”</span> : null}
        </div>
        <div className="dx-honesty" data-testid="replay-diagnosis-label">
          <span className="dx-kind">UNVERIFIED BRAIN CLAIM</span>{' '}
          {lead ? (
            <>
              Granularity as stated by the Brain: <b>{lead.mechanism}</b> on the component <code>{lead.suspected_component}</code>.{' '}
            </>
          ) : null}
          {evaluator
            ? 'What the independent evaluator serves for this decision is shown below; the Brain-side text above stays unverified.'
            : 'Whether it matches the fault is decided only by the independent evaluator, on the evaluator service; this origin holds no evaluator data, so nothing here says exact, partial or correct.'}
        </div>
        {evaluator ? <EvaluatorVerdict decisionId={rec.decision_id} /> : null}
      </div>

      <ol className="hyp-list" data-testid="replay-hypothesis-list">
        {shown.map((h, n) => (
          <li key={h.hypothesis_id} className={`hyp hyp-${h.status.toLowerCase()}`} data-status={h.status}>
            <div className="hyp-head">
              <span className="hyp-rank">#{n + 1}</span>
              <span className={`hyp-status hs-${h.status.toLowerCase()}`}>{h.status === 'LEADING' ? 'LEAD' : h.status === 'REFUTED' ? 'REFUTED' : `ALTERNATIVE · ${h.status}`}</span>
              <b>{h.mechanism}</b> on <code>{h.suspected_component}</code>
              <span className="hyp-p mono">
                <span data-src={`${route}#/data/record/hypotheses/${index(h)}/prior`}>{num(h.prior)}</span> →{' '}
                <b data-src={`${route}#/data/record/hypotheses/${index(h)}/posterior`}>{num(h.posterior)}</b>
              </span>
              <span className="hyp-bar" aria-hidden>
                <span style={{ width: `${Math.round(h.posterior * 100)}%` }} />
              </span>
            </div>
            <div className="dim hyp-statement">
              <code>{h.hypothesis_id}</code> · {h.statement}
            </div>
            <div className="hyp-ev">
              <EvidenceList title="supporting" ids={h.supporting_evidence_ids} ev={ev} tone="for" />
              <EvidenceList title="contradicting" ids={h.contradicting_evidence_ids} ev={ev} tone="against" />
            </div>
          </li>
        ))}
      </ol>
      {ranked.length > shown.length || all ? (
        <button type="button" className="link-btn" onClick={() => setAll(!all)}>
          {all ? 'Show the lead, the alternatives and the top refuted only' : `Show all ${ranked.length} hypotheses (${refuted.length - Math.min(3, refuted.length)} more refuted)`}
        </button>
      ) : null}
    </Panel>
  )
}

function EvidenceList({ title, ids, ev, tone }: { title: string; ids: string[]; ev: Map<string, Link>; tone: 'for' | 'against' }) {
  const [open, setOpen] = useState(false)
  const shown = open ? ids : ids.slice(0, 3)
  return (
    <div className={`ev-col ev-${tone}`}>
      <div className="ev-col-head">
        {tone === 'for' ? '+' : '−'} {title} <b>{ids.length}</b>
      </div>
      {ids.length === 0 ? <div className="dim">none cited</div> : null}
      <ul>
        {shown.map((id) => {
          const e = ev.get(id)
          return (
            <li key={id} title={e ? `${e.kind} · ${e.json_pointer} · ${e.status}` : 'not in the decision evidence list'}>
              <span className="ev-kind">{e?.kind ?? '?'}</span> {e?.summary ?? <span className="dim">{id}: not in the decision evidence list</span>}
              {e && e.status !== 'RESOLVED' ? <span className="odys-unresolved"> {e.status}</span> : null}
            </li>
          )
        })}
      </ul>
      {ids.length > 3 ? (
        <button type="button" className="link-btn" onClick={() => setOpen(!open)}>
          {open ? 'fewer' : `all ${ids.length}`}
        </button>
      ) : null}
    </div>
  )
}

// the evaluator's served verdict of this decision, verbatim (evaluator origin only)
function EvaluatorVerdict({ decisionId }: { decisionId: string }) {
  const q = useODYS<Schemas['DecisionEvaluationSet']>('evaluator', '/api/v1/evaluator/decision-evaluations')
  const set = data(q.data)
  const mine = set?.evaluations.filter((e) => e.subject_decision_id === decisionId) ?? []
  if (!q.data) return null
  if (!set)
    return (
      <div className="dx-eval" data-testid="replay-evaluator-verdict">
        <b>Independent evaluation (evaluator only):</b> no per-decision evaluation is served by this evaluator ({q.data.state}
        {'reason' in q.data ? `: ${q.data.reason}` : ''}); the sequence evaluation is in the Evaluator perspective.
      </div>
    )
  return (
    <div className="dx-eval" data-testid="replay-evaluator-verdict">
      <b>Independent evaluation (evaluator only, as served):</b>{' '}
      {mine.length
        ? mine.map((e) => (
            <span key={e.file_sha256}>
              verdict <b>{e.record.verdict}</b>
              {e.record.measures.length ? ` · ${e.record.measures.map((m) => `${m.name}=${num(m.value)}`).join(' · ')}` : ''}
            </span>
          ))
        : 'no odys.decision.evaluation.v1 record is bound to this decision; see the Evaluator perspective for the sequence evaluation.'}
    </div>
  )
}

// ---------------------------------------------------------------- evidence timeline

type Item = { e: Link; i: number; t: number | null; trace: string | null }

// the time and trace a resolved evidence value carries, read from the value
// itself (a BrainView metric sample's `at`, a log's `at`, a span's `start`)
function stamp(e: Link): { t: number | null; trace: string | null } {
  if (e.status !== 'RESOLVED' || !e.value || typeof e.value !== 'object' || Array.isArray(e.value)) return { t: null, trace: null }
  const v = e.value as Record<string, unknown>
  const at = typeof v.at === 'string' ? v.at : typeof v.start === 'string' ? v.start : null
  const t = at ? Date.parse(at) : NaN
  return { t: Number.isFinite(t) ? t : null, trace: typeof v.trace_id === 'string' ? v.trace_id : null }
}

const KINDS = ['METRIC', 'TRACE', 'LOG', 'TOPOLOGY', 'K8S_STATUS', 'MODEL_SCORE', 'INVESTIGATION_RESULT']

export function EvidenceTimeline({ v, env }: { v: View; env: Envelope<unknown> | undefined }) {
  const { scope, episodes } = useApp()
  const rec = v.record as unknown as DecisionRec
  const replays = useODYS<Schemas['ODYSBrainViewRef'][]>(scope, '/api/v1/brain/odys/replays')
  const view = data(replays.data)?.find((b) => b.sha256 === rec.inputs.brainview_sha256) ?? null
  const projections = useProjections(scope, episodes)
  // the bundle projection whose sealed view this decision read: where its
  // traces and logs can be opened in the Brain perspective
  const projection = [...projections.values()].find((p) => p.brainviewSha === rec.inputs.brainview_sha256)?.projection ?? null
  const t0 = view ? Date.parse(view.window.start) : NaN
  const t1 = view ? Date.parse(view.window.end) : NaN
  const items: Item[] = v.evidence.map((e, i) => ({ e, i, ...stamp(e) }))
  const timed = items.filter((x) => x.t !== null)
  const untimed = items.filter((x) => x.t === null)
  const cutoff = rec.data_cutoff ? Date.parse(rec.data_cutoff) : NaN
  const opened = Date.parse(rec.incident.opened_at)
  const byTrace = new Map<string, Item[]>()
  for (const x of items) if (x.trace) byTrace.set(x.trace, [...(byTrace.get(x.trace) ?? []), x])
  // correlated: a trace that two or more evidence items share
  const traces = [...byTrace.entries()].filter(([, xs]) => xs.length > 1).sort((a, b) => b[1].length - a[1].length || a[0].localeCompare(b[0]))
  const pos = (t: number) => `${(((t - t0) / (t1 - t0)) * 100).toFixed(2)}%`
  const ok = Number.isFinite(t0) && Number.isFinite(t1) && t1 > t0
  const kinds = KINDS.filter((k) => timed.some((x) => x.e.kind === k))
  return (
    <Panel
      title="Evidence timeline"
      subtitle="The evidence this decision cites, placed by the time its own resolved value carries, on the replayed view's window; evidence that shares a trace id is correlated"
      env={env}
      testId="replay-evidence-timeline"
    >
      {!ok ? (
        <div className="value-free" data-value-free="UNAVAILABLE">
          <div>
            <div className="vf-title">Unavailable</div>
            <div className="vf-text">The sealed view this decision read ({shortSha(rec.inputs.brainview_sha256)}) is not a loaded REPLAY view, so its window cannot be placed.</div>
          </div>
        </div>
      ) : (
        <>
          <div className="evt" data-testid="evidence-timeline-chart">
            {kinds.map((k) => (
              <div className="evt-row" key={k}>
                <span className="evt-kind">{k}</span>
                <div className="evt-track">
                  {Number.isFinite(opened) ? <span className="evt-mark evt-opened" style={{ left: pos(opened) }} title={`incident opened ${rec.incident.opened_at}`} /> : null}
                  {Number.isFinite(cutoff) ? <span className="evt-mark evt-cutoff" style={{ left: pos(cutoff) }} title={`observation cutoff ${rec.data_cutoff}`} /> : null}
                  {timed
                    .filter((x) => x.e.kind === k)
                    .map((x) => (
                      <span
                        key={x.e.evidence_id}
                        className={`evt-dot ${x.trace ? 'traced' : ''}`}
                        style={{ left: pos(x.t as number) }}
                        title={`${x.e.evidence_id} · ${x.e.summary}${x.trace ? ` · trace ${x.trace}` : ''}`}
                      />
                    ))}
                </div>
              </div>
            ))}
            <div className="evt-row evt-axis">
              <span />
              <div className="evt-track">
                <span style={{ left: '0%' }}>{tplus(0)}</span>
                <span style={{ left: '100%' }}>{tplus((t1 - t0) / 1000)}</span>
              </div>
            </div>
          </div>
          <p className="note dim">
            {timed.length} of {items.length} evidence items carry a time in their resolved value (metric samples, logs, spans) and are placed above; vertical marks: incident
            opened and this decision&apos;s observation cutoff.{' '}
            {untimed.length
              ? `${untimed.length} carry no time of their own (${[...new Set(untimed.map((x) => x.e.kind))].join(', ')}) and are not placed: they are listed with their hypotheses.`
              : ''}
          </p>
          <h4>Trace and log correlation</h4>
          {traces.length ? (
            <table className="odys-table" data-testid="evidence-correlation">
              <thead>
                <tr>
                  <th>Trace</th>
                  <th>Evidence sharing it</th>
                  <th>Open</th>
                </tr>
              </thead>
              <tbody>
                {traces.slice(0, 12).map(([id, xs]) => (
                  <tr key={id}>
                    <td>
                      <code title={id}>{id.slice(0, 12)}…</code>
                    </td>
                    <td>
                      <div className="dim" data-testid="correlation-records">
                        {xs.length} evidence items cite {new Set(xs.map((x) => `${x.e.source_sha256}${x.e.json_pointer}`)).size} distinct record
                        {new Set(xs.map((x) => `${x.e.source_sha256}${x.e.json_pointer}`)).size === 1 ? '' : 's'} of this trace
                        {new Set(xs.map((x) => `${x.e.source_sha256}${x.e.json_pointer}`)).size === 1 ? ' (the same exemplar record supports each item)' : ''}
                      </div>
                      {xs.map((x) => (
                        <div key={x.e.evidence_id}>
                          <span className="ev-kind">{x.e.kind}</span> {x.e.summary}
                        </div>
                      ))}
                    </td>
                    <td>
                      {projection ? (
                        <button type="button" className="link-btn" onClick={() => setMission({ view: 'brain', episode: projection, selection: { kind: 'trace', id }, cursor: Math.max(0, ((xs.find((x) => x.t)?.t ?? t0) - t0) / 1000) })}>
                          trace in Brain view
                        </button>
                      ) : (
                        <span className="dim">projection not listed</span>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          ) : (
            <p className="note" data-testid="evidence-correlation-none">
              UNAVAILABLE: no two evidence items of this decision share a trace id in their resolved values, so there is nothing to correlate. Each traced item opens
              in the Brain perspective from its own trace.
            </p>
          )}
          {traces.length > 12 ? <p className="note dim">{traces.length - 12} more correlated traces are not listed.</p> : null}
        </>
      )}
    </Panel>
  )
}

// ---------------------------------------------------------------- candidate actions

const ACTION_STATUS: Record<string, { label: string; tone: string; help: string }> = {
  SELECTED: { label: 'SELECTED', tone: 'selected', help: 'recommended by the Brain (SHADOW: never executed); governed below' },
  REJECTED: { label: 'REJECTED BY THE BRAIN', tone: 'rejected', help: 'considered and refused by the Brain, with its reason' },
  CANDIDATE: { label: 'HYPOTHETICAL · NOT SELECTED', tone: 'candidate', help: 'considered, neither selected nor refused: no recommendation was made' },
}

export function CandidateActions({ rec }: { rec: DecisionRec }) {
  const acts = rec.candidate_actions
  if (!acts.length)
    return (
      <p className="note" data-testid="replay-actions-none">
        The Brain proposed no candidate action for this decision (outcome {rec.outcome.kind.replace(/_/g, ' ')}).
      </p>
    )
  return (
    <table className="odys-table cand-table" data-testid="replay-candidate-actions">
      <thead>
        <tr>
          <th>Action</th>
          <th>Status</th>
          <th>Reason</th>
          <th>Addresses</th>
          <th>Blast radius · reversible</th>
        </tr>
      </thead>
      <tbody>
        {acts.map((a) => {
          const st = ACTION_STATUS[a.status] ?? { label: a.status, tone: '', help: '' }
          return (
            <tr key={a.action_id} data-action-status={a.status}>
              <td>
                <b>{a.kind}</b> <span className="mono">{a.target}</span>
                {Object.keys(a.params).length ? (
                  <div className="dim mono">
                    {Object.entries(a.params)
                      .map(([k, x]) => `${k}=${String(x)}`)
                      .join(' · ')}
                  </div>
                ) : null}
              </td>
              <td>
                <span className={`cand-status cand-${st.tone}`} title={st.help}>
                  {st.label}
                </span>
              </td>
              <td>{a.rejection_reason ?? (a.status === 'SELECTED' ? 'recommended (SHADOW: never executed)' : <span className="dim">{st.help}</span>)}</td>
              <td className="mono dim">{a.addresses_hypothesis_ids.join(', ') || '—'}</td>
              <td className="mono">
                {a.blast_radius.services} svc · {a.blast_radius.pods} pod · {a.reversible ? 'reversible' : 'NOT reversible'}
              </td>
            </tr>
          )
        })}
      </tbody>
    </table>
  )
}

/** Across an episode's decisions: which action kinds were ever selected,
 * refused (with the distinct reasons) or only considered. */
export function ActionSummary({ recs }: { recs: DecisionRec[] }) {
  const by = (s: string) => recs.flatMap((r) => r.candidate_actions.filter((a) => a.status === s).map((a) => ({ a, r })))
  const selected = by('SELECTED')
  const rejected = by('REJECTED')
  const candidate = by('CANDIDATE')
  const reasons = new Map<string, Set<string>>()
  for (const { a } of rejected) reasons.set(`${a.kind} ${a.target}`, new Set([...(reasons.get(`${a.kind} ${a.target}`) ?? []), a.rejection_reason ?? 'no reason stated']))
  const kinds = (xs: { a: CandidateAction }[]) => [...new Set(xs.map(({ a }) => `${a.kind} ${a.target}`))]
  return (
    <div className="act-summary" data-testid="replay-action-summary">
      <div className={`act-col ${selected.length ? '' : 'empty'}`}>
        <h4>Selected</h4>
        {selected.length ? (
          kinds(selected).map((k) => <div key={k}>{k}</div>)
        ) : (
          <div className="dim">No decision selected an action ({recs.length} decisions): nothing reached governance as a recommendation.</div>
        )}
      </div>
      <div className="act-col">
        <h4>Refused by the Brain</h4>
        {rejected.length ? (
          [...reasons.entries()].map(([k, rs]) => (
            <div key={k}>
              <b>{k}</b>
              <ul>
                {[...rs].map((r) => (
                  <li key={r}>{r}</li>
                ))}
              </ul>
            </div>
          ))
        ) : (
          <div className="dim">none</div>
        )}
      </div>
      <div className="act-col">
        <h4>Hypothetical, not selected</h4>
        {candidate.length ? kinds(candidate).map((k) => <div key={k}>{k}</div>) : <div className="dim">none</div>}
      </div>
    </div>
  )
}

