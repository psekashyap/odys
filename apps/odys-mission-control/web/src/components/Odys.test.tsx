import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { OdysRefusals, OdysStreams } from './Odys'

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
  })
})
