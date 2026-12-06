import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import type { Schemas } from '../api/client'
import { DecisionExplanation } from './DecisionExplanation'

type Bundle = Schemas['ODYSExplanationBundle']

const bundle = (over: Partial<Bundle> = {}): Bundle => ({
  evidence_window: { from: '2026-11-14T10:00:00Z', onset: '2026-11-14T10:11:00Z', to: '2026-11-14T10:11:45Z' },
  top_signals: [
    { label: 'a rollout of svc-001 started before onset', source: 'TELEMETRY', weight: 6, evidence_ids: ['ev-2'], stream_id: null, features: [] },
    {
      label: 'M1 scores svc-001 ANOMALOUS (counted)',
      source: 'MODEL',
      weight: 0.15,
      evidence_ids: ['ev-5'],
      stream_id: 'M1',
      features: [{ feature: 'http_latency_mean_s', contribution: 0.42 }],
    },
  ],
  confidence: {
    rule: 'confidence = evidence posterior when no healthy M1/M3/M4 model at ADVISE or ACT_LOW scores the leading service',
    value: 0.895,
    basis: 'EVIDENCE_AND_MODELS',
    evidence_part: 0.85,
    model_part: 1,
    model_weight: 0.3,
    evidence_only_reason: null,
    contributions: [
      {
        source: 'EVIDENCE',
        score_sha256: null,
        verdict: null,
        counted: true,
        weight: 0.7,
        reason: 'posterior of the leading hypothesis',
        level: null,
        model_version: null,
      },
      {
        source: 'M1',
        score_sha256: 'a'.repeat(64),
        verdict: 'ANOMALOUS',
        counted: true,
        weight: 0.15,
        reason: 'healthy: ANOMALOUS for svc-001',
        level: 'ADVISE',
        model_version: 'M1-V1',
      },
      {
        source: 'M3',
        score_sha256: 'b'.repeat(64),
        verdict: 'ANOMALOUS',
        counted: true,
        weight: 0.15,
        reason: 'healthy: ANOMALOUS for svc-001',
        level: 'ACT_LOW',
        model_version: 'M3-V2',
      },
      {
        source: 'M4',
        score_sha256: 'c'.repeat(64),
        verdict: 'ANOMALOUS',
        counted: false,
        weight: 0,
        reason: 'SHADOW: recorded only',
        level: 'SHADOW',
        model_version: 'M4-V9',
      },
    ],
  },
  model_health: { status: 'CORROBORATES', healthy: 3, abstaining: 0, counted: 2, reason: '2 of 2 counted models score svc-001 ANOMALOUS' },
  authority: {
    file_sha256: 'f'.repeat(64),
    streams: [
      { stream: 'M1', model_version: 'M1-V1', level: 'ADVISE' },
      { stream: 'M3', model_version: 'M3-V2', level: 'ACT_LOW' },
      { stream: 'M4', model_version: 'M4-V9', level: 'SHADOW' },
    ],
  },
  action_basis: { basis: 'RULE_EVIDENCE', stream_ids: [], reason: 'evidence grade STRONG (rule evidence)' },
  gates: [
    { gate: 'MODEL_HEALTH', result: 'PASS', reason: '2 of 2 healthy models agree', evidence_ids: ['ev-5'] },
    { gate: 'TELEMETRY_HEALTH', result: 'PASS', reason: 'the newest metric sample of svc-001 is 15 s before the cutoff', evidence_ids: ['ev-1'] },
    { gate: 'ROLLOUT', result: 'PASS', reason: 'deploy risk HIGH', evidence_ids: ['ev-2'] },
  ],
  deploy_risk: {
    level: 'HIGH',
    score: 0.9,
    basis: 'ROLLOUTS',
    workload: 'svc-001',
    revision: 7,
    image_id: 'img-00000000000000aa',
    image_change: 'NEW_IMAGE',
    rollout_at: '2026-11-14T10:10:44Z',
    seconds_before_onset: 16,
    reason: 'a rollout to a new image shortly before the onset',
    evidence_ids: ['ev-2'],
  },
  expected_effect: {
    action_id: 'a-rollback',
    kind: 'rollback',
    effect: 'rollback deployment/svc-001 addresses BAD_DEPLOY at svc-001',
    signals: ['HTTP 5xx ratio svc-001'],
  },
  evaluation_window: { from: '2026-11-14T10:11:45Z', to: '2026-11-14T10:17:45Z', rule: 'two consecutive reassessment cutoffs in band' },
  ...over,
})

const ROUTE = '/api/v1/brain/odys/decisions/dec-1'

