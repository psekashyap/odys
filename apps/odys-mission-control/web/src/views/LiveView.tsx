// The live episode (`odys ui up` while `odys run` runs: ?view=live&live=ep-…). Brain-safe only: the newest live view's
// world, the Brain's own sealed live decisions (reasoning and evidence), the live loop's rows, the approval requests and
// the governed operations of this one episode. No fault, target or evaluator truth is read here; the post-seal verdict is
// the evaluator's scorecard, shown only on the evaluator origin once the episode is sealed.
import { useMemo, useState } from 'react'
import { LIVE_DECISION_ROUTE, LIVE_ROUTE, LIVE_WORLD_ROUTE, SCORECARDS_ROUTE, type Schemas } from '../api/client'
import { awaitingApproval, brainSummary, brainSummaryAwaiting } from '../lib/liveWording'
import { BrainThoughts, DecisionTimeline, LiveSparklines, LiveTimeline, useLiveSeries, type LiveSeries } from '../components/LivePanels'
import { useApprovals, useLiveRecords, useODYS } from '../api/hooks'
import { useApp } from '../app/context'
import { Loading, Panel } from '../components/DataState'
import { LiveObservations, LiveOperations } from '../components/Odys'
import { Approvals } from '../components/Remediation'
import { Graph } from '../components/ReplayWorld'
import { useMission } from '../state/mission'

interface LiveDecision {
  episode: string
  seq: number
  sha256: string
  record: {
    decision_id: string
    decided_at: string
    outcome: { kind: string; selected_action_id: string | null; refusal_reason: string | null }
    confidence: { value: number; evidence_grade: string }
    explanation: { summary: string; claims: { claim: string; evidence_ids?: string[] }[]; bundle?: { confidence?: { basis?: string } } }
    hypotheses: { hypothesis_id: string; mechanism: string; status: string; suspected_component?: string; posterior: number; statement?: string }[]
    candidate_actions: { action_id: string; kind: string; target: string; status: string; blast_radius?: { pods?: number; services?: number } }[]
  }
  policy: { tier: string; ttl_s: number; cooldown_s: number } | null
}

const data = <T,>(e: { data?: T } | undefined): T | undefined => (e && 'data' in e ? e.data : undefined)

export default function LiveView() {
  const { scope, evaluator } = useApp()
  const ep = useMission((m) => m.live)
  const [pick, setPick] = useState<number | null>(null)
  if (!ep)
    return (
      <section className="live-view">
        <p className="note">No live episode is named: `odys ui up` prints the live URL while `odys run` runs.</p>
      </section>
    )
  if (evaluator)
    // the evaluator origin: the episode's post-seal verdict only (the live panels are the Brain-safe origin's)
    return (
      <section className="live-view" data-testid="live-view-evaluator">
        <header className="live-head">
          <h1>
            Post-seal verdict <span className="mono">{ep}</span>
          </h1>
          <p className="dim">Evaluator origin: the scorecard of the sealed episode, scored against sealed truth after ODYS&apos;s decisions were sealed.</p>
        </header>
        <PostSealVerdict ep={ep} />
      </section>
    )
  return (
    <section className="live-view" data-testid="live-view">
      <header className="live-head">
        <h1>
          Live episode <span className="mono">{ep}</span>
        </h1>
        <p className="dim">Brain-safe: live views of the world and ODYS&apos;s own records, read every 5 s. No fault, target or evaluator truth is shown while the episode runs.</p>
      </header>
      <div className="live-grid">
        <LiveWorld scope={scope} ep={ep} />
        <LiveReasoning scope={scope} ep={ep} seq={pick} onLatest={() => setPick(null)} />
      </div>
      <DecisionTimeline scope={scope} ep={ep} />
      <Approvals scope={scope} episode={ep} />
      <LiveTimeline scope={scope} ep={ep} />
      <LiveSparklines scope={scope} ep={ep} />
      <BrainThoughts scope={scope} ep={ep} onPick={setPick} />
      <LiveObservations scope={scope} episode={ep} latest={8} onPick={setPick} />
      <LiveOperations scope={scope} episode={ep} />
    </section>
  )
}

