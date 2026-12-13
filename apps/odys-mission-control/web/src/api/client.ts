// Typed, fail-closed access to the ODYS API. Every response is checked for
// the envelope contract before a component sees it: an unknown state, a
// value-free state carrying data, or a data state without data is an error,
// never rendered.
import type { components } from './schema.gen'

export type Schemas = components['schemas']
export type DataStateName = Schemas['State']

export type Source = Schemas['Source']

// STATE_LIVE is the one LIVE literal of the application (the lint rule
// reserves it everywhere else). The server serves LIVE only from its
// verified live producer (the remediation connector's hash-chained journal
// and its approval records, read when the request arrives; source kind
// LIVE_JOURNAL), and only on LIVE_ROUTES; parseEnvelope refuses it anywhere else.
// eslint-disable-next-line no-restricted-syntax
export const STATE_LIVE = 'LIVE' as const
export const APPROVALS_ROUTE = '/api/v1/brain/odys/approvals'
export const LIVE_EPISODE_ROUTE = '/api/v1/brain/odys/live-episode'
const LIVE_ROUTES = new Set([APPROVALS_ROUTE, LIVE_EPISODE_ROUTE])
const LIVE_SOURCE = 'LIVE_JOURNAL'

export type Envelope<T> =
  | { state: 'REPLAY' | 'SYNTHETIC' | 'SHADOW'; source: Source; data: T; route: string }
  // the verified live remediation state (approvals and the connector journal), only on its routes
  | { state: typeof STATE_LIVE; source: Source; data: T; route: string }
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
// the evaluator scorecards (odys.episode-scorecard.v1, odys.campaign-scorecard.v1): a LIVE set is served LIVE_NOT_VERIFIED
export const SCORECARDS_ROUTE = '/api/v1/evaluator/odys/scorecards'
// ODYS's own telemetry (odys.self-telemetry.v1): a record that states LIVE is served LIVE_NOT_VERIFIED
export const SELF_TELEMETRY_ROUTE = '/api/v1/brain/odys/self-telemetry'
// the live episode panels (Brain-safe, LIVE_NOT_VERIFIED): the newest live view's world and the live sealed decision
export const LIVE_WORLD_ROUTE = '/api/v1/brain/odys/live/world'
export const LIVE_DECISION_ROUTE = '/api/v1/brain/odys/live/decision'
// the episode's series so far and the Brain's sealed live decisions window by window (Brain-safe, LIVE_NOT_VERIFIED)
export const LIVE_SERIES_ROUTE = '/api/v1/brain/odys/live/series'
export const LIVE_THOUGHTS_ROUTE = '/api/v1/brain/odys/live/thoughts'
const LIVE_REASON_OF: Record<string, typeof LIVE_OBSERVED | typeof LIVE_OPERATED> = {
  [LIVE_ROUTE]: LIVE_OBSERVED,
  [LIVE_OPS_ROUTE]: LIVE_OPERATED,
  [SCORECARDS_ROUTE]: LIVE_OBSERVED,
  [SELF_TELEMETRY_ROUTE]: LIVE_OBSERVED,
  [LIVE_WORLD_ROUTE]: LIVE_OBSERVED,
  [LIVE_DECISION_ROUTE]: LIVE_OBSERVED,
  [LIVE_SERIES_ROUTE]: LIVE_OBSERVED,
  [LIVE_THOUGHTS_ROUTE]: LIVE_OBSERVED,
}

const STATES = new Set(['REPLAY', 'SYNTHETIC', 'SHADOW', STATE_LIVE, 'LIVE_NOT_VERIFIED', 'UNAVAILABLE', 'NOT_IMPLEMENTED'])

/** the route without its query string */
const routePath = (route: string) => route.split('?', 1)[0] ?? route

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
  if (state === STATE_LIVE) {
    // LIVE only on the live remediation routes, only from the verified journal source, always with data
    const src = e.source as Source | undefined
    if (!LIVE_ROUTES.has(routePath(route)) || !src || typeof src !== 'object' || src.kind !== LIVE_SOURCE) throw new ApiError(0, 'live_outside_live_routes')
    if (e.data === null || e.data === undefined) throw new ApiError(0, 'data_state_without_data')
    return { state, source: src, data: e.data as T, route }
  }
  const liveReason = Object.hasOwn(LIVE_REASON_OF, routePath(route)) ? LIVE_REASON_OF[routePath(route)] : undefined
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

