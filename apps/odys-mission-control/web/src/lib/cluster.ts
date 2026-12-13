// Deterministic service clustering for large observed graphs (G4.4).
//
// Label propagation over the observed span graph, undirected and weighted by
// span counts: nodes are visited in sorted id order, each takes the label
// carrying the most weight among its neighbours (ties: the smallest label),
// until no label changes. The front door, which calls every entry, is kept
// out of propagation and forms its own cluster; services with no observed
// edge are grouped by role. Clusters above maxSize are split into sorted
// chunks. The same graph always gives the same clusters, whatever the input
// order. Clusters are a reading aid only: they come from observed traffic,
// never from declared or evaluator data.
import { edgeKey, type Placed } from './layout'

export interface ClusterNode {
  service: string
  role?: string
  spans: number
}
export interface ClusterEdge {
  from: string
  to: string
  spans: number
}
export interface Cluster {
  id: string
  label: string
  members: string[]
}

const ROLE_ORDER = ['front_door', 'entry', 'mid', 'leaf', 'worker', '']

export function clusterServices(nodes: ClusterNode[], edges: ClusterEdge[], maxSize = 24): Cluster[] {
  const ids = nodes.map((n) => n.service).sort()
  const roleOf = new Map(nodes.map((n) => [n.service, n.role ?? '']))
  const front = new Set(ids.filter((id) => roleOf.get(id) === 'front_door'))
  const adj = new Map<string, Map<string, number>>()
  for (const e of edges) {
    if (e.from === e.to || front.has(e.from) || front.has(e.to) || !roleOf.has(e.from) || !roleOf.has(e.to)) continue
    for (const [a, b] of [
      [e.from, e.to],
      [e.to, e.from],
    ] as const) {
      const m = adj.get(a) ?? new Map<string, number>()
      m.set(b, (m.get(b) ?? 0) + Math.max(1, e.spans))
      adj.set(a, m)
    }
  }
  const label = new Map(ids.map((id) => [id, id]))
  for (let round = 0; round < 50; round++) {
    let changed = false
    for (const id of ids) {
      const nb = adj.get(id)
      if (!nb || front.has(id)) continue
      const weight = new Map<string, number>()
      for (const [n, w] of nb) weight.set(label.get(n)!, (weight.get(label.get(n)!) ?? 0) + w)
      let best = label.get(id)!
      let bestW = weight.get(best) ?? 0
      for (const [l, w] of [...weight].sort((a, b) => (a[0] < b[0] ? -1 : 1))) {
        if (w > bestW || (w === bestW && l < best)) {
          best = l
          bestW = w
        }
      }
      if (best !== label.get(id)) {
        label.set(id, best)
        changed = true
      }
    }
    if (!changed) break
  }
  const groups = new Map<string, string[]>()
  for (const id of ids) {
    const key = front.has(id) ? `front:${id}` : adj.has(id) ? `lpa:${label.get(id)}` : `role:${roleOf.get(id)}`
    groups.set(key, [...(groups.get(key) ?? []), id])
  }
  const spansOf = new Map(nodes.map((n) => [n.service, n.spans]))
  const out: Cluster[] = []
  for (const [key, members] of groups) {
    members.sort((a, b) => ROLE_ORDER.indexOf(roleOf.get(a) ?? '') - ROLE_ORDER.indexOf(roleOf.get(b) ?? '') || a.localeCompare(b))
    const parts = Math.ceil(members.length / maxSize)
    for (let p = 0; p < parts; p++) {
      const part = members.slice(p * maxSize, (p + 1) * maxSize)
      const hub = [...part].sort((a, b) => (spansOf.get(b) ?? 0) - (spansOf.get(a) ?? 0) || a.localeCompare(b))[0]!
      const name = key.startsWith('front:') ? 'Front door' : key.startsWith('role:') ? `Unconnected ${key.slice(5) || 'services'}` : `${hub} group`
      out.push({ id: `c:${[...part].sort()[0]}`, label: parts > 1 ? `${name} ${p + 1}/${parts}` : name, members: part })
    }
  }

  return out.sort((a, b) => a.id.localeCompare(b.id))
}

export interface ClusteredLayout extends Placed {
  clusters: Map<string, { x: number; y: number; w: number; h: number }>
  clusterOf: Map<string, string>
  clusterEdges: Map<string, { from: string; to: string; spans: number; members: string[]; points: { x: number; y: number }[] }>
}

export const CLUSTER_PAD = 28
export const CLUSTER_HEAD = 44

