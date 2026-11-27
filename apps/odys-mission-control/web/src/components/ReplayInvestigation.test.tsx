import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { Governance } from './ReplayInvestigation'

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

const rule = (r: string, result = 'PASS', detail = 'ok') => ({ rule: r, result, detail })
const why = "rollback is approval-required (connector APPROVAL_FLOOR ['rollback', 'load_shed']): no human approval was supplied"
const verdict = (decision: string, over: Record<string, unknown> = {}) => ({
  verdict_sha256: 'a'.repeat(64),
  decision_id: decision,
  decision_sha256: 'b'.repeat(64),
  incident_id: 'inc-1',
  data_state: 'REPLAY',
  result: 'REFUSED',
  disposition: 'ACTION_REFUSED',
  effective_mode: 'OBSERVE',
  execution: 'NEVER: C0 is not implemented; OBSERVE/SHADOW only',
  action: { action_id: 'a-rollback', kind: 'rollback', target: 'deployment/svc-001', refused: true, blast_radius_pods: 1, blast_radius_services: 1 },
  approval_required: true,
  approval_supplied: false,
  rules: [rule('CONTRACT_VALID'), rule('APPROVAL_REQUIRED', 'FAIL', why)],
  refusals: [rule('APPROVAL_REQUIRED', 'FAIL', why)],
  policy_id: 'p',
  policy_version: 1,
  config_sha256: 'c'.repeat(64),
  evaluated_at: '2026-10-31T17:24:38Z',
  ledger_seq: 10,
  ledger_sha256: 'd'.repeat(64),
  budgets: [],
  ...over,
})

const summary = (id: string) => ({ decision_id: id }) as never

describe('ODYS Replay governance', () => {
  it('shows a refused rollback as APPROVAL_REQUIRED, only for this episode, never executed', async () => {
    withRoutes({ '/api/v1/brain/odys/governance': env('REPLAY', { verdicts: [verdict('dec-1'), verdict('dec-other')], refusals: [] }) })
    wrap(<Governance scope="t" decisions={[summary('dec-1')]} />)
    await waitFor(() => expect(screen.getAllByTestId('replay-governance-item')).toHaveLength(1))
    expect(screen.getByTestId('replay-approval').textContent).toContain('APPROVAL_REQUIRED')
    expect(screen.getByTestId('replay-approval').textContent).toContain('none was supplied')
    expect(screen.getByTestId('replay-governance-result').textContent).toBe('REFUSED')
    const exec = screen.getByTestId('replay-governance-execution')
    expect(exec.textContent).toBe('Execution: Never executed: governed application remediation is not implemented; the Brain runs in OBSERVE/SHADOW only')
    expect(exec.getAttribute('data-recorded')).toBe('NEVER: C0 is not implemented; OBSERVE/SHADOW only')
    expect(exec.getAttribute('title')).toBe('recorded value: NEVER: C0 is not implemented; OBSERVE/SHADOW only')
    expect(screen.queryByText('dec-other')).toBeNull()
  })

  it('says so when no verdict is bound to the episode', async () => {
    withRoutes({ '/api/v1/brain/odys/governance': env('REPLAY', { verdicts: [verdict('dec-other')], refusals: [] }) })
    wrap(<Governance scope="t2" decisions={[summary('dec-1')]} />)
    await waitFor(() => expect(screen.getByText(/No verified governance verdict is bound/)).toBeTruthy())
  })

  it('shows an unknown execution value verbatim, without a description', async () => {
    withRoutes({ '/api/v1/brain/odys/governance': env('REPLAY', { verdicts: [verdict('dec-1', { execution: 'SOMETHING ELSE' })], refusals: [] }) })
    wrap(<Governance scope="t3" decisions={[summary('dec-1')]} />)
    await waitFor(() => expect(screen.getAllByTestId('replay-governance-item')).toHaveLength(1))
    const exec = screen.getByTestId('replay-governance-execution')
    expect(exec.textContent).toBe('Execution: SOMETHING ELSE')
    expect(exec.getAttribute('title')).toBeNull()
  })
})
