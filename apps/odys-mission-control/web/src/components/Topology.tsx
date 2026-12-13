// Interactive service topology. Observed structure comes from the trace
// plane (span parent/child across services); node state at the cursor comes
// from derived request health; edge activity from per-step span counts.
// Evaluator mode may overlay the declared world and the fault target.
import { memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type KeyboardEvent as RKE, type PointerEvent as RPE } from 'react'
import type { Schemas } from '../api/client'
import { clusteredLayout, clusterServices, CLUSTER_HEAD, type ClusteredLayout } from '../lib/cluster'
import { dagreFits, declaredFits, edgeKey, layout, NODE_H, NODE_W, smoothPath, timed, type Placed } from '../lib/layout'
import { healthMap, statusTable, stepIndex, STATUS_LABEL, THRESHOLDS, type Status } from '../lib/health'
import { ms, num, pct } from '../lib/format'
import { FOCUS_EVENT, takeFocus } from '../lib/palette'
import { IconFit, IconMinus, IconPlus, IconSearch, IconStatus } from './Icons'

export interface FaultOverlay {
  target: string
  active: boolean
  actuator: string
}

interface Props {
  topology: Schemas['Topology']
  health: Schemas['Health'] | undefined
  cursor: number
  selected: string | null
  onSelect: (service: string | null) => void
  onSelectEdge?: (from: string, to: string) => void
  world?: Schemas['World'] | undefined
  declared?: boolean
  fault?: FaultOverlay | null
  healthRoute: string
}

const ROLES = ['front_door', 'entry', 'mid', 'leaf', 'worker'] as const
const ROLE_LABEL: Record<string, string> = { front_door: 'Front door', entry: 'Entry', mid: 'Mid-tier', leaf: 'Leaf', worker: 'Worker' }
// Graphs beyond dagre's bound (lib/layout.ts dagreFits: 60 nodes or 300
// edges) are clustered and drawn with semantic zoom (G4.4, G4 closure).
// zoom levels of the clustered drawing
export const OVERVIEW_BELOW = 0.45
export const DETAIL_FROM = 0.9
// above this many edges in view, edges are painted on a canvas
export const CANVAS_EDGES = 400
// the opening zoom of a layered graph never goes below this unless the
// canvas height forces it (the whole graph is one Fit away)
export const READABLE_K = 0.6
const RES_W = 136
const RES_H = 40

interface View {
  x: number
  y: number
  k: number
}

