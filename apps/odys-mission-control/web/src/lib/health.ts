// Display status of a service at the cursor. These are presentation
// thresholds over Brain-plane derived values, stated in the UI legend; they
// are not detections and not scientific verdicts.
import type { Schemas } from '../api/client'

export type Status = 'ok' | 'degraded' | 'critical' | 'unknown'

export const THRESHOLDS = { errorCritical: 0.05, errorDegraded: 0.01, latencyFactor: 3 } as const

export const STATUS_LABEL: Record<Status, string> = { ok: 'Nominal', degraded: 'Degraded', critical: 'Critical', unknown: 'No data' }

export function stepIndex(health: Schemas['Health'] | undefined, t: number): number {
  if (!health || health.t_s.length === 0) return -1
  const i = Math.floor(t / health.step_s + 1e-9)
  return Math.min(Math.max(i, 0), health.t_s.length - 1)
}

export function baselineP95(s: Schemas['ServiceHealth'], uptoIndex = 8): number | null {
  const vals = s.p95_ms.slice(0, uptoIndex).filter((v): v is number => v !== null).sort((a, b) => a - b)
  if (vals.length === 0) return null
  return vals[Math.floor(vals.length / 2)] ?? null
}

export function statusAt(s: Schemas['ServiceHealth'] | undefined, i: number): Status {
  if (!s || i < 0) return 'unknown'
  const err = s.error_ratio[i]
  const p95 = s.p95_ms[i]
  if ((err === null || err === undefined) && (p95 === null || p95 === undefined)) return 'unknown'
  if (err !== null && err !== undefined && err >= THRESHOLDS.errorCritical) return 'critical'
  const base = baselineP95(s)
  if (err !== null && err !== undefined && err >= THRESHOLDS.errorDegraded) return 'degraded'
  if (p95 !== null && p95 !== undefined && base !== null && p95 >= THRESHOLDS.latencyFactor * base) return 'degraded'
  return 'ok'
}

export function healthMap(h: Schemas['Health'] | undefined): Map<string, Schemas['ServiceHealth']> {
  const m = new Map<string, Schemas['ServiceHealth']>()
  h?.services.forEach((s) => m.set(s.service, s))
  return m
}

// statusTable is every service's status at every step, computed once per
// health payload (statusAt re-derives the baseline on each call).
export function statusTable(h: Schemas['Health'] | undefined): Map<string, Status[]> {
  const m = new Map<string, Status[]>()
  for (const s of h?.services ?? []) m.set(s.service, h!.t_s.map((_, i) => statusAt(s, i)))
  return m
}
