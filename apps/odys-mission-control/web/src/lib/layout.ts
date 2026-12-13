// Deterministic layered layout (dagre). Same graph in, same coordinates out,
// so screenshots and episode-to-episode comparisons are reproducible.
import dagre from '@dagrejs/dagre'

export interface LNode {
  id: string
  w: number
  h: number
  rank?: number
}
export interface LEdge {
  from: string
  to: string
}
export interface Placed {
  nodes: Map<string, { x: number; y: number; w: number; h: number }>
  edges: Map<string, { points: { x: number; y: number }[] }>
  width: number
  height: number
}

// Dagre lays out a graph only while it is fast. Measured in Chromium
// (e2e/layout.spec.ts): about 20 ms for a Day 9 world (26 services, 60
// edges), but seconds at 200 services and 2,000 edges, whatever the ranker.
// Larger graphs use clustering and shelf packing (lib/cluster.ts).
export const DAGRE_MAX_NODES = 60
export const DAGRE_MAX_EDGES = 300
export const dagreFits = (nodes: number, edges: number) => nodes < DAGRE_MAX_NODES && edges <= DAGRE_MAX_EDGES

// declaredFits: the declared overlay (services, datastores and queues, with
// every observed and declared edge) is drawn by dagre, so it is offered only
// for worlds within dagre's bound. Day 9 worlds (15 to 26 services) are.
export const declaredFits = (
  t: { nodes: unknown[]; edges: unknown[] },
  w: { datastores: unknown[]; queues: unknown[]; bindings: unknown[] } | undefined,
) => Boolean(w) && dagreFits(t.nodes.length + (w?.datastores.length ?? 0) + (w?.queues.length ?? 0), t.edges.length + (w?.bindings.length ?? 0))

// Service card size in the topology (layout units).
export const NODE_W = 184
export const NODE_H = 58

export const edgeKey = (from: string, to: string) => `${from}>${to}`

export function layout(nodes: LNode[], edges: LEdge[]): Placed {
  const g = new dagre.graphlib.Graph({ multigraph: false })
  g.setGraph({ rankdir: 'LR', nodesep: 16, ranksep: 92, marginx: 32, marginy: 32, ranker: 'network-simplex' })
  g.setDefaultEdgeLabel(() => ({}))
  const sorted = [...nodes].sort((a, b) => a.id.localeCompare(b.id))
  for (const n of sorted) g.setNode(n.id, { width: n.w, height: n.h })
  const ids = new Set(sorted.map((n) => n.id))
  for (const e of [...edges].sort((a, b) => edgeKey(a.from, a.to).localeCompare(edgeKey(b.from, b.to)))) {
    if (ids.has(e.from) && ids.has(e.to) && e.from !== e.to) g.setEdge(e.from, e.to)
  }
  dagre.layout(g)
  const out: Placed = { nodes: new Map(), edges: new Map(), width: 0, height: 0 }
  for (const id of g.nodes()) {
    const n = g.node(id)
    out.nodes.set(id, { x: n.x, y: n.y, w: n.width, h: n.height })
  }
  for (const e of g.edges()) {
    const ed = g.edge(e)
    out.edges.set(edgeKey(e.v, e.w), { points: ed.points.map((p: { x: number; y: number }) => ({ x: p.x, y: p.y })) })
  }
  const gr = g.graph()
  out.width = gr.width ?? 0
  out.height = gr.height ?? 0
  return out
}

// Smooth path through dagre points (Catmull-Rom converted to cubic Béziers).
export function smoothPath(pts: { x: number; y: number }[]): string {
  if (pts.length === 0) return ''
  const first = pts[0]!
  if (pts.length < 3) return `M${first.x},${first.y} ` + pts.slice(1).map((p) => `L${p.x},${p.y}`).join(' ')
  let d = `M${first.x},${first.y}`
  for (let i = 0; i < pts.length - 1; i++) {
    const p0 = pts[Math.max(0, i - 1)]!
    const p1 = pts[i]!
    const p2 = pts[i + 1]!
    const p3 = pts[Math.min(pts.length - 1, i + 2)]!
    const c1x = p1.x + (p2.x - p0.x) / 6
    const c1y = p1.y + (p2.y - p0.y) / 6
    const c2x = p2.x - (p3.x - p1.x) / 6
    const c2y = p2.y - (p3.y - p1.y) / 6
    d += ` C${c1x.toFixed(1)},${c1y.toFixed(1)} ${c2x.toFixed(1)},${c2y.toFixed(1)} ${p2.x.toFixed(1)},${p2.y.toFixed(1)}`
  }
  return d
}

// timed runs f and records its duration as a User Timing measure, so the
// layout's own cost is measurable apart from rendering (G4 closure; read by
// e2e/perf.spec.ts as performance entries named odys:layout:*).
export function timed<T>(name: string, f: () => T): T {
  const t0 = performance.now()
  const v = f()
  if (typeof performance.measure === 'function') performance.measure(name, { start: t0, end: performance.now() })
  return v
}