export default function Topology(p: Props) {
  const wrap = useRef<HTMLDivElement>(null)
  const svgRef = useRef<SVGSVGElement>(null)
  const [size, setSize] = useState({ w: 800, h: 520 })
  // null = fitted to the viewport; a user pan/zoom stores an explicit view
  const [userView, setView] = useState<View | null>(null)
  const [query, setQuery] = useState('')
  const [roles, setRoles] = useState<Set<string>>(new Set(ROLES))
  const [affectedOnly, setAffectedOnly] = useState(false)
  const [hover, setHover] = useState<string | null>(null)
  const drag = useRef<{ x: number; y: number; vx: number; vy: number } | null>(null)
  const [grabbing, setGrabbing] = useState(false)

  const hm = useMemo(() => healthMap(p.health), [p.health])
  // status of every service at every step, computed once per health payload
  const statuses = useMemo(() => statusTable(p.health), [p.health])
  const nodeById = useMemo(() => new Map(p.topology.nodes.map((n) => [n.service, n])), [p.topology.nodes])
  const svcIndex = useMemo(() => new Map((p.health?.services ?? []).map((s, i) => [s.service, i])), [p.health])
  const idx = stepIndex(p.health, p.cursor)
  const bin = Math.min(Math.max(Math.floor(p.cursor / p.topology.step_s), 0), p.topology.bins - 1)

  const declaredOn = Boolean(p.declared && p.world && declaredFits(p.topology, p.world))
  const graph = useMemo(() => {
    const nodes = p.topology.nodes.map((n) => ({ id: n.service, w: NODE_W, h: NODE_H, kind: 'service' as const, node: n }))
    const edges = p.topology.edges.map((e) => ({ from: e.from, to: e.to }))
    const resources: { id: string; w: number; h: number; kind: 'resource'; label: string; rk: string }[] = []
    const declaredEdges: { from: string; to: string; kind: string; observed: boolean }[] = []
    if (declaredOn && p.world) {
      const observed = new Set(p.topology.edges.map((e) => edgeKey(e.from, e.to)))
      for (const d of p.world.datastores) resources.push({ id: `res:${d.name}`, w: RES_W, h: RES_H, kind: 'resource', label: d.name, rk: d.kind })
      for (const q of p.world.queues) resources.push({ id: `res:${q.name}`, w: RES_W, h: RES_H, kind: 'resource', label: q.name, rk: 'queue' })
      for (const b of p.world.bindings) {
        const from = b.source.name
        const to = b.target.kind === 'actor' ? b.target.name : `res:${b.target.name}`
        const isObserved = observed.has(edgeKey(from, to))
        declaredEdges.push({ from, to, kind: b.kind, observed: isObserved })
        if (!isObserved) edges.push({ from, to })
      }
    }
    return { nodes, resources, edges, declaredEdges }
  }, [p.topology, p.world, declaredOn])

  // dagre only within its measured bound; anything larger is clustered
  const clustered = !declaredOn && !dagreFits(p.topology.nodes.length, p.topology.edges.length)
  // the packing follows the canvas shape, rounded so resizes rarely re-lay
  const aspect = Math.min(4, Math.max(1, Math.round((size.w / Math.max(1, size.h - 40)) * 2) / 2))
  const clusters = useMemo(
    () =>
      clustered
        ? timed('odys:layout:cluster', () =>
            clusterServices(
              p.topology.nodes.map((n) => ({ service: n.service, role: n.role, spans: n.spans })),
              p.topology.edges.map((e) => ({ from: e.from, to: e.to, spans: e.spans })),
            ),
          )
        : null,
    [clustered, p.topology],
  )
  const placed = useMemo<Placed | ClusteredLayout>(
    () =>
      clusters
        ? timed('odys:layout:place', () =>
            clusteredLayout(
              clusters,
              p.topology.edges.map((e) => ({ from: e.from, to: e.to, spans: e.spans })),
              { w: NODE_W, h: NODE_H },
              aspect,
            ),
          )
        : timed('odys:layout:dagre', () => layout([...graph.nodes, ...graph.resources], graph.edges)),
    [clusters, graph, p.topology.edges, aspect],
  )
  const cl = clusters ? (placed as ClusteredLayout) : null
  const paths = useMemo(() => {
    const m = new Map<string, string>()
    for (const [k, e] of placed.edges) m.set(k, smoothPath(e.points))
    return m
  }, [placed])
  const onSelectRef = useRef(p.onSelect)
  const onSelectEdgeRef = useRef(p.onSelectEdge)
  useEffect(() => {
    onSelectRef.current = p.onSelect
    onSelectEdgeRef.current = p.onSelectEdge
  })
  const selectNode = useCallback((svc: string, sel: boolean) => onSelectRef.current(sel ? null : svc), [])
  const selectEdge = useCallback((a: string, b: string) => onSelectEdgeRef.current?.(a, b), [])

  // whole: the whole graph in the canvas (the Fit button). fitted: the
  // opening view. A layered (dagre) graph much wider than the canvas (a long
  // call chain) would open at an unreadable zoom, so it opens at a readable
  // zoom from its left edge (the front door) instead, and says so; the
  // clustered drawing keeps opening at its overview.
  const whole = useMemo<View>(() => {
    if (!placed.width) return { x: 0, y: 0, k: 1 }
    const k = Math.min(size.w / placed.width, (size.h - 40) / placed.height, 1.6) * 0.94
    return { k, x: (size.w - placed.width * k) / 2, y: (size.h - placed.height * k) / 2 + 12 }
  }, [placed, size])
  const fitted = useMemo<View>(() => {
    if (clustered || !placed.width || whole.k >= READABLE_K) return whole
    const k = Math.max(whole.k, Math.min(READABLE_K, ((size.h - 40) / placed.height) * 0.94))
    return { k, x: 16, y: (size.h - placed.height * k) / 2 + 12 }
  }, [clustered, placed, size, whole])
  // Fit chooses the whole graph until the next pan or zoom
  const [fitAll, setFitAll] = useState(false)
  const opening = fitAll ? whole : fitted
  const partial = userView === null && opening !== whole
  const view = userView ?? opening
  const fittedRef = useRef(opening)
  const wholeRef = useRef(whole)
  useEffect(() => {
    fittedRef.current = opening
    wholeRef.current = whole
  }, [opening, whole])
  const fit = useCallback(() => {
    setFitAll(true)
    setView(null)
  }, [])

  useLayoutEffect(() => {
    const el = wrap.current
    if (!el) return
    const ro = new ResizeObserver(([e]) => {
      if (e) setSize({ w: Math.max(240, e.contentRect.width), h: Math.max(240, e.contentRect.height) })
    })
    ro.observe(el)
    return () => ro.disconnect()
  }, [])

  useEffect(() => {
    const el = svgRef.current
    if (!el) return
    const onWheel = (ev: WheelEvent) => {
      ev.preventDefault()
      const r = el.getBoundingClientRect()
      const px = ev.clientX - r.left
      const py = ev.clientY - r.top
      setView((cur) => {
        const v = cur ?? fittedRef.current
        const k = Math.min(4, Math.max(Math.min(0.15, wholeRef.current.k), v.k * Math.exp(-ev.deltaY * 0.0015)))
        return { k, x: px - ((px - v.x) * k) / v.k, y: py - ((py - v.y) * k) / v.k }
      })
    }
    el.addEventListener('wheel', onWheel, { passive: false })
    return () => el.removeEventListener('wheel', onWheel)
  }, [])

  const zoomBy = (f: number) =>
    setView((cur) => {
      const v = cur ?? opening
      const k = Math.min(4, Math.max(Math.min(0.15, whole.k), v.k * f))
      const cx = size.w / 2
      const cy = size.h / 2
      return { k, x: cx - ((cx - v.x) * k) / v.k, y: cy - ((cy - v.y) * k) / v.k }
    })

  const centerOn = (id: string) => {
    const n = placed.nodes.get(id)
    if (!n) return
    setView((cur) => {
      const v = cur ?? opening
      const k = Math.max(v.k, 0.9)
      return { k, x: size.w / 2 - n.x * k, y: size.h / 2 - n.y * k }
    })
  }

  // zoomToCluster frames one cluster at the compact level or closer
  // zoomToCluster frames one cluster at the compact level or closer.
  // Overview dots are too small to aim at: a dot opens its cluster and
  // selects the service. Both are stable callbacks (through refs) so the
  // memoized cluster and dot components never re-render for them.
  const zoomRef = useRef<(id: string) => void>(() => {})
  const openRef = useRef<(svc: string) => void>(() => {})
  useEffect(() => {
    zoomRef.current = (id) => {
      const b = cl?.clusters.get(id)
      if (!b) return
      const k = Math.max(OVERVIEW_BELOW + 0.01, Math.min(DETAIL_FROM + 0.3, (size.w / b.w) * 0.9, (size.h / b.h) * 0.9))
      setView({ k, x: size.w / 2 - b.x * k, y: size.h / 2 - b.y * k })
    }
    openRef.current = (svc) => {
      const c = cl?.clusterOf.get(svc)
      if (c) zoomRef.current(c)
      onSelectRef.current(svc)
    }
  })
  // a focus request (command palette) brings the service into view at the
  // detail level, which also opens its cluster
  const focusRef = useRef<(svc: string) => void>(() => {})
  useEffect(() => {
    focusRef.current = (svc) => {
      if (!placed.nodes.has(svc)) return
      centerOn(svc)
    }
  })
  useEffect(() => {
    const pending = takeFocus()
    if (pending) focusRef.current(pending)
    const on = (e: Event) => {
      takeFocus()
      focusRef.current((e as CustomEvent<string>).detail)
    }
    window.addEventListener(FOCUS_EVENT, on)
    return () => window.removeEventListener(FOCUS_EVENT, on)
  }, [])
  const zoomToCluster = useCallback((id: string) => zoomRef.current(id), [])
  const openInCluster = useCallback((svc: string) => openRef.current(svc), [])

  const onPointerDown = (e: RPE<SVGSVGElement>) => {
    // panning starts on the background only: capturing the pointer would
    // swallow the click of a node, cluster or edge
    if ((e.target as Element).closest('[data-node], [data-cluster], .edge-hit')) return
    drag.current = { x: e.clientX, y: e.clientY, vx: view.x, vy: view.y }
    setGrabbing(true)
    ;(e.currentTarget as Element).setPointerCapture(e.pointerId)
  }
  const onPointerMove = (e: RPE<SVGSVGElement>) => {
    const d = drag.current
    if (!d) return
    setView((cur) => ({ ...(cur ?? opening), x: d.vx + e.clientX - d.x, y: d.vy + e.clientY - d.y }))
  }
  const onPointerUp = () => {
    drag.current = null
    setGrabbing(false)
  }

  const q = query.trim().toLowerCase()
  const matches = useMemo(() => (q ? p.topology.nodes.filter((n) => n.service.includes(q)).map((n) => n.service) : []), [q, p.topology.nodes])

  const statusOf = (svc: string): Status => (idx >= 0 ? (statuses.get(svc)?.[idx] ?? 'unknown') : 'unknown')
  const neighbours = useMemo(() => {
    const focus = hover ?? p.selected
    if (!focus) return null
    const s = new Set([focus])
    for (const e of p.topology.edges) {
      if (e.from === focus) s.add(e.to)
      if (e.to === focus) s.add(e.from)
    }
    return s
  }, [hover, p.selected, p.topology.edges])

  const visible = (n: Schemas['TopologyNode']) => {
    if (n.role && !roles.has(n.role)) return false
    if (affectedOnly && statusOf(n.service) === 'ok') return false
    return true
  }

  const onKey = (e: RKE<HTMLDivElement>) => {
    if ((e.target as HTMLElement).tagName === 'INPUT') return
    if (e.key === '+' || e.key === '=') zoomBy(1.2)
    else if (e.key === '-') zoomBy(1 / 1.2)
    else if (e.key === '0') fit()
    else if (e.key === 'Escape') p.onSelect(null)
    else return
    e.preventDefault()
  }

  const fs = p.fault

  // Semantic zoom (clustered graphs only): overview draws cluster frames,
  // member status dots and aggregated cluster edges; compact draws named
  // pills; detail draws full cards. Members and edges outside the viewport
  // are not drawn in compact and detail.
  const level: 'overview' | 'compact' | 'detail' = !cl ? 'detail' : view.k < OVERVIEW_BELOW ? 'overview' : view.k < DETAIL_FROM ? 'compact' : 'detail'
  const margin = 120 / view.k
  const vp = { x0: -view.x / view.k - margin, y0: -view.y / view.k - margin, x1: (size.w - view.x) / view.k + margin, y1: (size.h - view.y) / view.k + margin }
  const inView = (b: { x: number; y: number; w: number; h: number }) =>
    !cl || level === 'overview' || (b.x + b.w / 2 >= vp.x0 && b.x - b.w / 2 <= vp.x1 && b.y + b.h / 2 >= vp.y0 && b.y - b.h / 2 <= vp.y1)
  const edgeByKey = useMemo(() => new Map(p.topology.edges.map((e) => [edgeKey(e.from, e.to), e])), [p.topology.edges])
  const edgeState = (e: Schemas['TopologyEdge']): 'err' | 'active' | 'idle' =>
    (e.bin_errors[bin] ?? 0) > 0 ? 'err' : (e.bin_spans[bin] ?? 0) > 0 ? 'active' : 'idle'
  const memberEdges =
    level === 'overview'
      ? []
      : p.topology.edges.flatMap((e) => {
          const k = edgeKey(e.from, e.to)
          const pl = placed.edges.get(k)
          const d = paths.get(k)
          if (!pl || !d) return []
          const xs = pl.points.map((pt) => pt.x)
          const ys = pl.points.map((pt) => pt.y)
          const box = { x: (Math.min(...xs) + Math.max(...xs)) / 2, y: (Math.min(...ys) + Math.max(...ys)) / 2, w: Math.max(...xs) - Math.min(...xs), h: Math.max(...ys) - Math.min(...ys) }
          if (!inView(box)) return []
          const fromN = nodeById.get(e.from)
          const toN = nodeById.get(e.to)
          return [
            {
              e,
              k,
              d,
              points: pl.points,
              state: edgeState(e),
              hidden: Boolean((fromN && !visible(fromN)) || (toN && !visible(toN))),
              dim: Boolean((neighbours && !(neighbours.has(e.from) && neighbours.has(e.to))) || (q && !(matches.includes(e.from) || matches.includes(e.to)))),
            },
          ]
        })
  const onCanvas = memberEdges.length > CANVAS_EDGES
  const clusterEdges = cl && level === 'overview' ? [...cl.clusterEdges.entries()].sort((a, b) => b[1].spans - a[1].spans || a[0].localeCompare(b[0])).slice(0, 150) : []

  return (
    <div className="topology" onKeyDown={onKey}>
      <div className="topo-toolbar" role="toolbar" aria-label="Topology controls">
        <label className="search">
          <IconSearch width={15} height={15} />
          <input
            type="search"
            placeholder="Find service"
            aria-label="Find service"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && matches[0]) {
                centerOn(matches[0])
                p.onSelect(matches[0])
              }
            }}
          />
          {q ? <span className="search-count">{matches.length}</span> : null}
        </label>
        <div className="chips" role="group" aria-label="Filter by role">
          {ROLES.map((r) => (
            <button
              key={r}
              type="button"
              className={`chip ${roles.has(r) ? 'on' : ''}`}
              aria-pressed={roles.has(r)}
              onClick={() =>
                setRoles((s) => {
                  const n = new Set(s)
                  if (n.has(r)) n.delete(r)
                  else n.add(r)
                  return n
                })
              }
            >
              {ROLE_LABEL[r]}
            </button>
          ))}
          <button type="button" className={`chip ${affectedOnly ? 'on warn' : ''}`} aria-pressed={affectedOnly} onClick={() => setAffectedOnly((v) => !v)}>
            Affected at cursor
          </button>
        </div>
      </div>
      <div className="topo-zoom" role="group" aria-label="Zoom">
        <button type="button" className="icon-btn" onClick={() => zoomBy(1.2)} aria-label="Zoom in">
          <IconPlus />
        </button>
        <button type="button" className="icon-btn" onClick={() => zoomBy(1 / 1.2)} aria-label="Zoom out">
          <IconMinus />
        </button>
        <button type="button" className="icon-btn" onClick={fit} aria-label="Fit graph">
          <IconFit />
        </button>
        <span className="zoom-level" aria-live="polite">
          {Math.round(view.k * 100)}%
        </span>
        {partial ? (
          <span className="zoom-mode" data-testid="zoom-partial" title="The graph is wider than the view: it opens at a readable zoom from its left edge. Drag to pan; Fit shows the whole graph.">
            wider than the view · drag to pan · Fit shows all
          </span>
        ) : null}
        {clusters ? (
          <span className="zoom-mode" data-testid="zoom-mode">
            {level} · {clusters.length} clusters
          </span>
        ) : null}
      </div>
      <div className="topo-canvas" ref={wrap} tabIndex={-1} data-level={level} data-clusters={clusters?.length ?? 0} data-edges-in-view={memberEdges.length} data-edges={p.topology.edges.length}>
        {onCanvas ? <EdgeCanvas edges={memberEdges} view={view} width={size.w} height={size.h} /> : null}
        <svg
          ref={svgRef}
          width={size.w}
          height={size.h}
          className={grabbing ? 'grabbing' : ''}
          onPointerDown={onPointerDown}
          onPointerMove={onPointerMove}
          onPointerUp={onPointerUp}
          onPointerCancel={onPointerUp}
          role="group"
          aria-label={`Service topology: ${p.topology.nodes.length} services, ${p.topology.edges.length} observed dependencies`}
          data-testid="topology-svg"
        >
          <defs>
            <pattern id="grid" width="24" height="24" patternUnits="userSpaceOnUse" patternTransform={`translate(${view.x % 24},${view.y % 24})`}>
              <path d="M24 0H0V24" fill="none" stroke="var(--grid)" strokeWidth="1" />
            </pattern>
            <marker id="arrow" viewBox="0 0 8 8" refX="7" refY="4" markerWidth="6" markerHeight="6" orient="auto-start-reverse">
              <path d="M0 0 8 4 0 8z" fill="var(--text-4)" />
            </marker>
            <marker id="arrow-err" viewBox="0 0 8 8" refX="7" refY="4" markerWidth="6" markerHeight="6" orient="auto-start-reverse">
              <path d="M0 0 8 4 0 8z" fill="var(--critical)" />
            </marker>
          </defs>
          <rect width="100%" height="100%" fill="url(#grid)" />
          <g transform={`translate(${view.x},${view.y}) scale(${view.k})`}>
            {graph.declaredEdges
              .filter((d) => !d.observed)
              .map((d) => {
                const pl = placed.edges.get(edgeKey(d.from, d.to))
                if (!pl) return null
                return <path key={`d-${d.from}-${d.to}`} d={smoothPath(pl.points)} className={`edge declared kind-${d.kind}`} />
              })}
            {clusters && cl
              ? clusters.map((c) => {
                  const box = cl.clusters.get(c.id)!
                  const counts = { critical: 0, degraded: 0, ok: 0, unknown: 0 }
                  for (const m of c.members) counts[statusOf(m)]++
                  return (
                    <ClusterView
                      key={c.id}
                      id={c.id}
                      label={c.label}
                      x={box.x - box.w / 2}
                      y={box.y - box.h / 2}
                      w={box.w}
                      h={box.h}
                      members={c.members.length}
                      critical={counts.critical}
                      degraded={counts.degraded}
                      unknown={counts.unknown}
                      level={level}
                      onZoom={zoomToCluster}
                    />
                  )
                })
              : null}
            {clusterEdges.map(([k, ce]) => {
              let state: 'err' | 'active' | 'idle' = 'idle'
              for (const mk of ce.members) {
                const st = edgeState(edgeByKey.get(mk)!)
                if (st === 'err') {
                  state = 'err'
                  break
                }
                if (st === 'active') state = 'active'
              }
              return (
                <EdgeView key={k} from={ce.from} to={ce.to} d={smoothPath(ce.points)} state={state} width={1.5 + Math.log2(1 + ce.spans) * 0.7} hidden={false} dim={false}
                  title={`${ce.members.length} observed dependencies between clusters: ${ce.spans} spans`} />
              )
            })}
            {!onCanvas
              ? memberEdges.map((m) => (
                  <EdgeView key={m.k} from={m.e.from} to={m.e.to} d={m.d} state={m.state} width={1 + Math.log2(1 + m.e.spans) * 0.45} hidden={m.hidden} dim={m.dim}
                    title={`${m.e.from} calls ${m.e.to}: ${m.e.spans} spans, ${m.e.error_spans} errors`} onSelect={selectEdge} />
                ))
              : null}
            {graph.resources.map((r) => {
              const n = placed.nodes.get(r.id)
              if (!n) return null
              return (
                <g key={r.id} transform={`translate(${n.x - n.w / 2},${n.y - n.h / 2})`} className="res-node">
                  <rect width={n.w} height={n.h} rx={n.h / 2} />
                  <text x={14} y={16} className="res-kind">
                    {r.rk}
                  </text>
                  <text x={14} y={30} className="res-name">
                    {r.label}
                  </text>
                </g>
              )
            })}
            {p.topology.nodes.map((node) => {
              const n = placed.nodes.get(node.service)
              if (!n || !inView(n)) return null
              const status = statusOf(node.service)
              const common = {
                service: node.service,
                role: node.role ?? '',
                status,
                selected: p.selected === node.service,
                dim: Boolean((neighbours && !neighbours.has(node.service)) || (q && !matches.includes(node.service))),
                visible: visible(node),
                target: fs?.target === node.service,
                onSelect: selectNode,
                onHover: setHover,
              }
              if (level === 'overview') return <DotView key={node.service} {...common} onSelect={openInCluster} x={n.x} y={n.y} />
              if (level === 'compact') return <PillView key={node.service} {...common} x={n.x - n.w / 2} y={n.y - n.h / 2} w={n.w} h={n.h} />
              const h = hm.get(node.service)
              const err = idx >= 0 ? h?.error_ratio[idx] : null
              return (
                <NodeView
                  key={node.service}
                  node={node}
                  x={n.x - n.w / 2}
                  y={n.y - n.h / 2}
                  w={n.w}
                  h={n.h}
                  status={status}
                  rps={num(idx >= 0 ? h?.rps[idx] : null)}
                  err={pct(err)}
                  errBad={err != null && err >= THRESHOLDS.errorDegraded}
                  p95={ms(idx >= 0 ? h?.p95_ms[idx] : null)}
                  src={`${p.healthRoute}#/data/services/${svcIndex.get(node.service) ?? -1}`}
                  idx={idx}
                  selected={common.selected}
                  dim={common.dim}
                  visible={common.visible}
                  target={common.target}
                  targetActive={Boolean(fs?.active)}
                  onSelect={selectNode}
                  onHover={setHover}
                />
              )
            })}
          </g>
        </svg>
        <div className="topo-legend" aria-hidden>
          {(['ok', 'degraded', 'critical', 'unknown'] as Status[]).map((s) => (
            <span key={s} className={`legend-item st-${s}`}>
              <IconStatus status={s} width={13} height={13} />
              {STATUS_LABEL[s]}
            </span>
          ))}
          <span className="legend-note">
            display thresholds: error ≥ {THRESHOLDS.errorCritical * 100}% critical, ≥ {THRESHOLDS.errorDegraded * 100}% or p95 ≥ {THRESHOLDS.latencyFactor}× own baseline degraded
          </span>
        </div>
        {fs ? (
          <div className={`fault-banner ${fs.active ? 'active' : ''}`} role="note">
            <span className="fb-dot" aria-hidden />
            Fault target <b className="mono">{fs.target}</b> · <span className="mono">{fs.actuator}</span> · {fs.active ? 'active at cursor' : 'inactive at cursor'}
          </div>
        ) : null}
      </div>
    </div>
  )
}

