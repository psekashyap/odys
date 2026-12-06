import { memo, useEffect, useMemo, useState } from 'react'
import type { Schemas } from '../api/client'
import { cursorWindow, useHealth, useKubernetes, useSpans, useSummary, useTopology } from '../api/hooks'
import { useApp } from '../app/context'
import FutureContracts from '../components/FutureContracts'
import { LiveObservations, LiveOperations, OdysDecisions, OdysRefusals, OdysReplays } from '../components/Odys'
import { Loading, Panel } from '../components/DataState'
import RecordNavigator, { type Column } from '../components/RecordNavigator'
import { Approvals, LiveEpisode } from '../components/Remediation'
import { BrainHealth } from '../components/SelfTelemetry'
import { BRAIN_CAPABILITIES } from '../contracts'
import { ms, pct, tplus } from '../lib/format'
import { stepIndex } from '../lib/health'
import { logID, mission, setMission, useMission } from '../state/mission'
import { CadenceTag } from '../components/Cadence'

export default function BrainView() {
  const { scope, episode, dualCadence } = useApp()
  // the root never follows the cursor; each panel subscribes to what it needs
  const selection = useMission((m) => m.selection)
  const summary = useSummary(scope, episode)
  const health = useHealth(scope, episode)
  const topo = useTopology(scope, episode)
  const svc = selection?.kind === 'service' ? selection.id : null
  const k8s = useKubernetes(scope, episode)

  const s = summary.data && 'data' in summary.data ? summary.data.data : undefined
  const h = health.data && 'data' in health.data ? health.data.data : undefined
  const roles = useMemo(() => {
    const m = new Map<string, string>()
    if (topo.data && 'data' in topo.data) topo.data.data.nodes.forEach((n) => m.set(n.service, n.role ?? ''))
    return m
  }, [topo.data])

  return (
    <div className="view view-brain" data-testid="view-brain">
      <div className="view-head">
        <div>
          <h1>Brain</h1>
          <CadenceTag />
          <p className="view-sub">
            Everything the Brain may observe: the <code>arena.brainview.v1</code> allowlist projection. Dependencies appear only as opaque local slots; no
            fault truth exists on this plane.
          </p>
        </div>
      </div>

      <div className="plane-tiles" aria-label="Plane completeness">
        {s
          ? (Object.entries(s.completeness) as [string, Schemas['PlaneCompleteness']][]).map(([k, v]) => (
              <div key={k} className={`plane-tile plane-${v.status.toLowerCase()}`} data-src={`${summary.data?.route}#/data/completeness/${k}/status`}>
                <span className="pt-name">{k}</span>
                <b>{v.status}</b>
                <span className="pt-cover mono">{v.covered ? `${v.covered.from_s}–${v.covered.to_s} s` : 'no coverage'}</span>
              </div>
            ))
          : null}
      </div>

      <Panel
        title="Observation matrix"
        subtitle="Error ratio per service and capture step (derived from http_requests_total). Click a cell to move the cursor and select the service."
        env={health.data}
        className="matrix-panel"
        testId="matrix"
      >
        {h ? <Matrix health={h} roles={roles} selected={svc} route={health.data?.route ?? ''} /> : <Loading />}
      </Panel>

      <LogsPanel scope={scope} episode={episode} svc={svc} />
      <div className="brain-grid">
        <TracesPanel scope={scope} episode={episode} />
        <SpansPanel scope={scope} episode={episode} svc={svc} />
      </div>

      <Panel title="Kubernetes status" subtitle="Typed runtime projection: pods, deployments and event reasons only" env={k8s.data} testId="k8s-panel">
        {k8s.data && 'data' in k8s.data ? <Pods view={k8s.data.data} /> : <Loading />}
      </Panel>

      <section className="odys-section" aria-label="Brain decisions">
        <div className="section-head">
          <h2>Brain decisions</h2>
          <p>
            Sealed <code>odys.decision.v2</code> decisions with their investigation traces, served only after the server re-checked schema, contract rules and
            seal. Evidence links resolve against the exact verified source bytes. Decisions are SHADOW recommendations: nothing is executed.
          </p>
        </div>
        <OdysDecisions scope={scope} />
        <OdysReplays scope={scope} viewSha={s?.origin.brainview_sha256 ?? null} dual={dualCadence} />
        <OdysRefusals scope={scope} />
        <LiveObservations scope={scope} />
        <LiveOperations scope={scope} />
      </section>

      <section className="odys-section" aria-label="Live remediation">
        <div className="section-head">
          <h2>Live remediation</h2>
          <p>
            The remediation connector on this host, verified by the server when the view refreshes. LOW actions run automatically within the policy&apos;s
            caps; HIGH actions wait for an approval bound to their decision hash.
          </p>
        </div>
        <Approvals scope={scope} />
        <LiveEpisode scope={scope} />
      </section>

      <section className="odys-section" aria-label="Brain health">
        <div className="section-head">
          <h2>Brain health</h2>
          <p>
            ODYS&apos;s own telemetry: how the pipeline, the Brain, governance and the report narrator ran. It is kept apart from the world&apos;s telemetry
            above and never reaches the Brain.
          </p>
        </div>
        <BrainHealth scope={scope} />
      </section>

      <Capabilities />
    </div>
  )
}

