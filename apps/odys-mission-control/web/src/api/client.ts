// Typed, fail-closed access to the ODYS API. Every response is checked for
// the envelope contract before a component sees it: an unknown state, a
// value-free state carrying data, or a data state without data is an error,
// never rendered.
import type { components } from './schema.gen'

export type Schemas = components['schemas']
export type DataStateName = Schemas['State']

export type Source = Schemas['Source']

export type Envelope<T> =
  | { state: 'REPLAY' | 'SYNTHETIC' | 'SHADOW'; source: Source; data: T; route: string }
  | { state: 'UNAVAILABLE' | 'LIVE_NOT_VERIFIED'; reason: string; route: string }
  // the data-bearing LIVE_NOT_VERIFIED answers (records that state they were made live; never LIVE): the live observer's
  // (odys-live-v1) and the governed operations' (odys.live-operation.v1), each only on its own route with its own reason
  | { state: 'LIVE_NOT_VERIFIED'; reason: typeof LIVE_OBSERVED | typeof LIVE_OPERATED; source: Source; data: T; route: string }
  | { state: 'NOT_IMPLEMENTED'; contract: string; route: string }

export class ApiError extends Error {
  readonly status: number
  readonly code: string
  constructor(status: number, code: string) {
    super(`api ${status} ${code}`)
    this.status = status
    this.code = code
  }
}

export const LIVE_OBSERVED = 'LIVE_AS_STATED_BY_THE_RECORDS'
export const LIVE_ROUTE = '/api/v1/brain/odys/live'
export const LIVE_OPERATED = 'LIVE_OPERATION_AS_STATED_BY_THE_RECORDS'
export const LIVE_OPS_ROUTE = '/api/v1/brain/odys/live-operations'
const LIVE_REASON_OF: Record<string, typeof LIVE_OBSERVED | typeof LIVE_OPERATED> = { [LIVE_ROUTE]: LIVE_OBSERVED, [LIVE_OPS_ROUTE]: LIVE_OPERATED }

const STATES = new Set(['REPLAY', 'SYNTHETIC', 'SHADOW', 'LIVE_NOT_VERIFIED', 'UNAVAILABLE', 'NOT_IMPLEMENTED'])

export function parseEnvelope<T>(route: string, raw: unknown): Envelope<T> {
  if (!raw || typeof raw !== 'object') throw new ApiError(0, 'not_an_envelope')
  const e = raw as Record<string, unknown>
  if (e.api_version !== 'odys.api.v1' || typeof e.state !== 'string' || !STATES.has(e.state)) {
    throw new ApiError(0, 'unknown_envelope')
  }
  const state = e.state as DataStateName
  if (state === 'REPLAY' || state === 'SYNTHETIC' || state === 'SHADOW') {
    if (e.data === null || e.data === undefined || !e.source || typeof e.source !== 'object') throw new ApiError(0, 'data_state_without_data')
    return { state, source: e.source as Source, data: e.data as T, route }
  }
  const liveReason = Object.hasOwn(LIVE_REASON_OF, route) ? LIVE_REASON_OF[route] : undefined
  if (state === 'LIVE_NOT_VERIFIED' && liveReason !== undefined && e.reason_code === liveReason) {
    // only these routes, each only with its own reason: records labelled LIVE_NOT_VERIFIED
    if (e.data === null || e.data === undefined || !e.source || typeof e.source !== 'object') throw new ApiError(0, 'data_state_without_data')
    return { state, reason: liveReason, source: e.source as Source, data: e.data as T, route }
  }
  if (e.data !== null) throw new ApiError(0, 'value_free_state_with_data')
  if (state === 'NOT_IMPLEMENTED') return { state, contract: String(e.contract_ref ?? ''), route }
  return { state, reason: String(e.reason_code ?? ''), route }
}

export async function getEnvelope<T>(route: string, signal?: AbortSignal): Promise<Envelope<T>> {
  const res = await fetch(route, { credentials: 'same-origin', headers: { Accept: 'application/json' }, signal })
  let body: unknown = null
  try {
    body = await res.json()
  } catch {
    throw new ApiError(res.status, 'not_json')
  }
  if (!res.ok && res.status !== 501) {
    const code = body && typeof body === 'object' && 'error' in body ? String((body as { error: unknown }).error) : 'error'
    throw new ApiError(res.status, code)
  }
  return parseEnvelope<T>(route, body)
}

export type Meta = Schemas['Meta']

export async function getMeta(): Promise<Meta> {
  const res = await fetch('/api/v1/meta', { credentials: 'same-origin' })
  if (!res.ok) throw new ApiError(res.status, 'meta')
  const m = (await res.json()) as Meta
  if (m.api_version !== 'odys.api.v1' || (m.server_kind !== 'BRAIN' && m.server_kind !== 'EVALUATOR')) throw new ApiError(0, 'meta_contract')
  return m
}

export async function createSession(token: string): Promise<void> {
  const res = await fetch('/api/v1/auth/session', {
    method: 'POST',
    credentials: 'same-origin',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ token: token.trim() }),
  })
  if (res.status !== 204) throw new ApiError(res.status, 'session_refused')
}

export async function endSession(): Promise<void> {
  await fetch('/api/v1/auth/logout', { method: 'POST', credentials: 'same-origin' })
}
