import { describe, expect, it, vi } from 'vitest'
import { createMissionStore, fromURL, logID, parseLogID, toURL } from './mission'

describe('MissionContext URL', () => {
  it('round-trips view, episode, cursor, rate, selection and declared', () => {
    const m = fromURL('?view=brain&ep=ep-0123456789abcdef0123&t=300.5&rate=16&sel=service:svc-008&declared=1')
    expect(m).toMatchObject({ view: 'brain', episode: 'ep-0123456789abcdef0123', cursor: 300.5, rate: 16, declared: true, selection: { kind: 'service', id: 'svc-008' } })
    expect(fromURL(toURL(m))).toMatchObject({ view: 'brain', episode: m.episode, cursor: 300.5, rate: 16, selection: m.selection, declared: true })
  })
  it('sanitizes hostile or malformed parameters', () => {
    const m = fromURL('?view=admin&ep=../../etc&t=-5&rate=3&sel=service:<script>&declared=yes')
    expect(m).toMatchObject({ view: 'world', episode: null, cursor: 0, rate: 4, selection: null, declared: false })
  })
})

describe('mission store', () => {
  it('notifies on change and ignores no-op patches', () => {
    const s = createMissionStore(fromURL(''))
    const l = vi.fn()
    s.subscribe(l)
    s.set({ cursor: 10 })
    s.set({ cursor: 10 })
    s.set((m) => ({ cursor: m.cursor + 5 }))
    expect(l).toHaveBeenCalledTimes(2)
    expect(s.get().cursor).toBe(15)
  })
})

describe('range and record deep links', () => {
  it('round-trips r= and log/check selections', () => {
    const m = fromURL('?view=brain&t=300&r=120.5-480&sel=log:301.234567:svc-003:0123456789abcdef')
    expect(m.range).toEqual({ from: 120.5, to: 480 })
    expect(m.selection).toEqual({ kind: 'log', id: '301.234567:svc-003:0123456789abcdef' })
    expect(fromURL(toURL(m))).toEqual(m)
    const c = fromURL('?view=evaluator&sel=check:Q01-EFFECT-PRESENT')
    expect(fromURL(toURL(c)).selection).toEqual({ kind: 'check', id: 'Q01-EFFECT-PRESENT' })
  })
  it('refuses malformed and inverted ranges', () => {
    for (const r of ['480-120', '10-10', 'a-b', '1e3-2e3', '-5-10', '1.25-2']) expect(fromURL(`?r=${r}`).range).toBeNull()
  })
  it('identifies a log by time, service and span', () => {
    const id = logID({ t_s: 12.5, service: 'svc-001', span_id: 'abcdef0123456789', event: 'request_complete' })
    expect(parseLogID(id)).toEqual({ t: 12.5, service: 'svc-001', key: 'abcdef0123456789' })
  })
})
