// Contextual inspector: details of the current selection at the cursor,
// with jumps to related evidence in the other perspectives.
import { useMemo } from 'react'
import type { Schemas } from '../api/client'
import { cursorWindow, useHealth, useLogAt, useLogs, useSpans, useSummary, useTopology, useTrace } from '../api/hooks'
import { activeWindow, faultActiveAt, useApp } from '../app/context'
import { count, ms, num, pct, shortSha, tplus } from '../lib/format'
import { healthMap, stepIndex, statusAt, STATUS_LABEL } from '../lib/health'
import { logID, parseLogID, setMission, useMission } from '../state/mission'
import { StateChip } from './DataState'
import { IconClose, IconStatus } from './Icons'
import TimeSeries, { type Series } from './TimeSeries'
import TraceWaterfall from './TraceWaterfall'

export default function Inspector() {
  const sel = useMission((m) => m.selection)
  const { scope, episode } = useApp()
  return (
    <aside className="inspector" aria-label="Inspector" data-testid="inspector">
      <header className="insp-head">
        <h2>{sel ? labelOf(sel.kind) : 'Episode'}</h2>
        {sel ? (
          <button type="button" className="icon-btn" aria-label="Clear selection" onClick={() => setMission({ selection: null })}>
            <IconClose />
          </button>
        ) : null}
      </header>
      <div className="insp-body" tabIndex={0} role="region" aria-label="Inspector details">
        {!sel ? <EpisodeCard scope={scope} episode={episode} /> : null}
        {sel?.kind === 'service' ? <ServiceCard scope={scope} episode={episode} service={sel.id} /> : null}
        {sel?.kind === 'edge' ? <EdgeCard scope={scope} episode={episode} id={sel.id} /> : null}
        {sel?.kind === 'trace' ? <TraceCard scope={scope} episode={episode} trace={sel.id} /> : null}
        {sel?.kind === 'log' ? <LogCard scope={scope} episode={episode} id={sel.id} /> : null}
      </div>
    </aside>
  )
}

const labelOf = (k: string) => ({ service: 'Service', edge: 'Dependency', trace: 'Trace', log: 'Log record', check: 'Check' })[k] ?? k

function EpisodeCard({ scope, episode }: { scope: string; episode: string | null }) {
  const s = useSummary(scope, episode)
  const { evaluator, truth, caseEpisode } = useApp()
  if (!s.data || s.data.state !== 'REPLAY' && s.data.state !== 'SYNTHETIC') return <div className="empty">Select an episode.</div>
  const d = s.data.data
  const ce = episode ? caseEpisode(episode) : null
  const planes = Object.entries(d.completeness) as [string, Schemas['PlaneCompleteness']][]
  return (
    <div className="insp-section">
      <div className="kv">
        <span>Episode</span>
        <code>{d.episode_id}</code>
      </div>
      <div className="kv">
        <span>Data</span>
        <StateChip state={s.data.state} />
      </div>
      <div className="kv">
        <span>BrainView</span>
        <code title={d.origin.brainview_sha256}>{shortSha(d.origin.brainview_sha256)}</code>
      </div>
      <div className="kv">
        <span>Window</span>
        <span className="mono">
          {d.window.duration_s} s · step {d.window.step_s} s
        </span>
      </div>
      <h4>Planes</h4>
      <div className="plane-grid">
        {planes.map(([k, v]) => (
          <div key={k} className={`plane plane-${v.status.toLowerCase()}`}>
            <span>{k}</span>
            <b>{v.status}</b>
          </div>
        ))}
      </div>
      <h4>Records</h4>
      <div className="kv">
        <span>Services</span>
        <b data-src={`${s.data.route}#/data/services`}>{d.services.length}</b>
      </div>
      <div className="kv">
        <span>Metric series</span>
        <b>{count(d.metric_series)}</b>
      </div>
      <div className="kv">
        <span>Log records</span>
        <b>{count(d.log_records)}</b>
      </div>
      <div className="kv">
        <span>Spans</span>
        <b>{count(d.spans)}</b>
      </div>
      {evaluator && ce ? (
        <div className="eval-box">
          <h4>Evaluator</h4>
          <div className="kv">
            <span>Slot · arm</span>
            <span className="mono">
              {ce.slot} · {ce.arm}
            </span>
          </div>
          {truth?.truth.experiment ? (
            <div className="kv">
              <span>Fault target</span>
              <code>{truth.truth.experiment.target_service}</code>
            </div>
          ) : null}
        </div>
      ) : null}
      <p className="hint">Select a service, dependency or trace to inspect it at the cursor.</p>
    </div>
  )
}

