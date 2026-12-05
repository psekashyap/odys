// Model operations of the six frozen SHADOW streams: per-model status (scored,
// abstained and why, parity) and the anomaly-score timeline of one subject,
// from the served score records only (/api/v1/brain/odys/observability:
// streams, and each subject's points in window order). An abstention is
// drawn as an abstention with its reason, never as a value; nothing is
// interpolated, smoothed or derived.
import { useMemo, useState } from 'react'
import type { Envelope, Schemas } from '../api/client'
import { useODYS } from '../api/hooks'
import { Loading, Panel } from './DataState'
import { setMission, useMission } from '../state/mission'
import { shortSha, streamKind, tplus } from '../lib/format'
import { ParityLabel } from './Odys'

type Obs = Schemas['ODYSObservability']
type Subject = Schemas['ODYSStreamSubject']

const data = <T,>(e: Envelope<T> | undefined): T | undefined => (e && 'data' in e ? e.data : undefined)
const num = (v: number) => (Number.isInteger(v) ? String(v) : v.toFixed(3))

// what each abstention reason means, in words (the code is always shown too)
export const REASON_TEXT: Record<string, string> = {
  GOLDEN_VECTOR_PARITY_UNVERIFIED: 'the model artifact has not passed golden-vector parity on this platform, so the stream refuses to score',
  GOLDEN_VECTOR_PARITY_FAILED: 'golden-vector parity failed: the stream refuses to score',
  INSUFFICIENT_HISTORY: 'not enough earlier windows to score this one yet',
  ARTIFACT_HASH_MISMATCH: 'the installed model artifact does not hash to its manifest: the model is missing or altered',
  BUNDLE_TRUST_FAILED: 'the model bundle could not be verified or loaded: the model is unhealthy',
  RUNTIME_PIN_MISMATCH: 'the model runtime is not the pinned one its parity was established in',
  FEATURE_CONTRACT_MISMATCH: 'the telemetry does not carry the features this model was trained on (incompatible)',
  FEATURE_CADENCE_MISMATCH: 'the telemetry cadence is not the one the model needs (5 s scrapes): incompatible',
  MISSING_FEATURES: 'too many of the model features are missing in this window (thinned telemetry)',
  STALE_SOURCE: 'the scrapes behind this window are stale',
  LEAKAGE_CHECK_FAILED: 'the view failed the leakage check, so it is not scored',
  INFERENCE_ERROR: 'the model failed while scoring this window',
  TIMEOUT: 'the model did not answer in time',
}

export const reasonText = (r: string) => REASON_TEXT[r] ?? (/HISTORY/.test(r) ? 'not enough earlier windows to score this one yet' : '')

type Point = Subject['points'][number]

/** The served point whose window contains time t (seconds from t0): the first window ending at or after t; else the latest. */
export function pointAt(points: Point[], t0: number, t: number): Point | null {
  if (!points.length) return null
  for (const p of points) if ((Date.parse(p.window_to) - t0) / 1000 >= t) return p
  return points[points.length - 1] ?? null
}

/** Abstentions of a stream by reason, counted over the served points. */
export function abstentionsByReason(subjects: Subject[], stream: string): [string, number][] {
  const m = new Map<string, number>()
  for (const s of subjects)
    if (s.stream_id === stream) for (const p of s.points ?? []) if (p.status !== 'SCORED') m.set(p.reason || 'NOT_STATED', (m.get(p.reason || 'NOT_STATED') ?? 0) + 1)
  return [...m.entries()].sort((a, b) => b[1] - a[1])
}

