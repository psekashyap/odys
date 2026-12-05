// Live remediation (LIVE): the approvals of HIGH remediation actions and the
// connector's answers, read by the server from the remediation connector on
// its own host when the request arrives and verified there (the approval
// records' binding to their requests, the journal's hash chain). Approving
// here writes the connector's own approval record for one decision hash; it
// expires at the action's TTL and authorizes at most one execution.
//
// Scorecards: placeholders for the evaluator's per-episode SCORECARD.json and
// the campaign's CAMPAIGN-SCORECARD.json, naming the evaluator-server
// endpoint each expects. Nothing is computed here.
import { useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { ApiError, APPROVALS_ROUTE, decideApproval, LIVE_EPISODE_ROUTE, type Envelope, type Schemas } from '../api/client'
import { useApprovals, useEvaluatorRoute, useLiveEpisode } from '../api/hooks'
import { Failure, Loading, Panel } from './DataState'
import { ProvChip, provenanceOf } from './Provenance'

const data = <T,>(e: Envelope<T> | undefined): T | undefined => (e && 'data' in e ? e.data : undefined)
const short = (s: string | null | undefined) => (s ? s.slice(0, 12) : '-')

const REFUSAL_TEXT: Record<string, string> = {
  approvals_read_only: 'This server is read-only for approvals (not loopback, or behind an external origin). Approve on the host: ./odys approve <decision_hash>.',
  forbidden_origin: 'The request did not come from this page’s own origin.',
  not_pending: 'Nothing is pending for this decision hash any more.',
  already_decided: 'This request was already decided.',
  request_expired: 'The request expired before it was decided. The connector opens a new one if the decision is proposed again.',
  not_recorded: 'The decision could not be written on the server.',
  bad_request: 'The decision was refused as malformed (the reason must be printable text of at most 500 characters).',
}

function LiveChip({ env }: { env: Envelope<unknown> | undefined }) {
  const p = provenanceOf(env?.state)
  return p ? <ProvChip kind={p} /> : null
}

export function Approvals({ scope }: { scope: string }) {
  const q = useApprovals(scope)
  const set = data(q.data)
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
      {set ? <ApprovalList set={set} scope={scope} /> : null}
    </Panel>
  )
}

