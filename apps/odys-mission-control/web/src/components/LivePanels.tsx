// Live episode panels built from the same pieces as Replay (TimeSeries charts, the hypotheses ranking, the action
// stages): the episode's series so far, per-service sparklines, the Brain's thoughts window by window and the decision
// timeline. Brain-safe only: live views of the world and ODYS's own records; never fault, target or evaluator truth.
import { useMemo, useState } from 'react'
import { LIVE_OPS_ROUTE, LIVE_ROUTE, LIVE_SERIES_ROUTE, LIVE_THOUGHTS_ROUTE, type Schemas } from '../api/client'
import { useApprovals, useLiveRecords } from '../api/hooks'
import { decisionTimeline, thoughtMatrix, type Decided, type Op, type ThoughtWindow } from '../lib/liveTimeline'
import { Loading, Panel } from './DataState'
import TimeSeries from './TimeSeries'

export interface LiveSeries {
  episode_id: string
  view: string
  window_start: string
  window_end: string
  trailing_s: number
  t_s: number[]
  services: {
    service: string
    rps: (number | null)[]
    err_rps: (number | null)[]
    p95_ms: (number | null)[]
    requests: number
    errors: number
    deps: { name: string; kind: string; ops_60s: number; errors_60s: number }[]
  }[]
  total_rps: (number | null)[]
  total_err_rps: (number | null)[]
  total_err_step: (number | null)[]
  error_bands: { from_s: number; to_s: number }[]
  traces_status: string
  call_graph_known: boolean
  definitions: string[]
}

const data = <T,>(e: { data?: T } | undefined): T | undefined => (e && 'data' in e ? e.data : undefined)
const clockAt = (start: string, s: number) => new Date(Date.parse(start) + s * 1000).toISOString().slice(11, 19)
const mmss = (s: number) => `${Math.floor(s / 60)}:${String(Math.round(s % 60)).padStart(2, '0')}`

export function useLiveSeries(scope: string, ep: string) {
  return useLiveRecords<LiveSeries>(scope, `${LIVE_SERIES_ROUTE}?episode=${encodeURIComponent(ep)}`)
}

/** The episode so far: total request rate and 5xx rate with the band where 5xx were observed. */
export function LiveTimeline({ scope, ep }: { scope: string; ep: string }) {
  const q = useLiveSeries(scope, ep)
  const s = data(q.data as { data?: LiveSeries })
  const band = s?.error_bands.length ? ([s.error_bands[0]!.from_s, s.error_bands[s.error_bands.length - 1]!.to_s] as [number, number]) : null
  const last = s?.t_s[s.t_s.length - 1] ?? 0
  return (
    <Panel
      title="Episode timeline"
      subtitle={s ? `From the episode's start (${s.window_start.slice(11, 19)}Z) to the newest live view (${s.window_end.slice(11, 19)}Z), each point over its trailing ${s.trailing_s} s` : 'The episode so far, from the newest live view'}
      env={q.data}
      testId="live-timeline"
    >
      {s ? (
        <>
          <div className="chart-title">Request rate · all services · rps</div>
          <TimeSeries label="all services request rate" t={s.t_s} series={[{ label: 'rps', color: 'var(--series-1)', values: s.total_rps }]} cursor={last} height={110} band={band} format={(v) => v.toFixed(1)} />
          <div className="chart-title">5xx rate · all services · per s</div>
          <TimeSeries label="all services 5xx rate" t={s.t_s} series={[{ label: '5xx/s', color: 'var(--critical, #e5484d)', values: s.total_err_rps }]} cursor={last} height={110} band={band} yFloor={0.05} format={(v) => v.toFixed(2)} />
          <p className="note dim" data-testid="live-error-band">
            {s.error_bands.length
              ? `5xx observed (shaded): ${s.error_bands.map((b) => `${clockAt(s.window_start, b.from_s)}–${clockAt(s.window_start, b.to_s)}Z (T+${mmss(b.from_s)}–${mmss(b.to_s)})`).join(', ')}. An observation in the live views, not the fault.`
              : 'No 5xx observed so far.'}
          </p>
        </>
      ) : (
        <Loading label="Waiting for the first live view" />
      )}
    </Panel>
  )
}