function suspectsOf(d: LiveDecision | undefined) {
  const m = new Map<string, { status: string; mechanism: string; posterior: number }>()
  for (const h of d?.record.hypotheses ?? []) {
    const svc = h.suspected_component?.split('/')[0]
    if (svc && (h.status === 'LEADING' || h.status === 'SUPPORTED') && !m.has(svc)) m.set(svc, { status: h.status, mechanism: h.mechanism, posterior: h.posterior })
  }
  return m
}

function LiveWorld({ scope, ep }: { scope: string; ep: string }) {
  const route = `${LIVE_WORLD_ROUTE}?episode=${encodeURIComponent(ep)}`
  const q = useLiveRecords<Schemas['ODYSReplayWorld']>(scope, route)
  const dq = useLiveRecords<LiveDecision>(scope, `${LIVE_DECISION_ROUTE}?episode=${encodeURIComponent(ep)}`)
  const w = data(q.data as { data?: Schemas['ODYSReplayWorld'] })
  const suspects = useMemo(() => suspectsOf(data(dq.data as { data?: LiveDecision })), [dq.data])
  const series = data(useLiveSeries(scope, ep).data as { data?: LiveSeries })
  const [sel, setSel] = useState<string | null>(null)
  const failing = w?.services.filter((s) => s.errors > 0 || s.symptoms.includes('PODS_NOT_READY')).map((s) => s.service) ?? []
  return (
    <Panel
      title="World now"
      subtitle={w ? `The newest live view (${w.window.end}): requests and 5xx errors of each service over its last 60 s` : 'The newest Brain-safe live view of the episode'}
      env={q.data}
      testId="live-world"
    >
      {w ? (
        <>
          <p className={`live-status ${failing.length ? 'bad' : 'ok'}`} data-testid="live-world-status">
            {failing.length ? `Failing now: ${failing.join(', ')}` : 'No service is failing in the last 60 s'}
          </p>
          <Graph w={w} suspects={suspects} sel={sel} onSel={setSel} route={route} live />
          <p className="note dim" data-testid="live-topology-note">
            No calls are drawn: live views carry no traces (traces {series?.traces_status ?? 'MISSING'}), so during the episode neither the Brain nor this view knows
            which service calls which. The Brain&apos;s call-edge set is empty while live, so its &quot;leaf dependency (nothing below it)&quot; wording means it saw no callees.
            Each service&apos;s own datastores and queues are listed under Service metrics.
          </p>
        </>
      ) : (
        <Loading label="Waiting for the first live view" />
      )}
    </Panel>
  )
}

