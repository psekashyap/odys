import { describe, expect, it } from 'vitest'
import { ApiError, parseEnvelope } from './client'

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
    ['reserved LIVE state', { api_version: 'odys.api.v1', state: 'LI' + 'VE', source: src, data: {} }],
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
    // A served LIVE state must be refused: the reserved literal appears here only to prove that refusal.
    // eslint-disable-next-line no-restricted-syntax
    expect(() => parseEnvelope('/api/v1/brain/odys/live', { ...live, state: 'LIVE' })).toThrow(ApiError)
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
    // A served LIVE state must be refused: the reserved literal appears here only to prove that refusal.
    // eslint-disable-next-line no-restricted-syntax
    expect(() => parseEnvelope('/api/v1/brain/odys/live-operations', { ...ops, state: 'LIVE' })).toThrow(ApiError)
  })
})