// Approve/deny for one Brain server session, protected like a Jupyter
// server: `./odys ui` prints the URL with the server's random per-session
// token (?token=…). The page keeps it in this tab's sessionStorage (in
// memory when storage is unavailable), removes it from the address bar and
// sends it on each decision POST; the server also checks the Origin and a
// loopback connection, and writes the decision with `./odys approve|deny`.
export const APPROVAL_TOKEN_HEADER = 'X-ODYS-Approval-Token'
const APPROVAL_TOKEN_KEY = 'odys.approval-token'
const APPROVAL_TOKEN = /^[0-9a-f]{64}$/
const DECISION_HASH = /^[0-9a-f]{64}$/
let tokenInMemory: string | null = null

/** Moves a `token` URL parameter into this tab's session (a malformed one is
 * dropped) and removes it from the address bar. */
export function captureApprovalToken(): void {
  const url = new URL(window.location.href)
  const tok = url.searchParams.get('token')
  if (tok === null) return
  url.searchParams.delete('token')
  window.history.replaceState(window.history.state, '', url.pathname + url.search + url.hash)
  if (!APPROVAL_TOKEN.test(tok)) return
  try {
    window.sessionStorage.setItem(APPROVAL_TOKEN_KEY, tok)
  } catch {
    tokenInMemory = tok // storage unavailable: the token lives in memory only
  }
}

/** The approve/deny token of this tab's session, or null. */
export function approvalToken(): string | null {
  let tok: string | null
  try {
    tok = window.sessionStorage.getItem(APPROVAL_TOKEN_KEY)
  } catch {
    tok = tokenInMemory
  }
  return tok && APPROVAL_TOKEN.test(tok) ? tok : null
}

/** Unlock decisions in this tab: keeps a pasted approve/deny session token (from `./odys ui token --approve`) in this tab's session only, as
 * the printed URL would. False when it is not a well-formed token. The server still checks it on every decision. */
export function setApprovalToken(tok: string): boolean {
  const t = tok.trim()
  if (!APPROVAL_TOKEN.test(t)) return false
  try {
    window.sessionStorage.setItem(APPROVAL_TOKEN_KEY, t)
  } catch {
    tokenInMemory = t
  }
  return true
}

/** Forgets this tab's token (the server refused it). */
export function forgetApprovalToken(): void {
  try {
    window.sessionStorage.removeItem(APPROVAL_TOKEN_KEY)
  } catch {
    /* storage unavailable */
  }
  tokenInMemory = null
}

/** Approve or deny the open approval request of one decision hash with this
 * session's token. Answers the decision as the server read it back. */
export async function decideApproval(hash: string, verdict: 'approve' | 'deny', reason: string): Promise<Schemas['ODYSApprovalDecision']> {
  const token = approvalToken()
  if (!token) throw new ApiError(0, 'no_session_token')
  if (!DECISION_HASH.test(hash)) throw new ApiError(0, 'bad_decision_hash')
  const res = await fetch(`${APPROVALS_ROUTE}/${hash}/${verdict}`, {
    method: 'POST',
    credentials: 'same-origin',
    headers: { 'Content-Type': 'application/json', Accept: 'application/json', [APPROVAL_TOKEN_HEADER]: token },
    body: JSON.stringify(reason.trim() ? { reason: reason.trim() } : {}),
  })
  let body: unknown = null
  try {
    body = await res.json()
  } catch {
    throw new ApiError(res.status, 'not_json')
  }
  if (!res.ok) {
    const code = body && typeof body === 'object' && 'error' in body ? String((body as { error: unknown }).error) : 'error'
    throw new ApiError(res.status, code)
  }
  const e = parseEnvelope<Schemas['ODYSApprovalDecision']>(APPROVALS_ROUTE, body)
  if (e.state !== STATE_LIVE || e.data.decision_hash !== hash) throw new ApiError(0, 'decision_not_recorded')
  return e.data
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
