import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { SequenceEvalScope, sequenceEvalVersion } from './SequenceEvalScope'

describe('SequenceEvalScope (release 1, H1 decision 8)', () => {
  it('marks a 5S-1 verdict as an earlier evaluator version, not the decision_eval outcome', () => {
    render(<SequenceEvalScope version="DECISION-EVAL-SEQ-5S-1" />)
    const el = screen.getByTestId('factory-sequence-evaluation-scope')
    expect(el.getAttribute('data-version')).toBe('DECISION-EVAL-SEQ-5S-1')
    expect(el.textContent).toContain('earlier evaluator version')
    expect(el.textContent).toContain('not the decision_eval-1 outcome')
    expect(el.textContent).toContain('not part of this export')
  })

  it('names v1 when the record carries no version', () => {
    render(<SequenceEvalScope version={undefined} />)
    expect(screen.getByTestId('factory-sequence-evaluation-scope').getAttribute('data-version')).toBe('DECISION-EVAL-SEQ-v1')
    expect(sequenceEvalVersion('')).toBe('DECISION-EVAL-SEQ-v1')
  })

  it('negative control: a decision_eval record gets no "earlier version" note', () => {
    render(<SequenceEvalScope version="decision_eval-1" />)
    expect(screen.queryByTestId('factory-sequence-evaluation-scope')).toBeNull()
  })
})
