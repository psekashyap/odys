// The replayed world: observed service topology and service symptoms of one
// REPLAY BrainView, as measured by the server from the view's Brain-safe
// planes (spans, Kubernetes status and events). The Brain's suspected
// components come from its own sealed decision, never from evaluator truth.
import { useMemo, useState } from 'react'
import type { Envelope, Schemas } from '../api/client'
import { useODYS } from '../api/hooks'
import { edgeKey, layout, smoothPath } from '../lib/layout'
import { Loading, Panel } from './DataState'

const data = <T,>(e: Envelope<T> | undefined): T | undefined => (e && 'data' in e ? e.data : undefined)
const W = 132
const H = 46

interface DecisionRecord {
  hypotheses: { hypothesis_id: string; mechanism: string; status: string; suspected_component?: string; posterior: number }[]
}

function errClass(s: Schemas['ODYSWorldService'], live = false): string {
  if (s.symptoms.includes('PODS_NOT_READY') || s.symptoms.includes('CONTAINER_RESTARTS')) return 'critical'
  // live: a service answering 5xx in the last 60 s is failing now (red), and green again once it stops
  if (live && s.errors > 0) return 'critical'
  if (s.errors > 0) return 'degraded'
  if (s.requests === 0) return 'unknown'
  return 'ok'
}

export default function ReplayWorld({ scope, episode, hasView, decisions }: { scope: string; episode: string; hasView: boolean; decisions: Schemas['ODYSDecisionSummary'][] }) {
  const q = useODYS<Schemas['ODYSReplayWorld']>(scope, hasView ? `/api/v1/brain/odys/replays/${episode}/world` : null)
  const latest = decisions[decisions.length - 1]?.decision_id ?? null
  const dq = useODYS<Schemas['ODYSDecisionView']>(scope, latest ? `/api/v1/brain/odys/decisions/${encodeURIComponent(latest)}` : null)
  const w = data(q.data)
  const rec = data(dq.data)?.record as unknown as DecisionRecord | undefined
  const suspects = useMemo(() => {
    const m = new Map<string, { status: string; mechanism: string; posterior: number }>()
    for (const h of rec?.hypotheses ?? [])
      if (h.suspected_component && (h.status === 'LEADING' || h.status === 'SUPPORTED') && !m.has(h.suspected_component))
        m.set(h.suspected_component, { status: h.status, mechanism: h.mechanism, posterior: h.posterior })
    return m
  }, [rec])
  const [sel, setSel] = useState<string | null>(null)
  const route = q.data?.route ?? ''
  if (!hasView)
    return (
      <Panel title="World and symptoms" testId="replay-world">
        <p className="note">No verified REPLAY BrainView is loaded for this episode, so no world can be shown.</p>
      </Panel>
    )
  return (
    <>
      <Panel
        title="Observed topology"
        subtitle="Services and calls observed in the Brain-safe view (trace parent links); colour is what the view shows, outlines are the Brain's own suspects"
        env={q.data}
        testId="replay-world"
      >
        {w ? <Graph w={w} suspects={suspects} sel={sel} onSel={setSel} route={route} /> : <Loading label="Measuring the world" />}
      </Panel>
      {w ? (
        <Panel title="Service symptoms" subtitle={`Measured over ${w.window.start} → ${w.window.end} in ${w.bucket_s} s buckets`} env={q.data} testId="replay-symptoms">
          <table className="odys-table world-table" data-testid="replay-symptom-table">
            <thead>
              <tr>
                <th>Service</th>
                <th>Requests · errors</th>
                <th>Errors per bucket</th>
                <th>p50 · p95 (ms)</th>
                <th>p95 first → peak bucket</th>
                <th>Pods ready · restarts</th>
                <th>Symptoms</th>
              </tr>
            </thead>
            <tbody>
              {w.services
                .map((s, i) => ({ s, i }))
                .filter(({ s }) => s.application || s.requests > 0)
                .map(({ s, i }) => (
                  <tr key={s.service} className={sel === s.service ? 'selected' : ''} data-service={s.service} onClick={() => setSel(s.service)}>
                    <td>
                      <b>{s.service}</b> {s.role ? <span className="dim">{s.role}</span> : null}
                      {suspects.has(s.service) ? <span className="tag suspect">Brain {suspects.get(s.service)?.status.toLowerCase()}</span> : null}
                    </td>
                    <td className="mono" data-src={`${route}#/data/services/${i}/errors`}>
                      {s.requests} · <span className={s.errors ? 'bad' : ''}>{s.errors}</span>
                    </td>
                    <td>
                      <Bars buckets={s.buckets} />
                    </td>
                    <td className="mono">
                      <span data-src={`${route}#/data/services/${i}/p50_ms`}>{s.p50_ms ?? '—'}</span> ·{' '}
                      <span data-src={`${route}#/data/services/${i}/p95_ms`}>{s.p95_ms ?? '—'}</span>
                    </td>
                    <td className="mono">
                      {s.first_bucket_p95_ms ?? '—'} → {s.peak_bucket_p95_ms ?? '—'}
                    </td>
                    <td className="mono">
                      {s.pods ? `${s.pods_ready}/${s.pods}` : '—'} · {s.restarts}
                      {s.revision !== null ? <span className="dim"> rev {s.revision}</span> : null}
                    </td>
                    <td>
                      {s.symptoms.length ? s.symptoms.map((x) => <span key={x} className="tag warn">{x.replace(/_/g, ' ').toLowerCase()}</span>) : <span className="dim">none</span>}
                      {s.events.length ? (
                        <div className="dim">
                          {s.events
                            .slice(0, 3)
                            .map((e) => `${e.reason}${e.count > 1 ? ` ×${e.count}` : ''}`)
                            .join(', ')}
                          {s.events.length > 3 ? ` +${s.events.length - 3}` : ''}
                        </div>
                      ) : null}
                    </td>
                  </tr>
                ))}
            </tbody>
          </table>
          <details>
            <summary>Definitions</summary>
            <ul className="odys-problems">
              {w.definitions.map((d) => (
                <li key={d}>{d}</li>
              ))}
              {w.kubernetes_covered_from ? <li>Kubernetes status covered from {w.kubernetes_covered_from}</li> : null}
            </ul>
          </details>
        </Panel>
      ) : null}
    </>
  )
}

