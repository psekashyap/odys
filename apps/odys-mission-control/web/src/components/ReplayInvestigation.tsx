// The Brain's time-ordered investigation of an incident (contract revision 2
// odys.decision.sequence.v1, or one revision-1 decision), each decision's
// observation cutoff, outcome, leading hypothesis and what changed and why;
// the score admission gate re-run by Mission Control for each decision; the
// governance verdict and its human-approval requirement. Every value is a
// served value (data-src names its route and JSON pointer).
import { useState } from 'react'
import type { Envelope, Schemas } from '../api/client'
import { useODYS } from '../api/hooks'
import { Loading, Panel, StateChip } from './DataState'
import { OdysDecision } from './Odys'
import { ActionSummary, CandidateActions, EvidenceTimeline, RankedHypotheses, useDecisionViews, type DecisionRec } from './ReplayInsight'
import { shortSha, streamKind } from '../lib/format'

const data = <T,>(e: Envelope<T> | undefined): T | undefined => (e && 'data' in e ? e.data : undefined)
const num = (v: number) => (Number.isInteger(v) ? String(v) : v.toFixed(3))

export function OutcomeBadge({ outcome, small = false }: { outcome: string; small?: boolean }) {
  return (
    <span className={`outcome-badge outcome-${outcome.toLowerCase()} ${small ? 'small' : ''}`} data-outcome={outcome}>
      {outcome.replace(/_/g, ' ')}
    </span>
  )
}

export function Investigation({ scope, decisions, sequences }: { scope: string; decisions: Schemas['ODYSDecisionSummary'][]; sequences: Schemas['ODYSSequenceSummary'][] }) {
  const [picked, setPicked] = useState<string | null>(null)
  // the latest decision of the episode is open until another is picked
  const id = picked && decisions.some((d) => d.decision_id === picked) ? picked : (decisions[decisions.length - 1]?.decision_id ?? null)
  return (
    <div className="replay-investigation">
      {sequences.map((s) => (
        <Sequence key={s.sequence_id} scope={scope} id={s.sequence_id} picked={id} onPick={setPicked} />
      ))}
      <Standalone decisions={decisions} sequences={sequences} picked={id} onPick={setPicked} />
      {id ? <DecisionDetail key={id} scope={scope} id={id} /> : <p className="note">No verified decision names this episode.</p>}
    </div>
  )
}

function Standalone({
  decisions,
  sequences,
  picked,
  onPick,
}: {
  decisions: Schemas['ODYSDecisionSummary'][]
  sequences: Schemas['ODYSSequenceSummary'][]
  picked: string | null
  onPick: (id: string) => void
}) {
  // decisions that no listed sequence of this episode names (revision-1
  // decisions, or a sequence whose record is not loaded)
  const incidents = new Set(sequences.map((s) => s.incident_id))
  const rows = decisions.filter((d) => !incidents.has(d.incident_id))
  if (!rows.length) return null
  return (
    <Panel
      title="Decisions without a sequence"
      subtitle="Revision-1 decisions (one decision at detection, no reassessment chain), or decisions whose sequence record is not loaded"
      env={{ state: rows.every((r) => r.data_state === 'REPLAY') ? 'REPLAY' : 'SYNTHETIC' }}
      testId="replay-standalone"
    >
      <ol className="timeline">
        {rows.map((d) => (
          <li key={d.decision_id} className={`tl-step ${picked === d.decision_id ? 'on' : ''}`}>
            <button type="button" className="tl-card" onClick={() => onPick(d.decision_id)} data-testid="replay-step" data-decision={d.decision_id}>
              <div className="tl-head">
                <span className="tl-index">single decision</span>
                <OutcomeBadge outcome={d.outcome} />
                <StateChip state={d.data_state} compact />
              </div>
              <div className="tl-line">
                <span className="dim">decided</span> <span className="mono">{d.decided_at}</span>
              </div>
              <div className="tl-line">
                <span className="dim">leading</span> <code>{d.leading_hypothesis || '—'}</code> · confidence {num(d.confidence)} ({d.evidence_grade})
              </div>
              {d.selected_action ? (
                <div className="tl-line">
                  <span className="dim">recommends</span> <b>{d.selected_action}</b> <span className="dim">(SHADOW: never executed)</span>
                </div>
              ) : null}
            </button>
          </li>
        ))}
      </ol>
    </Panel>
  )
}

