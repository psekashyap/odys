import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import type { Schemas } from '../api/client'
import { PostSealVerdicts } from './PostSeal'

const recorded = (ok: boolean | null): Schemas['FactoryPostSeal']['recorded'] => ({
  version: 'DECISION-EVAL-SEQ-5S-1',
  schema: 'odys.decision-sequence-eval.5s.v1',
  ok,
})

describe('PostSealVerdicts (P5)', () => {
  it('labels both verdicts and states that LEAK-VERDICT-V2 governed the export', () => {
    render(
      <PostSealVerdicts
        ps={{
          governing: 'LEAK-VERDICT-V2',
          statement: 'The export used LEAK-VERDICT-V2.',
          recorded: recorded(false),
          v2: { schema: 'odys.post-seal-leakage.v2', rule_version: 'LEAK-VERDICT-V2', ok: true, status: 'PASS', governance_coverage: 'VERIFIED', content_sha256: 'a'.repeat(64) },
        }}
      />,
    )
    expect(screen.getByTestId('factory-post-seal').getAttribute('data-governing')).toBe('LEAK-VERDICT-V2')
    const rec = screen.getByTestId('factory-post-seal-recorded')
    expect(rec.textContent).toContain('DECISION-EVAL-SEQ-5S-1')
    expect(rec.textContent).toContain('ok:false')
    expect(rec.textContent).toContain('did not decide the export')
    expect(rec.getAttribute('data-governs')).toBe('false')
    const v2 = screen.getByTestId('factory-post-seal-v2')
    expect(v2.textContent).toContain('LEAK-VERDICT-V2 (odys.post-seal-leakage.v2)')
    expect(v2.textContent).toContain('PASS · ok:true')
    expect(v2.textContent).toContain('governance coverage VERIFIED')
    expect(v2.getAttribute('data-governs')).toBe('true')
  })

  it('without a v2 verdict the recorded verdict governed', () => {
    render(<PostSealVerdicts ps={{ governing: 'RECORDED', statement: 'recorded', recorded: recorded(true), v2: null }} />)
    expect(screen.getByTestId('factory-post-seal').getAttribute('data-governing')).toBe('RECORDED')
    expect(screen.getByTestId('factory-post-seal-recorded').textContent).toContain('ok:true · governed the export')
    expect(screen.getByTestId('factory-post-seal-v2').textContent).toContain('no verdict in this bundle')
    expect(screen.getByTestId('factory-post-seal-v2').getAttribute('data-governs')).toBe('false')
  })

  it('an unreadable recorded verdict is shown as unreadable, never as a pass', () => {
    render(<PostSealVerdicts ps={{ governing: 'RECORDED', statement: 'x', recorded: recorded(null), v2: null }} />)
    expect(screen.getByTestId('factory-post-seal-recorded').textContent).toContain('unreadable')
  })
})
