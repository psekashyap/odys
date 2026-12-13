// Formatting. Missing values render as an em dash, never as zero.
export const DASH = '—'

export function clock(t: number): string {
  const s = Math.max(0, t)
  const m = Math.floor(s / 60)
  const r = s - m * 60
  return `${String(m).padStart(2, '0')}:${r.toFixed(1).padStart(4, '0')}`
}

export const tplus = (t: number) => `T+${clock(t)}`

export function num(v: number | null | undefined, digits = 1): string {
  if (v === null || v === undefined || !Number.isFinite(v)) return DASH
  if (Math.abs(v) >= 1000) return v.toLocaleString('en-US', { maximumFractionDigits: 0 })
  return v.toFixed(digits)
}

export function pct(v: number | null | undefined, digits = 1): string {
  if (v === null || v === undefined || !Number.isFinite(v)) return DASH
  const p = v * 100
  return `${p < 0.1 && p > 0 ? '<0.1' : p.toFixed(digits)}%`
}

export function ms(v: number | null | undefined): string {
  if (v === null || v === undefined || !Number.isFinite(v)) return DASH
  if (v >= 1000) return `${(v / 1000).toFixed(2)} s`
  return `${v < 10 ? v.toFixed(1) : v.toFixed(0)} ms`
}

export const shortSha = (s: string | undefined | null) => (s ? `${s.slice(0, 8)}…${s.slice(-4)}` : DASH)

export function count(v: number | null | undefined): string {
  if (v === null || v === undefined || !Number.isFinite(v)) return DASH
  return v.toLocaleString('en-US')
}

// The model family of each frozen SHADOW scoring stream (the model
// inventory's kind), shown next to the stream id. Exact ids only; an
// unknown id gets no description.
const STREAM_KIND: Record<string, string> = {
  M1: 'rule-based detector',
  M2: 'isolation forest',
  M3: 'autoencoder',
  M4: 'gradient-boosted trees',
  'M5-D01': 'fitted-formula detector',
  'M5-D02': 'fitted-formula detector',
}

export const streamKind = (id: string | undefined | null): string => (id ? (STREAM_KIND[id] ?? '') : '')