function Sequence({ scope, id, picked, onPick }: { scope: string; id: string; picked: string | null; onPick: (id: string) => void }) {
  const q = useODYS<Schemas['ODYSSequenceView']>(scope, `/api/v1/brain/odys/sequences/${encodeURIComponent(id)}`)
  const v = data(q.data)
  const route = q.data?.route ?? ''
  return (
    <Panel
      title={v ? `Incident ${v.summary.incident_id || '(none opened)'}` : 'Incident'}
      subtitle={
        v ? (
          <>
            Sequence <code>{v.summary.sequence_id}</code> · {v.summary.decisions} sealed decisions · chain <b data-testid="replay-sequence-binding">{v.summary.binding}</b> · final:{' '}
            {v.summary.final_reason} · reassess every {v.summary.schedule.reassess_every_s} s, at most {v.summary.schedule.max_reassessments}, horizon{' '}
            {v.summary.schedule.horizon_s} s · {v.summary.brain_name} {v.summary.brain_version}
          </>
        ) : null
      }
      env={q.data}
      testId="replay-sequence"
    >
      {v ? (
        <>
          {v.summary.problems.length ? (
            <ul className="odys-problems">
              {v.summary.problems.map((p) => (
                <li key={p}>{p}</li>
              ))}
            </ul>
          ) : null}
          <ol className="timeline" data-testid="replay-timeline">
            {v.steps.map((s, i) => {
              // a reassessment that changed nothing is one compact line
              const same = s.index > 0 && s.changes && !s.changes.diagnosis_changed && s.changes.action_before === s.changes.action_after && s.changes.outcome_before === s.changes.outcome_after && !s.final
              return same ? (
              <li key={s.decision_sha256} className={`tl-step tl-same ${picked === s.decision_id ? 'on' : ''}`}>
                <button type="button" className="tl-card tl-compact" onClick={() => onPick(s.decision_id)} disabled={!s.loaded} data-testid="replay-step" data-decision={s.decision_id}>
                  <span className="tl-index">#{s.index} reassessment</span>
                  <OutcomeBadge outcome={s.outcome} small />
                  <span className="mono" data-src={`${route}#/data/steps/${i}/data_cutoff`}>cutoff {s.data_cutoff}</span>
                  {s.leading ? <span className="mono">p={num(s.leading.posterior)}</span> : null}
                  <span className="dim">no change since the previous decision</span>
                  <span className="dim">
                    scores admitted {s.scores_admitted} · refused {s.scores_refused}
                  </span>
                  {s.governance ? <span className={`gov-chip gov-${s.governance.toLowerCase()}`} data-governance={s.governance}>governance {s.governance}</span> : null}
                </button>
              </li>
              ) : (
              <li key={s.decision_sha256} className={`tl-step ${picked === s.decision_id ? 'on' : ''}`}>
                <button type="button" className="tl-card" onClick={() => onPick(s.decision_id)} disabled={!s.loaded} data-testid="replay-step" data-decision={s.decision_id}>
                  <div className="tl-head">
                    <span className="tl-index">
                      #{s.index} {s.trigger === 'DETECTION' ? 'detection' : 'reassessment'}
                    </span>
                    <OutcomeBadge outcome={s.outcome} />
                    {s.final ? <span className="tag">final · {s.final_reason}</span> : null}
                  </div>
                  <div className="tl-line">
                    <span className="dim">observation cutoff</span>{' '}
                    <b className="mono" data-src={`${route}#/data/steps/${i}/data_cutoff`}>
                      {s.data_cutoff}
                    </b>
                    {s.decided_at ? <span className="dim mono"> · decided {s.decided_at}</span> : null}
                  </div>
                  {s.leading ? (
                    <div className="tl-line">
                      <span className="dim">leading</span> <b>{s.leading.mechanism}</b> on <code>{s.leading.suspected_component}</code>{' '}
                      <span className="mono" data-src={`${route}#/data/steps/${i}/leading/posterior`}>
                        p={num(s.leading.posterior)}
                      </span>
                      <div className="dim">{s.leading.statement}</div>
                    </div>
                  ) : (
                    <div className="tl-line dim">{s.loaded ? 'no leading hypothesis' : 'decision record not loaded'}</div>
                  )}
                  {s.selected_action ? (
                    <div className="tl-line">
                      <span className="dim">recommends</span> <b>{s.selected_action}</b> <span className="dim">(SHADOW: never executed)</span>
                    </div>
                  ) : null}
                  {s.changes && s.index > 0 ? <Changes c={s.changes} action={s.selected_action} /> : null}
                  <div className="tl-foot">
                    <span>
                      scores admitted <b>{s.scores_admitted}</b> · refused <b>{s.scores_refused}</b>
                    </span>
                    {s.governance ? (
                      <span className={`gov-chip gov-${s.governance.toLowerCase()}`} data-governance={s.governance}>
                        governance {s.governance}
                      </span>
                    ) : null}
                    {s.expires_at ? <span className="dim mono">expires {s.expires_at}</span> : null}
                  </div>
                </button>
              </li>
              )
            })}
          </ol>
        </>
      ) : (
        <Loading />
      )}
    </Panel>
  )
}