function Spark({ values, cls, label }: { values: (number | null)[]; cls: string; label: string }) {
  const W = 120
  const H = 26
  const xs = values.map((v, i) => [i, v] as const).filter(([, v]) => v !== null) as [number, number][]
  const max = Math.max(1e-9, ...xs.map(([, v]) => v))
  const n = Math.max(1, values.length - 1)
  const pts = xs.map(([i, v]) => `${((i / n) * W).toFixed(1)},${(H - 2 - (v / max) * (H - 4)).toFixed(1)}`).join(' ')
  const lastV = xs[xs.length - 1]?.[1]
  return (
    <svg className={`spark ${cls}`} width={W} height={H} role="img" aria-label={`${label}: last ${lastV === undefined ? 'none' : lastV.toFixed(2)}, max ${max.toFixed(2)}`}>
      {pts ? <polyline points={pts} fill="none" /> : <line x1={0} y1={H - 2} x2={W} y2={H - 2} className="spark-empty" />}
    </svg>
  )
}

const f1 = (v: number | null | undefined, d = 2) => (v === null || v === undefined ? '—' : v.toFixed(d))

/** Per-service sparklines over the episode so far (request rate, 5xx rate, p95), the service's own dependencies, and
 * the selected service's charts (as the Replay inspector draws them). */