export function ModelStatus({ scope, viewSha, viewStart }: { scope: string; viewSha: string | null; viewStart: string | null }) {
  const q = useODYS<Obs>(scope, '/api/v1/brain/odys/observability')
  const o = data(q.data)
  const route = q.data?.route ?? ''
  // the score records of the projection on screen: bound to its sealed view
  const subjects = useMemo(() => (o?.subjects ?? []).filter((s) => viewSha !== null && s.brainview_sha256 === viewSha), [o, viewSha])
  const services = useMemo(() => [...new Set(subjects.filter((s) => s.subject_kind !== 'UNBOUND').map((s) => s.subject_id))].sort(), [subjects])
  const [picked, setPicked] = useState<string | null>(null)
  const subject = picked && services.includes(picked) ? picked : (services[0] ?? null)
  const anyBound = (o?.subjects ?? []).length > 0
  return (
    <Panel
      title="Per-model status"
      subtitle="Each frozen SHADOW stream over this projection's sealed view: how many windows it scored, how many it abstained on and why. No stream drives an action."
      env={q.data}
      testId="model-status"
    >
      {!o ? (
        <Loading />
      ) : subjects.length === 0 ? (
        <p className="note" data-testid="model-status-none">
          {anyBound
            ? `No verified score record is bound to this projection's sealed view (${shortSha(viewSha)}). The score records of this bundle are bound to another projection of the episode: use the cadence switch.`
            : 'No verified score record is loaded.'}
        </p>
      ) : (
        <>
          <div className="model-grid">
            {o.streams.map((st) => {
              const mine = subjects.filter((s) => s.stream_id === st.stream_id)
              const records = mine.reduce((n, s) => n + s.records, 0)
              const scored = mine.reduce((n, s) => n + s.scored, 0)
              const abst = abstentionsByReason(subjects, st.stream_id)
              const abstained = records - scored
              const allAbstain = records > 0 && scored === 0
              const status = records === 0 ? 'NO RECORD' : allAbstain ? 'ABSTAIN' : abstained > 0 ? 'SCORING · PARTIAL' : 'SCORING'
              return (
                <div key={st.stream_id} className={`model-card ${allAbstain ? 'abstain' : records === 0 ? 'none' : 'scoring'}`} data-stream={st.stream_id} data-testid="model-card">
                  <div className="model-card-head">
                    <span>
                      <b>{st.stream_id}</b>
                      {streamKind(st.stream_id) ? <span className="dim stream-kind"> {streamKind(st.stream_id)}</span> : null}
                    </span>
                    <span className={`model-status ${allAbstain ? 'abstain' : ''}`} data-model-status={status}>
                      {status}
                    </span>
                  </div>
                  {allAbstain ? (
                    <div className="model-reason" title={st.detail}>
                      <code>{abst[0]?.[0] ?? (st.reason || 'NOT_STATED')}</code>
                      <div className="dim">{reasonText(abst[0]?.[0] ?? st.reason)}</div>
                    </div>
                  ) : null}
                  <div className="model-counts">
                    <span>
                      scored <b>{scored}</b> of {records}
                    </span>
                    <span>
                      abstained <b>{abstained}</b>
                    </span>
                  </div>
                  {abst.length && !allAbstain ? (
                    <ul className="model-abst">
                      {abst.map(([r, n]) => (
                        <li key={r} title={reasonText(r)}>
                          <code>{r}</code> <b>{n}</b>
                          {/HISTORY/.test(r) ? <span className="dim"> (insufficient history)</span> : null}
                        </li>
                      ))}
                    </ul>
                  ) : null}
                  <div className="dim model-foot">
                    parity <ParityLabel parity={st.parity} detail={st.detail} /> · {mine.length} subject{mine.length === 1 ? '' : 's'}
                    {st.artifact_hash_verified === false ? ' · artifact hash NOT verified' : ''}
                  </div>
                </div>
              )
            })}
          </div>
          <p className="note dim">
            Counts are over every served score record bound to this projection&apos;s view ({route ? <span data-src={`${route}#/data/subjects`}>subjects</span> : 'subjects'}, points). ABSTAIN means the
            stream produced no score at all, with its reason; SCORING · PARTIAL means some windows were scored and the rest abstained for the reasons listed.
          </p>
          <ScoreTimeline subjects={subjects} services={services} subject={subject} onSubject={setPicked} viewStart={viewStart} streams={o.streams.map((s) => s.stream_id)} />
          <WindowAtCursor subjects={subjects} subject={subject} viewStart={viewStart} streams={o.streams.map((s) => s.stream_id)} />
        </>
      )}
    </Panel>
  )
}

/** One 15 s window of the chosen subject, at the shared cursor: per stream its status, score and verdict, and the
 * record's own top signals, or why it abstained. Values are the served records' only. */