// windowFrom is the start of the cursor's 30 s-snapped query window: the
// panels subscribed to it re-render when the window moves, not every step.
const windowFrom = (m: { cursor: number }) => cursorWindow(m.cursor).from
const windowAt = (from: number) => cursorWindow(from + 30)

const EVENTS = ['request_complete', 'downstream_call', 'datastore_op', 'queue_publish', 'queue_consume'] as const
const TEXT = /^[A-Za-z0-9 ._:/-]{0,64}$/

// useAnchor is where a navigator list starts: the cursor's 30 s window
// while following, else the instant of the last "jump to cursor".
// While the cursor moves, the windowed lists wait for it to settle (300 ms),
// so scrubbing or playback never refetches and re-places them per step.
function useSettledWindow(): number {
  const bucket = useMission(windowFrom)
  const [settled, setSettled] = useState(bucket)
  useEffect(() => {
    const id = setTimeout(() => setSettled(bucket), 300)
    return () => clearTimeout(id)
  }, [bucket])
  return settled
}

function useAnchor(follow: boolean, range: { from: number; to: number } | null) {
  const settled = useSettledWindow()
  const [pinned, setPinned] = useState<number | null>(null)
  const anchor = follow || pinned === null ? settled + 30 : pinned
  const clamped = range ? Math.min(Math.max(anchor, range.from), range.to) : anchor
  return { anchor: clamped, jump: () => setPinned(mission.get().cursor) }
}

// Navigator rows are memoized on these, so they are module constants.
const logClass = (r: Schemas['LogRecord']) => (r.outcome === 'error' || r.outcome === 'timeout' || (r.status ?? 0) >= 500 ? 'bad' : '')
const pickLog = (r: Schemas['LogRecord']) => setMission({ cursor: r.t_s, playing: false, selection: { kind: 'log', id: logID(r) } })
const LOG_COLUMNS: Column<'logs'>[] = [
{ head: 'time', cell: (r) => tplus(r.t_s), className: 'mono' },
{ head: 'service', cell: (r) => r.service, className: 'mono' },
{ head: 'event', cell: (r) => r.event.replace('_', ' ') },
{ head: 'outcome', cell: (r) => r.outcome ?? (r.status !== undefined ? String(r.status) : '') },
{ head: 'latency', cell: (r) => (r.latency_ms !== undefined ? ms(r.latency_ms) : ''), className: 'mono' },
{
  head: 'trace',
  className: 'mono',
  cell: (r) =>
    r.trace_id ? (
      <button
        type="button"
        className="link"
        onClick={(e) => {
          e.stopPropagation()
          setMission({ selection: { kind: 'trace', id: r.trace_id! } })
        }}
        aria-label={`Open trace ${r.trace_id}`}
      >
        {r.trace_id.slice(0, 8)}
      </button>
    ) : (
      ''
    ),
},
]
const spanKey = (s: Schemas['Span']) => `${s.trace_id}:${s.span_id}`
const spanClass = (s: Schemas['Span']) => (s.status === 'ERROR' ? 'bad' : '')
const pickSpan = (s: Schemas['Span']) => setMission({ selection: { kind: 'trace', id: s.trace_id } })
const SPAN_COLUMNS: Column<'spans'>[] = [
{ head: 'start', cell: (s) => tplus(s.start_s), className: 'mono' },
{ head: 'service', cell: (s) => s.service, className: 'mono' },
{ head: 'name', cell: (s) => s.name },
{ head: 'kind', cell: (s) => s.kind },
{ head: 'status', cell: (s) => s.status },
{ head: 'duration', cell: (s) => ms((s.end_s - s.start_s) * 1000), className: 'mono' },
]

