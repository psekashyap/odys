// Evaluator panels for the exported scientific records (G2). Every value is
// shown as the producer recorded it; nothing is recomputed. Each number
// carries data-src="<route>#<json-pointer>" for the provenance test.
import { useMemo, useState } from 'react'
import type { Envelope, Schemas } from '../api/client'
import { Loading, Panel } from './DataState'
import TimeSeries from './TimeSeries'
import { shortSha } from '../lib/format'
import { scenarioAlias, scenarioName } from '../lib/scenarios'
import { setMission } from '../state/mission'

const PILL: Record<string, string> = {
  PASS: 'ok',
  FAIL: 'critical',
  MISSING: 'degraded',
  NOT_APPLICABLE: 'unknown',
  WARN: 'degraded',
  REJECT: 'critical',
  INCONCLUSIVE: 'degraded',
  ELIGIBLE: 'ok',
  INELIGIBLE: 'critical',
  TRAINABLE: 'ok',
  NOT_TRAINABLE: 'critical',
  LOCAL_RESEARCH_TRAINABLE: 'ok',
}

function Pill({ v }: { v: string }) {
  return (
    <span className={`status-pill st-${PILL[v] ?? 'unknown'}`} data-status={v}>
      {v.replaceAll('_', ' ')}
    </span>
  )
}

function dataOf<T>(env: Envelope<T> | undefined): T | undefined {
  return env && 'data' in env ? env.data : undefined
}

