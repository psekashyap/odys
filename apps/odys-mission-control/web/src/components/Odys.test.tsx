import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { STATE_LIVE } from '../api/client'
import { LiveObservations, LiveOperations, OdysRefusals, OdysStreams } from './Odys'

const env = (state: string, data: unknown) => ({ api_version: 'odys.api.v1', state, source: { kind: 'SEALED_RECORD', schema: 'x' }, data })

function withRoutes(routes: Record<string, unknown>) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string) => ({ ok: true, status: 200, json: async () => routes[url] ?? { api_version: 'odys.api.v1', error: 'not_found' } })),
  )
}

function wrap(node: ReactNode) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(<QueryClientProvider client={qc}>{node}</QueryClientProvider>)
}

afterEach(() => vi.unstubAllGlobals())

const stream = (id: string, over: Record<string, unknown> = {}) => ({
  stream_id: id,
  status: 'NO_RECORD',
  reason: 'NO_VERIFIED_SCORE_RECORD',
  detail: '',
  parity: 'NOT_REPORTED',
  records: 0,
  scored: 0,
  not_scoreable: 0,
  latest_score_id: '',
  score: null,
  threshold: null,
  verdict: '',
  artifact_hash_verified: null,
  missing_fraction: null,
  cadence_ok: null,
  runtime: null,
  data_state: 'SHADOW',
  source_data_state: '',
  ...over,
})

describe('ODYS panels', () => {
  it('labels the six streams SHADOW and shows only served values', async () => {
    withRoutes({
      '/api/v1/brain/odys/observability': env('SHADOW', {
        streams: [
          stream('M1', { status: 'NOT_SCOREABLE', reason: 'GOLDEN_VECTOR_PARITY_UNVERIFIED', parity: 'UNVERIFIED', records: 1, not_scoreable: 1, source_data_state: 'REPLAY' }),
          stream('M2'),
          stream('M3'),
          stream('M4'),
          stream('M5-D01', { status: 'SCORED', score: 0.42, verdict: 'NO_THRESHOLD', records: 1, scored: 1, source_data_state: 'REPLAY' }),
          stream('M5-D02'),
        ],
        features: [],
        disagreement: { status: 'NOT_COMPUTABLE', reason: 'FEWER_THAN_TWO_THRESHOLDED_STREAMS_SCORED_ONE_WINDOW', windows_compared: 0, windows_disagreeing: 0 },
      }),
    })
    const { container } = wrap(<OdysStreams scope="t" />)
    await waitFor(() => expect(container.querySelector('[data-stream="M5-D01"]')).toBeTruthy())
    expect(container.querySelector('[data-testid="odys-streams"]')?.getAttribute('data-panel-state')).toBe('SHADOW')
    expect(screen.getByText('GOLDEN_VECTOR_PARITY_UNVERIFIED')).toBeTruthy()
    // the only number in a value column is the served score, and it names its pointer
    const score = container.querySelector('[data-src$="#/data/streams/4/score"]')
    expect(score?.textContent).toBe('0.420')
    expect(container.querySelector('[data-src$="#/data/streams/0/score"]')).toBeNull()
    expect(container.querySelectorAll('[data-status="NO_RECORD"]').length).toBe(4)
  })

  it('never shows a shadow computational M5 score as golden-attested', async () => {
    const detail = 'M5_SHADOW_COMPUTATIONAL_PARITY: SHADOW only; NOT historical golden-vector parity. Limitations: SYNTHETIC limitation'
    withRoutes({
      '/api/v1/brain/odys/observability': env('SHADOW', {
        streams: [
          stream('M1', { status: 'SCORED', score: 0.1, verdict: 'NOT_ANOMALOUS', parity: 'PRODUCER_ATTESTED', records: 1, scored: 1 }),
          stream('M2'),
          stream('M3'),
          stream('M4'),
          stream('M5-D01', { status: 'SCORED', score: 0.42, verdict: 'NO_THRESHOLD', parity: 'M5_SHADOW_COMPUTATIONAL_PARITY', detail, records: 1, scored: 1 }),
          stream('M5-D02'),
        ],
        features: [],
        disagreement: { status: 'NOT_COMPUTABLE', reason: 'FEWER_THAN_TWO_THRESHOLDED_STREAMS_SCORED_ONE_WINDOW', windows_compared: 0, windows_disagreeing: 0 },
      }),
    })
    const { container } = wrap(<OdysStreams scope="t" />)
    await waitFor(() => expect(container.querySelector('[data-stream="M5-D01"]')).toBeTruthy())
    const label = container.querySelector('[data-stream="M5-D01"] [data-testid="parity-shadow-computational"]')
    expect(label?.textContent).toContain('M5_SHADOW_COMPUTATIONAL_PARITY')
    expect(label?.textContent).toContain('NOT historical golden-vector parity')
    expect(label?.getAttribute('title')).toBe(detail)
    expect(container.querySelector('[data-stream="M5-D01"]')?.textContent).not.toContain('PRODUCER_ATTESTED')
    // the other streams are shown as before
    expect(container.querySelector('[data-stream="M1"]')?.textContent).toContain('PRODUCER_ATTESTED')
    expect(container.querySelectorAll('[data-testid="parity-shadow-computational"]').length).toBe(1)
  })

  it('shows refusals with their codes and withholds evaluator-private names', async () => {
    withRoutes({
      '/api/v1/brain/odys/index': env('SYNTHETIC', {
        records: [],
        brainviews: [],
        set_sha256: '0'.repeat(64),
        refusals: [
          { record_id: '', file_sha256: 'a'.repeat(64), contract: '', code: 'EVALUATOR_RECORD_REFUSED', problems: [] },
          { record_id: 'dec-1', file_sha256: 'b'.repeat(64), contract: 'odys.decision.v2', code: 'SEAL_MISMATCH', problems: ['content_sha256 does not match'] },
        ],
      }),
    })
    const { container } = wrap(<OdysRefusals scope="t" />)
    await waitFor(() => expect(screen.getByText('SEAL_MISMATCH')).toBeTruthy())
    expect(screen.getByText('EVALUATOR_RECORD_REFUSED')).toBeTruthy()
    expect(screen.getByText('(evaluator-private: withheld)')).toBeTruthy()
    expect(screen.getByText('dec-1')).toBeTruthy()
    expect(container.querySelector('[data-testid="odys-index"]')?.getAttribute('data-panel-state')).toBe('SYNTHETIC')
  })

  it('renders an unconfigured source value-free', async () => {
    withRoutes({ '/api/v1/brain/odys/observability': { api_version: 'odys.api.v1', state: 'UNAVAILABLE', reason_code: 'NOT_CONFIGURED', source: { kind: 'NONE' }, data: null } })
    const { container } = wrap(<OdysStreams scope="u" />)
    await waitFor(() => expect(screen.getByText('NOT_CONFIGURED')).toBeTruthy())
    expect(container.querySelector('[data-stream]')).toBeNull()
  })
})

