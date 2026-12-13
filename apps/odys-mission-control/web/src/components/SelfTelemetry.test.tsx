import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import { SELF_TELEMETRY_ROUTE } from '../api/client'
import { AIOBS_CAPABILITIES, future } from '../contracts'
import { BrainHealth, ModelTelemetry, NO_EPISODES_NOTE, NOT_LOADED_NOTE } from './SelfTelemetry'

// the record the Go fixture generator made with the real producer (a TEST FIXTURE over a synthetic run tree), as the server serves it
let data: Record<string, unknown>
beforeAll(async () => {
  const { readFileSync } = await import('node:fs')
  const raw = JSON.parse(readFileSync('../internal/odysrec/testdata/self-telemetry-test-fixture/SELF-TELEMETRY.json', 'utf8'))
  delete raw.schema
  delete raw.data_state
  data = { ...raw, file_sha256: 'f'.repeat(64) }
})

const source = { kind: 'COMMITTED_RECORD', schema: 'odys.self-telemetry.v1', sha256: 'f'.repeat(64) }
const served = (state: string, d: unknown) =>
  state === 'LIVE_NOT_VERIFIED'
    ? { api_version: 'odys.api.v1', state, reason_code: 'LIVE_AS_STATED_BY_THE_RECORDS', source, data: d }
    : { api_version: 'odys.api.v1', state, source, data: d }
const unconfigured = { api_version: 'odys.api.v1', state: 'UNAVAILABLE', reason_code: 'NOT_CONFIGURED', source: { kind: 'NONE' }, data: null }

function withRecord(body: unknown) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string) => ({ ok: true, status: 200, json: async () => (url === SELF_TELEMETRY_ROUTE ? body : { api_version: 'odys.api.v1', error: 'not_found' }) })),
  )
}

function wrap(node: ReactNode) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(<QueryClientProvider client={qc}>{node}</QueryClientProvider>)
}

afterEach(() => vi.unstubAllGlobals())

const MODEL_PANELS = ['model-health', 'inference-latency', 'inference-log', 'score-distributions', 'model-drift', 'model-comparison']
const ALL_PANELS = ['brain-health', ...MODEL_PANELS]

function both() {
  return wrap(
    <>
      <BrainHealth scope="brain" />
      <ModelTelemetry scope="brain" />
    </>,
  )
}

