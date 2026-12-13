// The live decision timeline of one episode: detected -> proposed -> governance -> awaiting human -> approved ->
// executed -> verified, each stage from the records that state it (the live loop's observations, the approvals store's
// decisions, the governed live operations). Display only: nothing is inferred beyond what a record says.

export type StageKey = 'detected' | 'proposed' | 'governance' | 'awaiting' | 'approved' | 'executed' | 'verified'

export interface Stage {
  key: StageKey
  label: string
  // REACHED: a record states it; PENDING: not yet; SKIPPED: does not apply (a LOW action needs no human)
  state: 'REACHED' | 'PENDING' | 'SKIPPED' | 'FAILED'
  at: string | null
  detail: string
  seq: number | null
}

interface Obs {
  seq: number
  episode_ref?: string | null
  status?: string
  brain?: unknown
  governance?: unknown
  timing?: { finished_at?: string | null } | null
}
type Brain = { incident_id?: string | null; outcome?: string; decided_at?: string; selected_action_id?: string | null; leading_hypothesis?: string | null }
type Gov = {
  result?: string
  disposition?: string
  executed?: boolean
  tier?: string | null
  decision_hash?: string | null
  action?: { action_id?: string; kind?: string; target?: string } | null
  approval_request?: { decision_hash?: string; expires_at?: string; status?: string } | null
  refusals?: { rule?: string; detail?: string }[]
  connector?: { status?: string } | null
}
export interface Decided {
  decision_hash: string
  verdict: string
  decided_at: string
  approver_kind?: string
  channel?: string
}
export interface Op {
  seq: number
  observation: { episode_ref: string | null }
  decision: { decision_id: string; action: { kind: string; target: string } | null }
  outcome: { state: string; outcome: string | null; recovery_s: number | null }
}

const LABELS: Record<StageKey, string> = {
  detected: 'Detected',
  proposed: 'Proposed',
  governance: 'Governance',
  awaiting: 'Awaiting human',
  approved: 'Approved',
  executed: 'Executed',
  verified: 'Verified',
}

const at = (o: Obs) => o.timing?.finished_at ?? null

// The live views' own series (Brain-safe): when 5xx stopped after the execution and stayed at 0.
export interface SeriesLite {
  window_start: string
  t_s: number[]
  total_err_step: (number | null)[]
}

export function decisionTimeline(observations: Obs[], episode: string, decided: Decided[], ops: Op[], series?: SeriesLite | null): Stage[] {
  const obs = observations.filter((o) => o.episode_ref === episode && o.status === 'OK').sort((a, b) => a.seq - b.seq)
  const st = (key: StageKey, state: Stage['state'], when: string | null, detail: string, seq: number | null = null): Stage => ({
    key,
    label: LABELS[key],
    state,
    at: when,
    detail,
    seq,
  })
  const b = (o: Obs) => (o.brain ?? {}) as Brain
  const g = (o: Obs) => (o.governance ?? {}) as Gov
  const out: Stage[] = []

  // an incident id the Brain opened (a `noinc-` id is its record of no incident)
  const det = obs.find((o) => b(o).incident_id && !String(b(o).incident_id).startsWith('noinc'))
  out.push(det ? st('detected', 'REACHED', b(det).decided_at ?? null, `incident ${b(det).incident_id} opened by the Brain`, det.seq) : st('detected', 'PENDING', null, 'no incident yet'))

  const prop = obs.find((o) => b(o).outcome === 'RECOMMEND' && b(o).selected_action_id)
  out.push(prop ? st('proposed', 'REACHED', b(prop).decided_at ?? null, `${b(prop).selected_action_id}`, prop.seq) : st('proposed', 'PENDING', null, 'no action recommended yet'))
  const action = prop ? b(prop).selected_action_id : null

  const gov = action ? obs.find((o) => g(o).action?.action_id === action && g(o).result) : undefined
  if (!gov) out.push(st('governance', 'PENDING', null, action ? 'not governed yet' : '-'))
  else {
    const gg = g(gov)
    const rules = (gg.refusals ?? []).map((r) => r.rule)
    const held = rules.includes('EFFECT_OBSERVED')
    const needsHuman = rules.includes('APPROVAL_REQUIRED') || !!gg.approval_request
    const other = rules.filter((r) => r !== 'EFFECT_OBSERVED' && r !== 'APPROVAL_REQUIRED')
    const why =
      gg.result === 'ALLOWED'
        ? 'allowed'
        : other.length
          ? `refused (${other.join(', ')})`
          : [held ? 'held: waiting to confirm the effect' : '', needsHuman ? 'HIGH: needs a human' : ''].filter(Boolean).join('; ') || `refused (${gg.disposition ?? ''})`
    out.push(st('governance', 'REACHED', at(gov), `${why} · ${gg.action?.kind ?? ''} ${gg.tier ?? ''}`.trim(), gov.seq))
  }

  const tierHigh = action ? obs.some((o) => g(o).action?.action_id === action && g(o).tier === 'HIGH') : false
  const req = action ? obs.find((o) => g(o).action?.action_id === action && g(o).approval_request) : undefined
  const hash = req ? (g(req).approval_request?.decision_hash ?? g(req).decision_hash ?? null) : null
  const exec = action ? obs.find((o) => g(o).action?.action_id === action && g(o).executed) : undefined
  if (!tierHigh && action) {
    out.push(st('awaiting', 'SKIPPED', null, 'LOW: runs within the policy caps, no human needed'))
    out.push(st('approved', 'SKIPPED', null, 'LOW: no approval'))
  } else if (!req) {
    out.push(st('awaiting', 'PENDING', null, action ? 'no approval request yet' : '-'))
    out.push(st('approved', 'PENDING', null, '-'))
  } else {
    out.push(st('awaiting', 'REACHED', at(req), `request ${hash?.slice(0, 12)}… until ${g(req).approval_request?.expires_at ?? '-'}`, req.seq))
    const d = decided.find((x) => x.decision_hash === hash)
    if (!d) out.push(st('approved', 'PENDING', null, 'waiting for a person'))
    else if (d.verdict === 'APPROVED') out.push(st('approved', 'REACHED', d.decided_at, `approved by the owner (${d.approver_kind ?? 'local_user'}${d.channel ? `, via ${d.channel}` : ''})`))
    else out.push(st('approved', 'FAILED', d.decided_at, `denied (${d.approver_kind ?? 'local_user'}${d.channel ? `, via ${d.channel}` : ''})`))
  }

  out.push(
    exec
      ? st('executed', 'REACHED', at(exec), `${g(exec).action?.kind ?? ''} ${g(exec).action?.target ?? ''} · connector ${g(exec).connector?.status ?? 'answered'}`.trim(), exec.seq)
      : st('executed', 'PENDING', null, action ? 'not executed yet' : '-'),
  )

  const op = exec ? ops.find((o) => o.observation.episode_ref === episode && o.outcome.state === 'MEASURED') : undefined
  const cleared = exec && !op && series ? clearedAfter(series, at(exec)) : null
  out.push(
    !op
      ? cleared
        ? st('verified', 'REACHED', cleared.at, `5xx stopped in the live views ${cleared.after_s} s after the execution and stayed at 0 for ${cleared.held_s} s (Brain-safe observation; the evaluator scores recovery after the seal)`)
        : st('verified', 'PENDING', null, exec ? 'watching the live views for the 5xx to stop' : '-')
      : op.outcome.outcome === 'RECOVERED'
        ? st('verified', 'REACHED', null, `recovered${op.outcome.recovery_s !== null ? ` in ${op.outcome.recovery_s} s` : ''} (operational measurement, not the evaluator)`, op.seq)
        : st('verified', 'FAILED', null, `${(op.outcome.outcome ?? 'not recovered').toLowerCase().replace(/_/g, ' ')}`, op.seq),
  )
  return out
}