function ServiceCard({ scope, episode, service }: { scope: string; episode: string | null; service: string }) {
  const cursor = useMission((m) => m.cursor)
  const range = useMission((m) => m.range)
  const h = useHealth(scope, episode)
  const topo = useTopology(scope, episode)
  const { truth, evaluator } = useApp()
  const health = h.data?.state === 'REPLAY' || h.data?.state === 'SYNTHETIC' ? h.data.data : undefined
  const sh = useMemo(() => healthMap(health).get(service), [health, service])
  const node = topo.data && 'data' in topo.data ? topo.data.data.nodes.find((n) => n.service === service) : undefined
  const idx = stepIndex(health, cursor)
  const st = statusAt(sh, idx)
  const logs = useLogs(scope, episode, { ...cursorWindow(cursor), service })
  const series = useMemo<Series[]>(
    () => (sh ? [{ label: 'rps', color: 'var(--series-1)', values: sh.rps }] : []),
    [sh],
  )
  const errSeries = useMemo<Series[]>(() => (sh ? [{ label: 'error ratio', color: 'var(--critical)', values: sh.error_ratio }] : []), [sh])
  const p95Series = useMemo<Series[]>(() => (sh ? [{ label: 'p95', color: 'var(--series-2)', values: sh.p95_ms }] : []), [sh])
  const isTarget = evaluator && truth?.truth.experiment?.target_service === service
  const band = isTarget ? activeWindow(truth) : null
  const callers = topo.data && 'data' in topo.data ? topo.data.data.edges.filter((e) => e.to === service) : []
  const callees = topo.data && 'data' in topo.data ? topo.data.data.edges.filter((e) => e.from === service) : []
  const route = h.data?.route ?? ''
  const svcIdx = health ? health.services.findIndex((s) => s.service === service) : -1
  return (
    <div className="insp-section" data-testid="service-card">
      <div className="svc-title">
        <span className={`status-pill st-${st}`}>
          <IconStatus status={st} width={14} height={14} />
          {STATUS_LABEL[st]}
        </span>
        <code className="svc-name">{service}</code>
      </div>
      {isTarget ? (
        <div className={`truth-callout ${faultActiveAt(truth, cursor) ? 'active' : ''}`}>
          Evaluator truth: controlled fault target · <span className="mono">{truth?.truth.experiment?.actuator_id}</span>
        </div>
      ) : null}
      <div className="stat-row">
        <div className="stat">
          <span>rps</span>
          <b data-src={`${route}#/data/services/${svcIdx}/rps/${idx}`}>{num(sh?.rps[idx])}</b>
        </div>
        <div className="stat">
          <span>errors</span>
          <b data-src={`${route}#/data/services/${svcIdx}/error_ratio/${idx}`}>{pct(sh?.error_ratio[idx])}</b>
        </div>
        <div className="stat">
          <span>p95</span>
          <b data-src={`${route}#/data/services/${svcIdx}/p95_ms/${idx}`}>{ms(sh?.p95_ms[idx])}</b>
        </div>
      </div>
      <div className="at-cursor mono">at {tplus(cursor)}</div>
      {health && sh ? (
        <>
          <div className="chart-title">Request rate · rps</div>
          <TimeSeries label={`${service} request rate`} t={health.t_s} series={series} cursor={cursor} onCursor={(t) => setMission({ cursor: t, playing: false })} height={86} band={band} range={range} format={(v) => v.toFixed(0)} />
          <div className="chart-title">Error ratio · 5xx</div>
          <TimeSeries label={`${service} error ratio`} t={health.t_s} series={errSeries} cursor={cursor} onCursor={(t) => setMission({ cursor: t, playing: false })} height={86} band={band} range={range} yFloor={0.05} format={(v) => `${(v * 100).toFixed(0)}%`} />
          <div className="chart-title">p95 latency · ms</div>
          <TimeSeries label={`${service} p95 latency`} t={health.t_s} series={p95Series} cursor={cursor} onCursor={(t) => setMission({ cursor: t, playing: false })} height={86} band={band} range={range} format={(v) => (v >= 1000 ? `${(v / 1000).toFixed(1)}s` : `${v.toFixed(0)}`)} />
        </>
      ) : null}
      {node ? (
        <>
          <h4>Opaque local slots (Brain-safe)</h4>
          <div className="slot-list">
            {[...node.call_slots, ...node.queue_slots, ...node.datastore_slots].map((s) => (
              <span key={s} className={`slot-tag slot-${s[0]}`}>
                {s}
              </span>
            ))}
            {node.call_slots.length + node.queue_slots.length + node.datastore_slots.length === 0 ? <span className="dim">none observed</span> : null}
          </div>
        </>
      ) : null}
      <h4>Observed dependencies</h4>
      <ul className="dep-list">
        {callers.map((e) => (
          <li key={`in-${e.from}`}>
            <button type="button" className="link" onClick={() => setMission({ selection: { kind: 'service', id: e.from } })}>
              ← {e.from}
            </button>
            <span className="mono dim">{count(e.spans)} spans</span>
          </li>
        ))}
        {callees.map((e) => (
          <li key={`out-${e.to}`}>
            <button type="button" className="link" onClick={() => setMission({ selection: { kind: 'service', id: e.to } })}>
              → {e.to}
            </button>
            <span className="mono dim">{count(e.spans)} spans</span>
          </li>
        ))}
      </ul>
      <h4>Logs near cursor</h4>
      <ul className="mini-logs">
        {logs.data && 'data' in logs.data
          ? logs.data.data.records.slice(0, 8).map((r, i) => (
              <li key={i} className={r.outcome === 'error' ? 'bad' : ''}>
                <span className="mono">{tplus(r.t_s)}</span> {r.event.replace('_', ' ')} <span className="mono">{r.outcome ?? ''}</span>
                {r.trace_id ? (
                  <button type="button" className="link" onClick={() => setMission({ selection: { kind: 'trace', id: r.trace_id! } })}>
                    trace
                  </button>
                ) : null}
              </li>
            ))
          : null}
      </ul>
      <div className="jump-row">
        <button type="button" className="btn ghost" onClick={() => setMission({ view: 'brain' })}>
          Brain observations →
        </button>
        {evaluator ? (
          <button type="button" className="btn ghost" onClick={() => setMission({ view: 'evaluator' })}>
            Evaluator truth →
          </button>
        ) : null}
      </div>
    </div>
  )
}