function Changes({ c, action }: { c: Schemas['ODYSDecisionChanges']; action: string }) {
  const actionChanged = c.action_before !== c.action_after
  const outcomeChanged = c.outcome_before !== c.outcome_after
  if (!c.diagnosis_changed && !actionChanged && !outcomeChanged) return <div className="tl-change dim">no change since the previous decision</div>
  return (
    <div className="tl-change" data-testid="replay-change">
      <b>What changed:</b>{' '}
      {c.diagnosis_changed ? (
        <span>
          diagnosis <code>{c.leading_before || '—'}</code> → <code>{c.leading_after || '—'}</code>;{' '}
        </span>
      ) : null}
      {outcomeChanged ? (
        <span>
          outcome {c.outcome_before || '—'} → {c.outcome_after};{' '}
        </span>
      ) : null}
      {actionChanged ? <span title={c.action_after}>selected action {c.action_after ? `→ ${action || shortSha(c.action_after)}` : 'withdrawn'}; </span> : null}
      {c.reasons.length ? (
        <ul>
          {c.reasons.map((r) => (
            <li key={r.text}>
              {r.text} <span className="dim">[{r.evidence_ids.join(', ')}]</span>
            </li>
          ))}
        </ul>
      ) : null}
    </div>
  )
}

function DecisionDetail({ scope, id }: { scope: string; id: string }) {
  const q = useODYS<Schemas['ODYSDecisionView']>(scope, `/api/v1/brain/odys/decisions/${encodeURIComponent(id)}`)
  const v = data(q.data)
  return (
    <div className="replay-decision" data-testid="replay-decision">
      {v ? <Cutoff v={v} route={q.data?.route ?? ''} /> : null}
      {v ? <RankedHypotheses v={v} env={q.data} /> : null}
      {v ? <EvidenceTimeline v={v} env={q.data} /> : null}
      {v ? (
        <Panel title="Candidate actions" subtitle="What the Brain considered doing: selected, refused with its reason, or only considered (SHADOW: nothing is executed)" env={q.data} testId="replay-actions">
          <CandidateActions rec={v.record as unknown as DecisionRec} />
        </Panel>
      ) : null}
      <OdysDecision scope={scope} id={id} compact />
      {v ? <Admission v={v} env={q.data} /> : null}
      {v ? <GovernanceCard g={v.governance} env={q.data} /> : null}
    </div>
  )
}