// clearedAfter: the end of the last sample step with 5xx, if it is at or after the execution and the views have stayed at
// zero 5xx for at least 60 s since.
export function clearedAfter(series: SeriesLite, execAt: string | null): { at: string; after_s: number; held_s: number } | null {
  if (!execAt) return null
  const t0 = Date.parse(series.window_start)
  const ex = (Date.parse(execAt) - t0) / 1000
  let last = -1
  series.total_err_step.forEach((v, i) => {
    if (v !== null && v > 0) last = i
  })
  if (last < 0) return null
  const end = series.t_s[series.t_s.length - 1] ?? 0
  const stop = series.t_s[last] ?? 0
  if (stop < ex - 60 || end - stop < 60) return null
  return { at: new Date(t0 + stop * 1000).toISOString().replace('.000Z', 'Z'), after_s: Math.max(0, Math.round(stop - ex)), held_s: Math.round(end - stop) }
}

// The hypotheses x windows matrix of the Brain's thoughts: the rows are the hypotheses ranked as the newest window left
// them (status, then posterior), the columns the newest windows that held hypotheses.
export interface ThoughtWindow {
  seq: number
  decided_at: string
  outcome: string
  hypotheses: { hypothesis_id: string; mechanism: string; suspected_component: string; status: string; prior: number; posterior: number }[]
}
const RANK: Record<string, number> = { LEADING: 0, SUPPORTED: 1, UNRESOLVED: 2, REFUTED: 3 }

export function thoughtMatrix(windows: ThoughtWindow[], maxRows = 6, maxCols = 14) {
  // consecutive windows that thought the same (outcome, every hypothesis's status and posterior to 2 places) are one
  // column, labelled with their first and last window
  const sig = (w: ThoughtWindow) => `${w.outcome}|${[...w.hypotheses].sort((a, b) => a.hypothesis_id.localeCompare(b.hypothesis_id)).map((h) => `${h.hypothesis_id}:${h.status}:${h.posterior.toFixed(2)}`).join(',')}`
  const runs: (ThoughtWindow & { to: number })[] = []
  for (const w of windows.filter((x) => x.hypotheses.length > 0)) {
    const prev = runs[runs.length - 1]
    if (prev && sig(prev) === sig(w)) prev.to = w.seq
    else runs.push({ ...w, to: w.seq })
  }
  const cols = runs.slice(-maxCols)
  const last = cols[cols.length - 1]
  const rows = [...(last?.hypotheses ?? [])]
    .sort((a, b) => (RANK[a.status] ?? 9) - (RANK[b.status] ?? 9) || b.posterior - a.posterior || a.hypothesis_id.localeCompare(b.hypothesis_id))
    .slice(0, maxRows)
    .map((h) => ({
      id: h.hypothesis_id,
      mechanism: h.mechanism,
      component: h.suspected_component,
      prior: h.prior,
      posterior: h.posterior,
      status: h.status,
      cells: cols.map((w) => {
        const x = w.hypotheses.find((y) => y.hypothesis_id === h.hypothesis_id)
        return x ? { posterior: x.posterior, status: x.status } : null
      }),
    }))
  return { cols: cols.map((w) => ({ seq: w.seq, to: w.to, outcome: w.outcome, decided_at: w.decided_at })), rows }
}