function EdgeCard({ scope, episode, id }: { scope: string; episode: string | null; id: string }) {
  const [from, to] = id.split('>')
  const topo = useTopology(scope, episode)
  const cursor = useMission((m) => m.cursor)
  const spans = useSpans(scope, episode, { ...cursorWindow(cursor), service: to ?? null })
  const e = topo.data && 'data' in topo.data ? topo.data.data.edges.find((x) => x.from === from && x.to === to) : undefined
  if (!e || !topo.data || !('data' in topo.data)) return <div className="empty">Dependency not observed.</div>
  const bin = Math.min(Math.floor(cursor / topo.data.data.step_s), topo.data.data.bins - 1)
  const traceIds = spans.data && 'data' in spans.data ? [...new Set(spans.data.data.spans.map((s) => s.trace_id))].slice(0, 6) : []
  return (
    <div className="insp-section">
      <div className="edge-title mono">
        <button type="button" className="link" onClick={() => setMission({ selection: { kind: 'service', id: e.from } })}>
          {e.from}
        </button>
        {' → '}
        <button type="button" className="link" onClick={() => setMission({ selection: { kind: 'service', id: e.to } })}>
          {e.to}
        </button>
      </div>
      <div className="stat-row">
        <div className="stat">
          <span>spans</span>
          <b>{count(e.spans)}</b>
        </div>
        <div className="stat">
          <span>error spans</span>
          <b className={e.error_spans ? 'bad' : ''}>{count(e.error_spans)}</b>
        </div>
        <div className="stat">
          <span>p95</span>
          <b>{ms(e.p95_ms)}</b>
        </div>
      </div>
      <div className="at-cursor mono">
        at {tplus(cursor)}: {e.bin_spans[bin] ?? 0} spans, {e.bin_errors[bin] ?? 0} errors in step
      </div>
      <h4>Traces through this dependency near cursor</h4>
      <ul className="dep-list">
        {traceIds.map((t) => (
          <li key={t}>
            <button type="button" className="link mono" onClick={() => setMission({ selection: { kind: 'trace', id: t } })}>
              {t.slice(0, 16)}
            </button>
          </li>
        ))}
        {traceIds.length === 0 ? <li className="dim">none sampled in ±30 s</li> : null}
      </ul>
    </div>
  )
}

