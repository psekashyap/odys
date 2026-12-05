import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiError, APPROVAL_TOKEN_HEADER, approvalToken, captureApprovalToken, decideApproval, parseEnvelope, STATE_LIVE } from './client'

const src = { kind: 'SYNTHETIC_FIXTURE' }

describe('parseEnvelope (fail-closed)', () => {
  it('accepts a data state with data and source', () => {
    const e = parseEnvelope('/r', { api_version: 'odys.api.v1', state: 'SYNTHETIC', source: src, data: { a: 1 } })
    expect(e.state).toBe('SYNTHETIC')
  })
  it('accepts SHADOW model output with data and source', () => {
    const e = parseEnvelope('/r', { api_version: 'odys.api.v1', state: 'SHADOW', source: { kind: 'SEALED_RECORD' }, data: { streams: [] } })
    expect(e.state).toBe('SHADOW')
  })
  it('refuses a SHADOW envelope without data', () => {
    expect(() => parseEnvelope('/r', { api_version: 'odys.api.v1', state: 'SHADOW', source: { kind: 'SEALED_RECORD' }, data: null })).toThrow(ApiError)
  })
  it('keeps the contract of NOT_IMPLEMENTED and the reason of UNAVAILABLE', () => {
    const ni = parseEnvelope('/r', { api_version: 'odys.api.v1', state: 'NOT_IMPLEMENTED', contract_ref: 'odys.decision.v1', source: { kind: 'NONE' }, data: null })
    expect(ni).toMatchObject({ state: 'NOT_IMPLEMENTED', contract: 'odys.decision.v1' })
    const un = parseEnvelope('/r', { api_version: 'odys.api.v1', state: 'UNAVAILABLE', reason_code: 'X', source: { kind: 'NONE' }, data: null })
    expect(un).toMatchObject({ state: 'UNAVAILABLE', reason: 'X' })
  })
  it.each([
    ['LIVE outside the live remediation routes', { api_version: 'odys.api.v1', state: STATE_LIVE, source: { kind: 'LIVE_JOURNAL' }, data: {} }],
    ['unknown state', { api_version: 'odys.api.v1', state: 'MAYBE', source: src, data: {} }],
    ['wrong api version', { api_version: 'odys.api.v0', state: 'REPLAY', source: src, data: {} }],
    ['data state without data', { api_version: 'odys.api.v1', state: 'REPLAY', source: src, data: null }],
    ['data state without source', { api_version: 'odys.api.v1', state: 'REPLAY', data: {} }],
    ['value-free state carrying data', { api_version: 'odys.api.v1', state: 'NOT_IMPLEMENTED', contract_ref: 'x', source: { kind: 'NONE' }, data: { score: 0.9 } }],
    ['not an object', 'REPLAY'],
  ])('refuses %s', (_name, raw) => {
    expect(() => parseEnvelope('/r', raw)).toThrow(ApiError)
  })
})

describe('the one data-bearing LIVE_NOT_VERIFIED answer (odys-live-v1)', () => {
  const src = { kind: 'COMMITTED_RECORD', schema: 'odys.live-observation.v1' }
  const live = { api_version: 'odys.api.v1', state: 'LIVE_NOT_VERIFIED', reason_code: 'LIVE_AS_STATED_BY_THE_RECORDS', source: src, data: { observations: [] } }
  it('is accepted only on the live route with its reason, and is never LIVE', () => {
    const e = parseEnvelope('/api/v1/brain/odys/live', live)
    expect(e.state).toBe('LIVE_NOT_VERIFIED')
    expect('data' in e && e.data).toEqual({ observations: [] })
  })
  it('is refused on any other route or with any other reason', () => {
    expect(() => parseEnvelope('/api/v1/brain/odys/decisions', live)).toThrow(ApiError)
    expect(() => parseEnvelope('/api/v1/brain/odys/live', { ...live, reason_code: 'NO_LEGITIMATE_LIVE_CHECK' })).toThrow(ApiError)
    // records that state they are live are never served as LIVE
    expect(() => parseEnvelope('/api/v1/brain/odys/live', { ...live, state: STATE_LIVE })).toThrow(ApiError)
  })
})

describe('the data-bearing LIVE_NOT_VERIFIED answer of governed operations (odys.live-operation.v1)', () => {
  const src = { kind: 'COMMITTED_RECORD', schema: 'odys.live-operation.v1' }
  const ops = { api_version: 'odys.api.v1', state: 'LIVE_NOT_VERIFIED', reason_code: 'LIVE_OPERATION_AS_STATED_BY_THE_RECORDS', source: src, data: { operations: [] } }
  it('is accepted only on the live-operations route with its own reason', () => {
    const e = parseEnvelope('/api/v1/brain/odys/live-operations', ops)
    expect(e.state).toBe('LIVE_NOT_VERIFIED')
    expect('data' in e && e.data).toEqual({ operations: [] })
  })
  it('is refused on any other route, with the observer reason, or as LIVE', () => {
    expect(() => parseEnvelope('/api/v1/brain/odys/live', ops)).toThrow(ApiError)
    expect(() => parseEnvelope('/api/v1/brain/odys/governance', ops)).toThrow(ApiError)
    expect(() => parseEnvelope('/api/v1/brain/odys/live-operations', { ...ops, reason_code: 'LIVE_AS_STATED_BY_THE_RECORDS' })).toThrow(ApiError)
    expect(() => parseEnvelope('/api/v1/brain/odys/live-operations', { ...ops, state: STATE_LIVE })).toThrow(ApiError)
  })
})

