import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { Schemas } from '../api/client'
import { setMission } from '../state/mission'
import { pointAt, REASON_TEXT, WindowAtCursor } from './ModelOps'
import { OdysStreams } from './Odys'

type Subject = Schemas['ODYSStreamSubject']

const T0 = '2026-01-01T00:00:00Z'
const at = (s: number) => new Date(Date.parse(T0) + s * 1000).toISOString().replace('.000Z', 'Z')

const point = (end: number, over: Partial<Subject['points'][number]> = {}): Subject['points'][number] => ({
  window_to: at(end),
  status: 'SCORED',
  reason: '',
  detail: '',
  score: 0.5,
  verdict: 'NOT_ANOMALOUS',
  top_signals: [],
  contribution_method: '',
  ...over,
})

const subject = (stream: string, points: Subject['points'], over: Partial<Subject> = {}): Subject => {
  const last = points[points.length - 1] ?? point(0)
  return {
    stream_id: stream,
    subject_kind: 'SERVICE',
    subject_id: 'svc-a',
    bound: true,
    episode_ref: 'ep-x',
    brainview_sha256: 'b'.repeat(64),
    records: points.length,
    scored: points.filter((p) => p.status === 'SCORED').length,
    not_scoreable: points.filter((p) => p.status !== 'SCORED').length,
    latest_score_id: 'sc-1',
    latest_sha256: 'c'.repeat(64),
    status: last.status,
    reason: last.reason,
    detail: last.detail,
    score: last.score,
    threshold: null,
    verdict: last.verdict,
    window_from: at(0),
    window_to: last.window_to,
    observed_through: last.window_to,
    missing_fraction: 0,
    cadence_ok: true,
    source_data_state: 'REPLAY',
    top_signals: last.top_signals,
    points,
    ...over,
  }
}

const nth = <T,>(xs: T[], i: number): T => {
  const x = xs[i]
  if (x === undefined) throw new Error(`no element ${i}`)
  return x
}

afterEach(() => {
  vi.unstubAllGlobals()
  act(() => setMission({ cursor: 0 }))
})

describe('per-window model state', () => {
  const m1 = subject('M1', [
    point(15, { score: 0.9, verdict: 'ANOMALOUS', top_signals: [{ feature: 'http_p99_s', contribution: 0.61 }, { feature: 'cpu', contribution: -0.2 }], contribution_method: 'SHAP' }),
    point(30, { status: 'NOT_SCOREABLE', score: null, verdict: '', reason: 'STALE_SOURCE', detail: 'scrapes 3 steps old' }),
  ])
  const m2 = subject('M2', [point(15, { status: 'NOT_SCOREABLE', score: null, verdict: '', reason: 'MISSING_FEATURES', detail: '40% missing' })])

  it('picks the window that contains the cursor, else the latest', () => {
    const t0 = Date.parse(T0)
    expect(pointAt(m1.points, t0, 0)?.window_to).toBe(at(15))
    expect(pointAt(m1.points, t0, 20)?.window_to).toBe(at(30))
    expect(pointAt(m1.points, t0, 999)?.window_to).toBe(at(30))
    expect(pointAt([], t0, 0)).toBeNull()
  })

  it('shows score, status and the top signals of a scored window, and the reason of an abstaining one', () => {
    render(<WindowAtCursor subjects={[m1, m2]} subject="svc-a" viewStart={T0} streams={['M1', 'M2', 'M3']} />)
    const rows = screen.getAllByTestId('window-row')
    expect(rows.map((r) => r.getAttribute('data-window-status'))).toEqual(['SCORED', 'ABSTAIN', 'NO_RECORD'])
    expect(within(nth(rows, 0)).getByText('0.900 · ANOMALOUS')).toBeTruthy()
    expect(within(nth(rows, 0)).getByText('http_p99_s 0.610 · cpu -0.200')).toBeTruthy()
    expect(within(nth(rows, 1)).getByText('MISSING_FEATURES')).toBeTruthy()
    expect(within(nth(rows, 1)).getByText(REASON_TEXT.MISSING_FEATURES ?? 'missing text')).toBeTruthy()
    expect(within(nth(rows, 2)).getByText('no record')).toBeTruthy()
  })

  it('moves with the shared cursor: a later abstaining window shows no score at all', () => {
    act(() => setMission({ cursor: 20 }))
    render(<WindowAtCursor subjects={[m1]} subject="svc-a" viewStart={T0} streams={['M1']} />)
    const row = screen.getByTestId('window-row')
    expect(row.getAttribute('data-window-status')).toBe('ABSTAIN')
    expect(within(row).getByText('STALE_SOURCE')).toBeTruthy()
    expect(within(row).queryByText(/0\.9/)).toBeNull()
  })
})

describe('streams view', () => {
  it('lists the top signals of a scored subject and the reason of an abstaining one', async () => {
    const env = (state: string, data: unknown) => ({ api_version: 'odys.api.v1', state, source: { kind: 'SEALED_RECORD', schema: 'x' }, data })
    const routes: Record<string, unknown> = {
      '/api/v1/brain/odys/observability': env('SHADOW', {
        streams: [],
        features: [],
        disagreement: { status: 'NOT_COMPUTABLE', reason: 'X', windows_compared: 0, windows_disagreeing: 0 },
        subjects: [
          subject('M1', [point(15, { top_signals: [{ feature: 'http_p99_s', contribution: 0.61 }] })]),
          subject('M2', [point(15, { status: 'NOT_SCOREABLE', score: null, verdict: '', reason: 'STALE_SOURCE', detail: 'scrapes 3 steps old' })]),
        ],
      }),
    }
    vi.stubGlobal('fetch', vi.fn(async (url: string) => ({ ok: true, status: 200, json: async () => routes[url] ?? { api_version: 'odys.api.v1', error: 'not_found' } })))
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const wrap = (n: ReactNode) => render(<QueryClientProvider client={qc}>{n}</QueryClientProvider>)
    wrap(<OdysStreams scope="brain" />)
    await waitFor(() => expect(screen.getAllByTestId('stream-subject')).toHaveLength(2))
    const cells = screen.getAllByTestId('subject-signals')
    expect(nth(cells, 0).textContent).toBe('http_p99_s 0.610')
    expect(nth(cells, 1).textContent).toBe('scrapes 3 steps old')
    expect(nth(screen.getAllByTestId('stream-subject'), 1).textContent).toContain('ABSTAIN')
  })
})