describe('ODYS decision Brain view', () => {
  it('renders a sealed decision with its trace, evidence links, actions and outcome', async () => {
    const { readFileSync } = await import('node:fs')
    const dir = '../internal/odysrec/testdata/records/bound-synthetic/'
    const record = JSON.parse(readFileSync(dir + 'decision.json', 'utf8'))
    const trace = JSON.parse(readFileSync(dir + 'trace.json', 'utf8'))
    const example = JSON.parse(readFileSync('../../../contracts/examples/decision.json', 'utf8'))
    const link = (e: { evidence_id: string; kind: string; source_sha256: string; json_pointer: string; summary: string }, status: string, value: unknown) => ({
      ...e,
      source_kind: 'arena.brainview.v1',
      source_state: 'REPLAY',
      status,
      bytes: value === null ? 0 : JSON.stringify(value).length,
      value,
    })
    const evidence = record.evidence.map((e: { evidence_id: string; kind: string; source_sha256: string; json_pointer: string; summary: string }) =>
      e.evidence_id === 'ev-1' ? link(e, 'RESOLVED', { name: 'datastore_duration_seconds_count', service: 'svc-004' }) : link(e, 'NOT_FOUND', null),
    )
    const summary = {
      decision_id: record.decision_id,
      incident_id: record.incident.incident_id,
      episode_ref: record.incident.episode_ref,
      data_state: 'SYNTHETIC',
      mode: record.mode,
      decided_at: record.decided_at,
      outcome: record.outcome.kind,
      selected_action: 'rollback deployment/svc-001',
      confidence: record.confidence.value,
      evidence_grade: record.confidence.evidence_grade,
      policy_result: record.policy.result,
      leading_hypothesis: 'h-deploy',
      content_sha256: record.seal.content_sha256,
      trace_binding: 'BOUND',
    }
    const binding = { sha256: record.inputs.brainview_sha256, status: 'BOUND', record_id: 'ep-5e0000045e5e5e5e5e5e', data_state: 'REPLAY' }
    withRoutes({
      '/api/v1/brain/odys/decisions': env('SYNTHETIC', [summary]),
      [`/api/v1/brain/odys/decisions/${record.decision_id}`]: env('SYNTHETIC', {
        summary,
        record,
        trace: { status: 'BOUND', sha256: trace.seal.content_sha256, data_state: 'SYNTHETIC', problems: [], record: trace },
        evidence,
        inputs: { brainview: binding, features: [], scores: [] },
        explanation: { present: true, summary: record.explanation.summary, bundle: example.explanation.bundle },
      }),
    })
    const { OdysDecisions } = await import('./Odys')
    const { container } = wrap(<OdysDecisions scope="d" />)
    await waitFor(() => expect(container.querySelector('[data-testid="odys-hypotheses"]')).toBeTruthy())
    expect(container.querySelector('[data-testid="odys-decision"]')?.getAttribute('data-panel-state')).toBe('SYNTHETIC')
    expect(container.querySelector('[data-testid="odys-outcome"]')?.textContent).toContain('RECOMMEND')
    // prior and posterior are the record's own values, each naming its pointer
    expect(container.querySelector('[data-src$="#/data/record/hypotheses/0/prior"]')?.textContent).toBe('0.400')
    expect(container.querySelector('[data-src$="#/data/record/hypotheses/0/posterior"]')?.textContent).toBe('0.850')
    expect(container.querySelectorAll('.odys-round').length).toBe(trace.rounds.length)
    expect(container.querySelector('[data-testid="odys-evidence"] [data-resolution="RESOLVED"]')?.textContent).toContain('svc-004')
    expect(container.querySelector('[data-testid="odys-evidence"] [data-resolution="NOT_FOUND"]')).toBeTruthy()
    const actions = container.querySelector('[data-testid="odys-actions"]')?.textContent ?? ''
    expect(actions).toContain('SELECTED')
    expect(actions).toContain('a restart keeps the faulty revision')
    // the explanation bundle: fused confidence, gates and deploy risk as served
    const gates = [...container.querySelectorAll('[data-testid="decision-explanation-gates"] li')].map((g) => g.getAttribute('data-result'))
    expect(gates).toEqual(['NOT_APPLICABLE', 'PASS', 'PASS'])
    expect(container.querySelector('[data-testid="decision-explanation-deploy-risk"]')?.getAttribute('data-level')).toBe('MEDIUM')
    expect(container.querySelector('[data-testid="decision-explanation-confidence"]')?.textContent).toContain('every model abstained')
  })
})