export function Q01Panel({ env }: { env: Envelope<Schemas['Q01Record']> | undefined }) {
  const rec = dataOf(env)
  const route = env?.route ?? ''
  const v = rec?.verdict
  return (
    <Panel title="Scientific admission" subtitle="Per-check evidence from the sealed episode, as recorded (contracts arena.d9.q01.v1–v3, q01c)" env={env} testId="q01">
      {v ? (
        <div className="q01">
          <div className="verdict-head">
            <div className="kv">
              <span>Contract</span>
              <code>{v.contract}</code>
            </div>
            <div className="kv">
              <span>Recorded outcome</span>
              <Pill v={v.outcome} />
            </div>
            <div className="kv">
              <span>Tolerances</span>
              <code title={v.tolerances_sha256}>{shortSha(v.tolerances_sha256)}</code>
            </div>
            <div className="kv">
              <span>Verdict</span>
              <code title={v.verdict_sha256}>{shortSha(v.verdict_sha256)}</code>
            </div>
          </div>
          {v.fallback ? <p className="note">Recorded fallback verdict: the producer did not evaluate this episode (no checks).</p> : null}
          {v.exceptions.length ? <p className="note">v3 exceptions used: {v.exceptions.join(', ')}</p> : null}
          {v.checks.length ? (
            <div className="checks-wrap">
              <table className="checks" aria-label="Scientific admission checks">
                <thead>
                  <tr>
                    <th>Check</th>
                    <th>Status</th>
                    <th>Detail</th>
                    <th>Values</th>
                  </tr>
                </thead>
                <tbody>
                  {v.checks.map((c, i) => (
                    <tr key={`${c.id}-${i}`} data-status={c.status}>
                      <td className="mono">{c.id}</td>
                      <td>
                        <Pill v={c.status} />
                      </td>
                      <td className="dim">{c.detail ?? ''}</td>
                      <td className="mono">
                        {Object.entries(c.values ?? {}).map(([k, x]) => (
                          <span key={k} className="val" data-src={`${route}#/data/verdict/checks/${i}/values/${k}`}>
                            {k}={x}{' '}
                          </span>
                        ))}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : null}
          {v.reasons.length ? (
            <ul className="reasons" aria-label="Recorded reasons">
              {v.reasons.map((r) => (
                <li key={r}>{r}</li>
              ))}
            </ul>
          ) : null}
        </div>
      ) : env ? null : (
        <Loading />
      )}
    </Panel>
  )
}

export function DQPanel({ env }: { env: Envelope<Schemas['DQRecord']> | undefined }) {
  const rec = dataOf(env)
  const route = env?.route ?? ''
  const [open, setOpen] = useState<string | null>(null)
  const groups = useMemo(() => {
    const out = new Map<string, Schemas['DQRequirement'][]>()
    for (const r of rec?.dq.requirements ?? []) out.set(r.category, [...(out.get(r.category) ?? []), r])
    return [...out.entries()].sort(([a], [b]) => a.localeCompare(b))
  }, [rec])
  const dq = rec?.dq
  return (
    <Panel title="External data-quality validation (v4)" subtitle="Requirements, trainability and telemetry integrity as recorded" env={env} testId="dq">
      {dq ? (
        <div className="dq">
          <div className="verdict-head">
            <div className="kv">
              <span>Telemetry integrity</span>
              <Pill v={dq.telemetry_integrity === 'OK' ? 'PASS' : 'FAIL'} />
            </div>
            <div className="kv">
              <span>Trainability</span>
              <Pill v={dq.trainability} />
            </div>
            <div className="kv">
              <span>Training eligibility</span>
              <Pill v={dq.training_eligibility} />
            </div>
            <div className="kv">
              <span>Requirements</span>
              <span className="mono">
                {Object.entries(dq.status_counts)
                  .sort()
                  .map(([k, n]) => (
                    <span key={k} data-src={`${route}#/data/dq/status_counts/${k}`}>
                      {k} {n}{' '}
                    </span>
                  ))}
              </span>
            </div>
          </div>
          {groups.map(([cat, reqs]) => (
            <details key={cat} className="dq-group" open={open === cat} onToggle={(e) => (e.currentTarget.open ? setOpen(cat) : null)}>
              <summary>
                <b>{cat}</b> <span className="dim">{reqs.length} requirements</span>
              </summary>
              <ul>
                {reqs.map((r) => (
                  <li key={r.id ?? ''}>
                    <span className="mono">{r.id}</span> <Pill v={r.status} /> <span className="dim">{r.reasons.join('; ')}</span>
                  </li>
                ))}
              </ul>
            </details>
          ))}
        </div>
      ) : env ? null : (
        <Loading />
      )}
    </Panel>
  )
}

export function CasePanel({ env, current }: { env: Envelope<Schemas['CaseRecord']> | undefined; current: string | null }) {
  const c = dataOf(env)
  return (
    <Panel title="Case result" subtitle="Per-slot categories from the supervisor's case-result record" env={env} testId="case-record">
      {c ? (
        <div className="case-rec">
          <div className="verdict-head">
            <div className="kv">
              <span>Case</span>
              <code>{c.case_id}</code>
            </div>
            <div className="kv">
              <span>Family</span>
              <code title={scenarioAlias(c.family)}>{scenarioName(c.family)}</code>
            </div>
            <div className="kv">
              <span>Release</span>
              <code>{c.release}</code>
            </div>
            <div className="kv">
              <span>Supervisor verdict</span>
              <code>{c.verdict}</code>
            </div>
          </div>
          <table className="checks" aria-label="Slots">
            <thead>
              <tr>
                <th>Slot</th>
                <th>Mode</th>
                <th>Category (local research)</th>
                <th>Scientific admission</th>
              </tr>
            </thead>
            <tbody>
              {c.slots.map((s) => (
                <tr key={s.slot} className={s.episode_id === current ? 'current' : ''}>
                  <td className="mono">{s.slot}</td>
                  <td className="mono">{s.episode_mode}</td>
                  <td>
                    <Pill v={s.category} />
                  </td>
                  <td>{s.q01_outcome ? <Pill v={s.q01_outcome} /> : <span className="dim">not recorded</span>}</td>
                </tr>
              ))}
            </tbody>
          </table>
          <p className="note canonical" data-testid="canonical-admission">
            Canonical admission: {c.canonical_admission}
          </p>
        </div>
      ) : env ? null : (
        <Loading />
      )}
    </Panel>
  )
}

export function MetricsPanel({ env, cursor }: { env: Envelope<Schemas['MetricsRecord']> | undefined; cursor: number }) {
  const m = dataOf(env)
  const plot = useMemo(() => {
    if (!m) return null
    const front = m.series.find((s) => s.name === 'front_door_rps')
    if (!front) return null
    return { t: front.t_s, series: [{ label: 'front_door_rps', color: 'var(--evaluator)', values: front.v.map((v) => v ?? null) }] }
  }, [m])
  return (
    <Panel title="Scientific metrics" subtitle="Prometheus stage export (DERIVED, 5 s): evaluator-only" env={env} testId="sci-metrics">
      {plot ? (
        <TimeSeries
          label="Front-door requests per second (stage export)"
          t={plot.t}
          series={plot.series}
          cursor={cursor}
          onCursor={(t) => setMission({ cursor: t, playing: false })}
          format={(v) => v.toFixed(2)}
        />
      ) : m ? (
        <p className="note">No front_door_rps series in the stage export.</p>
      ) : env ? null : (
        <Loading />
      )}
    </Panel>
  )
}

export function ExportProvenance({ p }: { p: Schemas['ExportProvenance'] }) {
  return (
    <div className="export-prov" data-testid="export-provenance">
      <div className="kv">
        <span>Kind decision</span>
        <span>
          <b>{p.bundle_kind}</b> · {p.kind_reason}
        </span>
      </div>
      {p.synthetic_signatures.length ? (
        <div className="kv">
          <span>Synthetic signatures</span>
          <span className="dim">{p.synthetic_signatures.join(' · ')}</span>
        </div>
      ) : null}
      <div className="kv">
        <span>Oracle</span>
        <span>
          {p.oracle.status}
          {p.oracle.binaries ? Object.entries(p.oracle.binaries).map(([b, s]) => ` · ${b} ${shortSha(s)}`) : null}
          {p.oracle.arena_tree ? ` · arena tree ${shortSha(p.oracle.arena_tree)}` : null}
          {p.oracle.record_sha256 ? ` · record ${shortSha(p.oracle.record_sha256)}` : null}
          {p.oracle.results_sha256 ? ` · results ${shortSha(p.oracle.results_sha256)}` : null}
        </span>
      </div>
      <div className="kv" data-testid="export-approval">
        <span>Operator approval</span>
        <span>
          <b>{p.approval.status.replaceAll('_', ' ')}</b>
          {p.approval.key_id ? ` · ${p.approval.key_purpose ?? ''} key ${p.approval.key_id}` : null}
          <span className="dim"> · {p.approval.statement}</span>
        </span>
      </div>
      <div className="kv">
        <span>Real-production parity</span>
        <span className="warn">{p.real_production_parity}</span>
      </div>
      <ul className="prov-checks">
        {[...p.checks, ...p.stage_seals, ...p.oracle.results].map((c) => (
          <li key={c.check}>
            <Pill v={c.result} /> <b>{c.check}</b> <span className="dim">{c.detail}</span>
          </li>
        ))}
      </ul>
      <details>
        <summary>{p.sources.length} verified sources</summary>
        <ul className="mono sources">
          {p.sources.map((s) => (
            <li key={s.path}>
              {shortSha(s.sha256)} {s.path}
            </li>
          ))}
        </ul>
      </details>
      <p className="dim">exporter {p.exporter} · classification {shortSha(p.classification_sha256)}</p>
    </div>
  )
}