// EdgeView and NodeView take only primitive props, so a cursor step
// re-renders just the edges and nodes whose state at the new step differs.
const EdgeView = memo(function EdgeView(e: {
  from: string
  to: string
  d: string
  state: 'err' | 'active' | 'idle'
  width: number
  hidden: boolean
  dim: boolean
  title: string
  onSelect?: (from: string, to: string) => void
}) {
  return (
    <g className={`edge-g ${e.hidden ? 'hidden' : ''} ${e.dim ? 'dim' : ''}`}>
      <path d={e.d} className={`edge ${e.state}`} strokeWidth={e.width} markerEnd={e.state === 'err' ? 'url(#arrow-err)' : 'url(#arrow)'} />
      {e.state === 'err' ? <path d={e.d} className="edge-flow" strokeWidth={Math.max(1.5, e.width)} /> : null}
      {e.onSelect ? (
        <path d={e.d} className="edge-hit" onClick={() => e.onSelect?.(e.from, e.to)}>
          <title>{e.title}</title>
        </path>
      ) : (
        <title>{e.title}</title>
      )}
    </g>
  )
})

const NodeView = memo(function NodeView(n: {
  node: Schemas['TopologyNode']
  x: number
  y: number
  w: number
  h: number
  status: Status
  rps: string
  err: string
  errBad: boolean
  p95: string
  src: string
  idx: number
  selected: boolean
  dim: boolean
  visible: boolean
  target: boolean
  targetActive: boolean
  onSelect: (service: string, selected: boolean) => void
  onHover: (service: string | null) => void
}) {
  const node = n.node
  const slots = [...node.call_slots, ...node.queue_slots, ...node.datastore_slots]
  return (
    <g
      data-node={node.service}
      data-status={n.status}
      transform={`translate(${n.x},${n.y})`}
      className={`node st-${n.status} ${n.selected ? 'selected' : ''} ${n.dim ? 'dim' : ''} ${n.visible ? '' : 'hidden'} ${n.target ? 'target' : ''}`}
      tabIndex={n.visible ? 0 : -1}
      role="button"
      aria-pressed={n.selected}
      aria-label={`${node.service}, ${ROLE_LABEL[node.role ?? ''] ?? 'service'}, ${STATUS_LABEL[n.status]}${n.target ? ', fault target' : ''}`}
      onClick={() => n.onSelect(node.service, n.selected)}
      onKeyDown={(e) => {
        if (e.key === 'Enter' || e.key === ' ') {
          e.preventDefault()
          n.onSelect(node.service, n.selected)
        }
      }}
      onPointerEnter={() => n.onHover(node.service)}
      onPointerLeave={() => n.onHover(null)}
    >
      {n.target ? <rect className={`target-ring ${n.targetActive ? 'active' : ''}`} x={-7} y={-7} width={n.w + 14} height={n.h + 14} rx={16} /> : null}
      <rect className="node-body" width={n.w} height={n.h} rx={11} />
      <rect className="node-status" x={0} y={10} width={3} height={n.h - 20} rx={1.5} />
      <text x={14} y={20} className="node-name">
        {node.service}
      </text>
      <text x={n.w - 12} y={20} className="node-role" textAnchor="end">
        {(ROLE_LABEL[node.role ?? ''] ?? '').toUpperCase()}
      </text>
      <text x={14} y={41} className="node-stats">
        <tspan data-src={`${n.src}/rps/${n.idx}`}>{n.rps}</tspan>
        <tspan className="unit"> rps </tspan>
        <tspan className={n.errBad ? 'bad' : ''} data-src={`${n.src}/error_ratio/${n.idx}`}>
          {n.err}
        </tspan>
        <tspan className="unit"> err </tspan>
        <tspan data-src={`${n.src}/p95_ms/${n.idx}`}>{n.p95}</tspan>
      </text>
      {slots.length > 0 ? (
        <g transform={`translate(${n.w - 10},${n.h - 9})`} className="slot-dots" aria-hidden>
          {slots.slice(0, 8).map((s, i) => (
            <circle key={s} cx={-i * 7} cy={0} r={2.2} className={`slot slot-${s[0]}`} />
          ))}
        </g>
      ) : null}
    </g>
  )
})

