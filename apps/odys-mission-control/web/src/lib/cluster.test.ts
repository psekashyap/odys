import { describe, expect, it } from 'vitest'
import { clusteredLayout, clusterServices, type ClusterEdge, type ClusterNode } from './cluster'

// a front door calling 8 entries, each with a private subtree of 6, and a
// few shared leaves called from two subtrees
function world(): { nodes: ClusterNode[]; edges: ClusterEdge[] } {
  const nodes: ClusterNode[] = [{ service: 'svc-000', role: 'front_door', spans: 900 }]
  const edges: ClusterEdge[] = []
  for (let e = 0; e < 8; e++) {
    const entry = `entry-${e}`
    nodes.push({ service: entry, role: 'entry', spans: 100 })
    edges.push({ from: 'svc-000', to: entry, spans: 100 })
    for (let k = 0; k < 6; k++) {
      const s = `mid-${e}-${k}`
      nodes.push({ service: s, role: 'mid', spans: 20 })
      edges.push({ from: entry, to: s, spans: 20 + k })
    }
  }
  for (let j = 0; j < 4; j++) {
    nodes.push({ service: `shared-${j}`, role: 'leaf', spans: 5 })
    edges.push({ from: `mid-${j}-0`, to: `shared-${j}`, spans: 5 }, { from: `mid-${j + 1}-1`, to: `shared-${j}`, spans: 3 })
  }
  nodes.push({ service: 'lonely', role: 'worker', spans: 0 })

  return { nodes, edges }
}

describe('clusterServices', () => {
  it('partitions every service exactly once, deterministically, whatever the input order', () => {
    const { nodes, edges } = world()
    const a = clusterServices(nodes, edges)
    const b = clusterServices([...nodes].reverse(), [...edges].reverse())
    expect(b).toEqual(a)
    const members = a.flatMap((c) => c.members).sort()
    expect(members).toEqual(nodes.map((n) => n.service).sort())
  })
  it('keeps the front door alone and groups each private subtree with its entry', () => {
    const { nodes, edges } = world()
    const cs = clusterServices(nodes, edges)
    expect(cs.find((c) => c.members.includes('svc-000'))!.members).toEqual(['svc-000'])
    for (let e = 0; e < 8; e++) {
      const c = cs.find((x) => x.members.includes(`entry-${e}`))!
      for (let k = 2; k < 6; k++) expect(c.members).toContain(`mid-${e}-${k}`)
    }
    expect(cs.find((c) => c.members.includes('lonely'))!.label).toBe('Unconnected worker')
  })
  it('splits clusters above the size bound', () => {
    const { nodes, edges } = world()
    const cs = clusterServices(nodes, edges, 4)
    expect(Math.max(...cs.map((c) => c.members.length))).toBeLessThanOrEqual(4)
    expect(cs.flatMap((c) => c.members).length).toBe(nodes.length)
  })
})

describe('clusteredLayout', () => {
  it('places members inside their cluster, clusters without overlap, deterministically', () => {
    const { nodes, edges } = world()
    const cs = clusterServices(nodes, edges)
    const a = clusteredLayout(cs, edges, { w: 184, h: 58 })
    const b = clusteredLayout(cs, [...edges].reverse(), { w: 184, h: 58 })
    expect([...b.nodes]).toEqual([...a.nodes])
    const boxes = [...a.clusters.values()]
    for (let i = 0; i < boxes.length; i++)
      for (let j = i + 1; j < boxes.length; j++) {
        const p = boxes[i]!
        const q = boxes[j]!
        const apart = Math.abs(p.x - q.x) >= (p.w + q.w) / 2 || Math.abs(p.y - q.y) >= (p.h + q.h) / 2
        expect(apart).toBe(true)
      }
    for (const c of cs) {
      const box = a.clusters.get(c.id)!
      for (const m of c.members) {
        const n = a.nodes.get(m)!
        expect(Math.abs(n.x - box.x) + n.w / 2).toBeLessThanOrEqual(box.w / 2)
        expect(Math.abs(n.y - box.y) + n.h / 2).toBeLessThanOrEqual(box.h / 2)
      }
    }
    // the packing follows the requested aspect ratio
    expect(a.width / a.height).toBeGreaterThan(1.2)
  })
})
