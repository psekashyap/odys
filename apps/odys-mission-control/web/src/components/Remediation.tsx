// Live remediation (LIVE): the approvals of HIGH remediation actions and the
// connector's answers, read by the server from the remediation connector on
// its own host when the request arrives and verified there (the approval
// records' binding to their requests, the journal's hash chain). A request is
// approved or denied on the host with the command shown,
// `./odys approve|deny <decision_hash>`, as the OS user who runs it, or here
// when the Brain server enabled approve/deny for the session `./odys ui`
// started and this tab carries its token: the server then runs that same
// command. The approval expires at the action's TTL and authorizes at most
// one execution.
//
// Scorecards: the evaluator's episode and campaign scorecards
// (factory/decision_eval.py), as the evaluator server verified and
// serves them on /api/v1/evaluator/odys/scorecards.
import { useQueryClient } from '@tanstack/react-query'
import { useEffect, useState } from 'react'
import {
  ApiError,
  approvalToken,
  APPROVALS_ROUTE,
  captureApprovalToken,
  decideApproval,
  forgetApprovalToken,
  LIVE_DECISION_ROUTE,
  LIVE_EPISODE_ROUTE,
  SCORECARDS_ROUTE,
  setApprovalToken,
  type Envelope,
  type Schemas,
} from '../api/client'
import { useApprovals, useLiveEpisode, useLiveRecords, useODYS } from '../api/hooks'
import { Failure, Loading, Panel } from './DataState'
import { ProvChip, provenanceOf } from './Provenance'
import { brainSummaryAwaiting } from '../lib/liveWording'
import { scenarioAlias, scenarioName } from '../lib/scenarios'

// the URL `./odys ui` printed carries the session token: taken into this tab's
// session when the app loads, before the address bar is rewritten
captureApprovalToken()

const data = <T,>(e: Envelope<T> | undefined): T | undefined => (e && 'data' in e ? e.data : undefined)
const short = (s: string | null | undefined) => (s ? s.slice(0, 12) : '-')

function LiveChip({ env }: { env: Envelope<unknown> | undefined }) {
  const p = provenanceOf(env?.state)
  return p ? <ProvChip kind={p} /> : null
}

export function Approvals({ scope, episode }: { scope: string; episode?: string | null }) {
  const q = useApprovals(scope)
  const all = data(q.data)
  // the live episode view: only this episode's requests and decisions (a request names its world namespace arena-<episode>)
  const set = (() => {
    if (!all || !episode) return all
    const pending = all.pending.filter((p) => p.episode === episode)
    const decided = all.decided.filter((d) => d.summary.includes(`arena-${episode}`))
    return { ...all, pending, decided, no_requests_yet: all.no_requests_yet || (pending.length === 0 && decided.length === 0) }
  })()
  return (
    <Panel
      title="Pending approvals"
      subtitle="HIGH remediation actions (rollback, terminate DB connections, anything destructive) wait here for a person. An approval is bound to one decision hash, expires at the action's TTL and authorizes one execution. LOW actions run automatically within the policy's caps."
      env={q.data}
      actions={<LiveChip env={q.data} />}
      testId="odys-approvals"
    >
      {q.error ? <Failure error={q.error} /> : null}
      {!q.data && !q.error ? <Loading /> : null}
      {set ? <ApprovalList set={set} scope={scope} episode={episode ?? null} /> : null}
    </Panel>
  )
}

const REFUSAL_TEXT: Record<string, string> = {
  approvals_read_only: 'This server only shows approvals. Decide on the host with the command shown.',
  forbidden_token: 'The session token was not accepted: open the URL that ./odys ui printed for the running server.',
  forbidden_origin: 'The request did not come from this server\u2019s own origin.',
  forbidden_listener: 'Approve/deny is served on a loopback connection only.',
  no_session_token: 'This tab has no session token: open the URL that ./odys ui printed.',
  not_pending: 'Nothing is pending for this decision hash any more.',
  refused: 'The approvals writer refused the decision (already decided or expired).',
  not_recorded: 'The decision could not be recorded on the server.',
  bad_request: 'The decision was refused as malformed (the reason is printable text of at most 500 characters, not starting with -).',
}