const ClusterView = memo(function ClusterView(c: {
  id: string
  label: string
  x: number
  y: number
  w: number
  h: number
  members: number
  critical: number
  degraded: number
  unknown: number
  level: string
  onZoom: (id: string) => void
}) {
  const worst = c.critical ? 'critical' : c.degraded ? 'degraded' : 'ok'
  const summary = `${c.members} services${c.critical ? `, ${c.critical} critical` : ''}${c.degraded ? `, ${c.degraded} degraded` : ''}${c.unknown ? `, ${c.unknown} no data` : ''}`
  return (
    <g
      className={`cluster st-${worst} lvl-${c.level}`}
      transform={`translate(${c.x},${c.y})`}
      data-cluster={c.id}
      role="button"
      tabIndex={0}
      aria-label={`Cluster ${c.label}: ${summary}. Zoom in`}
      onClick={() => c.onZoom(c.id)}
      onKeyDown={(e) => {
        if (e.key === 'Enter' || e.key === ' ') {
          e.preventDefault()
          c.onZoom(c.id)
        }
      }}
    >
      <rect className="cluster-frame" width={c.w} height={c.h} rx={18} />
      {c.level === 'overview' ? (
        // overview: the hub's name only; the counts stay in the label above
        <text x={22} y={CLUSTER_HEAD / 2 + 14} className="cluster-label">
          {c.label.replace(/ group( \d+\/\d+)?$/, '')}
        </text>
      ) : (
        <>
          <text x={22} y={CLUSTER_HEAD / 2 + 8} className="cluster-label">
            {c.label}
          </text>
          <text x={c.w - 22} y={CLUSTER_HEAD / 2 + 8} className="cluster-count" textAnchor="end">
            {summary}
          </text>
        </>
      )}
    </g>
  )
})

