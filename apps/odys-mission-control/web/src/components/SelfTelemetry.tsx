// ODYS's own telemetry (odys.self-telemetry.v1): how ODYS itself ran, derived
// after the fact from its own records. It is never the world's telemetry and
// never an input of the Brain; these panels only display it, each labelled
// with the data state the record states (REPLAY, SYNTHETIC, or LIVE served as
// LIVE_NOT_VERIFIED). Without a record the route answers UNAVAILABLE and every
// panel says what is missing instead of showing numbers.
import type { ReactNode } from 'react'
import { SELF_TELEMETRY_ROUTE, type Envelope, type Schemas } from '../api/client'
import { useODYS } from '../api/hooks'
import { Loading, Panel } from './DataState'
import { count, ms, num, pct, streamKind } from '../lib/format'

type Self = Schemas['ODYSSelfTelemetry']
type Model = Self['models'][number]
type Count = Schemas['ODYSSelfCount']

export const useSelfTelemetry = (scope: string) => useODYS<Self>(scope, SELF_TELEMETRY_ROUTE)

/** the record of a data-bearing answer, else undefined */
const dataOf = (env: Envelope<Self> | undefined): Self | undefined => (env && 'data' in env ? env.data : undefined)

const label = (c: Count) => c.severity ?? c.reason ?? c.outcome ?? c.result ?? c.kind ?? ''

const s = (v: number | null | undefined) => (v === null || v === undefined ? '—' : `${num(v, v < 1 ? 3 : 2)} s`)

export const NOT_LOADED_NOTE =
  'No ODYS self-telemetry record is loaded on this server. It is written at the end of each run (<run>/self-telemetry/SELF-TELEMETRY.json) and served when odys-brain-server is started with --self-telemetry.'

export const NO_EPISODES_NOTE =
  'The loaded ODYS self-telemetry record covers no episode: the collect read none, so there is nothing to show. It is an empty record, not a REPLAY.'

function NotLoaded({ env }: { env: Envelope<Self> | undefined }) {
  return env && !('data' in env) ? (
    <p className="note dim" data-testid="self-telemetry-empty">
      {env.state === 'UNAVAILABLE' && env.reason === 'NO_EPISODES' ? NO_EPISODES_NOTE : NOT_LOADED_NOTE}
    </p>
  ) : null
}

function Empty({ children }: { children: ReactNode }) {
  return (
    <p className="note dim" data-empty>
      {children}
    </p>
  )
}

function Counts({ xs, empty, testId }: { xs: Count[]; empty: string; testId?: string }) {
  if (!xs.length) return <Empty>{empty}</Empty>
  return (
    <ul className="self-counts" data-testid={testId}>
      {xs.map((c) => (
        <li key={label(c)}>
          <span className="mono">{label(c)}</span> <b>{count(c.count)}</b>
        </li>
      ))}
    </ul>
  )
}

const CONFORMANCE_TEXT: Record<string, string> = {
  PASS: 'Every checked step conforms to the safety specification.',
  VIOLATION: 'At least one checked step violates the safety specification.',
  UNAVAILABLE: 'The conformance checker could not check this run.',
  NONE: 'No conformance check has run (no CONFORMANCE.json).',
}

