import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { APPROVAL_TOKEN_HEADER, STATE_LIVE } from '../api/client'
import { Approvals, campaignScenarios, LiveEpisode, scorecardDimensions, Scorecards } from './Remediation'

const H = 'd'.repeat(64)
const TOKEN = '7'.repeat(64)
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

const onlyGets = (f: ReturnType<typeof withRoutes>) =>
  f.mock.calls.every(([, init]) => !init || !(init as RequestInit).method || (init as RequestInit).method === 'GET')

function wrap(node: ReactNode) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(<QueryClientProvider client={qc}>{node}</QueryClientProvider>)
}

afterEach(() => {
  vi.unstubAllGlobals()
  window.sessionStorage.clear()
})

describe('pending approvals', () => {
  it('lists the pending HIGH action under a LIVE label with the exact command that decides it, and never posts on a read-only server', async () => {
    window.sessionStorage.setItem('odys.approval-token', TOKEN) // a token alone does not make a read-only server writable
    const f = withRoutes({ '/api/v1/brain/odys/approvals': { body: live({ pending: [pending], decided: [], no_requests_yet: false, decisions_enabled: false }) } })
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
    expect(onlyGets(f)).toBe(true)
  })

  it('approves with the session token: posted to that hash with the token header, then the list is read again', async () => {
    window.sessionStorage.setItem('odys.approval-token', TOKEN)
    let approved = false
    const decision = {
      decision_hash: H,
      round: 1,
      verdict: 'APPROVED',
      approver: 'me',
      approver_kind: 'local_user',
      source: '',
      decided_at: '2027-01-15T08:00:10Z',
      expires_at: '2027-01-15T08:10:00Z',
      request_sha256: 'f'.repeat(64),
      reason: 'looks right',
      sha256: 'a'.repeat(64),
      summary: 'x',
    }
    const f = withRoutes({
      '/api/v1/brain/odys/approvals': () => ({
        body: live({ pending: approved ? [] : [pending], decided: approved ? [decision] : [], no_requests_yet: false, decisions_enabled: true }),
      }),
      [`/api/v1/brain/odys/approvals/${H}/approve`]: () => {
        approved = true
        return { body: live(decision) }
      },
    })
    wrap(<Approvals scope="brain" />)
    // an in-page modal (no browser dialog): the request, its countdown and hash prefix, then Approve / Deny
    fireEvent.click(await screen.findByRole('button', { name: 'Review and decide…' }))
    const modal = await screen.findByTestId('approval-modal')
    expect(modal.getAttribute('role')).toBe('dialog')
    expect(screen.getByTestId('approval-countdown').textContent).toContain('expires in')
    expect(modal.textContent).toContain(`hash ${H.slice(0, 12)}`)
    expect(screen.getByRole('button', { name: 'Deny' })).not.toBeNull()
    expect(screen.getByTestId('approvals-mode').textContent).toContain('Approve or deny here for this session')
    fireEvent.change(screen.getByLabelText('Reason (recorded with the decision)'), { target: { value: '  looks right ' } })
    const approve = screen.getByRole('button', { name: 'Approve' })
    fireEvent.click(approve)
    await waitFor(() => expect(screen.getByTestId('odys-approvals').querySelector('[data-verdict="APPROVED"]')).not.toBeNull())
    const post = f.mock.calls.find(([, init]) => (init as RequestInit | undefined)?.method === 'POST')
    expect(post?.[0]).toBe(`/api/v1/brain/odys/approvals/${H}/approve`)
    const init = post?.[1] as RequestInit
    expect((init.headers as Record<string, string>)[APPROVAL_TOKEN_HEADER]).toBe(TOKEN)
    expect((init.headers as Record<string, string>)['Content-Type']).toBe('application/json')
    expect(init.credentials).toBe('same-origin')
    expect(init.body).toBe(JSON.stringify({ reason: 'looks right' }))
  })

  it('says why a decision was refused', async () => {
    window.sessionStorage.setItem('odys.approval-token', TOKEN)
    withRoutes({
      '/api/v1/brain/odys/approvals': { body: live({ pending: [pending], decided: [], no_requests_yet: false, decisions_enabled: true }) },
      [`/api/v1/brain/odys/approvals/${H}/deny`]: { status: 403, body: { api_version: 'odys.api.v1', error: 'forbidden_token' } },
    })
    wrap(<Approvals scope="brain" />)
    fireEvent.click(await screen.findByRole('button', { name: 'Review and decide…' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Deny' }))
    // the modal stays open with the refusal (and the row says it too)
    expect((await screen.findAllByRole('alert'))[0]?.textContent).toContain('printed for the running server')
    expect(screen.getByTestId('approval-modal')).not.toBeNull()
  })

  it('without the session token offers no buttons on a server with approve/deny enabled, and says where the token is', async () => {
    const f = withRoutes({ '/api/v1/brain/odys/approvals': { body: live({ pending: [pending], decided: [], no_requests_yet: false, decisions_enabled: true }) } })
    wrap(<Approvals scope="brain" />)
    const panel = await screen.findByTestId('odys-approvals')
    await waitFor(() => expect(panel.querySelector(`[data-decision-hash="${H}"]`)).not.toBeNull())
    expect(screen.queryByRole('button', { name: 'Approve' })).toBeNull()
    expect(screen.getByTestId('approvals-mode').textContent).toContain('open the URL it printed')
    expect(panel.querySelector(`[data-decision-hash="${H}"] [data-command="approve"]`)?.textContent).toBe(`./odys approve ${H}`)
    expect(onlyGets(f)).toBe(true)
  })

  it('unlocks decisions in this tab with a pasted session token (an SSH tunnel), refusing a malformed one', async () => {
    const f = withRoutes({ '/api/v1/brain/odys/approvals': { body: live({ pending: [pending], decided: [], no_requests_yet: false, decisions_enabled: true }) } })
    wrap(<Approvals scope="brain" />)
    fireEvent.click(await screen.findByRole('button', { name: 'Unlock decisions' }))
    expect(screen.getByRole('dialog').textContent).toContain('./odys ui token --approve')
    fireEvent.change(screen.getByTestId('unlock-token'), { target: { value: 'not-a-token' } })
    fireEvent.click(screen.getByTestId('unlock-submit'))
    expect(screen.getByRole('alert').textContent).toContain('64 hexadecimal')
    expect(window.sessionStorage.getItem('odys.approval-token')).toBeNull()
    fireEvent.change(screen.getByTestId('unlock-token'), { target: { value: ` ${TOKEN} ` } })
    fireEvent.click(screen.getByTestId('unlock-submit'))
    expect(await screen.findByRole('button', { name: 'Review and decide…' })).not.toBeNull()
    expect(window.sessionStorage.getItem('odys.approval-token')).toBe(TOKEN)
    expect(screen.queryByRole('button', { name: 'Unlock decisions' })).toBeNull()
    expect(onlyGets(f)).toBe(true) // unlocking posts nothing: the server checks the token on each decision
  })

  it('locks the tab again when the server refuses its token', async () => {
    window.sessionStorage.setItem('odys.approval-token', TOKEN)
    withRoutes({
      '/api/v1/brain/odys/approvals': { body: live({ pending: [pending], decided: [], no_requests_yet: false, decisions_enabled: true }) },
      [`/api/v1/brain/odys/approvals/${H}/approve`]: { status: 403, body: { api_version: 'odys.api.v1', error: 'forbidden_token' } },
    })
    wrap(<Approvals scope="brain" />)
    fireEvent.click(await screen.findByRole('button', { name: 'Review and decide…' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Approve' }))
    expect(await screen.findByRole('button', { name: 'Unlock decisions' })).not.toBeNull()
    expect(window.sessionStorage.getItem('odys.approval-token')).toBeNull()
  })

  it('shows who decided, how and from which source', async () => {
    const decided = {
      decision_hash: H,
      round: 1,
      verdict: 'APPROVED',
      approver: 'campaign configuration',
      approver_kind: 'campaign_configuration',
      source: '--approve-high flag',
      decided_at: '2027-01-15T08:00:10Z',
      expires_at: '2027-01-15T08:10:00Z',
      request_sha256: 'f'.repeat(64),
      reason: 'auto-approved by campaign configuration (source: --approve-high flag)',
      sha256: 'a'.repeat(64),
      summary: 'rollback',
    }
    withRoutes({ '/api/v1/brain/odys/approvals': { body: live({ pending: [], decided: [decided], no_requests_yet: false, decisions_enabled: false }) } })
    wrap(<Approvals scope="brain" />)
    const panel = await screen.findByTestId('odys-approvals')
    await waitFor(() => expect(panel.querySelector('[data-verdict="APPROVED"]')).not.toBeNull())
    expect(panel.querySelector('[data-verdict="APPROVED"] [data-source]')?.textContent).toContain('--approve-high flag')
  })

  it('says no requests yet on a fresh host', async () => {
    withRoutes({ '/api/v1/brain/odys/approvals': { body: live({ pending: [], decided: [], no_requests_yet: true, decisions_enabled: false }) } })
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

const episodeCard = {
  file: 'run/ep-00000000000000000001/SCORECARD.json',
  file_sha256: '1'.repeat(64),
  content_sha256: '2'.repeat(64),
  data_state: 'REPLAY',
  episode_id: 'ep-00000000000000000001',
  scenario: 'F01',
  verdict: 'PASS',
  reasons: [],
  evaluation_mode: 'sequence',
  blinding: 'BLIND',
  sealed_before_truth: true,
  decisions: 3,
  record: {
    detection: { verdict: 'DETECTED_IN_WINDOW' },
    diagnosis: { final: 'CORRECT' },
    remediation: { episode_recovery: 'RECOVERED' },
    leakage: { status: 'CLEAN' },
  },
}
const campaignCard = {
  file: 'run/CAMPAIGN-SCORECARD.json',
  file_sha256: '3'.repeat(64),
  content_sha256: '4'.repeat(64),
  data_state: 'REPLAY',
  episodes: 2,
  evaluable: 2,
  verdicts: { PASS: 1, FAIL: 1 },
  pass_rate: 0.5,
  unreadable_scorecards: [],
  record: { per_scenario: { F01: { episodes: 1, verdicts: { PASS: 1 } }, F02: { episodes: 1, verdicts: { FAIL: 1 } } } },
}
const failCard = { ...episodeCard, episode_id: 'ep-00000000000000000002', file_sha256: '6'.repeat(64), verdict: 'FAIL', reasons: ['WRONG_ROOT_CAUSE'] }
const scorecards = (state: string, extra: Record<string, unknown> = {}) => ({
  api_version: 'odys.api.v1',
  state,
  source: { kind: 'COMMITTED_RECORD', schema: 'odys.scorecards.v1', sha256: '5'.repeat(64) },
  data: { episodes: [episodeCard, failCard], campaigns: [campaignCard], refusals: [], set_sha256: '7'.repeat(64) },
  ...extra,
})

describe('scorecards', () => {
  it('render the episode and campaign scorecards the evaluator server serves', async () => {
    withRoutes({ '/api/v1/evaluator/odys/scorecards': { body: scorecards('REPLAY') } })
    wrap(<Scorecards enabled episode="ep-00000000000000000002" />)
    const eps = await screen.findByTestId('scorecard-episodes')
    await waitFor(() => expect(eps.querySelectorAll('tr[data-episode]').length).toBe(2))
    expect(eps.getAttribute('data-panel-state')).toBe('REPLAY')
    const pass = eps.querySelector('tr[data-episode="ep-00000000000000000001"]')
    expect(pass?.getAttribute('data-verdict')).toBe('PASS')
    expect(pass?.textContent).toContain('DETECTED_IN_WINDOW')
    expect(pass?.textContent).toContain('RECOVERED')
    const fail = eps.querySelector('tr[data-episode="ep-00000000000000000002"]')
    expect(fail?.getAttribute('aria-current')).toBe('true')
    expect(fail?.textContent).toContain('WRONG_ROOT_CAUSE')
    const camp = screen.getByTestId('scorecard-campaigns')
    expect(camp.querySelector('[data-campaign-file="run/CAMPAIGN-SCORECARD.json"]')).not.toBeNull()
    expect(screen.getByTestId('campaign-pass-rate').textContent).toBe('50%')
    expect(camp.querySelector('tr[data-scenario="F02"]')?.textContent).toContain('FAIL 1')
    // the recorded code is shown by its plain name; the code stays the alias (title) and the row's data attribute
    const f02 = camp.querySelector('tr[data-scenario="F02"] td')
    expect(f02?.textContent).toBe('service-latency')
    expect(f02?.getAttribute('title')).toBe('code F02')
    expect(pass?.textContent).toContain('pod-crash')
    expect(document.body.textContent).not.toContain('does not serve')
  })

  it('label a live set LIVE_NOT_VERIFIED, and show nothing when not configured', async () => {
    withRoutes({ '/api/v1/evaluator/odys/scorecards': { body: scorecards('LIVE_NOT_VERIFIED', { reason_code: 'LIVE_AS_STATED_BY_THE_RECORDS' }) } })
    const r = wrap(<Scorecards enabled episode={null} />)
    const eps = await screen.findByTestId('scorecard-episodes')
    await waitFor(() => expect(eps.getAttribute('data-panel-state')).toBe('LIVE_OBSERVED'))
    expect(eps.querySelectorAll('tr[data-episode]').length).toBe(2)
    r.unmount()
    withRoutes({
      '/api/v1/evaluator/odys/scorecards': { body: { api_version: 'odys.api.v1', state: 'UNAVAILABLE', reason_code: 'NOT_CONFIGURED', source: { kind: 'NONE' }, data: null } },
    })
    wrap(<Scorecards enabled episode={null} />)
    const off = await screen.findByTestId('scorecard-campaigns')
    await waitFor(() => expect(off.getAttribute('data-panel-state')).toBe('UNAVAILABLE'))
    expect(off.querySelector('[data-campaign-file]')).toBeNull()
  })

  it('are not requested off the evaluator server', () => {
    const f = withRoutes({})
    wrap(<Scorecards enabled={false} episode={null} />)
    expect(screen.getByText('Served only by the evaluator server to an authenticated evaluator.')).not.toBeNull()
    expect(f).not.toHaveBeenCalled()
  })

  it('read the scorecard records as recorded', () => {
    expect(scorecardDimensions(episodeCard.record)).toEqual({ detection: 'DETECTED_IN_WINDOW', diagnosis: 'CORRECT', recovery: 'RECOVERED', leakage: 'CLEAN' })
    expect(scorecardDimensions(null)).toEqual({ detection: '-', diagnosis: '-', recovery: '-', leakage: '-' })
    expect(campaignScenarios(campaignCard.record)).toEqual([
      { scenario: 'F01', episodes: 1, verdicts: [['PASS', 1]] },
      { scenario: 'F02', episodes: 1, verdicts: [['FAIL', 1]] },
    ])
    expect(campaignScenarios({ per_scenario: 'x' })).toEqual([])
  })
})