// clusteredLayout packs the clusters in rows (shelf packing) wrapped to the
// given aspect ratio, ordered by their hop distance from the front door's
// cluster and then by id, and places each cluster's members on a grid
// inside it. A 200-service graph so keeps a readable shape whatever the
// fan-out; the same input always gives the same coordinates.
export function clusteredLayout(clusters: Cluster[], edges: ClusterEdge[], cell: { w: number; h: number }, aspect = 2.6): ClusteredLayout {
  const gapX = 28
  const gapY = 22
  const between = 72
  const clusterOf = new Map<string, string>()
  const boxes = new Map<string, { w: number; h: number; cols: number }>()
  for (const c of clusters) {
    for (const m of c.members) clusterOf.set(m, c.id)
    const cols = Math.max(1, Math.ceil(Math.sqrt(c.members.length * 1.4)))
    const rows = Math.ceil(c.members.length / cols)
    boxes.set(c.id, { cols, w: Math.max(cols * (cell.w + gapX) - gapX + 2 * CLUSTER_PAD, 420), h: rows * (cell.h + gapY) - gapY + CLUSTER_PAD + CLUSTER_HEAD })
  }
  const agg = new Map<string, { from: string; to: string; spans: number; members: string[] }>()
  for (const e of edges) {
    const a = clusterOf.get(e.from)
    const b = clusterOf.get(e.to)
    if (!a || !b || a === b) continue
    const k = edgeKey(a, b)
    const x = agg.get(k) ?? { from: a, to: b, spans: 0, members: [] }
    x.spans += e.spans
    x.members.push(edgeKey(e.from, e.to))
    agg.set(k, x)
  }
  // hop distance from the clusters nothing calls (the front door's)
  const into = new Set([...agg.values()].map((a) => a.to))
  const dist = new Map<string, number>()
  let frontier = clusters.filter((c) => !into.has(c.id)).map((c) => c.id)
  frontier.forEach((id) => dist.set(id, 0))
  for (let d = 1; frontier.length; d++) {
    const next: string[] = []
    for (const a of [...agg.values()].sort((x, y) => edgeKey(x.from, x.to).localeCompare(edgeKey(y.from, y.to)))) {
      if (frontier.includes(a.from) && !dist.has(a.to)) {
        dist.set(a.to, d)
        next.push(a.to)
      }
    }
    frontier = next
  }
  const order = [...clusters].sort((a, b) => (dist.get(a.id) ?? 1e9) - (dist.get(b.id) ?? 1e9) || a.id.localeCompare(b.id))
  const area = order.reduce((s, c) => s + (boxes.get(c.id)!.w + between) * (boxes.get(c.id)!.h + between), 0)
  const rowW = Math.max(...order.map((c) => boxes.get(c.id)!.w), Math.sqrt(area * aspect))
  const out: ClusteredLayout = { nodes: new Map(), edges: new Map(), clusters: new Map(), clusterOf, clusterEdges: new Map(), width: 0, height: 0 }
  let x = 40
  let y = 40
  let rowH = 0
  for (const c of order) {
    const b = boxes.get(c.id)!
    if (x > 40 && x + b.w > rowW + 40) {
      x = 40
      y += rowH + between
      rowH = 0
    }
    out.clusters.set(c.id, { x: x + b.w / 2, y: y + b.h / 2, w: b.w, h: b.h })
    const gridW = b.cols * (cell.w + gapX) - gapX
    const left = x + (b.w - gridW) / 2
    c.members.forEach((m, i) => {
      const col = i % b.cols
      const row = Math.floor(i / b.cols)
      out.nodes.set(m, { x: left + col * (cell.w + gapX) + cell.w / 2, y: y + CLUSTER_HEAD + row * (cell.h + gapY) + cell.h / 2, w: cell.w, h: cell.h })
    })
    out.width = Math.max(out.width, x + b.w + 40)
    rowH = Math.max(rowH, b.h)
    x += b.w + between
  }
  out.height = y + rowH + 40
  for (const [k, a] of agg) {
    const ra = out.clusters.get(a.from)!
    const rb = out.clusters.get(a.to)!
    out.clusterEdges.set(k, { ...a, points: [clip(ra, rb), clip(rb, ra)] })
  }
  // member edges: straight segments between the member cards' borders
  for (const e of edges) {
    const a = out.nodes.get(e.from)
    const b = out.nodes.get(e.to)
    if (!a || !b || e.from === e.to) continue
    out.edges.set(edgeKey(e.from, e.to), { points: [clip(a, b), clip(b, a)] })
  }

  return out
}

// clip is where the segment from a's centre to b's centre leaves box a.
function clip(a: { x: number; y: number; w: number; h: number }, b: { x: number; y: number }): { x: number; y: number } {
  const dx = b.x - a.x
  const dy = b.y - a.y
  if (dx === 0 && dy === 0) return { x: a.x, y: a.y }
  const t = Math.min(dx ? a.w / 2 / Math.abs(dx) : Infinity, dy ? a.h / 2 / Math.abs(dy) : Infinity)
  return { x: a.x + dx * Math.min(1, t), y: a.y + dy * Math.min(1, t) }
}
