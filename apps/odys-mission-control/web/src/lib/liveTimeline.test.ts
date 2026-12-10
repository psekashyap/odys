import { describe, expect, it } from 'vitest'
import { decisionTimeline, thoughtMatrix } from './liveTimeline'
import { awaitingApproval, brainSummaryAwaiting, HIGH_ROLES_SENTENCE } from './liveWording'

const EP = 'ep-b6e400f4de12718ca725'
const A = 'a-terminate-db-connections-svc-021'
const H = '033f40f8e3052f3fee148cd020b030e780fb493f6d87f9e0ef2e4c43b6f99328'
const ob = (seq: number, brain: object, governance: object | null, fin: string) => ({ seq, episode_ref: EP, status: 'OK', brain, governance, timing: { finished_at: fin } })
const act = { action_id: A, kind: 'terminate_db_connections', target: 'dependency/postgres' }
// the shape of today's F04 (ep-b6e400f4de12718ca725): incident, recommend, held, approval requested, approved, executed, recovered
const F04 = [
  ob(13, { outcome: 'NO_ACTION_NEEDED', incident_id: 'noinc-7feb342f74ea0e718bde41a9', decided_at: '2026-12-10T15:32:01Z' }, { result: 'NOT_GOVERNED' }, '15:32:10Z'),
  ob(15, { outcome: 'RECOMMEND', incident_id: 'inc-d1ece994def54f444f689e3e', selected_action_id: A, decided_at: '2026-12-10T15:32:31Z' }, { result: 'REFUSED', action: act, tier: 'HIGH', refusals: [{ rule: 'EFFECT_OBSERVED' }] }, '2026-12-10T15:32:40Z'),
  ob(18, { outcome: 'RECOMMEND', incident_id: 'inc-d1ece994def54f444f689e3e', selected_action_id: A, decided_at: '2026-12-10T15:33:31Z' }, { result: 'REFUSED', action: act, tier: 'HIGH', decision_hash: H, approval_request: { decision_hash: H, status: 'PENDING_APPROVAL', expires_at: '2026-12-10T15:38:42Z' }, refusals: [{ rule: 'APPROVAL_REQUIRED' }] }, '2026-12-10T15:33:44Z'),
  ob(24, { outcome: 'RECOMMEND', incident_id: 'inc-d1ece994def54f444f689e3e', selected_action_id: A, decided_at: '2026-12-10T15:34:48Z' }, { result: 'ALLOWED', action: act, tier: 'HIGH', executed: true, connector: { status: 'ACCEPTED' } }, '2026-12-10T15:35:23Z'),
]
const decided = [{ decision_hash: H, verdict: 'APPROVED', decided_at: '2026-12-10T15:35:02Z', approver_kind: 'local_user', channel: 'cli' }]
const ops = [{ seq: 1, observation: { episode_ref: EP }, decision: { decision_id: 'dec-cd3279d9ac016c1b141aa687', action: { kind: 'terminate_db_connections', target: 'dependency/postgres' } }, outcome: { state: 'MEASURED', outcome: 'RECOVERED', recovery_s: 30 } }]