interface MemberProps {
  service: string
  role: string
  status: Status
  selected: boolean
  dim: boolean
  visible: boolean
  target: boolean
  onSelect: (service: string, selected: boolean) => void
  onHover: (service: string | null) => void
}

function memberAttrs(m: MemberProps, className: string) {
  return {
    'data-node': m.service,
    'data-status': m.status,
    className: `${className} st-${m.status} ${m.selected ? 'selected' : ''} ${m.dim ? 'dim' : ''} ${m.visible ? '' : 'hidden'} ${m.target ? 'target' : ''}`,
    tabIndex: m.visible ? 0 : -1,
    role: 'button',
    'aria-pressed': m.selected,
    'aria-label': `${m.service}, ${ROLE_LABEL[m.role] ?? 'service'}, ${STATUS_LABEL[m.status]}${m.target ? ', fault target' : ''}`,
    onClick: () => m.onSelect(m.service, m.selected),
    onKeyDown: (e: RKE<SVGGElement>) => {
      if (e.key === 'Enter' || e.key === ' ') {
        e.preventDefault()
        m.onSelect(m.service, m.selected)
      }
    },
    onPointerEnter: () => m.onHover(m.service),
    onPointerLeave: () => m.onHover(null),
  }
}

// overview: one status dot per service, no text
const DotView = memo(function DotView(m: MemberProps & { x: number; y: number }) {
  return (
    <g {...memberAttrs(m, 'dot')} transform={`translate(${m.x},${m.y})`}>
      <circle r={24} className="dot-body" />
      <title>{m.service}</title>
    </g>
  )
})