/** Brain Health: stage latencies, decisions, governance verdicts, approval queue, token budgets and cooldowns, report acceptance and conformance */
export function BrainHealth({ scope }: { scope: string }) {
  const q = useSelfTelemetry(scope)
  const t = dataOf(q.data)
  const g = t?.governance
  return (
    <Panel
      title="Brain health"
      subtitle="How ODYS itself ran: its own telemetry, derived after the fact from its records. Never the world's telemetry and never an input of the Brain."
      env={q.data}
      testId="brain-health"
      extra={<NotLoaded env={q.data} />}
    >
      {t && g ? (
        <div className="self-health">
          {t.partial ? <p className="note">Partial: the collector stopped at its time budget; later episodes are not counted.</p> : null}
          <div className="self-block" data-testid="stage-latency">
            <h4>Stage latency</h4>
            <table className="odys-table">
              <thead>
                <tr>
                  <th>Stage</th>
                  <th>Samples</th>
                  <th>p50</th>
                  <th>p95</th>
                  <th>max</th>
                </tr>
              </thead>
              <tbody>
                {t.stages.map((st) => (
                  <tr key={st.stage} data-stage={st.stage}>
                    <td className="mono">{st.stage}</td>
                    <td>{count(st.count)}</td>
                    {st.count ? (
                      <>
                        <td>{s(st.p50)}</td>
                        <td>{s(st.p95)}</td>
                        <td>{s(st.max)}</td>
                      </>
                    ) : (
                      <td colSpan={3} className="dim">
                        not recorded in this run
                      </td>
                    )}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <div className="self-grid">
            <div className="self-block" data-testid="self-decisions">
              <h4>Decisions</h4>
              {t.brain.decisions.length ? (
                <ul className="self-counts">
                  {t.brain.decisions.map((d) => (
                    <li key={`${d.mode}/${d.tier}`}>
                      <span className="mono">
                        {d.mode} · {d.tier}
                      </span>{' '}
                      <b>{count(d.count)}</b>
                    </li>
                  ))}
                </ul>
              ) : (
                <Empty>No decision was recorded.</Empty>
              )}
              <Counts xs={t.brain.incidents} empty="No incident was opened." />
            </div>
            <div className="self-block" data-testid="self-verdicts">
              <h4>Governance verdicts</h4>
              {g.verdicts.length ? (
                <ul className="self-counts">
                  {g.verdicts.map((v) => (
                    <li key={`${v.verdict}/${v.reason}`}>
                      <span className="mono">
                        {v.verdict} · {v.reason}
                      </span>{' '}
                      <b>{count(v.count)}</b>
                    </li>
                  ))}
                </ul>
              ) : (
                <Empty>No governance verdict was recorded.</Empty>
              )}
            </div>
            <div className="self-block" data-testid="self-approvals">
              <h4>Approval queue</h4>
              <div className="kv">
                <span>Pending</span>
                <b>{count(g.approvals.pending)}</b>
              </div>
              <div className="kv">
                <span>Closest expiry</span>
                <b>
                  {q.data?.state !== 'LIVE_NOT_VERIFIED'
                    ? 'not applicable to a REPLAY or SYNTHETIC record'
                    : g.approvals.min_expires_in_s === null
                      ? '—'
                      : s(g.approvals.min_expires_in_s)}
                </b>
              </div>
              <Counts xs={g.approvals.outcomes} empty="No approval was decided or expired." />
            </div>
            <div className="self-block" data-testid="self-budgets">
              <h4>Token budgets and cooldowns</h4>
              {g.token_buckets.length || g.cooldowns.length ? (
                <ul className="self-counts">
                  {g.token_buckets.map((b) => (
                    <li key={`b/${b.action}`}>
                      <span className="mono">{b.action}</span> <b>{num(b.tokens, 0)} tokens</b>
                    </li>
                  ))}
                  {g.cooldowns.map((c) => (
                    <li key={`c/${c.action}`}>
                      <span className="mono">{c.action}</span> <b>{c.active ? 'cooling down' : 'no cooldown'}</b>
                    </li>
                  ))}
                </ul>
              ) : (
                <Empty>No token bucket or cooldown was evaluated.</Empty>
              )}
            </div>
            <div className="self-block" data-testid="self-reports">
              <h4>Incident reports</h4>
              <div className="kv">
                <span>Acceptance rate</span>
                <b>{pct(t.reports.acceptance_rate)}</b>
              </div>
              <div className="kv">
                <span>Tokens in · out</span>
                <b>
                  {count(t.reports.tokens.input)} · {count(t.reports.tokens.output)}
                </b>
              </div>
              <div className="kv">
                <span>Cost (estimate)</span>
                <b>{t.reports.cost_estimate_usd === null ? '—' : `$${t.reports.cost_estimate_usd.toFixed(4)}`}</b>
              </div>
              <Counts xs={t.reports.results} empty="No incident report was written." />
            </div>
            <div className="self-block" data-testid="self-conformance" data-conformance={t.safety.conformance.status}>
              <h4>Conformance</h4>
              <div className="kv">
                <span>Status</span>
                <b>{t.safety.conformance.status === 'NONE' ? 'none' : t.safety.conformance.status}</b>
              </div>
              <div className="kv">
                <span>Violations · files</span>
                <b>
                  {count(t.safety.conformance.violations)} · {count(t.safety.conformance.files)}
                </b>
              </div>
              <p className="note dim">{CONFORMANCE_TEXT[t.safety.conformance.status]}</p>
              <Counts xs={t.safety.guard_events} empty="No guard event was recorded." />
            </div>
          </div>
        </div>
      ) : q.data ? null : (
        <Loading />
      )}
    </Panel>
  )
}

function ModelPanel({
  title,
  subtitle,
  testId,
  env,
  t,
  render,
}: {
  title: string
  subtitle: string
  testId: string
  env: Envelope<Self> | undefined
  t: Self | undefined
  render: (models: Model[], t: Self) => ReactNode
}) {
  return (
    <Panel title={title} subtitle={subtitle} env={env} testId={testId} extra={<NotLoaded env={env} />}>
      {t ? t.models.length ? render(t.models, t) : <Empty>No model stream wrote a score record in this run.</Empty> : env ? null : <Loading />}
    </Panel>
  )
}

const rate = (m: Model) => (m.scored + m.abstained ? m.abstained / (m.scored + m.abstained) : null)

/** The AI Observability model panels: model health, inference latency and logs, score distributions, drift and model comparison */
export function ModelTelemetry({ scope }: { scope: string }) {
  const q = useSelfTelemetry(scope)
  const t = dataOf(q.data)
  const p = { env: q.data, t }
  return (
    <div className="self-models" data-testid="self-model-panels">
      <ModelPanel
        {...p}
        title="Model health"
        subtitle="Per stream: authority level, model version, scored and abstained windows, input completeness"
        testId="model-health"
        render={(ms_) => (
          <table className="odys-table">
            <thead>
              <tr>
                <th>Stream</th>
                <th>Authority</th>
                <th>Version</th>
                <th>Scored</th>
                <th>Abstained</th>
                <th>Input completeness</th>
              </tr>
            </thead>
            <tbody>
              {ms_.map((m) => (
                <tr key={m.stream} data-stream={m.stream}>
                  <td className="mono" title={streamKind(m.stream)}>
                    {m.stream}
                  </td>
                  <td>{m.authority_level}</td>
                  <td className="mono">{m.model_version ?? '—'}</td>
                  <td>{count(m.scored)}</td>
                  <td title={m.abstain_reasons.map((c) => `${label(c)} ${c.count}`).join(', ')}>{count(m.abstained)}</td>
                  <td>{pct(m.input_completeness)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      />
      <ModelPanel
        {...p}
        title="Inference latency"
        subtitle="Scoring time per window, from each score record's runtime"
        testId="inference-latency"
        render={(ms_) => (
          <table className="odys-table">
            <thead>
              <tr>
                <th>Stream</th>
                <th>p50</th>
                <th>p95</th>
                <th>p99</th>
              </tr>
            </thead>
            <tbody>
              {ms_.map((m) => (
                <tr key={m.stream} data-stream={m.stream}>
                  <td className="mono">{m.stream}</td>
                  <td>{ms(m.inference_ms?.p50)}</td>
                  <td>{ms(m.inference_ms?.p95)}</td>
                  <td>{ms(m.inference_ms?.p99)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      />
      <ModelPanel
        {...p}
        title="Inference log"
        subtitle="The latest score records (bounded): stream, subject, window, status, score or abstain reason"
        testId="inference-log"
        render={(_, tt) =>
          tt.inference_log.length ? (
            <table className="odys-table">
              <thead>
                <tr>
                  <th>Stream</th>
                  <th>Subject</th>
                  <th>Window end</th>
                  <th>Status</th>
                  <th>Score / reason</th>
                  <th>Time</th>
                </tr>
              </thead>
              <tbody>
                {tt.inference_log.map((e, i) => (
                  <tr key={`${e.stream}/${e.subject}/${e.window_to ?? i}`} data-testid="inference-log-row">
                    <td className="mono">{e.stream}</td>
                    <td className="mono">{e.subject}</td>
                    <td className="mono">{e.window_to ?? '—'}</td>
                    <td>{e.status ?? '—'}</td>
                    <td>{e.score !== null ? num(e.score, 3) : (e.reason ?? '—')}</td>
                    <td>{ms(e.duration_ms)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          ) : (
            <Empty>No score record was written in this run.</Empty>
          )
        }
      />
      <ModelPanel
        {...p}
        title="Score distributions"
        subtitle="Anomaly scores per stream over the run (scored windows only)"
        testId="score-distributions"
        render={(ms_) => (
          <table className="odys-table">
            <thead>
              <tr>
                <th>Stream</th>
                <th>n</th>
                <th>min</th>
                <th>p50</th>
                <th>p90</th>
                <th>p99</th>
                <th>max</th>
              </tr>
            </thead>
            <tbody>
              {ms_.map((m) => (
                <tr key={m.stream} data-stream={m.stream}>
                  <td className="mono">{m.stream}</td>
                  {m.scores ? (
                    <>
                      <td>{count(m.scores.count)}</td>
                      <td>{num(m.scores.min, 3)}</td>
                      <td>{num(m.scores.p50, 3)}</td>
                      <td>{num(m.scores.p90, 3)}</td>
                      <td>{num(m.scores.p99, 3)}</td>
                      <td>{num(m.scores.max, 3)}</td>
                    </>
                  ) : (
                    <td colSpan={6} className="dim">
                      no scored window
                    </td>
                  )}
                </tr>
              ))}
            </tbody>
          </table>
        )}
      />
      <ModelPanel
        {...p}
        title="Drift"
        subtitle="Report-only: the shift of the mean score after the first baseline windows, in baseline standard deviations. It never changes a model's authority."
        testId="model-drift"
        render={(ms_) => (
          <table className="odys-table">
            <thead>
              <tr>
                <th>Stream</th>
                <th>Shift</th>
                <th>Baseline · current windows</th>
              </tr>
            </thead>
            <tbody>
              {ms_.map((m) => (
                <tr key={m.stream} data-stream={m.stream}>
                  <td className="mono">{m.stream}</td>
                  <td>{m.drift.value === null ? <span className="dim">not computable (too few windows)</span> : `${num(m.drift.value, 2)} sd`}</td>
                  <td>
                    {count(m.drift.baseline_windows)} · {count(m.drift.current_windows)}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      />
      <ModelPanel
        {...p}
        title="Model comparison"
        subtitle="The streams side by side on the same run: version, abstain rate, p95 latency and mean score"
        testId="model-comparison"
        render={(ms_) =>
          ms_.length < 2 ? (
            <Empty>Only one stream wrote score records; there is nothing to compare.</Empty>
          ) : (
            <table className="odys-table">
              <thead>
                <tr>
                  <th>Stream</th>
                  <th>Version</th>
                  <th>Abstain rate</th>
                  <th>p95 latency</th>
                  <th>Mean score</th>
                </tr>
              </thead>
              <tbody>
                {ms_.map((m) => (
                  <tr key={m.stream} data-stream={m.stream}>
                    <td className="mono">{m.stream}</td>
                    <td className="mono">{m.model_version ?? '—'}</td>
                    <td>{pct(rate(m))}</td>
                    <td>{ms(m.inference_ms?.p95)}</td>
                    <td>{num(m.scores?.mean, 3)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )
        }
      />
    </div>
  )
}