function Cutoff({ v, route }: { v: Schemas['ODYSDecisionView']; route: string }) {
  const r = v.revision2
  return (
    <div className="replay-cutoff" data-testid="replay-cutoff">
      {r.present ? (
        <>
          <span>
            Observation cutoff <b className="mono" data-src={`${route}#/data/revision2/data_cutoff`}>{r.data_cutoff || 'not stated'}</b>
          </span>
          {r.index !== null ? (
            <span>
              {' '}
              · decision #{r.index} ({r.trigger}){r.final ? ` · final: ${r.final_reason}` : ''}
            </span>
          ) : null}
          {r.expires_at ? <span className="mono"> · recommendation expires {r.expires_at}</span> : null}
          {r.sequence_id ? <span> · in verified sequence {r.sequence_id}</span> : null}
        </>
      ) : (
        <span>Revision-1 decision: no explicit observation cutoff, no sequence, no recorded score admission.</span>
      )}
    </div>
  )
}

const GATE_HELP: Record<string, string> = {
  ADMITTED: 'admitted: may be evidence for this decision',
  CUTOFF_UNKNOWN: 'not evaluable: the decision states no data_cutoff',
  NOT_LOADED: 'no verified record with this seal is loaded',
  UNBOUND: 'no binding: nothing says which view, subject or window it describes',
  FUTURE_DATA: 'its window ends, or its inputs were observed, after the cutoff',
  VIEW_MISMATCH: 'bound to another Brain-safe view',
  EPISODE_MISMATCH: 'bound to another episode',
  SUBJECT_MISMATCH: 'describes another subject',
  WINDOW_OUTSIDE_VIEW: 'its window is not inside the view',
  STALE: 'too old at the cutoff',
  DATA_STATE_INCOMPATIBLE: 'another data state (SYNTHETIC never enters REPLAY)',
  ARTIFACT_UNVERIFIED: 'SCORED with an unverified model artifact',
  EXPERIMENTAL_SHADOW_NOT_DECISION_EVIDENCE: 'experimental shadow score (M5_SHADOW_COMPUTATIONAL_PARITY): shown, never decision evidence',
}