const h = (c: string) => c.repeat(64)
const operation = (seq: number, over: Record<string, unknown> = {}) => ({
  seq,
  operation_ref: `dec-${seq}`,
  statement: 'A recovery measured after an action is not proof that the action caused it.',
  observation: { sha256: h('a'), episode_ref: 'shop', file: 'live-0001.brainview.json', window: { start: '2026-11-14T10:01:55Z', end: '2026-11-14T10:11:55Z' }, evidence_cutoff: '2026-11-14T10:11:55Z', trace_sha256: h('b') },
  decision: { decision_id: `dec-${seq}`, decision_sha256: h('c'), incident_id: 'inc-1', action: { kind: 'restart', target: 'deployment/checkout' } },
  governance: { verdict_sha256: h('d'), ledger: { seq: 1, sha256: h('e') }, result: 'ALLOWED', effective_mode: 'AUTO_RECOVER', evaluated_at: '2026-11-14T10:12:00Z', authorized_by: 'test-fixture-operator', cluster_context: 'kind-test-fixture', namespace: 'shop', approval_supplied: false, live_authority_sha256: h('f') },
  execution: { state: 'ANSWERED', status: 'ACCEPTED', final_outcome: 'RECOVERED', executed: true, execution_receipt_sha256: h('1'), connector_rule_codes: ['EXECUTED'], problems: [], reconciled: false },
  outcome: { state: 'MEASURED', outcome: 'RECOVERED', recovery_s: 90, measurement_sha256: h('2'), evidence: { stage_sums_sha256: h('3'), export_sha256: h('4'), summary_sha256: h('5') }, reasons: ['back inside the baseline band 90 s after the action finished'] },
  attribution: { status: 'NOT_ESTABLISHED_NO_COUNTERFACTUAL', recovery_followed_action: true, brain_credited_for_recovery: false },
  content_sha256: h('6'),
  file_sha256: h('7'),
  ...over,
})

