// Display wording of the live episode view. Records are never changed: these helpers only choose how a sealed
// record's own words are shown on screen.

// The Brain's sealed summary ends "Mode SHADOW: the Brain records a decision and executes nothing." (the Brain itself
// never executes). Where governance let the connector execute the decision's action, that sentence reads as if nothing
// happened, so the live view states the division of roles instead.
const SHADOW_TAIL = /\s*Mode \w+: the Brain records a decision and executes nothing\.\s*$/
export const ROLES_SENTENCE = 'The Brain recommends; governance decides; the connector executes.'

export function brainSummary(summary: string, executionFollows: boolean): string {
  if (!executionFollows || !SHADOW_TAIL.test(summary)) return summary
  return `${summary.replace(SHADOW_TAIL, '')} ${ROLES_SENTENCE}`
}

type Gov = { result?: string; refusals?: { rule?: string; detail?: string }[]; action?: { kind?: string; target?: string } | null }

// A governance refusal whose only rule is EFFECT_OBSERVED is the effect-confirmation wait (governance holds an action
// until the incident's effect has been observed for min_effect_observed_s), not a real refusal. Returns that wait.
export function heldWaitS(g: Gov | null | undefined): number | null {
  const rs = g?.refusals ?? []
  if (g?.result !== 'REFUSED' || rs.length === 0 || !rs.every((r) => r.rule === 'EFFECT_OBSERVED')) return null
  const m = /min_effect_observed_s (\d+(?:\.\d+)?)/.exec(rs[0]?.detail ?? '')
  return m ? Number(m[1]) : 90
}

export const heldText = (s: number) => `Held: waiting ${s} s to confirm the effect`

// Consecutive held rows for the same action collapse into one (the first row kept, with the count and seq range).
export function collapseHeld<T extends { seq: number; governance?: unknown }>(rows: T[]): (T & { held?: { n: number; from: number; to: number } })[] {
  const out: (T & { held?: { n: number; from: number; to: number } })[] = []
  let prevKey: string | null = null
  for (const r of rows) {
    const g = (r.governance ?? null) as Gov | null
    const w = heldWaitS(g)
    const key = w === null ? null : `${w}|${g?.action?.kind ?? ''}|${g?.action?.target ?? ''}`
    const last = out[out.length - 1]
    if (key !== null && key === prevKey && last?.held) {
      last.held = { n: last.held.n + 1, from: Math.min(last.held.from, r.seq), to: Math.max(last.held.to, r.seq) }
    } else {
      out.push(key !== null ? { ...r, held: { n: 1, from: r.seq, to: r.seq } } : { ...r })
    }
    prevKey = key
  }
  return out
}

// A plain reason for a real governance refusal (the rule's own detail, first clause).
export function plainRefusal(r: { rule?: string; detail?: string }): string {
  const d = (r.detail ?? '').replace(/: the connector .*$/, '').trim()
  return d || (r.rule ?? '').replace(/_/g, ' ').toLowerCase()
}

// While a HIGH action waits for a person, governance records the window as REFUSED with rule APPROVAL_REQUIRED (and the
// open request). That is a wait for a human, not a refusal: the live view says so.
export const HIGH_ROLES_SENTENCE = 'The Brain recommends; HIGH actions wait for a human; the connector executes.'

type GovApproval = Gov & { approval_request?: { status?: string; expires_at?: string; decision_hash?: string } | null }

export function awaitingApproval(g: GovApproval | null | undefined): { expires_at: string | null } | null {
  const rs = g?.refusals ?? []
  const pending = g?.approval_request?.status === 'PENDING_APPROVAL'
  const onlyApproval = rs.length > 0 && rs.every((r) => r.rule === 'APPROVAL_REQUIRED')
  if (g?.result !== 'REFUSED' || !(pending || onlyApproval)) return null
  return { expires_at: g?.approval_request?.expires_at ?? null }
}

// The Brain's summary where a HIGH request of its action is open: the HIGH division of roles.
export function brainSummaryAwaiting(summary: string): string {
  if (!SHADOW_TAIL.test(summary)) return summary
  return `${summary.replace(SHADOW_TAIL, '')} ${HIGH_ROLES_SENTENCE}`
}
