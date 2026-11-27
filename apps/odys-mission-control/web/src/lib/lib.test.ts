import { describe, expect, it } from 'vitest'
import { DASH, ms, num, pct, streamKind } from './format'
import { statusAt, stepIndex } from './health'
import { layout } from './layout'

describe('format never invents a value', () => {
  it.each([null, undefined, Number.NaN, Infinity])('%s renders as a dash', (v) => {
    expect(num(v)).toBe(DASH)
    expect(pct(v)).toBe(DASH)
    expect(ms(v)).toBe(DASH)
  })
})

describe('stream descriptions', () => {
  it('describe exactly the six frozen streams and nothing else', () => {
    expect(['M1', 'M2', 'M3', 'M4', 'M5-D01', 'M5-D02'].map(streamKind)).toEqual([
      'rule-based detector',
      'isolation forest',
      'autoencoder',
      'gradient-boosted trees',
      'fitted-formula detector',
      'fitted-formula detector',
    ])
    expect(streamKind('M6')).toBe('')
    expect(streamKind('m1')).toBe('')
    expect(streamKind(undefined)).toBe('')
  })
})

const svc = (err: (number | null)[], p95: (number | null)[]) => ({ service: 's', rps: err.map(() => 1), error_ratio: err, p95_ms: p95 })

describe('display status', () => {
  const s = svc([0, 0, 0.02, 0.2, null], [10, 10, 10, 10, null])
  it('maps thresholds and missing data', () => {
    expect(statusAt(s, 0)).toBe('ok')
    expect(statusAt(s, 2)).toBe('degraded')
    expect(statusAt(s, 3)).toBe('critical')
    expect(statusAt(s, 4)).toBe('unknown')
    expect(statusAt(undefined, 0)).toBe('unknown')
  })
  it('flags latency against the service own baseline', () => {
    expect(statusAt(svc([0, 0, 0], [10, 10, 31]), 2)).toBe('degraded')
  })
  it('indexes the capture step holding the cursor (no interpolation)', () => {
    const h = { step_s: 15, t_s: [0, 15, 30], services: [] }
    expect(stepIndex(h, 0)).toBe(0)
    expect(stepIndex(h, 14.9)).toBe(0)
    expect(stepIndex(h, 15)).toBe(1)
    expect(stepIndex(h, 999)).toBe(2)
  })
})

describe('layout', () => {
  it('is deterministic regardless of input order', () => {
    const nodes = ['a', 'b', 'c', 'd'].map((id) => ({ id, w: 100, h: 40 }))
    const edges = [{ from: 'a', to: 'b' }, { from: 'a', to: 'c' }, { from: 'c', to: 'd' }]
    const one = layout(nodes, edges)
    const two = layout([...nodes].reverse(), [...edges].reverse())
    for (const id of ['a', 'b', 'c', 'd']) expect(two.nodes.get(id)).toEqual(one.nodes.get(id))
  })
})

describe('design contracts (G4.5)', () => {
  it('gives every capability card a unique id', async () => {
    const c = await import('../contracts')
    for (const list of [c.BRAIN_CAPABILITIES, c.AIOBS_CAPABILITIES, c.EVALUATION_CAPABILITIES]) {
      const ids = list.map((x) => x.id)
      expect(new Set(ids).size).toBe(ids.length)
    }
  })
  it('retires only the generic cards an implemented ODYS panel serves', async () => {
    const c = await import('../contracts')
    const all = [...c.BRAIN_CAPABILITIES, ...c.AIOBS_CAPABILITIES, ...c.EVALUATION_CAPABILITIES]
    expect(c.served(all).map((x) => x.id).length).toBe(13)
    expect(c.future(all).map((x) => x.id).sort()).toEqual(
      ['approvals', 'drift', 'incident-clusters', 'inference-logs', 'inference-telemetry', 'model-comparison', 'model-health', 'score-distributions', 'xai-evaluations'].sort(),
    )
    for (const x of c.served(all)) expect(x.servedBy).toMatch(/^(ODYS Replay|Evaluator) · /)
  })
  it('resolves colour tokens for canvas drawing', async () => {
    const { resolveColor } = await import('./color')
    const css = { getPropertyValue: (n: string) => ({ '--series-1': ' #5cc8e0 ' })[n] ?? '' }
    expect(resolveColor(css, 'var(--series-1)')).toBe('#5cc8e0')
    expect(resolveColor(css, 'var(--missing, #ede6d6)')).toBe('#ede6d6')
    expect(resolveColor(css, 'var(--missing, var(--series-1))')).toBe('#5cc8e0')
    expect(resolveColor(css, '#123456')).toBe('#123456')
  })
})