function LogsPanel({ scope, episode, svc }: { scope: string; episode: string | null; svc: string | null }) {
  // the plane's state is the bundle's: SYNTHETIC for labelled fixtures, REPLAY for sealed exports
  const planeState = useApp().meta.synthetic ? 'SYNTHETIC' : 'REPLAY'

  const range = useMission((m) => m.range)
  const sel = useMission((m) => (m.selection?.kind === 'log' ? m.selection.id : null))
  const [follow, setFollow] = useState(true)
  const [event, setEvent] = useState('')
  const [text, setText] = useState('')
  const [q, setQ] = useState('')
  const [total, setTotal] = useState(0)
  const { anchor, jump } = useAnchor(follow, range)
  useEffect(() => {
    const id = setTimeout(() => setQ(TEXT.test(text) ? text.trim() : ''), 250)
    return () => clearTimeout(id)
  }, [text])
  const filter = `${svc ? `&service=${svc}` : ''}${event ? `&event=${event}` : ''}${q ? `&q=${encodeURIComponent(q)}` : ''}`
  return (
    <Panel
      title={svc ? `Logs · ${svc}` : 'Logs'}
      subtitle={`${total.toLocaleString()} records ${range ? `in ${tplus(range.from)} – ${tplus(range.to)}` : 'in the episode'} before filters; scroll loads both ways`}
      env={episode ? { state: planeState } : undefined}
      testId="logs-panel"
      actions={
        svc ? (
          <button type="button" className="chip on" onClick={() => setMission({ selection: null })}>
            {svc} ×
          </button>
        ) : null
      }
    >
        <div className="nav-tools" role="group" aria-label="Log filters">
          <select aria-label="Event" value={event} onChange={(e) => setEvent(e.target.value)}>
            <option value="">all events</option>
            {EVENTS.map((ev) => (
              <option key={ev} value={ev}>
                {ev.replace('_', ' ')}
              </option>
            ))}
          </select>
          <input type="search" aria-label="Filter log text" placeholder="filter text" value={text} maxLength={64} onChange={(e) => setText(e.target.value)} aria-invalid={!TEXT.test(text)} />
          <label className="chk">
            <input type="checkbox" checked={follow} onChange={(e) => setFollow(e.target.checked)} /> follow cursor
          </label>
          <button type="button" className="btn ghost" onClick={() => (setFollow(false), jump())} data-testid="jump-logs">
            Jump to cursor
          </button>
        </div>
      {episode ? (
        <RecordNavigator
          plane="logs"
          scope={scope}
          episode={episode}
          anchor={anchor}
          range={range}
          filter={filter}
          label="Log records"
          keyOf={logID}
          selectedKey={sel}
          onTotal={setTotal}
          rowClass={logClass}
          onPick={pickLog}
          columns={LOG_COLUMNS}
        />
      ) : (
        <Loading />
      )}
    </Panel>
  )
}

function SpansPanel({ scope, episode, svc }: { scope: string; episode: string | null; svc: string | null }) {
  const planeState = useApp().meta.synthetic ? 'SYNTHETIC' : 'REPLAY'

  const range = useMission((m) => m.range)
  const [follow, setFollow] = useState(true)
  const [status, setStatus] = useState('')
  const [total, setTotal] = useState(0)
  const { anchor, jump } = useAnchor(follow, range)
  const filter = `${svc ? `&service=${svc}` : ''}${status ? `&status=${status}` : ''}`
  return (
    <Panel
      title={svc ? `Spans · ${svc}` : 'Spans'}
      subtitle={`${total.toLocaleString()} spans ${range ? `starting in ${tplus(range.from)} – ${tplus(range.to)}` : 'in the episode'} before filters, by start time; open one to see its trace`}
      env={episode ? { state: planeState } : undefined}
      testId="spans-panel"
    >
        <div className="nav-tools" role="group" aria-label="Span filters">
          <select aria-label="Span status" value={status} onChange={(e) => setStatus(e.target.value)}>
            <option value="">all statuses</option>
            <option value="ERROR">ERROR</option>
            <option value="OK">OK</option>
            <option value="UNSET">UNSET</option>
          </select>
          <label className="chk">
            <input type="checkbox" checked={follow} onChange={(e) => setFollow(e.target.checked)} /> follow cursor
          </label>
          <button type="button" className="btn ghost" onClick={() => (setFollow(false), jump())}>
            Jump to cursor
          </button>
        </div>
      {episode ? (
        <RecordNavigator
          plane="spans"
          scope={scope}
          episode={episode}
          anchor={anchor}
          range={range}
          filter={filter}
          label="Spans"
          height={300}
          keyOf={spanKey}
          onTotal={setTotal}
          rowClass={spanClass}
          onPick={pickSpan}
          columns={SPAN_COLUMNS}
        />
      ) : (
        <Loading />
      )}
    </Panel>
  )
}