export function LiveSparklines({ scope, ep }: { scope: string; ep: string }) {
  const q = useLiveSeries(scope, ep)
  const s = data(q.data as { data?: LiveSeries })
  const [sel, setSel] = useState<string | null>(null)
  const rows = useMemo(() => [...(s?.services ?? [])].filter((x) => x.requests > 0).sort((a, b) => b.errors - a.errors || a.service.localeCompare(b.service)), [s])
  const pick = rows.find((r) => r.service === sel) ?? rows[0]
  const band = s?.error_bands.length ? ([s.error_bands[0]!.from_s, s.error_bands[s.error_bands.length - 1]!.to_s] as [number, number]) : null
  const lastT = s?.t_s[s.t_s.length - 1] ?? 0
  return (
    <Panel
      title="Service metrics over the episode"
      subtitle="Request rate, 5xx rate and p95 latency of each service since the episode started (live views only); services with 5xx first. Click a row for its charts."
      env={q.data}
      testId="live-sparklines"
    >
      {s ? (
        <div className="live-spark-grid">
          <table className="odys-table spark-table" data-testid="live-spark-table">
            <thead>
              <tr>
                <th>Service</th>
                <th>rps</th>
                <th>5xx / s</th>
                <th>p95 ms</th>
                <th>Its datastores / queues (last 60 s)</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((r) => {
                const i = s.t_s.length - 1
                return (
                  <tr key={r.service} className={`pickable ${pick?.service === r.service ? 'selected' : ''}`} onClick={() => setSel(r.service)} data-service={r.service}>
                    <td>
                      <b className={r.errors ? 'bad' : ''}>{r.service}</b>
                      <div className="dim mono">
                        {r.errors}/{r.requests} 5xx
                      </div>
                    </td>
                    <td>
                      <Spark values={r.rps} cls="sp-rps" label={`${r.service} rps`} /> <span className="mono">{f1(r.rps[i])}</span>
                    </td>
                    <td>
                      <Spark values={r.err_rps} cls={r.errors ? 'sp-err' : 'sp-ok'} label={`${r.service} 5xx/s`} /> <span className="mono">{f1(r.err_rps[i])}</span>
                    </td>
                    <td>
                      <Spark values={r.p95_ms} cls="sp-p95" label={`${r.service} p95`} /> <span className="mono">{f1(r.p95_ms[i], 0)}</span>
                    </td>
                    <td>
                      {r.deps.length ? (
                        r.deps.map((d) => (
                          <span key={d.name} className={`tag dep ${d.errors_60s ? 'bad' : ''}`} title={`${d.kind}: ${d.ops_60s} ops, ${d.errors_60s} not ok in the last 60 s`}>
                            {d.name}
                            {d.errors_60s ? ` · ${d.errors_60s} failed` : ''}
                          </span>
                        ))
                      ) : (
                        <span className="dim">none</span>
                      )}
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
          {pick ? (
            <div className="live-svc-charts" data-testid="live-svc-charts">
              <div className="svc-title">
                <code className="svc-name">{pick.service}</code>
              </div>
              <div className="chart-title">Request rate · rps</div>
              <TimeSeries label={`${pick.service} request rate`} t={s.t_s} series={[{ label: 'rps', color: 'var(--series-1)', values: pick.rps }]} cursor={lastT} height={86} band={band} format={(v) => v.toFixed(2)} />
              <div className="chart-title">5xx rate · per s</div>
              <TimeSeries label={`${pick.service} 5xx rate`} t={s.t_s} series={[{ label: '5xx/s', color: 'var(--critical, #e5484d)', values: pick.err_rps }]} cursor={lastT} height={86} band={band} yFloor={0.05} format={(v) => v.toFixed(2)} />
              <div className="chart-title">p95 latency · ms</div>
              <TimeSeries label={`${pick.service} p95 latency`} t={s.t_s} series={[{ label: 'p95', color: 'var(--series-3)', values: pick.p95_ms }]} cursor={lastT} height={86} band={band} format={(v) => (v >= 1000 ? `${(v / 1000).toFixed(1)}s` : `${v.toFixed(0)}`)} />
            </div>
          ) : null}
        </div>
      ) : (
        <Loading label="Waiting for the first live view" />
      )}
    </Panel>
  )
}

interface Thoughts {
  episode_id: string
  windows: (ThoughtWindow & { decision_id: string; confidence: number; evidence_grade: string; selected_action_id: string })[]
}

const shortComp = (c: string) => c.replace('/datastore:', ' → ').replace(':postgres', ' postgres').replace(':redis', ' redis')

/** The Brain's thoughts over time: its hypotheses ranked as the newest window left them, each with its posterior in
 * every recent window and its prior -> posterior now; the leading one is marked. */
export function BrainThoughts({ scope, ep, onPick }: { scope: string; ep: string; onPick?: (seq: number) => void }) {
  const q = useLiveRecords<Thoughts>(scope, `${LIVE_THOUGHTS_ROUTE}?episode=${encodeURIComponent(ep)}`)
  const t = data(q.data as { data?: Thoughts })
  const m = useMemo(() => (t ? thoughtMatrix(t.windows) : null), [t])
  return (
    <Panel
      title="Brain thoughts over time"
      subtitle="Each column is a live window's sealed decision (consecutive windows that thought the same are one column); each row a hypothesis, ranked as the newest window left them. Cell: the posterior; ★ the leading hypothesis of that window. Right: prior → posterior now."
      env={q.data}
      testId="live-thoughts"
    >
      {!m ? (
        <Loading label="Waiting for the first live decision" />
      ) : m.rows.length === 0 ? (
        <p className="note dim">No hypotheses yet.</p>
      ) : (
        <table className="odys-table thoughts-table" data-testid="thoughts-table">
          <thead>
            <tr>
              <th>Hypothesis</th>
              {m.cols.map((c) => (
                <th key={c.seq} className={`th-win pickable outcome-${c.outcome.toLowerCase()}`} title={`${c.outcome} · windows ${c.seq}${c.to !== c.seq ? `–${c.to}` : ''} · first decided ${c.decided_at}`} onClick={onPick ? () => onPick(c.seq) : undefined}>
                  {c.to !== c.seq ? `${c.seq}–${c.to}` : c.seq}
                  <div className="dim">{c.outcome === 'RECOMMEND' ? 'rec' : c.outcome === 'NO_ACTION_NEEDED' ? 'none' : c.outcome === 'INSUFFICIENT_EVIDENCE' ? 'insuf' : c.outcome.slice(0, 5).toLowerCase()}</div>
                </th>
              ))}
              <th>prior → now</th>
            </tr>
          </thead>
          <tbody>
            {m.rows.map((r) => (
              <tr key={r.id} className={r.status === 'LEADING' ? 'thought-lead' : ''} data-hypothesis={r.id}>
                <td>
                  <b>{r.mechanism.replace(/_/g, ' ').toLowerCase()}</b> <span className="mono dim">{shortComp(r.component)}</span>
                  <div className={`dim st-${r.status.toLowerCase()}`}>{r.status.toLowerCase()}</div>
                </td>
                {r.cells.map((c, i) => (
                  <td key={i} className={`heat ${c?.status === 'LEADING' ? 'lead' : ''}`} style={c ? { background: `rgba(122, 162, 247, ${Math.min(0.85, c.posterior * 0.9).toFixed(2)})` } : undefined}>
                    {c ? (
                      <>
                        {c.status === 'LEADING' ? '★' : ''}
                        {c.posterior.toFixed(2)}
                      </>
                    ) : (
                      <span className="dim">·</span>
                    )}
                  </td>
                ))}
                <td className="mono">
                  {r.prior.toFixed(2)} → <b>{r.posterior.toFixed(2)}</b>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </Panel>
  )
}

/** The decision timeline: detected -> proposed -> governance -> awaiting human -> approved -> executed -> verified. */
export function DecisionTimeline({ scope, ep }: { scope: string; ep: string }) {
  const lq = useLiveRecords<Schemas['ODYSLiveSet']>(scope, LIVE_ROUTE)
  const oq = useLiveRecords<Schemas['ODYSLiveOperationSet']>(scope, LIVE_OPS_ROUTE)
  const aq = useApprovals(scope)
  const sq = useLiveSeries(scope, ep)
  const stages = useMemo(() => {
    const obs = data(lq.data as { data?: Schemas['ODYSLiveSet'] })?.observations
    const ops = (data(oq.data as { data?: Schemas['ODYSLiveOperationSet'] })?.operations ?? []) as unknown as Op[]
    const decided = (data(aq.data as { data?: Schemas['ODYSApprovalSet'] })?.decided ?? []) as unknown as Decided[]
    return obs ? decisionTimeline(obs as never, ep, decided, ops, data(sq.data as { data?: LiveSeries }) ?? null) : null
  }, [lq.data, oq.data, aq.data, sq.data, ep])
  return (
    <Panel
      title="Decision timeline"
      subtitle="Each stage as its record states it: the Brain's decisions, governance's verdicts, the approvals store and the connector. Verified: the operational recovery measurement when one exists, else when 5xx stopped in the live views after the execution (Brain-safe); never the evaluator's verdict, which comes after the seal."
      env={lq.data}
      testId="live-decision-timeline"
    >
      {!stages ? (
        <Loading label="Waiting for the live loop's records" />
      ) : (
        <ol className="decision-steps" data-testid="decision-steps">
          {stages.map((s) => (
            <li key={s.key} className={`step step-${s.state.toLowerCase()}`} data-stage={s.key} data-state={s.state}>
              <div className="step-dot" aria-hidden="true" />
              <div className="step-label">{s.label}</div>
              <div className="step-at mono">{s.at ? s.at.slice(11, 19) + 'Z' : s.state === 'SKIPPED' ? 'n/a' : 'not yet'}</div>
              <div className="step-detail">
                {s.detail}
                {s.seq ? <span className="dim"> · window {s.seq}</span> : null}
              </div>
            </li>
          ))}
        </ol>
      )}
    </Panel>
  )
}