function Bars({ buckets }: { buckets: Schemas['ODYSWorldBucket'][] }) {
  const max = Math.max(1, ...buckets.map((b) => b.errors))
  const n = buckets.length || 1
  return (
    <svg className="bars" width={n * 6} height={18} role="img" aria-label={`errors per bucket: ${buckets.map((b) => b.errors).join(', ')}`}>
      {buckets.map((b, i) => {
        const h = b.errors ? Math.max(2, (b.errors / max) * 16) : 1
        return <rect key={i} x={i * 6} y={18 - h} width={4} height={h} className={b.errors ? 'bar-err' : 'bar-ok'} />
      })}
    </svg>
  )
}

export function Graph({
  w,
  suspects,
  sel,
  onSel,
  route,
  live = false,
}: {
  w: Schemas['ODYSReplayWorld']
  suspects: Map<string, { status: string; mechanism: string; posterior: number }>
  sel: string | null
  onSel: (s: string) => void
  route: string
  live?: boolean
}) {
  const shown = useMemo(() => {
    const linked = new Set(w.edges.flatMap((e) => [e.from, e.to]))
    // live: every application service stays on the grid (an idle one shows its pods), so the picture does not shrink
    // when traffic stops reaching part of the world
    return w.services.filter((s) => linked.has(s.service) || (s.application && (live || s.requests > 0)))
  }, [w, live])
  const placed = useMemo(
    () =>
      w.edges.length === 0
        ? grid(shown.map((s) => s.service))
        : layout(
            shown.map((s) => ({ id: s.service, w: W, h: H })),
            w.edges.filter((e) => shown.some((s) => s.service === e.from) && shown.some((s) => s.service === e.to)).map((e) => ({ from: e.from, to: e.to })),
          ),
    [shown, w.edges],
  )
  const idx = new Map(w.services.map((s, i) => [s.service, i]))
  const maxCalls = Math.max(1, ...w.edges.map((e) => e.calls))
  return (
    <div className="world-graph" data-testid="replay-graph">
      <svg
        viewBox={`-10 -10 ${placed.width + 20} ${placed.height + 20}`}
        width={placed.width + 20}
        height={placed.height + 20}
        role="img"
        aria-label="observed service topology"
      >
        <defs>
          <marker id="rw-arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse">
            <path d="M 0 0 L 10 5 L 0 10 z" className="rw-arrow" />
          </marker>
        </defs>
        {w.edges.map((e) => {
          const p = placed.edges.get(edgeKey(e.from, e.to))
          if (!p) return null
          const d = smoothPath(p.points)
          return (
            <path
              key={`${e.from}-${e.to}-${e.kind}`}
              d={d}
              className={`rw-edge ${e.errors ? 'err' : ''} ${e.kind === 'ASYNC' ? 'async' : ''}`}
              strokeWidth={1 + (3 * e.calls) / maxCalls}
              markerEnd="url(#rw-arrow)"
            >
              <title>
                {e.from} → {e.to} ({e.kind}): {e.calls} calls, {e.errors} errors
              </title>
            </path>
          )
        })}
        {shown.map((s) => {
          const n = placed.nodes.get(s.service)
          if (!n) return null
          const sus = suspects.get(s.service)
          return (
            <g
              key={s.service}
              transform={`translate(${n.x - n.w / 2},${n.y - n.h / 2})`}
              className={`rw-node st-${errClass(s, live)} ${sus ? `suspect suspect-${sus.status.toLowerCase()}` : ''} ${sel === s.service ? 'sel' : ''}`}
              onClick={() => onSel(s.service)}
              data-service={s.service}
              data-src={`${route}#/data/services/${idx.get(s.service)}`}
            >
              <rect width={n.w} height={n.h} rx={7} />
              <text x={10} y={18} className="rw-name">
                {s.service}
              </text>
              <text x={10} y={34} className="rw-meta">
                {s.requests
                  ? live
                    ? `${s.errors}/${s.requests} err`
                    : `${s.errors}/${s.requests} err · p95 ${s.p95_ms === null ? '—' : Math.round(s.p95_ms)} ms`
                  : s.pods
                    ? `${s.pods_ready}/${s.pods} ready`
                    : 'no server spans'}
              </text>
              {sus ? (
                <text x={live ? 2 : n.w - 8} y={live ? -6 : 14} textAnchor={live ? 'start' : 'end'} className="rw-suspect">
                  {sus.status === 'LEADING' ? 'Brain: leading' : 'Brain: supported'}
                </text>
              ) : null}
            </g>
          )
        })}
      </svg>
      <div className="world-legend dim">
        {live ? (
          <>
            <span className="lg st-ok">no errors in the last 60 s</span> <span className="lg st-critical">5xx errors in the last 60 s / pods not ready</span>{' '}
            <span className="lg suspect">outlined: the Brain&apos;s suspects (its own live decision)</span> · calls are drawn after the seal (traces)
          </>
        ) : (
          <>
            <span className="lg st-ok">no errors</span> <span className="lg st-degraded">errors observed</span> <span className="lg st-critical">pods not ready / restarts</span>{' '}
            <span className="lg suspect">outlined: the Brain&apos;s suspects (its own decision)</span> · edge width: calls · dashed: asynchronous
          </>
        )}
      </div>
    </div>
  )
}

// grid places the services of a world without observed calls (a live view has no traces) in rows of five
function grid(ids: string[]): ReturnType<typeof layout> {
  const cols = 5
  const gx = W + 28
  const gy = H + 34
  const top = 22 // room for the suspect label drawn above a first-row node
  const nodes = new Map(ids.map((id, i) => [id, { x: (i % cols) * gx + W / 2, y: top + Math.floor(i / cols) * gy + H / 2, w: W, h: H }]))
  const rows = Math.max(1, Math.ceil(ids.length / cols))
  return { nodes, edges: new Map(), width: Math.min(ids.length, cols) * gx - 28, height: top + rows * gy - 28 } as unknown as ReturnType<typeof layout>
}