// compact: a named pill per service
const PillView = memo(function PillView(m: MemberProps & { x: number; y: number; w: number; h: number }) {
  return (
    <g {...memberAttrs(m, 'pill')} transform={`translate(${m.x},${m.y})`}>
      <rect className="node-body" width={m.w} height={m.h} rx={m.h / 2} />
      <circle cx={20} cy={m.h / 2} r={7} className="pill-status" />
      <text x={36} y={m.h / 2 + 6} className="pill-name">
        {m.service}
      </text>
    </g>
  )
})

// EdgeCanvas paints member edges when too many are in view for SVG; the
// dependencies stay listed in the inspector of each service.
function EdgeCanvas({ edges, view, width, height }: { edges: { points: { x: number; y: number }[]; state: string; hidden: boolean; dim: boolean }[]; view: View; width: number; height: number }) {
  const ref = useRef<HTMLCanvasElement>(null)
  useLayoutEffect(() => {
    const c = ref.current
    const ctx = c?.getContext('2d')
    if (!c || !ctx) return
    const dpr = window.devicePixelRatio || 1
    c.width = width * dpr
    c.height = height * dpr
    const css = getComputedStyle(c)
    const color = { err: css.getPropertyValue('--critical').trim() || '#ff5d6c', active: css.getPropertyValue('--text-3').trim() || '#6f7b8b', idle: css.getPropertyValue('--surface-3').trim() || '#2a3340' }
    ctx.setTransform(dpr * view.k, 0, 0, dpr * view.k, dpr * view.x, dpr * view.y)
    ctx.lineWidth = 1.2 / view.k
    for (const state of ['idle', 'active', 'err'] as const) {
      ctx.strokeStyle = color[state]
      ctx.beginPath()
      for (const e of edges) {
        if (e.state !== state || e.hidden) continue
        const [a, ...rest] = e.points
        if (!a) continue
        ctx.globalAlpha = e.dim ? 0.25 : 1
        ctx.moveTo(a.x, a.y)
        for (const p of rest) ctx.lineTo(p.x, p.y)
      }
      ctx.stroke()
    }
  }, [edges, view, width, height])
  return <canvas ref={ref} className="edge-canvas" style={{ width, height }} aria-hidden data-testid="edge-canvas" />
}