describe('live decision timeline', () => {
  it('walks every stage of a HIGH action from the records', () => {
    const t = decisionTimeline(F04, EP, decided, ops)
    expect(t.map((s) => `${s.key}:${s.state}`)).toEqual(['detected:REACHED', 'proposed:REACHED', 'governance:REACHED', 'awaiting:REACHED', 'approved:REACHED', 'executed:REACHED', 'verified:REACHED'])
    expect(t[2]?.detail).toMatch(/^held: waiting to confirm the effect/)
    expect(t[0]?.seq).toBe(15) // window 13's noinc- id is the Brain's record of no incident
    expect(t[3]?.at).toBe('2026-12-10T15:33:44Z')
    expect(t[4]?.detail).toBe('approved by the owner (local_user, via cli)')
    expect(t[6]?.detail).toMatch(/^recovered in 30 s/)
  })
  it('stops at awaiting human while the request is open, and marks a denial', () => {
    const open = decisionTimeline(F04.slice(0, 3), EP, [], [])
    expect(open.map((s) => s.state)).toEqual(['REACHED', 'REACHED', 'REACHED', 'REACHED', 'PENDING', 'PENDING', 'PENDING'])
    const denied = decisionTimeline(F04.slice(0, 3), EP, [{ ...decided[0]!, verdict: 'DENIED' }], [])
    expect(denied[4]?.state).toBe('FAILED')
  })
  it('verifies from the live views when no operational measurement exists: 5xx stopped after the execution and stayed at 0', () => {
    const series = { window_start: '2026-12-10T15:28:46Z', t_s: [0, 400, 410, 420, 500], total_err_step: [null, 0.8, 0.5, 0, 0] }
    const t = decisionTimeline(F04, EP, decided, [], series) // execution answered 15:35:23Z = T+397 s
    expect(t[6]?.state).toBe('REACHED')
    expect(t[6]?.at).toBe('2026-12-10T15:35:36Z')
    expect(t[6]?.detail).toMatch(/^5xx stopped in the live views 13 s after the execution and stayed at 0 for 90 s/)
    const early = decisionTimeline(F04, EP, decided, [], { ...series, t_s: [0, 400, 410, 420, 450] })
    expect(early[6]?.state).toBe('PENDING') // not yet 60 s at zero
  })
  it('skips the human stages for a LOW action', () => {
    const low = F04.map((o) => ({ ...o, governance: o.governance && { ...o.governance, tier: 'LOW', approval_request: null } }))
    const t = decisionTimeline(low, EP, [], [])
    expect(t[3]?.state).toBe('SKIPPED')
    expect(t[4]?.state).toBe('SKIPPED')
  })
})

describe('Brain thoughts matrix', () => {
  it('ranks the newest window and keeps posteriors per window', () => {
    const h = (id: string, status: string, prior: number, posterior: number) => ({ hypothesis_id: id, mechanism: 'M', suspected_component: 'c', status, prior, posterior })
    const m = thoughtMatrix([
      { seq: 1, decided_at: '', outcome: 'NO_ACTION_NEEDED', hypotheses: [] },
      { seq: 2, decided_at: '', outcome: 'RECOMMEND', hypotheses: [h('h-a', 'LEADING', 0.15, 0.4), h('h-b', 'UNRESOLVED', 0.15, 0.3)] },
      { seq: 3, decided_at: '', outcome: 'RECOMMEND', hypotheses: [h('h-b', 'UNRESOLVED', 0.15, 0.05), h('h-a', 'LEADING', 0.15, 0.81)] },
    ])
    expect(m.cols.map((c) => c.seq)).toEqual([2, 3])
    const same = thoughtMatrix([
      { seq: 4, decided_at: '', outcome: 'NO_ACTION_NEEDED', hypotheses: [h('h-a', 'LEADING', 0.15, 0.65)] },
      { seq: 5, decided_at: '', outcome: 'NO_ACTION_NEEDED', hypotheses: [h('h-a', 'LEADING', 0.15, 0.651)] },
    ])
    expect(same.cols).toEqual([{ seq: 4, to: 5, outcome: 'NO_ACTION_NEEDED', decided_at: '' }])
    expect(m.rows.map((r) => r.id)).toEqual(['h-a', 'h-b'])
    expect(m.rows[0]?.cells.map((c) => c?.posterior)).toEqual([0.4, 0.81])
    expect(m.rows[0]?.prior).toBe(0.15)
  })
})

describe('awaiting human approval (display only)', () => {
  it('reads a pending HIGH request as a wait, not a refusal', () => {
    expect(awaitingApproval(F04[2]!.governance as never)).toEqual({ expires_at: '2026-12-10T15:38:42Z' })
    expect(awaitingApproval(F04[1]!.governance as never)).toBeNull()
    expect(awaitingApproval({ result: 'REFUSED', refusals: [{ rule: 'BLAST_RADIUS' }] })).toBeNull()
  })
  it('states the HIGH roles', () => {
    expect(brainSummaryAwaiting('X leads. Mode SHADOW: the Brain records a decision and executes nothing.')).toBe(`X leads. ${HIGH_ROLES_SENTENCE}`)
  })
})