describe('the LIVE answers of the live remediation routes', () => {
  const journal = { kind: 'LIVE_JOURNAL', schema: 'odys.remediation-approvals.v1', sha256: 'a'.repeat(64) }
  const live = { api_version: 'odys.api.v1', state: STATE_LIVE, source: journal, data: { pending: [] } }
  it('are accepted only on the approvals and live-episode routes, from the verified journal source', () => {
    expect(parseEnvelope('/api/v1/brain/odys/approvals', live).state).toBe(STATE_LIVE)
    expect(parseEnvelope('/api/v1/brain/odys/live-episode?episode=ep1', live).state).toBe(STATE_LIVE)
  })
  it.each([
    ['another route', '/api/v1/brain/odys/decisions', live],
    ['a route that only starts like one', '/api/v1/brain/odys/approvals-x', live],
    ['another source kind', '/api/v1/brain/odys/approvals', { ...live, source: { kind: 'COMMITTED_RECORD' } }],
    ['no source', '/api/v1/brain/odys/approvals', { ...live, source: undefined }],
    ['no data', '/api/v1/brain/odys/live-episode', { ...live, data: null }],
  ])('are refused on %s', (_name, route, raw) => {
    expect(() => parseEnvelope(route, raw)).toThrow(ApiError)
  })
})

describe('the approve/deny session token', () => {
  const TOKEN = 'a1'.repeat(32)
  const hash = 'b'.repeat(64)
  afterEach(() => {
    vi.unstubAllGlobals()
    window.sessionStorage.clear()
    window.history.replaceState(null, '', '/')
  })

  it('is taken from the URL the ui command printed into this tab, and removed from the address bar', () => {
    window.history.replaceState(null, '', `/?view=replay&token=${TOKEN}#x`)
    captureApprovalToken()
    expect(approvalToken()).toBe(TOKEN)
    expect(window.location.search).toBe('?view=replay')
    expect(window.location.hash).toBe('#x')
    expect(window.location.href).not.toContain(TOKEN)
  })

  it('drops a malformed token, from the URL too', () => {
    window.history.replaceState(null, '', '/?token=not-a-token&view=brain')
    captureApprovalToken()
    expect(approvalToken()).toBeNull()
    expect(window.location.search).toBe('?view=brain')
  })

  it('is sent on a decision POST, which never goes out without it', async () => {
    const recorded = { api_version: 'odys.api.v1', state: STATE_LIVE, source: { kind: 'LIVE_JOURNAL' }, data: { decision_hash: hash, verdict: 'DENIED' } }
    const f = vi.fn(async () => ({ ok: true, status: 200, json: async () => recorded }))
    vi.stubGlobal('fetch', f)
    await expect(decideApproval(hash, 'deny', '')).rejects.toMatchObject({ code: 'no_session_token' })
    expect(f).not.toHaveBeenCalled()
    window.sessionStorage.setItem('odys.approval-token', TOKEN)
    await expect(decideApproval('nope', 'deny', '')).rejects.toMatchObject({ code: 'bad_decision_hash' })
    expect(f).not.toHaveBeenCalled()
    expect((await decideApproval(hash, 'deny', '')).verdict).toBe('DENIED')
    const [url, init] = f.mock.calls[0] as unknown as [string, RequestInit]
    expect(url).toBe(`/api/v1/brain/odys/approvals/${hash}/deny`)
    expect(init.method).toBe('POST')
    expect((init.headers as Record<string, string>)[APPROVAL_TOKEN_HEADER]).toBe(TOKEN)
    expect(init.body).toBe('{}')
  })

  it('passes the server refusal on, and refuses an answer for another decision hash', async () => {
    window.sessionStorage.setItem('odys.approval-token', TOKEN)
    vi.stubGlobal('fetch', vi.fn(async () => ({ ok: false, status: 403, json: async () => ({ api_version: 'odys.api.v1', error: 'forbidden_origin' }) })))
    await expect(decideApproval(hash, 'approve', '')).rejects.toMatchObject({ status: 403, code: 'forbidden_origin' })
    const other = { api_version: 'odys.api.v1', state: STATE_LIVE, source: { kind: 'LIVE_JOURNAL' }, data: { decision_hash: 'c'.repeat(64) } }
    vi.stubGlobal('fetch', vi.fn(async () => ({ ok: true, status: 200, json: async () => other })))
    await expect(decideApproval(hash, 'approve', '')).rejects.toMatchObject({ code: 'decision_not_recorded' })
  })
})

describe('the scorecards route', () => {
  it('accepts a live scorecard set only as LIVE_NOT_VERIFIED with its reason', () => {
    const set = { episodes: [], campaigns: [], refusals: [], set_sha256: 'e'.repeat(64) }
    const route = '/api/v1/evaluator/odys/scorecards'
    const e = parseEnvelope(route, { api_version: 'odys.api.v1', state: 'LIVE_NOT_VERIFIED', reason_code: 'LIVE_AS_STATED_BY_THE_RECORDS', source: src, data: set })
    expect(e.state).toBe('LIVE_NOT_VERIFIED')
    expect(() => parseEnvelope(route, { api_version: 'odys.api.v1', state: STATE_LIVE, source: { kind: 'LIVE_JOURNAL' }, data: set })).toThrow(ApiError)
  })
})

