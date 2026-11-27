import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { AppProvider, type AppCtx } from '../app/context'
import type { Schemas } from '../api/client'
import { abstentionsByReason } from './ModelOps'
import { ActionSummary, CandidateActions, RankedHypotheses, rankHypotheses, type DecisionRec, type Hypothesis } from './ReplayInsight'

// Labelled synthetic shapes only: no value of any real episode.
const h = (id: string, status: string, posterior: number, over: Partial<Hypothesis> = {}): Hypothesis => ({
  hypothesis_id: id,
  statement: `statement ${id}`,
  mechanism: 'LATENCY',
  suspected_component: `svc-${id}`,
  prior: 0.1,
  posterior,
  status,
  supporting_evidence_ids: ['ev-1'],
  contradicting_evidence_ids: [],
  ...over,
})

const rec = (over: Partial<DecisionRec> = {}): DecisionRec => ({
  decision_id: 'dec-1',
  data_state: 'SYNTHETIC',
  mode: 'OBSERVE',
  incident: { incident_id: 'inc-1', episode_ref: 'ep-synthetic', opened_at: '2026-01-01T00:01:00Z', trigger_evidence_ids: ['ev-1'] },
  hypotheses: [h('a', 'REFUTED', 0.4), h('b', 'LEADING', 0.3), h('c', 'SUPPORTED', 0.2), h('d', 'UNRESOLVED', 0.25)],
  investigation: { rounds: 2, queries: 4, termination: 'BUDGET_EXHAUSTED' },
  candidate_actions: [],
  outcome: { kind: 'INSUFFICIENT_EVIDENCE', selected_action_id: null, refusal_reason: 'evidence too weak to act' },
  confidence: { value: 0.3, evidence_grade: 'WEAK' },
  policy: { policy_id: 'p', result: 'NOT_EVALUATED', reasons: [] },
  decided_at: '2026-01-01T00:02:00Z',
  inputs: { brainview_sha256: 'f'.repeat(64) },
  ...over,
})

const view = (r: DecisionRec) =>
  ({
    record: r,
    evidence: [{ evidence_id: 'ev-1', kind: 'METRIC', source_sha256: 'f'.repeat(64), json_pointer: '/metrics/0', summary: 'synthetic metric above band', source_kind: 'arena.brainview.v1', source_state: 'SYNTHETIC', status: 'RESOLVED', bytes: 10, value: { at: '2026-01-01T00:00:30Z', value: 1 } }],
  }) as unknown as Schemas['ODYSDecisionView']

function wrap(node: ReactNode, evaluator = false) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const ctx = { evaluator, scope: 't', episodes: [], meta: {} } as unknown as AppCtx
  return render(
    <QueryClientProvider client={qc}>
      <AppProvider value={ctx}>{node}</AppProvider>
    </QueryClientProvider>,
  )
}

afterEach(() => vi.unstubAllGlobals())

describe('ranked hypotheses', () => {
  it('ranks by the Brain status first, then posterior: a refuted hypothesis never outranks the lead', () => {
    expect(rankHypotheses(rec().hypotheses).map((x) => x.hypothesis_id)).toEqual(['b', 'c', 'd', 'a'])
  })

  it('labels the lead an unverified Brain claim on the Brain origin and never says exact, and requests nothing from the evaluator', () => {
    const fetch = vi.fn()
    vi.stubGlobal('fetch', fetch)
    wrap(<RankedHypotheses v={view(rec())} env={{ state: 'SYNTHETIC' } as never} />)
    const label = screen.getByTestId('replay-diagnosis-label').textContent ?? ''
    expect(label).toContain('UNVERIFIED BRAIN CLAIM')
    expect(label).toContain('component')
    expect(screen.getByTestId('replay-diagnosis').textContent).not.toMatch(/\bexact (match|diagnosis)\b|root cause/i)
    expect(screen.getByTestId('replay-uncertainty').textContent).toContain('evidence too weak to act')
    expect(screen.queryByTestId('replay-evaluator-verdict')).toBeNull()
    expect(fetch).not.toHaveBeenCalled()
    const items = screen.getByTestId('replay-hypothesis-list').querySelectorAll('li')
    expect(items[0]?.getAttribute('data-status')).toBe('LEADING')
  })
})

describe('candidate actions', () => {
  const acts = [
    { action_id: 'x1', kind: 'restart', target: 'deployment/svc-a', params: {}, addresses_hypothesis_ids: ['b'], blast_radius: { services: 1, pods: 1 }, reversible: true, status: 'REJECTED', rejection_reason: 'synthetic reason' },
    { action_id: 'x2', kind: 'escalate', target: 'deployment/svc-a', params: {}, addresses_hypothesis_ids: ['b'], blast_radius: { services: 0, pods: 0 }, reversible: true, status: 'CANDIDATE', rejection_reason: null },
  ]

  it('shows refused actions with their reason and considered ones as hypothetical', () => {
    wrap(<CandidateActions rec={rec({ candidate_actions: acts })} />)
    const t = screen.getByTestId('replay-candidate-actions')
    expect(t.querySelector('[data-action-status=REJECTED]')?.textContent).toContain('synthetic reason')
    expect(t.querySelector('[data-action-status=CANDIDATE]')?.textContent).toContain('HYPOTHETICAL')
  })

  it('says when nothing was ever selected, and when no action was proposed', () => {
    wrap(<ActionSummary recs={[rec({ candidate_actions: acts })]} />)
    expect(screen.getByTestId('replay-action-summary').textContent).toContain('No decision selected an action')
    wrap(<CandidateActions rec={rec()} />)
    expect(screen.getByTestId('replay-actions-none').textContent).toContain('no candidate action')
  })
})

describe('model abstentions', () => {
  it('counts abstentions by the reason each served point states, never inventing one', () => {
    const subj = (points: { status: string; reason: string; score: number | null }[]) =>
      ({ stream_id: 'M1', points: points.map((p, i) => ({ ...p, window_to: `t${i}`, verdict: '' })) }) as unknown as Schemas['ODYSStreamSubject']
    const out = abstentionsByReason(
      [
        subj([
          { status: 'NOT_SCOREABLE', reason: 'INSUFFICIENT_HISTORY', score: null },
          { status: 'SCORED', reason: '', score: 1 },
        ]),
        subj([{ status: 'NOT_SCOREABLE', reason: '', score: null }]),
      ],
      'M1',
    )
    expect(out).toEqual([
      ['INSUFFICIENT_HISTORY', 1],
      ['NOT_STATED', 1],
    ])
  })
})