function ApprovalList({ set, scope }: { set: Schemas['ODYSApprovalSet']; scope: string }) {
  return (
    <div>
      <p className="note dim">
        {set.writable ? (
          <>
            A decision made here is recorded as <code>mission_control_session</code> by <b>{set.approver}</b>, the account running this server.
          </>
        ) : (
          <>This server is read-only for approvals. Approve or deny on the host with <code>./odys approve|deny &lt;decision_hash&gt;</code>.</>
        )}
      </p>
      {set.pending.length === 0 ? <p className="note dim" data-testid="no-pending">No approval is pending.</p> : null}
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
                <PendingRow key={`${p.decision_hash}-${p.round}`} p={p} writable={set.writable} scope={scope} />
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
                    {d.approver} <span className="dim">({d.approver_kind})</span>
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

function PendingRow({ p, writable, scope }: { p: Schemas['ODYSApprovalRequest']; writable: boolean; scope: string }) {
  const qc = useQueryClient()
  const [reason, setReason] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const decide = async (verdict: 'approve' | 'deny') => {
    setBusy(true)
    setError(null)
    try {
      await decideApproval(p.decision_hash, verdict, reason)
    } catch (e) {
      const code = e instanceof ApiError ? e.code : 'error'
      setError(REFUSAL_TEXT[code] ?? `Refused: ${code}`)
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
      <td>
        {writable ? (
          <div className="approval-actions">
            <input
              aria-label={`Reason for ${p.decision_id}`}
              placeholder="reason (optional)"
              maxLength={500}
              value={reason}
              onChange={(e) => setReason(e.target.value)}
              disabled={busy}
            />
            <button type="button" className="btn small primary" disabled={busy} onClick={() => void decide('approve')}>
              Approve
            </button>
            <button type="button" className="btn small" disabled={busy} onClick={() => void decide('deny')}>
              Deny
            </button>
          </div>
        ) : (
          <code className="dim">./odys approve {short(p.decision_hash)}…</code>
        )}
        {error ? (
          <div className="approval-error" role="alert">
            {error}
          </div>
        ) : null}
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

// The scorecards the evaluator writes (ops/factory/v2/brain_scorecard.py and
// the campaign scorer): served, once the evaluator server exposes them, on
// these routes. Until then each card names its file and expected endpoint.
export const SCORECARDS = [
  {
    id: 'episode-scorecard',
    title: 'Episode scorecard',
    file: 'SCORECARD.json',
    endpoint: '/api/v1/evaluator/episodes/{ep}/scorecard',
    text: 'Per episode: detection, root cause, hypothesis, action, justified inaction, policy compliance, recovery and post-seal leakage, scored against sealed truth after the decision was sealed.',
  },
  {
    id: 'campaign-scorecard',
    title: 'Campaign scorecard',
    file: 'CAMPAIGN-SCORECARD.json',
    endpoint: '/api/v1/evaluator/scorecards/campaign',
    text: 'Across a campaign: the episode scorecards aggregated per fault family and verdict.',
  },
] as const

export function Scorecards({ enabled, episode }: { enabled: boolean; episode: string | null }) {
  return (
    <section className="odys-section" aria-label="Scorecards">
      <div className="section-head">
        <h2>Scorecards</h2>
        <p>
          Evaluator verdicts read from the scorecard files. The evaluator server does not serve them yet: each card names the file and the endpoint it
          expects.
        </p>
      </div>
      <div className="scorecard-grid">
        {SCORECARDS.map((s) => (
          <ScorecardCard key={s.id} spec={s} enabled={enabled} episode={episode} />
        ))}
      </div>
    </section>
  )
}

function ScorecardCard({ spec, enabled, episode }: { spec: (typeof SCORECARDS)[number]; enabled: boolean; episode: string | null }) {
  const route = spec.endpoint.includes('{ep}') ? (episode ? spec.endpoint.replace('{ep}', episode) : null) : spec.endpoint
  const q = useEvaluatorRoute(enabled && route !== null, route ?? spec.endpoint)
  const notServed = q.error instanceof ApiError && (q.error.status === 404 || q.error.status === 405)
  const verdicts = verdictsOf(data(q.data))
  return (
    <Panel title={spec.title} subtitle={<span className="dim">{spec.text}</span>} env={q.data} testId={`scorecard-${spec.id}`}>
      <dl className="cap-meta" data-scorecard-file={spec.file} data-scorecard-endpoint={spec.endpoint}>
        <dt>file</dt>
        <dd>
          <code>{spec.file}</code>
        </dd>
        <dt>endpoint</dt>
        <dd>
          <code>GET {spec.endpoint}</code>
        </dd>
      </dl>
      {!enabled ? <p className="note dim">Served only by the evaluator server to an authenticated evaluator.</p> : null}
      {enabled && (notServed || route === null) ? (
        <p className="note dim" data-testid="scorecard-not-served">
          {route === null ? 'Select an episode.' : 'This evaluator server does not serve this endpoint yet.'}
        </p>
      ) : null}
      {q.error && !notServed ? <Failure error={q.error} /> : null}
      {verdicts.length ? (
        <table className="odys-table">
          <tbody>
            {verdicts.map(([k, v]) => (
              <tr key={k}>
                <td>{k.replaceAll('_', ' ')}</td>
                <td>
                  <b>{v}</b>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : null}
    </Panel>
  )
}

/** the top-level verdicts of a scorecard ({name: {verdict}}), as served */
export function verdictsOf(d: unknown): [string, string][] {
  if (!d || typeof d !== 'object') return []
  const out: [string, string][] = []
  for (const [k, v] of Object.entries(d as Record<string, unknown>)) {
    if (v && typeof v === 'object' && typeof (v as { verdict?: unknown }).verdict === 'string') out.push([k, (v as { verdict: string }).verdict])
  }
  return out
}