function LiveReasoning({ scope, ep, seq, onLatest }: { scope: string; ep: string; seq: number | null; onLatest: () => void }) {
  const route = `${LIVE_DECISION_ROUTE}?episode=${encodeURIComponent(ep)}${seq ? `&seq=${seq}` : ''}`
  const q = useLiveRecords<LiveDecision>(scope, route)
  const d = data(q.data as { data?: LiveDecision })
  const r = d?.record
  const lead = r?.hypotheses.find((h) => h.status === 'LEADING')
  const sel = r?.candidate_actions.find((a) => a.action_id === r.outcome.selected_action_id)
  const models = (r?.explanation.bundle?.confidence?.basis ?? '').includes('MODELS')
  // did governance let the connector execute this decision's action (at this window or a later one of the episode)?
  const lq = useLiveRecords<Schemas['ODYSLiveSet']>(scope, LIVE_ROUTE)
  const obs = data(lq.data as { data?: Schemas['ODYSLiveSet'] })?.observations
  const decided = data(useApprovals(scope).data as { data?: Schemas['ODYSApprovalSet'] })?.decided
  const executed = !!(
    d &&
    sel &&
    obs?.some((o) => {
      const g = (o.governance ?? {}) as { executed?: boolean; action?: { action_id?: string } | null }
      return o.episode_ref === ep && o.seq >= d.seq && g.executed === true && g.action?.action_id === sel.action_id
    })
  )
  // a HIGH request of this decision's action is open: not executed, requested, and no person has answered it yet
  const awaiting =
    !executed &&
    !!sel &&
    !!obs?.some((o) => {
      const g = (o.governance ?? {}) as Parameters<typeof awaitingApproval>[0] & { action?: { action_id?: string } | null; decision_hash?: string | null }
      return o.episode_ref === ep && g?.action?.action_id === sel.action_id && awaitingApproval(g) !== null && !decided?.some((x) => x.decision_hash === g?.decision_hash)
    })

  return (
    <Panel
      title="Brain reasoning"
      subtitle={d ? `Live window ${d.seq}${seq ? ' (picked)' : ' (newest)'} · decided ${r?.decided_at} · sealed ${d.sha256.slice(0, 12)}` : "The Brain's own sealed live decision"}
      env={q.data}
      testId="live-reasoning"
      actions={
        seq ? (
          <button type="button" className="btn small ghost" onClick={onLatest}>
            follow newest
          </button>
        ) : undefined
      }
    >
      {r ? (
        <div className="live-reasoning">
          <div className="reason-row">
            <span className={`tag outcome-${r.outcome.kind.toLowerCase()}`}>{r.outcome.kind.replace(/_/g, ' ')}</span>
            {sel ? (
              <span className="reason-action">
                <b>{sel.kind}</b> <span className="mono">{sel.target}</span> {d?.policy ? <span className={d.policy.tier === 'HIGH' ? 'tier-high' : 'tier-low'}>{d.policy.tier}</span> : null}
              </span>
            ) : null}
          </div>
          {lead ? (
            <p className="reason-lead">
              Leading: <b>{lead.mechanism.replace(/_/g, ' ').toLowerCase()}</b> at <span className="mono">{lead.suspected_component ?? '-'}</span> · posterior {lead.posterior.toFixed(2)}
            </p>
          ) : null}
          <p className="reason-conf">
            Confidence {r.confidence.value.toFixed(2)} · evidence {r.confidence.evidence_grade}
            {models ? <span className="dim"> · model scores are advisory (ADVISE)</span> : null}
          </p>
          <p className="reason-summary">{awaiting ? brainSummaryAwaiting(r.explanation.summary) : brainSummary(r.explanation.summary, executed)}</p>
          <ul className="reason-claims">
            {r.explanation.claims.slice(0, 4).map((c, i) => (
              <li key={i}>{c.claim}</li>
            ))}
          </ul>
        </div>
      ) : (
        <Loading label="Waiting for the first live decision" />
      )}
    </Panel>
  )
}

interface CardLive {
  verdict?: string
  brain_credited_for_recovery?: boolean
  best_action?: { action?: string; tier?: string; recovery?: string; recovery_s?: number; attribution?: string } | null
  approvals?: { answer?: string; wait_s?: number }[]
}

// The post-seal verdict: the evaluator's scorecard of this episode (evaluator origin only, after the seal).
function PostSealVerdict({ ep }: { ep: string }) {
  const q = useODYS<Schemas['ODYSScorecardSet']>('evaluator', SCORECARDS_ROUTE)
  const set = data(q.data as { data?: Schemas['ODYSScorecardSet'] })
  const card = set?.episodes.find((c) => c.episode_id === ep)
  const live = (card?.record as { live?: CardLive } | undefined)?.live
  const b = live?.best_action
  return (
    <Panel title="Post-seal verdict" subtitle="The evaluator's scorecard, scored against sealed truth after the decisions were sealed" env={q.data} testId="live-postseal">
      {!card ? (
        <p className="note dim">No scorecard yet: the verdict appears once the episode is sealed and evaluated (`odys ui up` again after the run).</p>
      ) : (
        <div className={`postseal ${live?.brain_credited_for_recovery ? 'credited' : ''}`} data-testid="postseal-verdict">
          <p className="postseal-main">
            {b?.recovery === 'RECOVERED' ? `Recovered in ${b.recovery_s} s` : (b?.recovery ?? 'no action')}
            {live?.brain_credited_for_recovery ? ' · credited to ODYS' : ' · not credited'}
          </p>
          <p className="dim">
            {b ? `${b.action} (${b.tier}) · attribution ${b.attribution}` : ''} · scorecard verdict {live?.verdict ?? '-'}
            {live?.approvals?.length ? ` · approval ${live.approvals[0]?.answer} after ${live.approvals[0]?.wait_s} s` : ''}
          </p>
        </div>
      )}
    </Panel>
  )
}