describe('DecisionExplanation', () => {
  it('shows the fused confidence, its parts and every source with its weight', () => {
    render(<DecisionExplanation explanation={{ present: true, summary: 's', bundle: bundle() }} route={ROUTE} />)
    const conf = screen.getByTestId('decision-explanation-confidence')
    expect(conf.textContent).toContain('0.895 evidence and models')
    expect(conf.textContent).toContain('evidence 0.850 · models 1 (weight 0.300)')
    expect(conf.textContent).toContain('CORROBORATES · 3 healthy, 0 abstaining, 2 counted')
    expect(conf.querySelector('[data-src]')?.getAttribute('data-src')).toBe(`${ROUTE}#/data/explanation/bundle/confidence/value`)
    const rows = screen.getByTestId('decision-explanation-contributions').querySelectorAll('tbody tr')
    expect([...rows].map((r) => r.textContent?.slice(0, 8))).toEqual(['EVIDENCE', 'M1ADVISE', 'M3ACT_LO', 'M4SHADOW'])
    expect([...rows].map((r) => r.getAttribute('data-level'))).toEqual(['', 'ADVISE', 'ACT_LOW', 'SHADOW'])
    const signals = screen.getByTestId('decision-explanation-signals')
    expect(signals.querySelector('[data-source="MODEL"]')?.textContent).toContain('http_latency_mean_s 0.420')
  })

  it('shows the earned authority level of every stream, the authority file and the action basis', () => {
    render(<DecisionExplanation explanation={{ present: true, summary: 's', bundle: bundle() }} route={ROUTE} />)
    const auth = screen.getByTestId('decision-explanation-authority')
    const levels = [...auth.querySelectorAll('li')].map((li) => `${li.getAttribute('data-stream')}:${li.getAttribute('data-level')}`)
    expect(levels).toEqual(['M1:ADVISE', 'M3:ACT_LOW', 'M4:SHADOW'])
    expect(auth.textContent).toContain('M3 M3-V2 ACT_LOW')
    expect(auth.textContent).toContain('f'.repeat(64))
    expect(auth.querySelector('code[data-src]')?.getAttribute('data-src')).toBe(`${ROUTE}#/data/explanation/bundle/authority/file_sha256`)
    const basis = screen.getByTestId('decision-explanation-basis')
    expect(basis.getAttribute('data-basis')).toBe('RULE_EVIDENCE')
    expect(basis.textContent).toContain('evidence grade STRONG (rule evidence)')
  })

  it('names the ACT_LOW streams an action rests on', () => {
    const b = bundle({ action_basis: { basis: 'MODEL_AUTHORITY', stream_ids: ['M3'], reason: 'M3 at ACT_LOW scores svc-001 ANOMALOUS' } })
    render(<DecisionExplanation explanation={{ present: true, summary: 's', bundle: b }} route={ROUTE} />)
    const basis = screen.getByTestId('decision-explanation-basis')
    expect(basis.getAttribute('data-basis')).toBe('MODEL_AUTHORITY')
    expect(basis.textContent).toContain('earned model authority (M3)')
  })

  it('shows every gate with its result, deploy risk with the opaque image id, the effect and its window', () => {
    render(<DecisionExplanation explanation={{ present: true, summary: 's', bundle: bundle() }} route={ROUTE} />)
    const gates = screen.getByTestId('decision-explanation-gates').querySelectorAll('li')
    expect([...gates].map((g) => `${g.getAttribute('data-gate')}:${g.getAttribute('data-result')}`)).toEqual([
      'MODEL_HEALTH:PASS',
      'TELEMETRY_HEALTH:PASS',
      'ROLLOUT:PASS',
    ])
    const risk = screen.getByTestId('decision-explanation-deploy-risk')
    expect(risk.getAttribute('data-level')).toBe('HIGH')
    expect(risk.textContent).toContain('revision 7')
    expect(risk.textContent).toContain('image img-00000000000000aa (NEW_IMAGE)')
    expect(risk.textContent).toContain('16 s before onset')
    const effect = screen.getByTestId('decision-explanation-effect')
    expect(effect.textContent).toContain('rollback deployment/svc-001')
    expect(effect.textContent).toContain('2026-11-14T10:11:45Z → 2026-11-14T10:17:45Z')
  })

  it('states why the confidence is evidence only and marks a failed gate', () => {
    const b = bundle({
      confidence: {
        ...bundle().confidence,
        value: 0.85,
        basis: 'EVIDENCE_ONLY',
        model_part: null,
        model_weight: 0,
        evidence_only_reason: 'every model abstained (2 M1/M3/M4 records)',
        contributions: bundle().confidence.contributions.slice(0, 1),
      },
      gates: [{ gate: 'TELEMETRY_HEALTH', result: 'FAIL', reason: 'STALE: the newest metric sample is 60 s old', evidence_ids: ['ev-9'] }],
      top_signals: [],
    })
    render(<DecisionExplanation explanation={{ present: true, summary: 's', bundle: b }} route={ROUTE} />)
    expect(screen.getByTestId('decision-explanation-confidence').textContent).toContain('every model abstained')
    const failed = screen.getByTestId('decision-explanation-gates').querySelector('[data-result="FAIL"] b')
    expect(failed?.className).toBe('bad')
    expect(failed?.textContent).toBe('TELEMETRY_HEALTH FAIL')
    expect(screen.queryByTestId('decision-explanation-signals')).toBeNull()
  })

  it('says so when a decision carries no bundle', () => {
    render(<DecisionExplanation explanation={{ present: false, summary: 's', bundle: null }} route={ROUTE} />)
    expect(screen.getByTestId('decision-explanation-absent').textContent).toContain('no explanation bundle')
    expect(screen.queryByTestId('decision-explanation')).toBeNull()
  })
})