function ApprovalList({ set, scope, episode }: { set: Schemas['ODYSApprovalSet']; scope: string; episode: string | null }) {
  const [token, setToken] = useState<string | null>(() => approvalToken())
  const canDecide = set.decisions_enabled && token !== null
  return (
    <div>
      <p className="note dim" data-testid="approvals-mode">
        {canDecide
          ? 'Approve or deny here for this session: the server records it with ./odys approve|deny, as the OS user running Mission Control. The command next to each request does the same on the host.'
          : set.decisions_enabled
            ? 'Approve/deny is enabled for the session ./odys ui started: open the URL it printed (it carries the session token), or decide on the host with the command next to each request.'
            : 'Mission Control only shows approvals here. Approve or deny on the host, as yourself, with the command next to each request.'}
      </p>
      {set.decisions_enabled && token === null ? <UnlockDecisions onUnlocked={() => setToken(approvalToken())} /> : null}
      {set.pending.length === 0 ? (
        <p className="note dim" data-testid="no-pending">
          {set.no_requests_yet ? 'No requests yet: nothing has asked for an approval on this host.' : 'No approval is pending.'}
        </p>
      ) : null}
      {set.pending.length ? (
        <div className="remediation-table-wrap">
          <table className="odys-table">
            <thead>
              <tr>
                <th>Action</th>
                <th>Target</th>
                <th>Decision</th>
                <th>Expires</th>
                <th>Decide</th>
              </tr>
            </thead>
            <tbody>
              {set.pending.map((p) => (
                <PendingRow
                  key={`${p.decision_hash}-${p.round}`}
                  p={p}
                  canDecide={canDecide}
                  scope={scope}
                  episode={episode}
                  onTokenRefused={() => {
                    forgetApprovalToken()
                    setToken(null)
                  }}
                />
              ))}
            </tbody>
          </table>
        </div>
      ) : null}
      {set.decided.length ? (
        <details className="odys-decided">
          <summary>
            <b>Decided</b> <span className="dim">· latest {set.decided.length}</span>
          </summary>
          <table className="odys-table">
            <tbody>
              {set.decided.map((d) => (
                <tr key={`${d.decision_hash}-${d.round}`} data-verdict={d.verdict}>
                  <td>
                    <b>{d.verdict}</b>
                  </td>
                  <td>{d.summary}</td>
                  <td>
                    {d.approver} <span className="dim">({d.approver_kind}{(d as { channel?: string }).channel ? ` · via ${(d as { channel?: string }).channel}` : ''})</span>
                    {d.source ? (
                      <div className="dim" data-source={d.source}>
                        source: {d.source}
                      </div>
                    ) : null}
                    {d.reason ? <div className="dim">{d.reason}</div> : null}
                  </td>
                  <td className="mono">
                    {d.decided_at}
                    <div className="dim">valid until {d.expires_at}</div>
                  </td>
                  <td className="mono">
                    <code title={d.decision_hash}>{short(d.decision_hash)}</code>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </details>
      ) : null}
    </div>
  )
}

function PendingRow({
  p,
  canDecide,
  scope,
  episode,
  onTokenRefused,
}: {
  p: Schemas['ODYSApprovalRequest']
  canDecide: boolean
  scope: string
  episode: string | null
  onTokenRefused?: () => void
}) {
  const qc = useQueryClient()
  const [reason, setReason] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [open, setOpen] = useState(false)
  const decide = async (verdict: 'approve' | 'deny'): Promise<boolean> => {
    setBusy(true)
    setError(null)
    try {
      await decideApproval(p.decision_hash, verdict, reason)
      return true
    } catch (e) {
      const code = e instanceof ApiError ? e.code : 'error'
      setError(REFUSAL_TEXT[code] ?? `Refused: ${code}`)
      if (code === 'forbidden_token' || code === 'no_session_token') onTokenRefused?.()
      return false
    } finally {
      setBusy(false)
      await qc.invalidateQueries({ queryKey: [scope, APPROVALS_ROUTE] })
      await qc.invalidateQueries({ predicate: (x) => typeof x.queryKey[1] === 'string' && x.queryKey[1].startsWith(LIVE_EPISODE_ROUTE) })
    }
  }
  return (
    <tr className="approval-row" data-decision-hash={p.decision_hash} data-tier={p.tier}>
      <td>
        <b>{p.action.type}</b> <span className={p.tier === 'HIGH' ? 'tier-high' : 'dim'}>{p.tier}</span>
        {p.action.params !== '{}' ? <div className="dim mono">{p.action.params}</div> : null}
      </td>
      <td className="mono">{p.target}</td>
      <td>
        <code>{p.decision_id}</code> <span className="dim">{p.episode}</span>
        <div className="dim">{p.incident}</div>
        <div className="dim">
          hash <code title={p.decision_hash}>{short(p.decision_hash)}</code> · round {p.round}
        </div>
      </td>
      <td className="mono">
        {p.expires_at}
        <div className="dim">TTL {p.ttl_s} s</div>
      </td>
      <td className="approval-commands">
        {canDecide ? (
          <div className="approval-actions">
            <button type="button" className="btn primary review-btn" disabled={busy} onClick={() => setOpen(true)} data-testid="review-approval">
              Review and decide…
            </button>
          </div>
        ) : null}
        {open ? (
          <ApprovalModal
            p={p}
            scope={scope}
            episode={episode ?? p.episode}
            reason={reason}
            onReason={setReason}
            busy={busy}
            error={error}
            onDecide={(v) => decide(v)}
            onClose={() => setOpen(false)}
          />
        ) : null}
        {error ? (
          <div className="approval-error" role="alert">
            {error}
          </div>
        ) : null}
        <code data-command="approve">./odys approve {p.decision_hash}</code>
        <code className="dim" data-command="deny">
          ./odys deny {p.decision_hash}
        </code>
      </td>
    </tr>
  )
}

export function LiveEpisode({ scope }: { scope: string }) {
  const [filter, setFilter] = useState('')
  const episode = /^[A-Za-z0-9._-]{1,128}$/.test(filter) ? filter : null
  const q = useLiveEpisode(scope, episode)
  const set = data(q.data)
  return (
    <Panel
      title="Live episode"
      subtitle="The remediation connector's answers, newest first, from its hash-chained journal: verified entry by entry by the server when this view refreshes. Mode, tier, reasons and whether the action executed are the connector's own."
      env={q.data}
      actions={
        <>
          <input
            className="live-filter"
            aria-label="Episode"
            placeholder="episode (all)"
            value={filter}
            onChange={(e) => setFilter(e.target.value.trim())}
          />
          <LiveChip env={q.data} />
        </>
      }
      testId="odys-live-episode"
    >
      {q.error ? <Failure error={q.error} /> : null}
      {!q.data && !q.error ? <Loading /> : null}
      {set ? (
        <div>
          <p className="note dim">
            Mode <b>{set.mode || 'not answered yet'}</b> · {set.pending_approvals} pending approval{set.pending_approvals === 1 ? '' : 's'} ·{' '}
            {set.journal.configured ? (
              <>
                journal {set.journal.entries} entries, head <code title={set.journal.head}>{short(set.journal.head)}</code>
              </>
            ) : (
              'no connector journal configured'
            )}
          </p>
          {set.decisions.length === 0 ? <p className="note dim">No decision was answered{set.episode ? ` for ${set.episode}` : ''}.</p> : null}
          {set.decisions.length ? (
            <div className="remediation-table-wrap">
              <table className="odys-table">
                <thead>
                  <tr>
                    <th>#</th>
                    <th>Decision</th>
                    <th>Action</th>
                    <th>Answer</th>
                    <th>Executed</th>
                  </tr>
                </thead>
                <tbody>
                  {set.decisions.map((d) => (
                    <tr key={d.audit_seq} data-status={d.status} data-executed={String(d.executed)}>
                      <td>{d.audit_seq}</td>
                      <td>
                        <code>{d.decision_id}</code> <span className="dim">{d.episode}</span>
                        <div className="dim">{d.incident}</div>
                        <div className="dim mono">{d.answered_at}</div>
                      </td>
                      <td>
                        <b>{d.action}</b> <span className={d.tier === 'HIGH' ? 'tier-high' : 'dim'}>{d.tier}</span>
                        <div className="mono">{d.target}</div>
                      </td>
                      <td>
                        <b>{d.status}</b> <span className="dim">{d.final_outcome}</span>
                        <div className="dim">
                          {d.requested_mode} → {d.effective_mode}
                        </div>
                        {d.reasons.length ? (
                          <div className="dim">
                            {d.reasons.map((r) => (
                              <code key={r}>{r} </code>
                            ))}
                          </div>
                        ) : null}
                      </td>
                      <td>{d.executed ? (d.execution_ok ? 'executed' : 'executed, failed') : 'not executed'}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : null}
        </div>
      ) : null}
    </Panel>
  )
}

type EpisodeScorecard = Schemas['ODYSEpisodeScorecard']
type CampaignScorecard = Schemas['ODYSCampaignScorecard']

const obj = (v: unknown): Record<string, unknown> => (v && typeof v === 'object' && !Array.isArray(v) ? (v as Record<string, unknown>) : {})
const text = (v: unknown): string => (typeof v === 'string' || typeof v === 'number' || typeof v === 'boolean' ? String(v) : '-')

/** what an episode scorecard record says per dimension (decision_eval.py episode_scorecard), as recorded */
export function scorecardDimensions(record: unknown): { detection: string; diagnosis: string; recovery: string; leakage: string } {
  const r = obj(record)
  return {
    detection: text(obj(r.detection).verdict),
    diagnosis: text(obj(r.diagnosis).final),
    recovery: text(obj(r.remediation).episode_recovery),
    leakage: text(obj(r.leakage).status),
  }
}

/** the per-scenario rows of a campaign scorecard record (per_scenario: {scenario: {episodes, verdicts}}), as recorded */
export function campaignScenarios(record: unknown): { scenario: string; episodes: number; verdicts: [string, number][] }[] {
  return Object.entries(obj(obj(record).per_scenario)).map(([scenario, v]) => ({
    scenario,
    episodes: typeof obj(v).episodes === 'number' ? (obj(v).episodes as number) : 0,
    verdicts: Object.entries(obj(obj(v).verdicts)).filter((x): x is [string, number] => typeof x[1] === 'number'),
  }))
}

const verdictList = (v: [string, number][]) => (v.length ? v.map(([k, n]) => `${k} ${n}`).join(' · ') : '-')

// The evaluator scorecards decision_eval.py writes: SCORECARD.json per
// evaluated episode and CAMPAIGN-SCORECARD.json per run, verified and served by
// the evaluator server (evaluator only) on /api/v1/evaluator/odys/scorecards.
export function Scorecards({ enabled, episode }: { enabled: boolean; episode: string | null }) {
  const q = useODYS<Schemas['ODYSScorecardSet']>(enabled ? 'evaluator' : 'none', enabled ? SCORECARDS_ROUTE : null)
  const set = data(q.data)
  return (
    <section className="odys-section" aria-label="Scorecards">
      <div className="section-head">
        <h2>Scorecards</h2>
        <p>
          Evaluator verdicts from the scorecards <code>decision_eval.py</code> writes (<code>SCORECARD.json</code> per episode,{' '}
          <code>CAMPAIGN-SCORECARD.json</code> per run), scored against sealed truth after the decisions were sealed and verified by the evaluator server.
        </p>
      </div>
      {!enabled ? <p className="note dim">Served only by the evaluator server to an authenticated evaluator.</p> : null}
      {enabled ? (
        <div className="scorecard-grid">
          <Panel title="Episode scorecards" subtitle="Per episode: the verdict, its reasons and what the scorecard records per dimension." env={q.data} testId="scorecard-episodes">
            {q.error ? <Failure error={q.error} /> : null}
            {!q.data && !q.error ? <Loading /> : null}
            {set ? <EpisodeScorecards cards={set.episodes} episode={episode} /> : null}
          </Panel>
          <Panel title="Campaign scorecards" subtitle="Per run: the episode scorecards counted per verdict and scenario." env={q.data} testId="scorecard-campaigns">
            {q.error ? <Failure error={q.error} /> : null}
            {!q.data && !q.error ? <Loading /> : null}
            {set ? <CampaignScorecards cards={set.campaigns} /> : null}
          </Panel>
        </div>
      ) : null}
      {set && set.refusals.length ? (
        <p className="note dim" data-testid="scorecard-refusals">
          {set.refusals.length} scorecard file(s) refused by the evaluator server: {set.refusals.map((r) => `${r.file} (${r.code})`).join(', ')}
        </p>
      ) : null}
    </section>
  )
}

function EpisodeScorecards({ cards, episode }: { cards: EpisodeScorecard[]; episode: string | null }) {
  if (cards.length === 0) return <p className="note dim">No episode scorecard for the episodes served here.</p>
  return (
    <div className="remediation-table-wrap">
      <table className="odys-table">
        <thead>
          <tr>
            <th>Episode</th>
            <th>Verdict</th>
            <th>Detection</th>
            <th>Diagnosis</th>
            <th>Recovery</th>
            <th>Leakage</th>
          </tr>
        </thead>
        <tbody>
          {cards.map((c) => {
            const d = scorecardDimensions(c.record)
            return (
              <tr
                key={c.file_sha256}
                data-episode={c.episode_id}
                data-verdict={c.verdict}
                data-data-state={c.data_state}
                aria-current={c.episode_id === episode ? 'true' : undefined}
              >
                <td>
                  <code>{c.episode_id}</code>{' '}
                  <span className="dim" title={scenarioAlias(c.scenario)}>
                    {scenarioName(c.scenario)}
                  </span>
                  <div className="dim">
                    {c.data_state} · {c.decisions} decision{c.decisions === 1 ? '' : 's'} · blinding {c.blinding ?? '-'} · sealed before truth{' '}
                    {c.sealed_before_truth === null ? '-' : c.sealed_before_truth ? 'yes' : 'no'}
                  </div>
                </td>
                <td>
                  <b>{c.verdict}</b>
                  {c.reasons.length ? <div className="dim">{c.reasons.join('; ')}</div> : null}
                </td>
                <td>{d.detection}</td>
                <td>{d.diagnosis}</td>
                <td>{d.recovery}</td>
                <td>{d.leakage}</td>
              </tr>
            )
          })}
        </tbody>
      </table>
    </div>
  )
}

function CampaignScorecards({ cards }: { cards: CampaignScorecard[] }) {
  if (cards.length === 0) return <p className="note dim">No campaign scorecard is served beside these episode scorecards.</p>
  return (
    <div>
      {cards.map((c) => {
        const verdicts = Object.entries(c.verdicts) as [string, number][]
        const scenarios = campaignScenarios(c.record)
        return (
          <div key={c.file_sha256} className="campaign-scorecard" data-campaign-file={c.file} data-data-state={c.data_state}>
            <p className="note">
              <b>{c.episodes}</b> episode{c.episodes === 1 ? '' : 's'}, <b>{c.evaluable}</b> evaluable · pass rate{' '}
              <b data-testid="campaign-pass-rate">{c.pass_rate === null ? '-' : `${Math.round(c.pass_rate * 1000) / 10}%`}</b> · {verdictList(verdicts)}
              {c.unreadable_scorecards.length ? <span className="dim"> · {c.unreadable_scorecards.length} unreadable</span> : null}
            </p>
            {scenarios.length ? (
              <table className="odys-table">
                <thead>
                  <tr>
                    <th>Scenario</th>
                    <th>Episodes</th>
                    <th>Verdicts</th>
                  </tr>
                </thead>
                <tbody>
                  {scenarios.map((x) => (
                    <tr key={x.scenario} data-scenario={x.scenario}>
                      <td title={scenarioAlias(x.scenario)}>{scenarioName(x.scenario)}</td>
                      <td>{x.episodes}</td>
                      <td>{verdictList(x.verdicts)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            ) : null}
            <div className="dim mono">
              {c.file} · <code title={c.content_sha256}>{short(c.content_sha256)}</code>
            </div>
          </div>
        )
      })}
    </div>
  )
}

interface LiveDecisionAnswer {
  episode: string
  seq: number
  sha256: string
  record: {
    decision_id: string
    confidence: { value: number; evidence_grade: string }
    explanation: { summary: string; claims: { claim: string }[]; bundle?: { confidence?: { basis?: string } } }
    outcome: { selected_action_id: string | null }
    candidate_actions: { action_id: string; kind: string; target: string; blast_radius?: { pods?: number; services?: number }; reversible?: boolean }[]
  }
  policy: { tier: string; ttl_s: number; cooldown_s: number; max_pods: number | null; policy_file: string } | null
}

function useCountdown(until: string): number {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(t)
  }, [])
  return Math.max(0, Math.round((Date.parse(until) - now) / 1000))
}

// ApprovalModal: an in-page dialog (no browser dialog) with what a person needs to decide one HIGH request: the action and
// target, the Brain's own reasoning and evidence (its sealed live decision), its confidence, the blast radius, TTL and
// cooldown, the expiry countdown and the decision hash. The decision is written by the server with `./odys approve|deny`.
function ApprovalModal({
  p,
  scope,
  episode,
  reason,
  onReason,
  busy,
  error,
  onDecide,
  onClose,
}: {
  p: Schemas['ODYSApprovalRequest']
  scope: string
  episode: string
  reason: string
  onReason: (r: string) => void
  busy: boolean
  error: string | null
  onDecide: (v: 'approve' | 'deny') => Promise<boolean>
  onClose: () => void
}) {
  const route = `${LIVE_DECISION_ROUTE}?episode=${encodeURIComponent(episode)}&decision_id=${encodeURIComponent(p.decision_id)}`
  const q = useLiveRecords<LiveDecisionAnswer>(scope, route)
  const d = q.data && 'data' in q.data ? q.data.data : undefined
  const left = useCountdown(p.expires_at)
  const sel = d?.record.candidate_actions.find((a) => a.action_id === d.record.outcome.selected_action_id)
  const basis = d?.record.explanation.bundle?.confidence?.basis ?? ''
  useEffect(() => {
    const k = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose()
    }
    window.addEventListener('keydown', k)
    return () => window.removeEventListener('keydown', k)
  }, [onClose])
  return (
    <div className="modal-backdrop" onClick={onClose}>
      <div className="modal" role="dialog" aria-modal="true" aria-labelledby="approval-title" onClick={(e) => e.stopPropagation()} data-testid="approval-modal">
        <h2 id="approval-title">
          <span className="tier-high">HIGH</span> {p.action.type} <span className="mono">{p.target}</span>
        </h2>
        <div className={`countdown ${left < 60 ? 'urgent' : ''}`} data-testid="approval-countdown">
          expires in {Math.floor(left / 60)}:{String(left % 60).padStart(2, '0')} <span className="dim">({p.expires_at})</span>
        </div>
        <dl className="modal-facts">
          <dt>Blast radius</dt>
          <dd>
            {sel?.blast_radius ? `${sel.blast_radius.pods ?? '?'} pod · ${sel.blast_radius.services ?? '?'} service` : '-'}
            {sel ? (sel.reversible ? ' · reversible' : ' · not reversible') : ''}
            {d?.policy?.max_pods !== undefined && d?.policy?.max_pods !== null ? <span className="dim"> (policy max {d.policy.max_pods} pod)</span> : null}
          </dd>
          <dt>TTL · cooldown</dt>
          <dd>
            TTL {p.ttl_s} s{d?.policy ? ` · cooldown ${d.policy.cooldown_s} s after execution` : ''} <span className="dim">{d?.policy ? `(${d.policy.policy_file})` : ''}</span>
          </dd>
          <dt>Brain confidence</dt>
          <dd>
            {d ? `${d.record.confidence.value.toFixed(2)} · evidence ${d.record.confidence.evidence_grade}` : '-'}
            {basis.includes('MODELS') ? <span className="dim"> · model contributions are advisory (ADVISE), never the basis of a HIGH action</span> : null}
          </dd>
          <dt>Decision</dt>
          <dd className="mono">
            {p.decision_id} · hash {p.decision_hash.slice(0, 12)}… · round {p.round}
          </dd>
        </dl>
        <h3>The Brain&apos;s reasoning</h3>
        {d ? (
          <>
            <p className="modal-summary">{brainSummaryAwaiting(d.record.explanation.summary)}</p>
            <ul className="modal-claims">
              {d.record.explanation.claims.slice(0, 5).map((c, i) => (
                <li key={i}>{c.claim}</li>
              ))}
            </ul>
            <p className="dim">
              live window {d.seq} · sealed decision <code>{d.sha256.slice(0, 12)}</code> (Brain-safe: no fault or evaluator truth)
            </p>
          </>
        ) : (
          <p className="dim">{q.isLoading ? 'Reading the Brain’s sealed decision…' : 'The sealed live decision is not available here.'}</p>
        )}
        <label className="modal-reason">
          Reason (recorded with the decision)
          <input maxLength={500} value={reason} onChange={(e) => onReason(e.target.value)} disabled={busy} placeholder="optional" autoFocus />
        </label>
        {error ? (
          <div className="approval-error" role="alert">
            {error}
          </div>
        ) : null}
        <div className="modal-buttons">
          <button type="button" className="btn primary big" disabled={busy || left === 0} onClick={() => void onDecide('approve').then((ok) => ok && onClose())} data-testid="modal-approve">
            Approve
          </button>
          <button type="button" className="btn big" disabled={busy || left === 0} onClick={() => void onDecide('deny').then((ok) => ok && onClose())} data-testid="modal-deny">
            Deny
          </button>
          <button type="button" className="btn ghost" onClick={onClose}>
            Cancel
          </button>
        </div>
        <p className="dim">Recorded by the server with ./odys approve|deny (channel mission-control), as the OS user running Mission Control.</p>
      </div>
    </div>
  )
}

/** Unlock decisions for this tab (an SSH tunnel to the server's own origin, or a URL opened without its token): the
 * owner pastes the session token from `./odys ui token`; it is kept for this tab only. An in-page dialog, never a
 * browser prompt. The server checks the token, the origin and a loopback connection on every decision as before. */
export function UnlockDecisions({ onUnlocked }: { onUnlocked: () => void }) {
  const [open, setOpen] = useState(false)
  const [tok, setTok] = useState('')
  const [bad, setBad] = useState(false)
  const submit = () => {
    if (setApprovalToken(tok)) {
      setTok('')
      setOpen(false)
      onUnlocked()
    } else setBad(true)
  }
  return (
    <div className="unlock" data-testid="unlock-decisions">
      <button type="button" className="btn primary" onClick={() => setOpen(true)} data-testid="unlock-open">
        Unlock decisions
      </button>
      <span className="dim"> This tab has no session token: unlock to approve or deny here.</span>
      {open ? (
        <div className="modal-backdrop" onClick={() => setOpen(false)}>
          <div className="modal unlock-modal" role="dialog" aria-modal="true" aria-labelledby="unlock-title" onClick={(e) => e.stopPropagation()} onKeyDown={(e) => e.key === 'Escape' && setOpen(false)}>
            <h2 id="unlock-title">Unlock decisions in this tab</h2>
            <p>
              Paste the approve/deny session token that <code>./odys ui token --approve</code> prints on the host (not the evaluator token of{' '}
              <code>./odys ui token</code>). It is kept for this browser tab only (closing the tab forgets it) and is checked by the server on every decision.
            </p>
            <p className="dim">
              Over an SSH tunnel, forward the same port to the same address (<code>ssh -L 8740:127.0.0.1:8740 …</code>) and open <code>http://127.0.0.1:8740</code>: the
              server accepts decisions only from its own origin on a loopback connection.
            </p>
            <label className="modal-reason">
              <span>Session token</span>
              <input
                type="password"
                autoComplete="off"
                spellCheck={false}
                value={tok}
                autoFocus
                onChange={(e) => {
                  setTok(e.target.value)
                  setBad(false)
                }}
                onKeyDown={(e) => e.key === 'Enter' && submit()}
                data-testid="unlock-token"
                aria-invalid={bad}
              />
            </label>
            {bad ? (
              <p className="approval-error" role="alert">
                That is not a session token (64 hexadecimal characters).
              </p>
            ) : null}
            <div className="modal-actions">
              <button type="button" className="btn primary big" onClick={submit} data-testid="unlock-submit">
                Unlock
              </button>
              <button type="button" className="btn" onClick={() => setOpen(false)}>
                Cancel
              </button>
            </div>
          </div>
        </div>
      ) : null}
    </div>
  )
}