function TraceCard({ scope, episode, trace }: { scope: string; episode: string | null; trace: string }) {
  const tr = useTrace(scope, episode, trace)
  if (!tr.data || !('data' in tr.data)) return <div className="empty">Loading trace…</div>
  return (
    <div className="insp-section">
      <code className="trace-id">{trace}</code>
      <TraceWaterfall
        spans={tr.data.data.spans}
        onService={(s) => setMission({ selection: { kind: 'service', id: s } })}
        onCursor={(t) => setMission({ cursor: t, playing: false })}
      />
    </div>
  )
}

// LogCard shows one Brain-safe log record, found again from its id (time,
// service, span or event), so a deep link reopens the same record.
function LogCard({ scope, episode, id }: { scope: string; episode: string | null; id: string }) {
  const at = useMemo(() => parseLogID(id), [id])
  const q = useLogAt(scope, episode, at)
  const rec = q.data && 'data' in q.data ? q.data.data.records.find((r) => logID(r) === id) : undefined
  if (!at) return <div className="empty">Unknown log record.</div>
  if (q.isLoading) return <div className="empty">Loading record…</div>
  if (!rec) return <div className="empty">This record is not in the episode.</div>
  const fields = Object.entries(rec).filter(([k]) => k !== 't_s') as [string, string | number | boolean][]
  return (
    <div className="insp-section" data-testid="log-card">
      <div className="kv">
        <span>Time</span>
        <button type="button" className="link mono" onClick={() => setMission({ cursor: rec.t_s, playing: false })}>
          {tplus(rec.t_s)}
        </button>
      </div>
      {fields.map(([k, v]) => (
        <div className="kv" key={k}>
          <span>{k === 'decision_id' ? 'decision_id (workload correlation)' : k}</span>
          {k === 'service' ? (
            <button type="button" className="link mono" onClick={() => setMission({ selection: { kind: 'service', id: String(v) } })}>
              {String(v)}
            </button>
          ) : k === 'trace_id' ? (
            <button type="button" className="link mono" onClick={() => setMission({ selection: { kind: 'trace', id: String(v) } })}>
              {String(v)}
            </button>
          ) : (
            <code>{String(v)}</code>
          )}
        </div>
      ))}
    </div>
  )
}