function TracesPanel({ scope, episode }: { scope: string; episode: string | null }) {
  // the window follows the cursor once it settles, like the navigators
  const { from, to } = windowAt(useSettledWindow())
  const spans = useSpans(scope, episode, { from, to, service: null })
  return (
    <Panel title="Traces near cursor" subtitle="Sampled traces starting in the same window; open one in the inspector" env={spans.data} testId="traces-panel">
      {spans.data && 'data' in spans.data ? <TraceList spans={spans.data.data.spans} /> : <Loading />}
    </Panel>
  )
}

const Capabilities = memo(function Capabilities() {
  return (
    <FutureContracts
      label="Future Brain capabilities"
      title="Brain capabilities (v1 contracts)"
      note="These v1 capability contracts have no verified producer. ODYS v2 decisions and traces, when loaded, are shown above under their own contracts and in ODYS Replay; a v1 panel lights up only when a real producer of its contract is attached."
      specs={BRAIN_CAPABILITIES}
    />
  )
})

// Matrix: the cells are rendered once per health payload and selection, in
// their own compositing layer; the cursor is a separate overlay moved by a
// CSS transform, so a cursor step repaints nothing (G4.3, G4 closure).
function Matrix({ health, roles, selected, route }: { health: Schemas['Health']; roles: Map<string, string>; selected: string | null; route: string }) {
  const rows = useMemo(() => {
    const order = ['front_door', 'entry', 'mid', 'leaf', 'worker', '']
    return [...health.services]
      .map((s, i) => ({ s, i }))
      .sort((a, b) => order.indexOf(roles.get(a.s.service) ?? '') - order.indexOf(roles.get(b.s.service) ?? '') || a.s.service.localeCompare(b.s.service))
  }, [health, roles])
  const cols = health.t_s.length
  const W = M_LABEL + cols * (M_CELL + 2)
  const H = rows.length * (M_CELL + 2) + 4
  return (
    <div className="matrix-wrap">
      <div className="matrix-inner" style={{ width: W, height: H }}>
        <svg width={W} height={H} role="grid" aria-label="Service by time error matrix" data-chart="matrix" className="matrix-cells">
          <MatrixCells health={health} rows={rows} selected={selected} route={route} />
        </svg>
        <MatrixCursor health={health} height={H} />
      </div>
    </div>
  )
}

const M_CELL = 12
const M_LABEL = 86

function MatrixCursor({ health, height }: { health: Schemas['Health']; height: number }) {
  const idx = useMission((m) => stepIndex(health, m.cursor))
  return idx >= 0 ? <div className="m-cursor" aria-hidden="true" style={{ transform: `translateX(${M_LABEL + idx * (M_CELL + 2) - 1.5}px)`, width: M_CELL + 3, height }} /> : null
}

const matrixColor = (v: number | null | undefined) =>
  v === null || v === undefined ? 'var(--surface-2)' : v >= 0.05 ? 'var(--critical)' : v >= 0.01 ? 'var(--degraded)' : 'rgba(60,207,145,.30)'

