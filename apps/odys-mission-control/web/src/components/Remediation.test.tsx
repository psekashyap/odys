import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { STATE_LIVE } from '../api/client'
import { Approvals, LiveEpisode, Scorecards, verdictsOf } from './Remediation'

const H = 'd'.repeat(64)
const live = (data: unknown) => ({ api_version: 'odys.api.v1', state: STATE_LIVE, source: { kind: 'LIVE_JOURNAL', schema: 'x', sha256: 'e'.repeat(64) }, data })
const pending = {
  decision_hash: H,
  round: 1,
  requested_at: '2027-01-15T08:00:00Z',
  expires_at: '2027-01-15T08:10:00Z',
  ttl_s: 600,
  decision_id: 'dec-0002',
  episode: 'ep2',
  incident: 'inc-2',
  action: { type: 'terminate_db_connections', params: '{}' },
  target: 'arena-ep2/dependency/postgres-001',
  tier: 'HIGH',
  summary: 'terminate_db_connections on arena-ep2',
  request_sha256: 'f'.repeat(64),
}

type Route = { status?: number; body: unknown }
function withRoutes(routes: Record<string, Route | ((init?: RequestInit) => Route)>) {
  const f = vi.fn(async (url: string, init?: RequestInit) => {
    const r = routes[url]
    const x = typeof r === 'function' ? r(init) : (r ?? { status: 404, body: { api_version: 'odys.api.v1', error: 'not_found' } })
    const status = x.status ?? 200
    return { ok: status >= 200 && status < 300, status, json: async () => x.body }
  })
  vi.stubGlobal('fetch', f)
  return f
}

function wrap(node: ReactNode) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(<QueryClientProvider client={qc}>{node}</QueryClientProvider>)
}

afterEach(() => vi.unstubAllGlobals())