export function Admission({ v, env }: { v: Schemas['ODYSDecisionView']; env: Envelope<unknown> | undefined }) {
  const a = v.admission
  const route = env?.route ?? ''
  const [all, setAll] = useState(false)
  const shown = all ? a.entries : a.entries.filter((e) => e.used_by_brain || e.brain_rejection || e.gate !== 'ADMITTED').slice(0, 60)
  return (
    <Panel
      title="Score admission"
      subtitle="Mission Control re-runs the contract admission gate (contracts.score_admission) for this decision and compares it with what the Brain recorded"
      env={env}
      testId="replay-admission"
    >
      <p className="note">
        Gate <b>{a.status}</b>
        {a.cutoff ? (
          <>
            {' '}
            at cutoff <span className="mono">{a.cutoff}</span>
          </>
        ) : null}{' '}
        · admitted <b data-src={`${route}#/data/admission/admitted`}>{a.admitted}</b> · refused <b data-src={`${route}#/data/admission/refused`}>{a.refused}</b> · not
        evaluable {a.not_evaluable} · disagreements with the Brain{' '}
        <b className={a.disagreements ? 'bad' : ''} data-testid="replay-admission-disagreements">
          {a.disagreements}
        </b>
        {a.truncated ? <span className="dim"> · {a.truncated} more not listed</span> : null}
      </p>
      {a.entries.length ? (
        <table className="odys-table" data-testid="replay-admission-table">
          <thead>
            <tr>
              <th>Score</th>
              <th>Subject · window</th>
              <th>Gate</th>
              <th>Brain</th>
              <th>Agreement</th>
            </tr>
          </thead>
          <tbody>
            {shown.map((e) => (
              <tr key={e.score_sha256} data-gate={e.gate} data-agreement={e.agreement} className={e.selected ? 'selected' : ''}>
                <td>
                  <b title={streamKind(e.stream_id) || undefined}>{e.stream_id || '?'}</b> <code title={e.score_sha256}>{e.score_id || shortSha(e.score_sha256)}</code>
                  <div className="dim">{e.status}</div>
                </td>
                <td className="mono">
                  {e.subject ? `${e.subject.kind} ${e.subject.id}` : 'unbound'}
                  {e.window ? (
                    <div className="dim">
                      {e.window.from} → {e.window.to}
                    </div>
                  ) : null}
                </td>
                <td title={e.detail}>
                  <b className={e.gate === 'ADMITTED' ? 'good' : ''}>{e.gate}</b>
                  {e.selected ? <span className="tag">latest per stream and subject</span> : null}
                  <div className="dim">{GATE_HELP[e.gate] ?? e.detail}</div>
                </td>
                <td>{e.used_by_brain ? 'used as evidence' : e.brain_rejection ? <span title={e.brain_detail}>rejected: {e.brain_rejection}</span> : <span className="dim">not listed</span>}</td>
                <td>
                  <span className={`agree agree-${e.agreement.toLowerCase()}`}>{e.agreement}</span>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : (
        <p className="note">The decision cites no score record, and no loaded score describes its view.</p>
      )}
      {a.entries.length > shown.length || all ? (
        <button type="button" className="link-btn" onClick={() => setAll(!all)}>
          {all ? 'Show the relevant entries only' : `Show all ${a.entries.length} entries`}
        </button>
      ) : null}
    </Panel>
  )
}

function GovernanceCard({ g, env }: { g: Schemas['ODYSGovernanceVerdict'] | null; env: Envelope<unknown> | undefined }) {
  if (!g) {
    return (
      <Panel title="Governance" subtitle="odys.governance.verdict.v1" testId="replay-governance-none">
        <p className="note">No verified governance verdict is bound to this decision.</p>
      </Panel>
    )
  }
  return (
    <Panel title="Governance" subtitle={`Verdict ${shortSha(g.verdict_sha256)} · policy ${g.policy_id} v${g.policy_version} · ledger #${g.ledger_seq}`} env={env} testId="replay-governance">
      <GovernanceBody g={g} />
    </Panel>
  )
}

// EXECUTION_TEXT describes the exact recorded values of a governance
// verdict's execution field in plain language. The recorded value stays
// available (title and data-recorded); any other value is shown verbatim.
const C0_NEVER = 'Never executed: governed application remediation is not implemented; the Brain runs in OBSERVE/SHADOW only'
const EXECUTION_TEXT: Record<string, string> = {
  'NEVER: C0 is not implemented': 'Never executed: governed application remediation is not implemented',
  'NEVER: C0 is not implemented; OBSERVE/SHADOW only': C0_NEVER,
  'NEVER: C0 is not implemented; OBSERVE/SHADOW only; every Brain action is hypothetical': `${C0_NEVER}; every Brain action is hypothetical`,
}

function Execution({ value }: { value: string }) {
  const text = EXECUTION_TEXT[value]
  return (
    <p className="note dim" data-testid="replay-governance-execution" data-recorded={value} title={text ? `recorded value: ${value}` : undefined}>
      Execution: {text ?? value}
    </p>
  )
}

function GovernanceBody({ g }: { g: Schemas['ODYSGovernanceVerdict'] }) {
  const approval = g.rules.find((r) => r.rule === 'APPROVAL_REQUIRED')
  return (
    <div className="gov" data-result={g.result}>
      <div className="gov-head">
        <span className={`gov-chip gov-${g.result.toLowerCase()}`} data-testid="replay-governance-result">
          {g.result}
        </span>
        {g.action ? (
          <span>
            <b>{g.action.kind}</b> <span className="mono">{g.action.target}</span>{' '}
            <span className="dim">
              blast radius {g.action.blast_radius_services} service · {g.action.blast_radius_pods} pod
            </span>
          </span>
        ) : (
          <span className="dim">no action selected: nothing to govern</span>
        )}
        {g.disposition ? (
          <span className="tag" data-disposition={g.disposition}>
            {g.disposition.replace(/_/g, ' ').toLowerCase()}
          </span>
        ) : null}
        <span className="dim">effective mode {g.effective_mode}</span>
      </div>
      {g.approval_required ? (
        <div className={`gov-approval ${approval?.result === 'FAIL' ? 'missing' : 'ok'}`} data-testid="replay-approval">
          <b>APPROVAL_REQUIRED</b> ·{' '}
          {approval?.result === 'FAIL'
            ? 'a human approval is required for this action and none was supplied: the action is refused'
            : 'a human approval was required and verified'}
          {approval?.detail && approval.detail !== 'ok' ? <div className="dim">{approval.detail}</div> : null}
        </div>
      ) : null}
      {g.refusals.length ? (
        <ul className="odys-problems">
          {g.refusals.map((r) => (
            <li key={r.rule}>
              <b>{r.rule}</b>: {r.detail}
            </li>
          ))}
        </ul>
      ) : null}
      <details className="gov-rules-fold">
        <summary>
          {g.rules.length} policy rules: {(['FAIL', 'PASS', 'NOT_APPLICABLE'] as const).map((r) => `${g.rules.filter((x) => x.result === r).length} ${r}`).join(' · ')}
        </summary>
      <table className="odys-table gov-rules">
        <thead>
          <tr>
            <th>Rule</th>
            <th>Result</th>
            <th>Detail</th>
          </tr>
        </thead>
        <tbody>
          {g.rules.map((r) => (
            <tr key={r.rule} data-rule={r.rule} data-result={r.result}>
              <td>{r.rule}</td>
              <td>
                <b className={r.result === 'FAIL' ? 'bad' : r.result === 'PASS' ? 'good' : 'dim'}>{r.result}</b>
              </td>
              <td className="dim">{r.detail}</td>
            </tr>
          ))}
        </tbody>
      </table>
      </details>
      {g.budgets.length ? (
        <p className="note">
          Budgets:{' '}
          {g.budgets.map((b) => (
            <span key={b.budget_id} className="mono">
              {b.scope} {b.consumed}/{b.limit}{' '}
            </span>
          ))}
        </p>
      ) : null}
      <Execution value={g.execution} />
    </div>
  )
}

export function Governance({ scope, decisions }: { scope: string; decisions: Schemas['ODYSDecisionSummary'][] }) {
  const q = useODYS<Schemas['ODYSGovernanceSet']>(scope, '/api/v1/brain/odys/governance')
  const set = data(q.data)
  const mine = new Set(decisions.map((d) => d.decision_id))
  const rows = (set?.verdicts ?? []).filter((v) => mine.has(v.decision_id))
  const views = useDecisionViews(
    scope,
    decisions.map((d) => d.decision_id),
  )
  const recs = new Map<string, DecisionRec>()
  for (const v of views) {
    const d = v.data && 'data' in v.data ? v.data.data : undefined
    if (d) recs.set(d.summary.decision_id, d.record as unknown as DecisionRec)
  }
  return (
    <Panel
      title="Governance verdicts for this episode"
      subtitle="Stateful policy between a decision and the connector (OBSERVE/SHADOW only; nothing is executed). Each verdict is stamp-verified and bound by seal to a verified decision."
      env={q.data}
      testId="replay-governance-list"
    >
      {recs.size ? <ActionSummary recs={[...recs.values()]} /> : null}
      <p className="note gov-never" data-testid="replay-execution-never">
        <b>Execution: NEVER.</b> Governance decides what would be allowed; no connector executes anything (OBSERVE/SHADOW only). No remediation exists in this product.
      </p>
      {set ? (
        rows.length ? (
          <div className="gov-list">
            {rows.map((g) => (
              <div key={g.verdict_sha256} className="gov-item" data-testid="replay-governance-item" data-decision={g.decision_id}>
                <div className="gov-item-head">
                  Decision <code>{g.decision_id}</code> <StateChip state={g.data_state as Schemas['State']} compact />{' '}
                  <span className="dim mono">evaluated {g.evaluated_at}</span>
                </div>
                {recs.get(g.decision_id) ? <CandidateActions rec={recs.get(g.decision_id) as DecisionRec} /> : null}
                <GovernanceBody g={g} />
              </div>
            ))}
          </div>
        ) : (
          <p className="note">No verified governance verdict is bound to a decision of this episode.</p>
        )
      ) : (
        <Loading />
      )}
      {set && set.refusals.length ? (
        <details>
          <summary>{set.refusals.length} governance file(s) refused</summary>
          <ul className="odys-problems">
            {set.refusals.map((r, i) => (
              <li key={`${r.file_sha256}-${i}`}>
                <b>{r.code}</b> {r.record_id} {r.problems.join('; ')}
              </li>
            ))}
          </ul>
        </details>
      ) : null}
    </Panel>
  )
}