describe('ODYS self-telemetry panels', () => {
  it.each([
    ['SYNTHETIC', 'SYNTHETIC'],
    ['REPLAY', 'REPLAY'],
    ['LIVE_NOT_VERIFIED', 'LIVE_OBSERVED'],
  ])('labels every panel with the data state the record states (%s)', async (state, panelState) => {
    withRecord(served(state, data))
    both()
    await waitFor(() => expect(screen.getByTestId('stage-latency')).toBeTruthy())
    for (const id of ALL_PANELS) {
      const p = screen.getByTestId(id)
      expect(p.getAttribute('data-panel-state'), id).toBe(panelState)
      expect(p.querySelector(`[data-state="${state}"]`), id).toBeTruthy()
    }
    expect(screen.queryByTestId('self-telemetry-empty')).toBeNull()
  })

  it('shows the Brain health values of the record and says which stages were not recorded', async () => {
    withRecord(served('SYNTHETIC', data))
    wrap(<BrainHealth scope="brain" />)
    const stages = await screen.findByTestId('stage-latency')
    const rows = stages.querySelectorAll('tr[data-stage]')
    expect(rows).toHaveLength(11)
    const exec = stages.querySelector('tr[data-stage="execution"]') as HTMLElement
    expect(within(exec).getByText('not recorded in this run')).toBeTruthy()
    const gov = stages.querySelector('tr[data-stage="governance"]') as HTMLElement
    expect(gov.textContent).toContain('0.420 s')
    expect(screen.getByTestId('self-decisions').textContent).toContain('OBSERVE · HIGH')
    expect(screen.getByTestId('self-verdicts').textContent).toContain('REFUSED · APPROVAL_REQUIRED')
    expect(screen.getByTestId('self-approvals').textContent).toContain('Pending1')
    expect(screen.getByTestId('self-budgets').textContent).toContain('rollback')
    expect(screen.getByTestId('self-budgets').textContent).toContain('cooling down')
    expect(screen.getByTestId('self-reports').textContent).toContain('50.0%')
    expect(screen.getByTestId('self-reports').textContent).toContain('$0.0152')
    const conf = screen.getByTestId('self-conformance')
    expect(conf.getAttribute('data-conformance')).toBe('PASS')
    expect(conf.textContent).toContain('blast_radius')
  })

  it('shows each conformance status, and none when no check has run', async () => {
    for (const [status, text] of [
      ['VIOLATION', 'violates the safety specification'],
      ['UNAVAILABLE', 'could not check this run'],
      ['NONE', 'No conformance check has run'],
    ]) {
      const d = structuredClone(data) as { safety: { conformance: { status: string; violations: number } } }
      d.safety.conformance.status = status as string
      d.safety.conformance.violations = status === 'VIOLATION' ? 2 : 0
      withRecord(served('SYNTHETIC', d))
      const r = wrap(<BrainHealth scope="brain" />)
      const conf = await screen.findByTestId('self-conformance')
      expect(conf.getAttribute('data-conformance')).toBe(status)
      expect(conf.textContent).toContain(text)
      if (status === 'NONE') expect(conf.textContent).toContain('Statusnone')
      r.unmount()
      vi.unstubAllGlobals()
    }
  })

  it('fills the six model capabilities from the record', async () => {
    withRecord(served('SYNTHETIC', data))
    wrap(<ModelTelemetry scope="brain" />)
    await waitFor(() => expect(screen.getAllByTestId('inference-log-row').length).toBeGreaterThan(0))
    const health = screen.getByTestId('model-health')
    expect([...health.querySelectorAll('tr[data-stream]')].map((r) => r.getAttribute('data-stream'))).toEqual(['M1', 'M3', 'M4'])
    expect(health.textContent).toContain('M1-RULES-V2-SC-CORE-N2R')
    expect(screen.getByTestId('inference-latency').textContent).toContain('4.0 ms')
    expect(screen.getByTestId('score-distributions').textContent).toContain('no scored window')
    const drift = screen.getByTestId('model-drift')
    expect(drift.textContent).toContain('45.25 sd')
    expect(drift.textContent).toContain('not computable')
    expect(screen.getByTestId('model-comparison').querySelectorAll('tr[data-stream]')).toHaveLength(3)
  })

  it('says what is missing, with no numbers, when no record is loaded', async () => {
    withRecord(unconfigured)
    both()
    await waitFor(() => expect(screen.getAllByTestId('self-telemetry-empty')).toHaveLength(ALL_PANELS.length))
    for (const id of ALL_PANELS) {
      const p = screen.getByTestId(id)
      expect(p.getAttribute('data-panel-state'), id).toBe('UNAVAILABLE')
      expect(p.querySelector('[data-value-free="UNAVAILABLE"]'), id).toBeTruthy()
      expect(p.querySelector('table'), id).toBeNull()
      expect(within(p).getByText(NOT_LOADED_NOTE)).toBeTruthy()
    }
  })

  it('shows the empty state, with no numbers, when the record covers no episode', async () => {
    withRecord({ api_version: 'odys.api.v1', state: 'UNAVAILABLE', reason_code: 'NO_EPISODES', source: { kind: 'NONE' }, data: null })
    both()
    await waitFor(() => expect(screen.getAllByTestId('self-telemetry-empty')).toHaveLength(ALL_PANELS.length))
    for (const id of ALL_PANELS) {
      const p = screen.getByTestId(id)
      expect(p.getAttribute('data-panel-state'), id).toBe('UNAVAILABLE')
      expect(p.querySelector('table'), id).toBeNull()
      expect(within(p).getByText(NO_EPISODES_NOTE)).toBeTruthy()
      expect(within(p).queryByText(NOT_LOADED_NOTE)).toBeNull()
    }
  })

  it('gives the time to the closest approval expiry only for a LIVE record', async () => {
    for (const state of ['REPLAY', 'SYNTHETIC']) {
      withRecord(served(state, data))
      const r = wrap(<BrainHealth scope="brain" />)
      const a = await screen.findByTestId('self-approvals')
      expect(a.textContent, state).toContain('not applicable to a REPLAY or SYNTHETIC record')
      r.unmount()
      vi.unstubAllGlobals()
    }
    const d = structuredClone(data) as { governance: { approvals: { min_expires_in_s: number | null } } }
    d.governance.approvals.min_expires_in_s = 300
    withRecord(served('LIVE_NOT_VERIFIED', d))
    wrap(<BrainHealth scope="brain" />)
    const a = await screen.findByTestId('self-approvals')
    expect(a.textContent).toContain('300')
    expect(a.textContent).not.toContain('not applicable')
  })

  it('states an empty run plainly instead of showing empty tables', async () => {
    const d = structuredClone(data) as Record<string, unknown> & { brain: Record<string, unknown>; governance: Record<string, unknown> }
    d.models = []
    d.inference_log = []
    d.brain.decisions = []
    d.governance.verdicts = []
    d.governance.token_buckets = []
    d.governance.cooldowns = []
    withRecord(served('REPLAY', d))
    both()
    await screen.findByTestId('stage-latency')
    for (const id of MODEL_PANELS) {
      expect(within(screen.getByTestId(id)).getByText('No model stream wrote a score record in this run.'), id).toBeTruthy()
      expect(screen.getByTestId(id).getAttribute('data-panel-state')).toBe('REPLAY')
    }
    expect(screen.getByTestId('self-decisions').textContent).toContain('No decision was recorded.')
    expect(screen.getByTestId('self-verdicts').textContent).toContain('No governance verdict was recorded.')
    expect(screen.getByTestId('self-budgets').textContent).toContain('No token bucket or cooldown was evaluated.')
  })
})

describe('AI Observability capabilities', () => {
  it('no longer lists the six model capabilities as NOT IMPLEMENTED cards', () => {
    const ids = ['model-health', 'inference-telemetry', 'inference-logs', 'score-distributions', 'drift', 'model-comparison']
    const open = future(AIOBS_CAPABILITIES).map((c) => c.id)
    for (const id of ids) {
      expect(open).not.toContain(id)
      expect(AIOBS_CAPABILITIES.find((c) => c.id === id)?.servedBy).toMatch(/^ODYS self-telemetry · /)
    }
  })
})