export function WindowAtCursor({ subjects, subject, viewStart, streams }: { subjects: Subject[]; subject: string | null; viewStart: string | null; streams: string[] }) {
  const cursor = useMission((m) => m.cursor)
  const t0 = viewStart ? Date.parse(viewStart) : NaN
  if (!Number.isFinite(t0) || subject === null) return null
  return (
    <div className="window-at-cursor" data-testid="window-at-cursor">
      <h4>
        Window at the cursor <span className="dim">({subject}, {tplus(cursor)})</span>
      </h4>
      <table className="odys-table">
        <thead>
          <tr>
            <th>Stream</th>
            <th>Window end</th>
            <th>Status</th>
            <th>Score · verdict</th>
            <th>Top signals / why it abstained</th>
          </tr>
        </thead>
        <tbody>
          {streams.map((id) => {
            const s = subjects.find((x) => x.stream_id === id && x.subject_id === subject)
            const p = s ? pointAt(s.points ?? [], t0, cursor) : null
            const scored = p?.status === 'SCORED' && p.score !== null
            return (
              <tr key={id} data-stream={id} data-window-status={p ? (scored ? 'SCORED' : 'ABSTAIN') : 'NO_RECORD'} data-testid="window-row">
                <td>
                  <b>{id}</b>
                </td>
                <td className="mono">{p ? tplus((Date.parse(p.window_to) - t0) / 1000) : '—'}</td>
                <td>{p ? (scored ? 'SCORED' : 'ABSTAIN') : 'no record'}</td>
                <td className="mono">{scored ? `${num(p.score as number)} · ${p.verdict || '—'}` : '—'}</td>
                <td>
                  {!p ? (
                    <span className="dim">no score record for this subject</span>
                  ) : scored ? (
                    (p.top_signals ?? []).length ? (
                      <span className="mono" title={p.contribution_method || undefined}>
                        {(p.top_signals ?? []).map((g) => `${g.feature} ${num(g.contribution)}`).join(' · ')}
                      </span>
                    ) : (
                      <span className="dim">no contributions recorded</span>
                    )
                  ) : (
                    <span title={p.detail || undefined}>
                      <code>{p.reason || 'NOT_STATED'}</code> <span className="dim">{reasonText(p.reason) || p.detail}</span>
                    </span>
                  )}
                </td>
              </tr>
            )
          })}
        </tbody>
      </table>
    </div>
  )
}

const W = 520
const H = 92
const PAD_L = 44
const PAD_R = 8
const PAD_T = 8
const PAD_B = 18

