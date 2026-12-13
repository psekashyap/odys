// The explanation bundle of one sealed odys.decision.v2 (explanation.bundle),
// exactly as Mission Control serves it: the fused confidence and its parts,
// the earned authority level of every model stream (SHADOW, ADVISE,
// ACT_LOW) and the authority file the decision read, the action basis (rule
// evidence or earned model authority; never a model for a HIGH action),
// the gates (model health, telemetry health, rollout), deploy risk from
// Brain-visible rollout fields only, the top signals with model
// contributions, the expected effect and the evaluation window. Nothing
// here is computed: every value is a served value (data-src names its route
// and JSON pointer).
import type { Schemas } from '../api/client'

type Explanation = Schemas['ODYSDecisionExplanation']
type Basis = Schemas['ODYSExplanationBundle']['action_basis']

const num = (v: number) => (Number.isInteger(v) ? String(v) : v.toFixed(3))
const RESULT_CLASS: Record<string, string> = { PASS: 'ok', FAIL: 'bad', ADVISORY: 'warn', NOT_APPLICABLE: 'dim' }
const LEVEL_CLASS: Record<string, string> = { ACT_LOW: 'ok', ADVISE: '', SHADOW: 'dim' }
const basisText = (a: Basis) =>
  a.basis === 'RULE_EVIDENCE'
    ? 'rule evidence'
    : a.basis === 'MODEL_AUTHORITY'
      ? `earned model authority (${a.stream_ids.join(', ')})`
      : 'no action'

export function DecisionExplanation({ explanation, route }: { explanation: Explanation | undefined; route: string }) {
  const b = explanation?.bundle
  const src = (p: string) => `${route}#/data/explanation/bundle/${p}`
  if (!explanation?.present || !b) {
    return (
      <p className="note dim" data-testid="decision-explanation-absent">
        This decision carries no explanation bundle (recorded before decisions carried one).
      </p>
    )
  }
  const c = b.confidence
  const r = b.deploy_risk
  return (
    <div className="decision-explanation" data-testid="decision-explanation">
      <div className="odys-kv" data-testid="decision-explanation-confidence">
        <span>Confidence</span>
        <span className="mono" data-src={src('confidence/value')}>
          <b>{num(c.value)}</b> {c.basis === 'EVIDENCE_ONLY' ? 'evidence only' : 'evidence and models'}
          {' '}· evidence {num(c.evidence_part)}
          {c.model_part !== null ? ` · models ${num(c.model_part)} (weight ${num(c.model_weight)})` : ''}
        </span>
        {c.evidence_only_reason ? (
          <>
            <span>Why evidence only</span>
            <span data-src={src('confidence/evidence_only_reason')}>{c.evidence_only_reason}</span>
          </>
        ) : null}
        <span>Rule</span>
        <span className="dim">{c.rule}</span>
        <span>Models</span>
        <span data-src={src('model_health')}>
          {b.model_health.status} · {b.model_health.healthy} healthy, {b.model_health.abstaining} abstaining, {b.model_health.counted} counted
        </span>
        <span>Evidence window</span>
        <span className="mono">
          {b.evidence_window.from} → {b.evidence_window.to}
          {b.evidence_window.onset ? ` (onset ${b.evidence_window.onset})` : ''}
        </span>
      </div>

      <table className="odys-table" data-testid="decision-explanation-contributions">
        <thead>
          <tr>
            <th>Source</th>
            <th>Authority</th>
            <th>Verdict</th>
            <th>Counted · weight</th>
            <th>Reason</th>
          </tr>
        </thead>
        <tbody>
          {c.contributions.map((x, i) => (
            <tr key={`${x.source}-${i}`} data-counted={String(x.counted)} data-level={x.level ?? ''}>
              <td>{x.source}</td>
              <td className={LEVEL_CLASS[x.level ?? ''] ?? ''} data-src={src(`confidence/contributions/${i}/level`)}>
                {x.level ? `${x.level} · ${x.model_version}` : '—'}
              </td>
              <td>{x.verdict ?? '—'}</td>
              <td className="mono" data-src={src(`confidence/contributions/${i}/weight`)}>
                {x.counted ? 'counted' : 'not counted'} · {num(x.weight)}
              </td>
              <td>{x.reason}</td>
            </tr>
          ))}
        </tbody>
      </table>

      <h5>Model authority</h5>
      <div data-testid="decision-explanation-authority">
        <ul className="decision-authority">
          {b.authority.streams.map((a, i) => (
            <li key={a.stream} data-stream={a.stream} data-level={a.level}>
              <b className={LEVEL_CLASS[a.level] ?? ''} data-src={src(`authority/streams/${i}/level`)}>
                {a.stream}
              </b>{' '}
              <span className="mono">{a.model_version}</span> {a.level}
            </li>
          ))}
        </ul>
        <p className="note dim">
          Authority file <code data-src={src('authority/file_sha256')}>{b.authority.file_sha256}</code>, read once at campaign
          start; a stream version it does not name is SHADOW.
        </p>
      </div>
      <p className="note" data-testid="decision-explanation-basis" data-basis={b.action_basis.basis}>
        <b data-src={src('action_basis/basis')}>Action basis: {basisText(b.action_basis)}</b> · {b.action_basis.reason}
      </p>

      <h5>Gates</h5>
      <ul className="decision-gates" data-testid="decision-explanation-gates">
        {b.gates.map((g, i) => (
          <li key={g.gate} data-gate={g.gate} data-result={g.result}>
            <b className={RESULT_CLASS[g.result] ?? ''} data-src={src(`gates/${i}/result`)}>
              {g.gate} {g.result}
            </b>{' '}
            {g.reason}
            {g.evidence_ids.length ? <span className="dim"> [{g.evidence_ids.join(', ')}]</span> : null}
          </li>
        ))}
      </ul>

      <h5>Deploy risk</h5>
      <p className="note" data-testid="decision-explanation-deploy-risk" data-level={r.level}>
        <b data-src={src('deploy_risk/level')}>{r.level}</b> ({num(r.score)}, from {r.basis.toLowerCase()})
        {r.workload ? <> · <span className="mono">{r.workload}</span></> : null}
        {r.revision !== null ? ` · revision ${r.revision}` : ''}
        {r.image_id ? <> · image <code>{r.image_id}</code> ({r.image_change})</> : r.image_change ? ` · ${r.image_change}` : ''}
        {r.seconds_before_onset !== null ? ` · ${num(r.seconds_before_onset)} s before onset` : ''}
        <br />
        <span className="dim">{r.reason}</span>
      </p>

      {b.top_signals.length ? (
        <>
          <h5>Top signals</h5>
          <ul className="decision-signals" data-testid="decision-explanation-signals">
            {b.top_signals.map((s, i) => (
              <li key={i} data-source={s.source}>
                <span className="mono" data-src={src(`top_signals/${i}/weight`)}>
                  ×{num(s.weight)}
                </span>{' '}
                {s.label}
                {s.features.length ? (
                  <span className="dim"> · {s.features.map((f) => `${f.feature} ${num(f.contribution)}`).join(', ')}</span>
                ) : null}{' '}
                <span className="dim">[{s.evidence_ids.join(', ')}]</span>
              </li>
            ))}
          </ul>
        </>
      ) : null}

      <h5>Expected effect</h5>
      <p className="note" data-testid="decision-explanation-effect">
        {b.expected_effect.effect}
        <br />
        <span className="dim">
          Evaluated {b.evaluation_window.from} → {b.evaluation_window.to}: {b.evaluation_window.rule}
        </span>
      </p>
    </div>
  )
}