describe('pending approvals', () => {
  it('lists the pending HIGH action under a LIVE label with the exact command that decides it, and never posts', async () => {
    const f = withRoutes({ '/api/v1/brain/odys/approvals': { body: live({ pending: [pending], decided: [], no_requests_yet: false }) } })
    wrap(<Approvals scope="brain" />)
    const panel = await screen.findByTestId('odys-approvals')
    await waitFor(() => expect(panel.querySelector(`[data-decision-hash="${H}"]`)).not.toBeNull())
    expect(panel.getAttribute('data-panel-state')).toBe(STATE_LIVE)
    expect(panel.querySelector(`[data-state="${STATE_LIVE}"]`)).not.toBeNull()
    expect(panel.querySelector('[data-provenance="LIVE_DATA"]')).not.toBeNull()
    expect(panel.textContent).toContain('terminate_db_connections')
    const cmd = panel.querySelector(`[data-decision-hash="${H}"] [data-command="approve"]`)
    expect(cmd?.textContent).toBe(`./odys approve ${H}`)
    expect(panel.querySelector(`[data-decision-hash="${H}"] [data-command="deny"]`)?.textContent).toBe(`./odys deny ${H}`)
    expect(screen.queryByRole('button', { name: 'Approve' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Deny' })).toBeNull()
    expect(panel.querySelector('input')).toBeNull()
    expect(f.mock.calls.every(([, init]) => !init || !(init as RequestInit).method || (init as RequestInit).method === 'GET')).toBe(true)
  })

  it('shows who decided, how and from which source', async () => {
    const decided = {
      decision_hash: H,
      round: 1,
      verdict: 'APPROVED',
      approver: 'campaign configuration',
      approver_kind: 'campaign_configuration',
      source: 'policy file',
      decided_at: '2027-01-15T08:00:10Z',
      expires_at: '2027-01-15T08:10:00Z',
      request_sha256: 'f'.repeat(64),
      reason: 'auto-approved by campaign configuration (source: policy file)',
      sha256: 'a'.repeat(64),
      summary: 'rollback',
    }
    withRoutes({ '/api/v1/brain/odys/approvals': { body: live({ pending: [], decided: [decided], no_requests_yet: false }) } })
    wrap(<Approvals scope="brain" />)
    const panel = await screen.findByTestId('odys-approvals')
    await waitFor(() => expect(panel.querySelector('[data-verdict="APPROVED"]')).not.toBeNull())
    expect(panel.querySelector('[data-verdict="APPROVED"] [data-source]')?.textContent).toContain('policy file')
  })

  it('says no requests yet on a fresh host', async () => {
    withRoutes({ '/api/v1/brain/odys/approvals': { body: live({ pending: [], decided: [], no_requests_yet: true }) } })
    wrap(<Approvals scope="brain" />)
    const panel = await screen.findByTestId('odys-approvals')
    await waitFor(() => expect(screen.getByTestId('no-pending').textContent).toContain('No requests yet'))
    expect(panel.getAttribute('data-panel-state')).toBe(STATE_LIVE)
  })

  it('is value-free when the server has no approvals directory', async () => {
    withRoutes({
      '/api/v1/brain/odys/approvals': { body: { api_version: 'odys.api.v1', state: 'UNAVAILABLE', reason_code: 'NOT_CONFIGURED', source: { kind: 'NONE' }, data: null } },
    })
    wrap(<Approvals scope="brain" />)
    const panel = await screen.findByTestId('odys-approvals')
    await waitFor(() => expect(panel.getAttribute('data-panel-state')).toBe('UNAVAILABLE'))
    expect(panel.querySelector('[data-provenance]')).toBeNull()
  })
})

describe('live episode', () => {
  it('shows the connector answers newest first with mode, tier and execution, under a LIVE label', async () => {
    withRoutes({
      '/api/v1/brain/odys/live-episode': {
        body: live({
          journal: { configured: true, entries: 5, head: 'e752d9de5db3b0bae44fcde58cd4000ff30570aac8f33c99130243ec17311dd2' },
          mode: 'AUTO_RECOVER',
          episode: '',
          pending_approvals: 1,
          decisions: [
            { decision_id: 'dec-0002', episode: 'ep2', incident: 'inc-2', action: 'rollback', target: 'arena-ep2/deployment/checkout', requested_mode: 'AUTO_RECOVER',
              effective_mode: 'AUTO_RECOVER', status: 'BLOCKED', final_outcome: 'NOT_EXECUTED', tier: 'HIGH', decision_hash: 'e'.repeat(64), executed: false,
              execution_ok: false, reasons: ['APPROVAL'], received_at: '', answered_at: '2027-01-15T08:00:21Z', audit_seq: 5 },
            { decision_id: 'dec-0001', episode: 'ep1', incident: 'inc-1', action: 'restart', target: 'arena-ep1/deployment/checkout', requested_mode: 'AUTO_RECOVER',
              effective_mode: 'AUTO_RECOVER', status: 'COMPLETED', final_outcome: 'RECOVERED', tier: 'LOW', decision_hash: 'b'.repeat(64), executed: true,
              execution_ok: true, reasons: [], received_at: '', answered_at: '2027-01-15T08:00:12Z', audit_seq: 3 },
          ],
        }),
      },
    })
    wrap(<LiveEpisode scope="brain" />)
    const panel = await screen.findByTestId('odys-live-episode')
    await waitFor(() => expect(panel.querySelectorAll('tr[data-status]').length).toBe(2))
    expect(panel.getAttribute('data-panel-state')).toBe(STATE_LIVE)
    const rows = [...panel.querySelectorAll('tr[data-status]')]
    expect(rows.map((r) => r.getAttribute('data-status'))).toEqual(['BLOCKED', 'COMPLETED'])
    expect(rows[1]?.getAttribute('data-executed')).toBe('true')
    expect(panel.textContent).toContain('AUTO_RECOVER')
    expect(panel.textContent).toContain('APPROVAL')
    expect(panel.textContent).toContain('1 pending approval')
  })

  it('serves nothing from a journal that does not verify', async () => {
    withRoutes({
      '/api/v1/brain/odys/live-episode': {
        body: { api_version: 'odys.api.v1', state: 'UNAVAILABLE', reason_code: 'LIVE_JOURNAL_DOES_NOT_VERIFY', source: { kind: 'NONE' }, data: null },
      },
    })
    wrap(<LiveEpisode scope="brain" />)
    const panel = await screen.findByTestId('odys-live-episode')
    await waitFor(() => expect(panel.textContent).toContain('does not verify'))
    expect(panel.querySelector('tr[data-status]')).toBeNull()
  })
})

describe('scorecard placeholders', () => {
  it('name the file and the evaluator endpoint each expects, and say when it is not served', async () => {
    withRoutes({})
    wrap(<Scorecards enabled episode="ep-00000000000000000001" />)
    const ep = await screen.findByTestId('scorecard-episode-scorecard')
    const camp = screen.getByTestId('scorecard-campaign-scorecard')
    expect(ep.querySelector('[data-scorecard-file="SCORECARD.json"]')?.getAttribute('data-scorecard-endpoint')).toBe('/api/v1/evaluator/episodes/{ep}/scorecard')
    expect(camp.querySelector('[data-scorecard-file="CAMPAIGN-SCORECARD.json"]')?.getAttribute('data-scorecard-endpoint')).toBe('/api/v1/evaluator/scorecards/campaign')
    await waitFor(() => expect(screen.getAllByTestId('scorecard-not-served').length).toBe(2))
  })

  it('reads only the served verdicts', () => {
    expect(verdictsOf({ detection: { verdict: 'DETECTED', delay_s: 4 }, schema: 'x', recovery: { episode_recovery: 'RECOVERED' } })).toEqual([['detection', 'DETECTED']])
    expect(verdictsOf(null)).toEqual([])
  })
})