describe('governed LIVE operations (odys.live-operation.v1)', () => {
  it('links observation, decision, verdict, execution, outcome and attribution, labelled LIVE_NOT_VERIFIED and never causal', async () => {
    withRoutes({
      '/api/v1/brain/odys/live-operations': {
        api_version: 'odys.api.v1',
        state: 'LIVE_NOT_VERIFIED',
        reason_code: 'LIVE_OPERATION_AS_STATED_BY_THE_RECORDS',
        source: { kind: 'COMMITTED_RECORD', schema: 'odys.live-operation.v1' },
        data: {
          statement: 'Operational records of governed LIVE decisions. A recovery measured after an action is not proof that the action caused it.',
          operations: [
            operation(1),
            operation(2, {
              execution: { state: 'ANSWERED', status: 'REJECTED', final_outcome: 'NOT_EXECUTED', executed: false, execution_receipt_sha256: null, connector_rule_codes: ['ACTION_ALLOWED'], problems: [], reconciled: false },
              outcome: { state: 'NOT_APPLICABLE', outcome: null, recovery_s: null, measurement_sha256: null, evidence: null, reasons: [] },
              attribution: { status: 'NOT_APPLICABLE_NOT_EXECUTED', recovery_followed_action: false, brain_credited_for_recovery: false },
            }),
            operation(3, {
              execution: { state: 'SUBMITTED_UNANSWERED', status: null, final_outcome: null, executed: null, execution_receipt_sha256: null, connector_rule_codes: [], problems: [], reconciled: false },
              outcome: { state: 'NOT_APPLICABLE', outcome: null, recovery_s: null, measurement_sha256: null, evidence: null, reasons: [] },
              attribution: { status: 'NOT_APPLICABLE_NOT_EXECUTED', recovery_followed_action: false, brain_credited_for_recovery: false },
            }),
          ],
          refusals: [{ seq: 4, code: 'RECORD_CLAIMS_CAUSALITY' }],
        },
      },
    })
    wrap(<LiveOperations scope="s" />)
    const panel = await screen.findByTestId('odys-live-operations')
    await waitFor(() => expect(panel.querySelectorAll('tr[data-op-seq]')).toHaveLength(3))
    expect(panel.getAttribute('data-panel-state')).toBe('LIVE_OBSERVED')
    expect(panel.textContent).toContain('Live · not verified')
    expect(panel.textContent).toContain('not proof that the action caused it')
    const [a, b, c] = Array.from(panel.querySelectorAll('tr[data-op-seq]')) as [Element, Element, Element]
    expect(a.getAttribute('data-executed')).toBe('true')
    expect(a.getAttribute('data-outcome')).toBe('MEASURED')
    expect(a.getAttribute('data-attribution')).toBe('NOT_ESTABLISHED_NO_COUNTERFACTUAL')
    expect(a.textContent).toContain('shop')
    expect(a.textContent).toContain('restart')
    expect(a.textContent).toContain('ALLOWED')
    expect(a.textContent).toContain('test-fixture-operator')
    expect(a.textContent).toContain('RECOVERED')
    expect(a.textContent).toContain('90 s')
    expect(a.textContent).toContain('no counterfactual')
    expect(b.getAttribute('data-executed')).toBe('false')
    expect(b.textContent).toContain('REJECTED')
    expect(b.textContent).toContain('ACTION_ALLOWED')
    expect(c.getAttribute('data-executed')).toBe('unknown')
    expect(c.textContent).toContain('never answered')
    expect(panel.textContent).toContain('RECORD_CLAIMS_CAUSALITY')
    // read-only: the panel offers no control that could authorize or execute anything
    expect(panel.querySelectorAll('button, form, input')).toHaveLength(0)
  })
})

const liveObs = (ep: string, seq: number, governance: Record<string, unknown>, execution?: Record<string, unknown>) => ({
  seq,
  episode_ref: ep,
  status: 'OK',
  refusal: null,
  window: { start: '2027-01-15T08:00:00Z', end: `2027-01-15T08:0${seq}:00Z` },
  view_sha256: 'a'.repeat(64),
  view_used: '15s',
  view_5s: { status: 'OFF' },
  brain: { outcome: 'RECOMMEND', decision_id: `dec-${ep}-${seq}`, selected_action_id: 'act-restart' },
  governance,
  sha256: 'b'.repeat(64),
  ...(execution ? { execution } : {}),
})

