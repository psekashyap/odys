import { describe, expect, it } from 'vitest'
import { ROLES_SENTENCE, brainSummary, collapseHeld, heldWaitS, plainRefusal } from './liveWording'

const S = 'LATENCY at svc-000/http leads (posterior 0.900, grade B); outcome RECOMMEND restart deployment/svc-000. Mode SHADOW: the Brain records a decision and executes nothing.'
const held = (seq: number, s = 27.7) => ({
  seq,
  governance: {
    result: 'REFUSED',
    action: { kind: 'restart', target: 'deployment/svc-000' },
    refusals: [{ rule: 'EFFECT_OBSERVED', detail: `the incident effect was observed ${s} s ago (opened_at 2026-12-10T12:14:39Z), less than min_effect_observed_s 90: the connector would block it` }],
  },
})

describe('live wording (display only)', () => {
  it('states the roles only where an execution follows', () => {
    expect(brainSummary(S, true)).toBe(`LATENCY at svc-000/http leads (posterior 0.900, grade B); outcome RECOMMEND restart deployment/svc-000. ${ROLES_SENTENCE}`)
    expect(brainSummary(S, false)).toBe(S)
  })
  it('reads the effect-confirmation wait as a hold, not a refusal', () => {
    expect(heldWaitS(held(1).governance)).toBe(90)
    expect(heldWaitS({ result: 'REFUSED', refusals: [{ rule: 'EFFECT_OBSERVED' }, { rule: 'BLAST_RADIUS', detail: 'x' }] })).toBeNull()
    expect(heldWaitS({ result: 'ALLOWED', refusals: [] })).toBeNull()
  })
  it('collapses consecutive identical holds', () => {
    const rows = [{ seq: 10, governance: { result: 'ALLOWED' } }, held(11), held(12), held(13), { seq: 14, governance: { result: 'ALLOWED' } }, held(15)]
    const out = collapseHeld(rows)
    expect(out.map((r) => r.seq)).toEqual([10, 11, 14, 15])
    expect(out[1]?.held).toEqual({ n: 3, from: 11, to: 13 })
    expect(out[3]?.held).toEqual({ n: 1, from: 15, to: 15 })
  })
  it('gives a plain reason for a real refusal', () => {
    expect(plainRefusal({ rule: 'BLAST_RADIUS', detail: 'the action touches 3 pods, more than max_pods 1: the connector would refuse it' })).toBe('the action touches 3 pods, more than max_pods 1')
    expect(plainRefusal({ rule: 'TIER_HIGH' })).toBe('tier high')
  })
})