const MatrixCells = memo(function MatrixCells({ health, rows, selected, route }: { health: Schemas['Health']; rows: { s: Schemas['ServiceHealth']; i: number }[]; selected: string | null; route: string }) {
  return (
    <>
      {rows.map(({ s, i }, r) => (
        <g key={s.service} role="row" transform={`translate(0,${r * (M_CELL + 2) + 2})`} className={selected === s.service ? 'm-row sel' : 'm-row'}>
          <text x={M_LABEL - 8} y={M_CELL - 2} textAnchor="end" className="m-label">
            {s.service}
          </text>
          {s.error_ratio.map((v, c) => (
            <rect
              key={c}
              role="gridcell"
              x={M_LABEL + c * (M_CELL + 2)}
              y={0}
              width={M_CELL}
              height={M_CELL}
              rx={2}
              fill={matrixColor(v)}
              data-src={`${route}#/data/services/${i}/error_ratio/${c}`}
              onClick={() => setMission({ cursor: health.t_s[c] ?? 0, playing: false, selection: { kind: 'service', id: s.service } })}
            >
              <title>{`${s.service} @ ${tplus(health.t_s[c] ?? 0)}: ${pct(v)} errors, ${ms(s.p95_ms[c])} p95`}</title>
            </rect>
          ))}
        </g>
      ))}
    </>
  )
})

function TraceList({ spans }: { spans: Schemas['Span'][] }) {
  const traces = useMemo(() => {
    const m = new Map<string, { root: Schemas['Span']; n: number; err: boolean; end: number }>()
    for (const s of spans) {
      const e = m.get(s.trace_id)
      if (!e) m.set(s.trace_id, { root: s, n: 1, err: s.status === 'ERROR', end: s.end_s })
      else {
        e.n++
        e.err ||= s.status === 'ERROR'
        e.end = Math.max(e.end, s.end_s)
        if (!s.parent_span_id || s.start_s < e.root.start_s) e.root = s
      }
    }
    return [...m.entries()].sort((a, b) => a[1].root.start_s - b[1].root.start_s)
  }, [spans])
  if (traces.length === 0) return <div className="empty">No traces in this window.</div>
  return (
    <ul className="trace-list">
      {traces.map(([id, t]) => (
        <li key={id}>
          <button type="button" className={`trace-row ${t.err ? 'err' : ''}`} onClick={() => setMission({ selection: { kind: 'trace', id } })}>
            <span className="mono">{tplus(t.root.start_s)}</span>
            <span className="mono">{t.root.service}</span>
            <span className="tr-name">{t.root.name}</span>
            <span className="mono">{t.n} spans</span>
            <span className="mono">{ms((t.end - t.root.start_s) * 1000)}</span>
            <span className={`tr-status ${t.err ? 'bad' : 'ok'}`}>{t.err ? 'ERROR' : 'OK'}</span>
          </button>
        </li>
      ))}
    </ul>
  )
}

function Pods({ view }: { view: Schemas['KubernetesView'] }) {
  // the pod list changes only when the cursor crosses an observation
  const seen = useMission((m) => view.pods.filter((p) => p.observed_s <= m.cursor + 1e-9).length)
  return <PodGrid view={view} seen={seen} />
}

const PodGrid = memo(function PodGrid({ view, seen }: { view: Schemas['KubernetesView']; seen: number }) {
  const latest = useMemo(() => {
    const m = new Map<string, Schemas['PodStatus']>()
    for (const p of [...view.pods].sort((a, b) => a.observed_s - b.observed_s).slice(0, seen)) m.set(p.pod, p)
    return [...m.values()].sort((a, b) => a.workload.localeCompare(b.workload))
  }, [view, seen])
  if (latest.length === 0) return <div className="empty">No pod observation at or before the cursor.</div>
  const obs = Math.max(...latest.map((p) => p.observed_s))
  return (
    <div className="pods">
      <div className="pods-meta mono dim">observation at {tplus(obs)} · {latest.length} pods · {view.events.length} events in window</div>
      <div className="pod-grid">
        {latest.map((p) => {
          const restarts = p.containers.reduce((a, c) => a + c.restart_count, 0)
          return (
            <button key={p.pod} type="button" className={`pod ${p.ready ? 'ready' : 'notready'}`} onClick={() => setMission({ selection: { kind: 'service', id: p.workload } })} title={p.pod}>
              <span className="mono">{p.workload}</span>
              <span>{p.phase}</span>
              <span className="mono">{restarts} restarts</span>
            </button>
          )
        })}
      </div>
    </div>
  )
})
