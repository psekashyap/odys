import { expect, test } from '@playwright/test'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { build, type Rollup } from 'vite'
import { shotDir } from './env'

// G4 closure: topology layout timing apart from rendering, at the
// specification's representative size of 200 services and 2,000 edges
// (neither synthetic fixture has that many observed edges). The production
// layout modules (src/lib/layout.ts with dagre, src/lib/cluster.ts) are
// bundled by Vite into one script, run in Chromium on deterministic layered
// graphs, and timed with performance.now: 1 warm-up and 10 measured runs.
//
// Asserted under 300 ms: the clustered layout the app runs for such a graph
// (clusterServices + clusteredLayout), and dagre at the largest graph the app
// gives it (dagreFits: 59 nodes, 300 edges). Dagre at 200 services and 2,000
// edges is measured once and reported: it takes seconds, which is why the app
// never gives it a graph that size (asserted here through dagreFits).

test.use({ trace: 'off' })

const web = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const SERVICES = 200
const EDGES = 2000

interface Graph {
  nodes: { service: string; role: string; spans: number }[]
  edges: { from: string; to: string; spans: number }[]
}

// graph: svc-000 is the front door, then 10% entries, 50% mid-tier and the
// rest leaves; edges only go to a later layer or a later mid-tier service,
// so the graph is acyclic like an observed call graph.
function graph(services: number, edges: number): Graph {
  let seed = 0x1a2b3c4d
  const rnd = (n: number) => {
    seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0
    return seed % n
  }
  const entries = Math.max(1, Math.round(services * 0.1))
  const mids = Math.round(services * 0.6)
  const id = (i: number) => `svc-${String(i).padStart(3, '0')}`
  const role = (i: number) => (i === 0 ? 'front_door' : i <= entries ? 'entry' : i <= mids ? 'mid' : 'leaf')
  const nodes = Array.from({ length: services }, (_, i) => ({ service: id(i), role: role(i), spans: 100 + rnd(5000) }))
  const keys = new Set<string>()
  const out: Graph['edges'] = []
  const add = (a: number, b: number) => {
    const k = `${a}>${b}`
    if (a === b || keys.has(k)) return
    keys.add(k)
    out.push({ from: id(a), to: id(b), spans: 1 + rnd(2000) })
  }
  for (let e = 1; e <= entries; e++) add(0, e)
  while (out.length < edges) {
    const a = 1 + rnd(mids)
    const b = a <= entries ? entries + 1 + rnd(mids - entries) : rnd(3) === 0 ? Math.min(mids, a + 1 + rnd(20)) : mids + 1 + rnd(services - mids - 1)
    if (b > a) add(a, b)
  }
  return { nodes, edges: out }
}

test('topology layout under 300 ms: clustered at 200 services and 2,000 edges, dagre at its bound', async ({ page }) => {
  test.setTimeout(120_000)
  const entry = path.join(fs.mkdtempSync(path.join(os.tmpdir(), 'odys-layout-')), 'entry.ts')
  fs.writeFileSync(
    entry,
    `export { layout, NODE_W, NODE_H, DAGRE_MAX_NODES, DAGRE_MAX_EDGES, dagreFits } from ${JSON.stringify(path.join(web, 'src/lib/layout'))}\n` +
      `export { clusterServices, clusteredLayout } from ${JSON.stringify(path.join(web, 'src/lib/cluster'))}\n`,
  )
  const out = (await build({
    root: web,
    configFile: false,
    logLevel: 'silent',
    build: { write: false, minify: true, lib: { entry, formats: ['iife'], name: 'ODYSLayout', fileName: 'layout' } },
  })) as Rollup.RollupOutput[]
  const code = out[0]!.output[0].code
  fs.rmSync(path.dirname(entry), { recursive: true, force: true })

  await page.goto('about:blank')
  await page.addScriptTag({ content: code })
  const bound = await page.evaluate(
    ({ services, edges }) => {
      const L = (window as unknown as { ODYSLayout: { DAGRE_MAX_NODES: number; DAGRE_MAX_EDGES: number; dagreFits: (n: number, e: number) => boolean } }).ODYSLayout
      return { nodes: L.DAGRE_MAX_NODES, edges: L.DAGRE_MAX_EDGES, fitsLarge: L.dagreFits(services, edges) }
    },
    { services: SERVICES, edges: EDGES },
  )
  expect(bound.fitsLarge, 'the app never gives dagre 200 services and 2,000 edges').toBe(false)

  const measure = (g: Graph, path: 'dagre' | 'clustered', runs: number) =>
    page.evaluate(
      ({ g, path, runs }) => {
        type P = { nodes: Map<string, unknown>; edges: Map<string, unknown> }
        type L = {
          layout: (n: { id: string; w: number; h: number }[], e: { from: string; to: string }[]) => P
          clusterServices: (n: Graph['nodes'], e: Graph['edges']) => unknown[]
          clusteredLayout: (c: unknown[], e: Graph['edges'], cell: { w: number; h: number }, aspect: number) => P
          NODE_W: number
          NODE_H: number
        }
        const L = (window as unknown as { ODYSLayout: L }).ODYSLayout
        const f =
          path === 'dagre'
            ? () => L.layout(g.nodes.map((n) => ({ id: n.service, w: L.NODE_W, h: L.NODE_H })), g.edges)
            : () => L.clusteredLayout(L.clusterServices(g.nodes, g.edges), g.edges, { w: L.NODE_W, h: L.NODE_H }, 2.5)
        const times: number[] = []
        let placed = { nodes: 0, edges: 0 }
        for (let i = 0; i < runs + (runs > 1 ? 1 : 0); i++) {
          const t0 = performance.now()
          const p = f()
          const t = performance.now() - t0
          if (runs === 1 || i > 0) times.push(t)
          placed = { nodes: p.nodes.size, edges: p.edges.size }
        }
        times.sort((a, b) => a - b)
        return { median: times[Math.floor(times.length / 2)]!, max: times[times.length - 1]!, runs: times, placed }
      },
      { g, path, runs },
    )

  const large = graph(SERVICES, EDGES)
  const small = graph(bound.nodes - 1, bound.edges)
  expect(large.edges).toHaveLength(EDGES)
  const results = {
    'clustered (200 services, 2000 edges)': { r: await measure(large, 'clustered', 10), g: large, asserted: true },
    [`dagre at its bound (${small.nodes.length} services, ${small.edges.length} edges)`]: { r: await measure(small, 'dagre', 10), g: small, asserted: true },
    'dagre (200 services, 2000 edges), not used by the app': { r: await measure(large, 'dagre', 1), g: large, asserted: false },
  }
  for (const [name, { r: m, g, asserted }] of Object.entries(results)) {
    const line = `PERF layout ${name}: median ${m.median.toFixed(1)} / max ${m.max.toFixed(1)} ms over ${m.runs.length} run(s); placed ${m.placed.nodes} nodes, ${m.placed.edges} edges${asserted ? '' : ' (reported, not asserted)'}`
    console.log(line)
    test.info().annotations.push({ type: 'perf', description: line })
    expect(m.placed.nodes, `${name}: every service placed`).toBe(g.nodes.length)
    expect(m.placed.edges, `${name}: every edge routed`).toBe(g.edges.length)
    if (asserted) expect(m.max, `${name}: slowest of ${m.runs.length} runs`).toBeLessThan(300)
  }
  fs.writeFileSync(path.join(path.dirname(shotDir()), 'perf-layout.json'), JSON.stringify(Object.fromEntries(Object.entries(results).map(([k, v]) => [k, v.r])), null, 1))
})
