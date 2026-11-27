import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { Panel, ValueFree } from './DataState'

describe('value-free states render no values', () => {
  it('NOT_IMPLEMENTED shows the contract and nothing measured', () => {
    const { container } = render(<ValueFree env={{ state: 'NOT_IMPLEMENTED', contract: 'odys.anomaly.score.dist.v1', route: '/x' }} />)
    expect(screen.getByText('odys.anomaly.score.dist.v1')).toBeTruthy()
    // digits may appear only inside the contract reference (its version)
    const text = [...container.querySelectorAll('*')].filter((e) => !e.closest('[data-contract-ref]') && e.children.length === 0).map((e) => e.textContent).join(' ')
    expect(text).not.toMatch(/\d/)
    expect(container.querySelector('canvas, [data-chart], [data-src]')).toBeNull()
  })
  it('NOT_IMPLEMENTED for a contract with a producer says no records are loaded, not that no producer exists', () => {
    const { container } = render(<ValueFree env={{ state: 'NOT_IMPLEMENTED', contract: 'odys.decision.evaluation.v1', route: '/x' }} />)
    expect(screen.getByText('No records loaded')).toBeTruthy()
    expect(container.textContent).toContain('No decision-evaluation records are loaded on this server')
    expect(container.textContent).not.toContain('No producer exists')
    render(<ValueFree env={{ state: 'NOT_IMPLEMENTED', contract: 'odys.rca.evaluation.v1', route: '/y' }} />)
    expect(screen.getByText(/No producer exists/)).toBeTruthy()
  })
  it('the sealed-evidence reason names no internal milestone or blocker code', () => {
    const { container } = render(<ValueFree env={{ state: 'UNAVAILABLE', reason: 'REQUIRES_SEALED_EVIDENCE', route: '/x' }} />)
    expect(container.textContent).toContain('Requires an operator-approved sealed evidence export')
    expect(container.textContent).not.toMatch(/Day 9|B-1/)
  })
  it('a value-free Panel never renders its data children', () => {
    render(
      <Panel title="Model health" env={{ state: 'UNAVAILABLE', reason: 'NOT_CONFIGURED', route: '/x' }}>
        <span data-src="/x#/data/score">0.97</span>
      </Panel>,
    )
    expect(screen.queryByText('0.97')).toBeNull()
    expect(screen.getByText('NOT_CONFIGURED')).toBeTruthy()
  })
})