function ScoreTimeline({
  subjects,
  services,
  subject,
  onSubject,
  viewStart,
  streams,
}: {
  subjects: Subject[]
  services: string[]
  subject: string | null
  onSubject: (s: string) => void
  viewStart: string | null
  streams: string[]
}) {
  const cursor = useMission((m) => m.cursor)
  const t0 = viewStart ? Date.parse(viewStart) : NaN
  // every point of the chosen subject, on one shared time axis (seconds
  // from the view window start, as the World timeline)
  const rows = streams.map((id) => ({ id, s: subjects.find((x) => x.stream_id === id && x.subject_id === subject) ?? null }))
  const times = rows.flatMap((r) => (r.s?.points ?? []).map((p) => (Date.parse(p.window_to) - t0) / 1000)).filter(Number.isFinite)
  const xmin = 0
  const xmax = Math.max(1, ...times)
  const x = (t: number) => PAD_L + ((t - xmin) / (xmax - xmin)) * (W - PAD_L - PAD_R)
  if (!Number.isFinite(t0)) return <p className="note">The view window start is not served, so the score timeline cannot be placed on the episode clock.</p>
  return (
    <div className="score-timeline" data-testid="score-timeline">
      <div className="score-timeline-head">
        <h4>Anomaly-score timeline</h4>
        <label>
          <span>Subject</span>
          <select value={subject ?? ''} onChange={(e) => onSubject(e.target.value)} aria-label="Score timeline subject" data-testid="score-subject">
            {services.map((s) => (
              <option key={s} value={s}>
                {s}
              </option>
            ))}
          </select>
        </label>
        <span className="dim">
          one mark per served score record (window end) · dashed line: the threshold of the subject&apos;s latest record · hatched: abstained · vertical line: the shared cursor
        </span>
      </div>
      <div className="score-rows">
        {rows.map(({ id, s }) => {
          const pts = s?.points ?? []
          const vals = pts.map((p) => p.score).filter((v): v is number => v !== null)
          const th = s?.threshold ?? null
          const lo = Math.min(...vals, ...(th !== null ? [th] : []))
          const hi = Math.max(...vals, ...(th !== null ? [th] : []))
          const span = hi - lo || 1
          const y = (v: number) => PAD_T + (1 - (v - lo) / span) * (H - PAD_T - PAD_B)
          // consecutive scored points form one polyline; an abstention breaks it
          const segs: string[] = []
          let cur: string[] = []
          for (const p of pts) {
            const t = (Date.parse(p.window_to) - t0) / 1000
            if (p.score === null || !Number.isFinite(t)) {
              if (cur.length) segs.push(cur.join(' '))
              cur = []
            } else cur.push(`${x(t).toFixed(1)},${y(p.score).toFixed(1)}`)
          }
          if (cur.length) segs.push(cur.join(' '))
          const abst = pts.filter((p) => p.score === null)
          const step = pts.length > 1 ? (x(xmax) - x(xmin)) / pts.length : 4
          return (
            <div key={id} className="score-row" data-stream={id} data-testid="score-row">
              <div className="score-row-label">
                <b title={streamKind(id) || undefined}>{id}</b>
                <span className="dim">{s ? `${s.scored}/${s.records} scored` : 'no record'}</span>
              </div>
              <svg viewBox={`0 0 ${W} ${H}`} className="score-svg" role="img" aria-label={`${id} anomaly score of ${subject ?? 'no subject'} over the episode`}>
                <defs>
                  <pattern id={`hatch-${id}`} width="6" height="6" patternUnits="userSpaceOnUse" patternTransform="rotate(45)">
                    <line x1="0" y1="0" x2="0" y2="6" stroke="var(--text-4)" strokeWidth="1.2" opacity="0.5" />
                  </pattern>
                </defs>
                <line x1={PAD_L} x2={W - PAD_R} y1={H - PAD_B} y2={H - PAD_B} stroke="var(--hairline-strong)" />
                {abst.map((p) => {
                  const t = (Date.parse(p.window_to) - t0) / 1000
                  return Number.isFinite(t) ? <rect key={p.window_to} x={x(t) - step / 2} y={PAD_T} width={Math.max(1.5, step)} height={H - PAD_T - PAD_B} fill={`url(#hatch-${id})`} /> : null
                })}
                {vals.length && th !== null ? <line x1={PAD_L} x2={W - PAD_R} y1={y(th)} y2={y(th)} stroke="var(--degraded)" strokeDasharray="4 3" strokeWidth="1" /> : null}
                {segs.map((d, i) => (
                  <polyline key={i} points={d} fill="none" stroke="var(--state-shadow)" strokeWidth="1.4" />
                ))}
                {pts.map((p) =>
                  p.score !== null && p.verdict === 'ANOMALOUS' ? (
                    <circle key={p.window_to} cx={x((Date.parse(p.window_to) - t0) / 1000)} cy={y(p.score)} r="2.2" fill="var(--critical)" />
                  ) : null,
                )}
                {cursor >= xmin && cursor <= xmax ? <line x1={x(cursor)} x2={x(cursor)} y1={PAD_T} y2={H - PAD_B} stroke="var(--accent)" strokeWidth="1" /> : null}
                {vals.length ? (
                  <>
                    <text x={PAD_L - 4} y={PAD_T + 8} textAnchor="end" className="score-axis">
                      {num(hi)}
                    </text>
                    <text x={PAD_L - 4} y={H - PAD_B} textAnchor="end" className="score-axis">
                      {num(lo)}
                    </text>
                  </>
                ) : (
                  <text x={(W + PAD_L) / 2} y={H / 2} textAnchor="middle" className="score-empty">
                    {s ? `no score: abstained on every window (${abst[0]?.reason || 'reason not stated'})` : 'no score record for this subject'}
                  </text>
                )}
                <text x={PAD_L} y={H - 4} className="score-axis">
                  {tplus(xmin)}
                </text>
                <text x={W - PAD_R} y={H - 4} textAnchor="end" className="score-axis">
                  {tplus(xmax)}
                </text>
                <rect
                  x={PAD_L}
                  y={PAD_T}
                  width={W - PAD_L - PAD_R}
                  height={H - PAD_T - PAD_B}
                  fill="transparent"
                  style={{ cursor: 'pointer' }}
                  onClick={(e) => {
                    const r = (e.currentTarget as SVGRectElement).getBoundingClientRect()
                    const f = (e.clientX - r.left) / r.width
                    setMission({ cursor: Math.max(0, xmin + f * (xmax - xmin)), playing: false })
                  }}
                />
              </svg>
              <div className="score-row-legend dim">
                {th !== null ? `threshold ${num(th)} (latest record)` : 'no threshold'}
                {pts.some((p) => p.verdict === 'ANOMALOUS') ? ' · red: ANOMALOUS verdict' : ''}
              </div>
            </div>
          )
        })}
      </div>
    </div>
  )
}
