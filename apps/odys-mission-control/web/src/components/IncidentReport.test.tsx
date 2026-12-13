import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { Schemas } from '../api/client'
import { IncidentReportView, OdysIncidentReport } from './IncidentReport'
import source from './IncidentReport.tsx?raw'

type Report = Schemas['ODYSIncidentReport']

const TEMPLATE = `## Summary

Incident inc-1 of episode ep-1: decision 0 (DETECTION) reached INSUFFICIENT_EVIDENCE, with confidence 0.45 (WEAK) [ev:ev-1].

## Evidence

- METRIC: svc-001 5xx ratio rose from 0.0 to 0.22 [ev:ev-1].
- Claim: errors began when the new ReplicaSet started [ev:ev-1, ev:ev-2].
- GOVERNANCE_VERDICT: governance verdict ALLOWED [ev:governance:verdict].
`

const report = (over: Partial<Report> = {}): Report => ({
  schema: 'odys.incident-report.v1',
  episode_ref: 'ep-1',
  decision_id: 'dec-1',
  decision_index: 0,
  decision_sha256: 'a'.repeat(64),
  sequence_sha256: 'b'.repeat(64),
  explanation_bundle_sha256: null,
  bundle_sha256: 'c'.repeat(64),
  data_state: 'SYNTHETIC',
  inputs: [{ file: 'run/ep-1/brain/d000/decision.json', schema: 'odys.decision.v2', sha256: 'd'.repeat(64) }],
  notes: [],
  shown: 'template',
  badge: 'Template report',
  markdown: TEMPLATE,
  template_markdown: TEMPLATE,
  citations: [
    { id: 'ev-1', kind: 'METRIC', summary: 'svc-001 5xx ratio rose from 0.0 to 0.22' },
    { id: 'ev-2', kind: 'K8S_STATUS', summary: 'Deployment svc-001 scaled a new ReplicaSet' },
    { id: 'governance:verdict', kind: 'GOVERNANCE_VERDICT', summary: 'governance verdict ALLOWED' },
  ],
  llm: {
    provider: 'anthropic',
    model: 'claude-sonnet-5-5',
    status: 'NO_KEY',
    reason: 'ANTHROPIC_API_KEY is not set (nor in ~/.odys/llm.env)',
    prompt_sha256: null,
    response_sha256: null,
    input_tokens: null,
    output_tokens: null,
    latency_ms: null,
    cost_estimate_usd: null,
    cost_note: 'estimate only, not a bill',
    cache_hit: false,
    stop_reason: null,
    prompt_version: 'odys-incident-report-4',
  },
  grounding: { passed: null, problems: [], failures: [] },
  generated_at: '2026-12-06T00:00:00Z',
  content_sha256: 'e'.repeat(64),
  ...over,
})

const ROUTE = '/api/v1/brain/odys/incident-reports/dec-1'

afterEach(() => vi.unstubAllGlobals())