describe('the live remediation loop (odys-live-v1)', () => {
  it('labels an executed decision LIVE only from the verified connector journal and shows each episode of the loop', async () => {
    const allowed = { result: 'ALLOWED', disposition: 'ACTION_ALLOWED', effective_mode: 'AUTO_RECOVER', executed: true, action: { kind: 'restart', target: 'deployment/checkout' } }
    withRoutes({
      '/api/v1/brain/odys/live': {
        api_version: 'odys.api.v1',
        state: 'LIVE_NOT_VERIFIED',
        reason_code: 'LIVE_AS_STATED_BY_THE_RECORDS',
        source: { kind: 'COMMITTED_RECORD', schema: 'odys.live-observation.v1' },
        data: {
          statement: 'Made by ODYS during the episode; a record of an executed decision is labelled LIVE only from the verified connector journal.',
          scanned_at: '2027-01-15T08:10:00Z',
          episodes: [
            {
              episode_id: 'ep-a', loop: 'ENDED', observations: 2,
              summary: { mode: 'auto', campaign_id: 'c', started_at: 's', ended_at: 'e', ended_reason: 'LANE_ENDED', incident_id: 'inc-1', decisions: 2,
                executions: [{ decision_id: 'dec-ep-a-1', action: 'restart', outcome: 'SUCCEEDED', started_at: 's', finished_at: 'f' }],
                approvals: [{ decision_hash: 'h', requested_at: 'r', answer: 'EXPIRED', answered_at: 'a' }], sha256: 'c'.repeat(64) },
            },
            { episode_id: 'ep-b', loop: 'NO_LOOP_RECORD_YET', observations: 1 },
          ],
          observations: [
            liveObs('ep-a', 1, allowed, { label: STATE_LIVE, record_says_executed: true, connector_decision_id: 'gov:dec-ep-a-1', audit_seq: 2, status: 'ACCEPTED', execution_ok: true }),
            liveObs('ep-a', 2, { result: 'PENDING_APPROVAL', disposition: 'ACTION_REFUSED', effective_mode: 'AUTO_RECOVER', executed: false, action: { kind: 'rollback', target: 'deployment/checkout' }, tier: 'HIGH', decision_hash: 'f'.repeat(64), re_governed: true, approval_request: { expires_at: '2027-01-15T08:10:35Z' }, refusals: [{ rule: 'APPROVAL_REQUIRED', detail: 'pending' }] }),
            liveObs('ep-b', 1, allowed, { label: 'LIVE_NOT_VERIFIED', record_says_executed: true, connector_decision_id: 'gov:dec-ep-b-1', reason: 'NO_CONNECTOR_JOURNAL' }),
          ],
          refusals: [{ episode: 'ep-b', seq: 2, code: 'RECORD_CLAIMS_EXECUTION' }],
        },
      },
    })
    wrap(<LiveObservations scope="s" />)
    const panel = await screen.findByTestId('odys-live')
    await waitFor(() => expect(panel.querySelectorAll('tr[data-live-seq]')).toHaveLength(3))
    expect(panel.getAttribute('data-panel-state')).toBe('LIVE_OBSERVED')
    expect(panel.textContent).not.toContain('Nothing was executed')
    const [a1, a2, b1] = Array.from(panel.querySelectorAll('tr[data-live-seq]')) as [Element, Element, Element]
    expect(a1.getAttribute('data-live-episode')).toBe('ep-a')
    expect(a1.getAttribute('data-executed')).toBe('true')
    expect(a1.getAttribute('data-execution-label')).toBe(STATE_LIVE)
    expect(a1.querySelector('[data-execution-label] .state-chip')?.getAttribute('data-state')).toBe(STATE_LIVE)
    expect(a1.textContent).toContain('connector journal #2')
    expect(a2.getAttribute('data-executed')).toBe('false')
    expect(a2.getAttribute('data-execution-label')).toBe('')
    expect(a2.textContent).toContain('APPROVAL_REQUIRED')
    expect(a2.querySelector('[data-approval-request]')?.textContent).toContain(`odys approve ${'f'.repeat(64)}`)
    expect(a2.textContent).toContain('re-governed')
    expect(b1.getAttribute('data-execution-label')).toBe('LIVE_NOT_VERIFIED')
    expect(b1.textContent).toContain('no connector journal is configured')
    expect(b1.querySelector('.state-chip')?.getAttribute('data-state')).toBe('LIVE_NOT_VERIFIED')
    const eps = Array.from(panel.querySelectorAll('[data-live-episode-id]'))
    expect(eps.map((e) => `${e.getAttribute('data-live-episode-id')}:${e.getAttribute('data-loop')}`)).toEqual(['ep-a:ENDED', 'ep-b:NO_LOOP_RECORD_YET'])
    expect(eps[0]!.textContent).toContain('mode auto')
    expect(eps[0]!.textContent).toContain('restart SUCCEEDED')
    expect(eps[1]!.textContent).toContain('running')
    expect(panel.textContent).toContain('ep-b record 2 not served')
    expect(panel.querySelectorAll('button, form, input')).toHaveLength(0)
  })
})