describe('IncidentReportView', () => {
  it('shows the template report with its badge, its sections and citations that link to the cited evidence', () => {
    const { container } = render(<IncidentReportView report={report()} route={ROUTE} />)
    expect(screen.getByTestId('incident-report-badge').textContent).toBe('Template report')
    const headings = [...container.querySelectorAll('[data-testid="incident-report-text"] h5')].map((h) => h.textContent)
    expect(headings).toEqual(['Summary', 'Evidence'])
    const links = [...container.querySelectorAll('[data-testid="incident-report-text"] a')]
    expect(links.map((a) => a.getAttribute('href'))).toEqual([
      '#report-evidence-ev-1',
      '#report-evidence-ev-1',
      '#report-evidence-ev-1',
      '#report-evidence-ev-2',
      '#report-evidence-governance:verdict',
    ])
    for (const a of links) {
      expect(container.querySelector(`[id="${a.getAttribute('href')!.slice(1)}"]`)).not.toBeNull()
    }
    expect(screen.getByTestId('incident-report-evidence').textContent).toContain('svc-001 5xx ratio rose from 0.0 to 0.22')
    expect(screen.getByTestId('incident-report-record').textContent).toContain('NO_KEY')
  })

  it('names the provider and model of a grounded LLM text and records what it cost, as an estimate', () => {
    const md = TEMPLATE.replace('reached INSUFFICIENT_EVIDENCE', 'ended INSUFFICIENT_EVIDENCE')
    render(
      <IncidentReportView
        report={report({
          shown: 'llm',
          badge: 'Written by anthropic claude-sonnet-5-5 from ODYS evidence',
          markdown: md,
          llm: { ...report().llm, status: 'ACCEPTED', reason: null, prompt_sha256: 'f'.repeat(64), response_sha256: '1'.repeat(64),
            input_tokens: 6120, output_tokens: 980, latency_ms: 2140, cost_estimate_usd: 0.02204 },
          grounding: { passed: true, problems: [], failures: [] },
        })}
        route={ROUTE}
      />,
    )
    expect(screen.getByTestId('incident-report-badge').textContent).toBe('Written by anthropic claude-sonnet-5-5 from ODYS evidence')
    expect(screen.getByTestId('incident-report-text').textContent).toContain('ended INSUFFICIENT_EVIDENCE')
    const rec = screen.getByTestId('incident-report-record').textContent ?? ''
    for (const s of ['ACCEPTED', '6120 in', '980 out', '2140 ms', '$0.0220 (estimate)', 'grounding passed']) {
      expect(rec).toContain(s)
    }
    expect(screen.getByTestId('incident-report-template').textContent).toContain('reached INSUFFICIENT_EVIDENCE')
  })

  it('says why an LLM text was not shown', () => {
    render(
      <IncidentReportView
        report={report({
          llm: {
            ...report().llm,
            status: 'REJECTED',
            reason: '1 failure(s) of the strict grounding check: the whole text is rejected and the template is shown',
          },
          grounding: {
            passed: false,
            problems: ["Impact, sentence 2: a number, unit, spelled-out number or hedge that its cited evidence does not write ('0.93')"],
            failures: [{ section: 'Impact', sentence: 2, rule: 'number', token: '0.93' }],
          },
        })}
        route={ROUTE}
      />,
    )
    expect(screen.getByTestId('incident-report-badge').textContent).toBe('Template report')
    expect(screen.getByTestId('incident-report-record').textContent).toContain("Impact, sentence 2: a number")
    expect(screen.getByTestId('incident-report-record').textContent).toContain('the whole text is rejected and the template is shown')
  })

  it('renders untrusted text as text: no HTML, no outside link, no citation that is not evidence', () => {
    const hostile = `## Summary

<img src=x onerror="alert(1)"> <script>alert(2)</script> **bold** [click](https://evil.example/x) javascript:alert(3) [ev:ev-1] [ev:ev-404] [ev:a"b]
`
    const { container } = render(<IncidentReportView report={report({ markdown: hostile, template_markdown: hostile })} route={ROUTE} />)
    const text = screen.getByTestId('incident-report-text')
    expect(text.querySelector('img, script, iframe, object, embed, style')).toBeNull()
    expect(text.textContent).toContain('<img src=x onerror="alert(1)">')
    expect(text.textContent).toContain('[click](https://evil.example/x)')
    const hrefs = [...container.querySelectorAll('a')].map((a) => a.getAttribute('href'))
    expect(hrefs).toEqual(['#report-evidence-ev-1'])
    expect(text.textContent).toContain('[ev:ev-404]')
  })

  it('links every id of a citation the grounding check accepts, with or without a space after the comma', () => {
    const text = `## Evidence

- One [ev:ev-1,ev:ev-2] two [ev:ev-2 , ev:governance:verdict] three [ev:ev-1,  ev:ev-404].
`
    const { container } = render(<IncidentReportView report={report({ markdown: text, template_markdown: text })} route={ROUTE} />)
    const hrefs = [...container.querySelectorAll('[data-testid="incident-report-text"] a')].map((a) => a.getAttribute('href'))
    expect(hrefs).toEqual([
      '#report-evidence-ev-1',
      '#report-evidence-ev-2',
      '#report-evidence-ev-2',
      '#report-evidence-governance:verdict',
    ])
    expect(screen.getByTestId('incident-report-text').textContent).toContain('[ev:ev-1,  ev:ev-404]')
  })

  it('never sets HTML', () => {
    expect(source).not.toMatch(/dangerouslySetInnerHTML|innerHTML|outerHTML|insertAdjacentHTML|document\.write/)
  })
})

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

const unavailable = (reason: string) => ({ api_version: 'odys.api.v1', state: 'UNAVAILABLE', reason_code: reason, source: { kind: 'NONE' }, data: null })

describe('OdysIncidentReport', () => {
  it('shows the served report in its data state', async () => {
    withRoutes({ [ROUTE]: { api_version: 'odys.api.v1', state: 'SYNTHETIC', source: { kind: 'SYNTHETIC_FIXTURE', schema: 'odys.incident-report.v1', sha256: 'e'.repeat(64) }, data: report() } })
    wrap(<OdysIncidentReport scope="s" id="dec-1" />)
    await waitFor(() => expect(screen.getByTestId('incident-report-badge').textContent).toBe('Template report'))
    expect(screen.getByTestId('odys-incident-report').querySelector('[data-state="SYNTHETIC"]')).not.toBeNull()
  })

  it('says why there is no report', async () => {
    const cases: [string, string][] = [
      ['NOT_CONFIGURED', 'No incident reports are loaded'],
      ['NO_INCIDENT_REPORT', 'No incident report was written for this decision'],
      ['REPORT_NOT_BOUND_TO_DECISION', 'was not written from this decision'],
    ]
    for (const [reason, text] of cases) {
      withRoutes({ [ROUTE]: unavailable(reason) })
      const { unmount } = wrap(<OdysIncidentReport scope={reason} id="dec-1" />)
      await waitFor(() => expect(screen.getByTestId('incident-report-absent').textContent).toContain(text))
      unmount()
    }
  })
})
