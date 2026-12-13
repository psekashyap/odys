import { useMemo, useState } from 'react'
import type { Envelope, Schemas } from '../api/client'
import { useCaseRecord, useCatalogue, useFactoryEpisode, useProvenance, useRecord } from '../api/hooks'
import { activeWindow, faultActiveAt, useApp } from '../app/context'
import CapabilityCard from '../components/CapabilityCard'
import { Loading, Panel, StateChip, ValueFree } from '../components/DataState'
import { IconSeal } from '../components/Icons'
import { CasePanel, DQPanel, ExportProvenance, MetricsPanel, Q01Panel } from '../components/Science'
import { DecisionEvaluations, ScienceRecords } from '../components/Odys'
import { PostSealVerdicts } from '../components/PostSeal'
import { Scorecards } from '../components/Remediation'
import { SequenceEvalScope, sequenceEvalVersion } from '../components/SequenceEvalScope'
import { EVALUATION_CAPABILITIES, future } from '../contracts'
import { ServedBy } from '../components/FutureContracts'
import { count, shortSha, tplus } from '../lib/format'
import { scenarioAlias, scenarioName } from '../lib/scenarios'
import { setMission, useMission } from '../state/mission'

const STATUS_CLASS: Record<string, string> = {
  LIVE_VALIDATED: 'ok',
  BLOCKED: 'critical',
  ATTEMPTED_NOT_VALIDATED: 'degraded',
  LOCAL_RESEARCH_TRAINABLE: 'ok',
  REJECT: 'critical',
  INCONCLUSIVE: 'degraded',
  GATE_A_NOT_QUALIFIED: 'degraded',
  INTERRUPTED: 'unknown',
  GATE_A_ONLY_QUALIFICATION_SLOT: 'unknown',
}

export default function EvaluatorView() {
  const { evaluator, episode, truth, truthState } = useApp()
  if (!evaluator) {
    const gate: Envelope<never> = { state: 'UNAVAILABLE', reason: 'EVALUATOR_SERVICE_REQUIRED', route: 'role' }
    return (
      <div className="view view-evaluator gated" data-testid="view-evaluator">
        <div className="view-head">
          <div>
            <h1>Independent Evaluator</h1>
            <p className="view-sub">Privileged scientific truth is never served by the Brain service.</p>
          </div>
        </div>
        <div className="gate-card">
          <ValueFree env={gate} title="Evaluator service required" />
        </div>
      </div>
    )
  }
  return <EvaluatorStudio episode={episode} truth={truth} truthState={truthState} />
}

function EvaluatorStudio({ episode, truth, truthState }: { episode: string | null; truth: Schemas['TruthView'] | null; truthState: Schemas['State'] | null }) {
  const cursor = useMission((m) => m.cursor)
  const catalogue = useCatalogue(true)
  const provenance = useProvenance(true)
  const q01 = useRecord<Schemas['Q01Record']>(true, episode, 'q01')
  const dq = useRecord<Schemas['DQRecord']>(true, episode, 'dq')
  const metrics = useRecord<Schemas['MetricsRecord']>(true, episode, 'metrics')
  const caseRec = useCaseRecord(true, truth?.case_id)
  const factoryEnv = useFactoryEpisode(true, episode)
  const factory = factoryEnv.data && 'data' in factoryEnv.data ? factoryEnv.data.data : undefined
  const cat = catalogue.data && 'data' in catalogue.data ? catalogue.data.data : undefined
  const prov = provenance.data && 'data' in provenance.data ? provenance.data.data : undefined
  const ex = truth?.truth.experiment
  const win = activeWindow(truth)
  const active = faultActiveAt(truth, cursor)

  return (
    <div className="view view-evaluator" data-testid="view-evaluator">
      <div className="view-head">
        <div>
          <h1>Independent Evaluator</h1>
          <p className="view-sub">
            Privileged scientific truth, scientific-admission and data-quality verification, and provenance. Nothing on this page ever flows to the Brain plane.
          </p>
        </div>
        <span className="priv-badge">EVALUATOR · PRIVILEGED</span>
      </div>

      <div className="eval-top">
        {factory ? (
          <FactoryEpisodePanel f={factory} env={factoryEnv.data} cursor={cursor} />
        ) : (
          <Panel title="Episode truth" subtitle="Experiment truth of the selected episode" env={truth && truthState ? { state: truthState } : undefined} testId="episode-truth">
          {truth ? (
            <div className="truth">
              <div className="truth-row">
                <div className="kv">
                  <span>Case · slot</span>
                  <code>
                    {truth.case_id} · {truth.slot}
                  </code>
                </div>
                <div className="kv">
                  <span>Arm</span>
                  <b className={truth.arm === 'CONTROLLED_FAULT' ? 'warn' : 'ok'}>{truth.arm}</b>
                </div>
                <div className="kv">
                  <span>Window start</span>
                  <code>{truth.window_start}</code>
                </div>
              </div>
              {ex ? (
                <div className="truth-fault">
                  <div className="kv">
                    <span>Actuator</span>
                    <code>{ex.actuator_id}</code>
                  </div>
                  <div className="kv">
                    <span>Target</span>
                    <button type="button" className="link mono" onClick={() => setMission({ view: 'world', selection: { kind: 'service', id: ex.target_service } })}>
                      {ex.target_service}
                    </button>
                  </div>
                  <div className="kv">
                    <span>Schedule</span>
                    <span className="mono">
                      offset {ex.offset_s} s · ttl {ex.ttl_s} s
                    </span>
                  </div>
                  <div className="kv">
                    <span>Parameters</span>
                    <span className="mono">{ex.params.map((p) => `${p.name}=${p.value}`).join(' · ')}</span>
                  </div>
                  <div className={`at-cursor-pill ${active ? 'active' : ''}`}>{active ? 'Fault active at cursor' : 'Fault not active at cursor'}</div>
                </div>
              ) : (
                <p className="note">Healthy arm: no controlled fault was applied.</p>
              )}
              <Lifecycle stages={truth.truth.lifecycle} cursor={cursor} win={win} />
              <p className="note restoration">
                Recovery is <b>{truth.truth.restoration_role}</b> by the harness. Brain remediation under test: <b>{truth.truth.brain_remediation_under_test}</b>.
              </p>
            </div>
          ) : (
            <Loading />
          )}
          </Panel>
        )}

        <div className="eval-verdicts">
          <Q01Panel env={q01.data} />
          <DQPanel env={dq.data} />
        </div>
      </div>

      <div className="eval-science">
        {/* a FACTORY_V2_EPISODE has no Day 9 case: the panel says so instead of waiting for a case id that never comes */}
        <CasePanel env={factory ? FACTORY_NO_CASE : caseRec.data} current={episode} />
        <MetricsPanel env={metrics.data} cursor={cursor} />
      </div>

      <Panel
        title={cat ? `Scientific catalogue ${cat.version}` : 'Scientific catalogue'}
        subtitle={cat ? <span>Sealed factory catalogue · built {cat.built_at}</span> : 'Sealed factory catalogue'}
        env={catalogue.data}
        className="catalogue"
        testId="catalogue"
        actions={cat ? <SealBadge sha={cat.source.sha256} by={cat.source.sealed_by} /> : null}
      >
        {cat ? <Catalogue cat={cat} route={catalogue.data?.route ?? ''} /> : <Loading />}
      </Panel>

      <Panel title="Provenance" subtitle="Seal chain of everything this evaluator server serves" env={provenance.data} testId="provenance">
        {prov ? (
          <div className="prov">
            <div className="kv">
              <span>Bundle</span>
              <code title={prov.bundle_id}>
                {shortSha(prov.bundle_id)} · {prov.bundle_kind}
              </code>
            </div>
            <div className="kv">
              <span>Brain partition seal</span>
              <code>{shortSha(prov.brain_partition_seal)}</code>
            </div>
            <div className="kv">
              <span>Evaluator partition seal</span>
              <code>{shortSha(prov.evaluator_partition_seal)}</code>
            </div>
            <div className="kv">
              <span>Catalogue</span>
              <code>{prov.catalogue ? `${prov.catalogue.repo_path} · ${shortSha(prov.catalogue.sha256)} · ${prov.catalogue.seal_status}` : prov.catalogue_refusal ?? 'not configured'}</code>
            </div>
            <div className="kv">
              <span>Family table</span>
              <span className="dim">{prov.family_table_source}</span>
            </div>
            <ul className="disclosures">
              {prov.disclosures.map((d) => (
                <li key={d}>{d}</li>
              ))}
            </ul>
            {prov.export ? <ExportProvenance p={prov.export} /> : null}
          </div>
        ) : (
          <Loading />
        )}
      </Panel>

      <DecisionEvaluations enabled />
      <ScienceRecords enabled />
      <Scorecards enabled episode={episode} />

      <section className="cap-section" aria-label="Brain evaluation">
        <div className="section-head">
          <h2>Brain evaluation</h2>
          <p>
            Decision evaluations are served above from independent <code>odys.decision.evaluation.v1</code> records when the evaluator server is given them,
            each bound to the sealed decision it scores. The other scoring kinds connect through these contracts.
          </p>
        </div>
        <ServedBy specs={EVALUATION_CAPABILITIES} />
        <div className="cap-grid">
          {future(EVALUATION_CAPABILITIES).map((c) => (
            <CapabilityCard key={c.id} spec={c} />
          ))}
        </div>
      </section>
    </div>
  )
}

function SealBadge({ sha, by }: { sha: string; by: string }) {
  return (
    <span className="seal" title={`${sha}\nsealed by ${by}`}>
      <IconSeal width={15} height={15} />
      seal verified · <span className="mono">{shortSha(sha)}</span>
    </span>
  )
}

function Lifecycle({ stages, cursor, win }: { stages: Schemas['Stage'][]; cursor: number; win: [number, number] | null }) {
  const max = Math.max(720, ...stages.map((s) => s.t_s))
  return (
    <div className="lifecycle" aria-label="Experiment lifecycle">
      <div className="lc-track">
        {win ? <div className="lc-active" style={{ left: `${(win[0] / max) * 100}%`, width: `${((win[1] - win[0]) / max) * 100}%` }} /> : null}
        <div className="lc-cursor" style={{ left: `${(cursor / max) * 100}%` }} />
        {stages.map((s) => (
          <button
            key={s.stage}
            type="button"
            className={`lc-stage ${s.t_s <= cursor ? 'past' : ''}`}
            style={{ left: `${(s.t_s / max) * 100}%` }}
            onClick={() => setMission({ cursor: s.t_s, playing: false })}
            aria-label={`${s.stage} at ${tplus(s.t_s)}`}
            title={`${s.stage} · ${tplus(s.t_s)}`}
          />
        ))}
      </div>
      <ol className="lc-list">
        {stages.map((s) => (
          <li key={s.stage} className={s.t_s <= cursor ? 'past' : ''}>
            <span className="mono">{tplus(s.t_s)}</span>
            <span>{s.stage.replaceAll('_', ' ').toLowerCase()}</span>
          </li>
        ))}
      </ol>
    </div>
  )
}

function Catalogue({ cat, route }: { cat: Schemas['Catalogue']; route: string }) {
  const [open, setOpen] = useState<string | null>(null)
  const totals = useMemo(() => cat.slot_categories_factory, [cat])
  const maxCount = Math.max(1, ...cat.dataset.counts_by_arm_phase_label.map((c) => c.count))
  return (
    <div className="cat">
      <div className="cat-notice" role="note">
        <b>Local research.</b> {cat.notice} <span className="mono">CANONICAL_ADMITTED = {cat.canonical_admitted}</span>
      </div>
      <div className="cat-cols">
        {/* a list of disclosure rows: each row is one button, so it is not an ARIA table */}
        <div className="fam-table" role="list" aria-label="Fault family coverage">
          <div className="fam-head" aria-hidden="true">
            <span>Family</span>
            <span>Actuator</span>
            <span>Status</span>
            <span>Validating case</span>
            <span>Slots</span>
          </div>
          {cat.families.map((f, i) => (
            <div key={f.code} role="listitem" className={`fam-row ${open === f.code ? 'open' : ''}`}>
              <button type="button" className="fam-main" onClick={() => setOpen(open === f.code ? null : f.code)} aria-expanded={open === f.code}>
                <span className="mono fam-code" title={scenarioAlias(f.code)}>
                  {scenarioName(f.code)}
                </span>
                <span className="fam-label">
                  {f.label} <span className="dim mono">({f.code})</span>
                  <i className="mono">{f.actuator_id}</i>
                </span>
                <span>
                  <span className={`status-pill st-${STATUS_CLASS[f.status] ?? 'unknown'}`} data-src={`${route}#/data/families/${i}/status`}>
                    {f.status}
                  </span>
                </span>
                <span className="mono">{f.case ? `${f.case} · ${f.campaign}` : '—'}</span>
                <span className="slot-cats">
                  {f.slots.map((s, j) => (
                    <span key={j} className={`cat-dot st-${STATUS_CLASS[s] ?? 'unknown'}`} title={s} />
                  ))}
                </span>
              </button>
              {open === f.code ? (
                <div className="fam-detail">
                  {f.attempts.map((a, j) => (
                    <div key={j} className="attempt">
                      <span className="mono">
                        {a.case} · {a.campaign}
                      </span>
                      <span className={`status-pill st-${STATUS_CLASS[a.status] ?? 'unknown'}`}>{a.status}</span>
                      <span className="mono">{a.slots.join(' / ')}</span>
                      {a.label_note ? <p>{a.label_note}</p> : null}
                    </div>
                  ))}
                  {f.label_notes.map((n, j) => (
                    <p key={`n${j}`} className="note">
                      <span className="mono">
                        {n.case} {n.slot}
                      </span>{' '}
                      {n.note}
                    </p>
                  ))}
                  {f.attempts.length === 0 && f.label_notes.length === 0 ? <p className="dim">No attempt recorded.</p> : null}
                </div>
              ) : null}
            </div>
          ))}
        </div>
        <div className="cat-side">
          <h4>Slot categories (factory)</h4>
          <div className="cat-totals">
            {totals.map((c, i) => (
              <div key={c.key} className="cat-total">
                <span className={`cat-dot st-${STATUS_CLASS[c.key] ?? 'unknown'}`} />
                <span>{c.key.replaceAll('_', ' ').toLowerCase()}</span>
                <b data-src={`${route}#/data/slot_categories_factory/${i}/count`}>{c.count}</b>
              </div>
            ))}
          </div>
          <h4>Releases</h4>
          {cat.releases.map((r) => (
            <div key={r.name} className="release">
              <b>{r.name}</b>
              <code title={r.revision}>{r.revision.slice(0, 12)}</code>
              <span className="mono">{r.q01_contract}</span>
              <span className="dim">{r.cases.length} cases</span>
            </div>
          ))}
          <h4>Dataset validation · {count(cat.dataset.rows)} rows</h4>
          <div className="ds-bars">
            {cat.dataset.counts_by_arm_phase_label.map((c, i) => (
              <div key={c.key} className="ds-bar">
                <span className="mono">{c.key}</span>
                <div className="bar-track">
                  <div className={`bar-fill ${c.key.endsWith('/1') ? 'pos' : c.key.endsWith('excluded') ? 'excl' : ''}`} style={{ width: `${(c.count / maxCount) * 100}%` }} />
                </div>
                <b className="mono" data-src={`${route}#/data/dataset/counts_by_arm_phase_label/${i}/count`}>
                  {count(c.count)}
                </b>
              </div>
            ))}
          </div>
          <p className="note dim">{cat.dataset.sufficiency}</p>
        </div>
      </div>
      <details className="cases">
        <summary>
          Case results ({cat.cases.length}) · preserved, not admitted ({cat.preserved_not_admitted.length})
        </summary>
        <div className="case-grid">
          {cat.cases.map((c) => (
            <div key={c.case_id} className={`case ${c.verdict === 'HALT' ? 'halt' : ''}`}>
              <div className="case-head">
                <code>{c.case_id}</code>
                <span className="dim">{c.release}</span>
                <StateChip state="REPLAY" compact />
              </div>
              {c.slots.map((s) => (
                <div key={s.sequence} className="case-slot">
                  <span className="mono">P{String(s.sequence).padStart(6, '0')}</span>
                  <span>{s.episode_mode}</span>
                  <span className={`status-pill st-${STATUS_CLASS[s.category] ?? 'unknown'}`}>{s.category}</span>
                </div>
              ))}
              {c.halt.length ? <p className="halt-text">{c.halt[0]}</p> : null}
            </div>
          ))}
        </div>
      </details>
    </div>
  )
}

// FactoryEpisodePanel shows one sealed Factory V2 episode (export kind
// FACTORY_V2_EPISODE) as the evaluator records it: never LIVE, Day 9 Q01/DQ
// not applicable, eligibility and the independent evaluator's evaluation as recorded.
// A FACTORY_V2_EPISODE is one Factory episode, not a Day 9 case: the Case
// result panel (CASE-RESULT slot categories) is not applicable to it.
const FACTORY_NO_CASE: Envelope<Schemas['CaseRecord']> = { state: 'UNAVAILABLE', reason: 'NOT_APPLICABLE_TO_FACTORY_V2_EPISODE', route: 'factory-episode' }

function BrainPlane5s({ f }: { f: Schemas['FactoryEpisodeView'] }) {
  const p = f.brain_plane_5s
  if (!p) return null
  return (
    <div className="kv" data-testid="factory-plane-5s" data-status={p.status}>
      <span>Dual-cadence Brain plane</span>
      <code>
        {p.status}
        {p.exported
          ? ` · 5 s view exported (Brain episode ${f.episode_id_5s ?? ''})`
          : p.withheld
            ? ` · 5 s view withheld from the Brain partition: ${p.withheld}${p.withheld_reason ? ` (${p.withheld_reason})` : ''}`
            : ' · no 5 s view exported (the dataset record states this reason)'}
      </code>
    </div>
  )
}

function FactoryEpisodePanel({ f, env, cursor }: { f: Schemas['FactoryEpisodeView']; env: Envelope<unknown> | undefined; cursor: number }) {
  const ev = f.sequence_evaluation
  const detection = (ev?.first_decision as { detection?: { detected?: boolean; delay_s?: number } } | null)?.detection
  return (
    <Panel title="Factory V2 episode truth" subtitle={
        <span>
          {f.data_label} · sealed campaign episode, replayed (never live)
          {f.evidence_label ? (
            <>
              {' '}
              · <b data-testid="factory-evidence-label">{f.evidence_label}</b>
            </>
          ) : null}
        </span>
      } env={env} testId="factory-episode">
      <div className="truth factory-truth">
        <div className="truth-row">
          <div className="kv">
            <span>Episode</span>
            <code title={f.episode_id}>{f.arena_episode_id}</code>
          </div>
          <div className="kv">
            <span>Experiment</span>
            <code>{f.experiment_id}</code>
          </div>
          <div className="kv">
            <span>Scenario · families</span>
            <code>
              <span title={scenarioAlias(f.scenario.scenario)}>{scenarioName(f.scenario.scenario)}</span> · <span title={f.scenario.families.join(', ')}>{f.scenario.families.map(scenarioName).join(', ')}</span>
            </code>
          </div>
          <div className="kv">
            <span>Mode · profile</span>
            <code>
              {f.execution_mode} · {f.profile}
            </code>
          </div>
          <div className="kv">
            <span>Window start</span>
            <code>{f.window_start}</code>
          </div>
          <BrainPlane5s f={f} />
        </div>
        {f.faults.map((x) => {
          const active = x.applied_s != null && cursor >= x.applied_s && (x.removed_s == null || cursor <= x.removed_s)
          return (
            <div className="truth-fault" key={x.fault_id} data-testid="factory-fault">
              <div className="kv">
                <span>Fault · actuator</span>
                <code>
                  {x.fault_id} · {x.actuator_id || 'not recorded'}
                </code>
              </div>
              <div className="kv">
                <span>Target</span>
                <button type="button" className="link mono" onClick={() => setMission({ view: 'world', selection: { kind: 'service', id: x.target_service } })}>
                  {x.target_service}
                </button>
              </div>
              <div className="kv">
                <span>Parameters</span>
                <span className="mono">{x.params.map((p) => `${p.name}=${p.value}`).join(' · ')}</span>
              </div>
              <div className="kv">
                <span>Applied · removed</span>
                <span className="mono">
                  {x.applied_s != null ? tplus(x.applied_s) : 'n/a'} · {x.removed_s != null ? tplus(x.removed_s) : 'n/a'}
                </span>
              </div>
              <div className="kv">
                <span>Effect · recovery</span>
                <span className="mono">
                  {x.effect ? `${tplus(x.effect.from_s)}–${tplus(x.effect.to_s)} ${x.effect.stop_reason}` : 'not recorded'} ·{' '}
                  {x.recovery_phase ? `${tplus(x.recovery_phase.from_s)}–${tplus(x.recovery_phase.to_s)} ${x.recovery_phase.stop_reason}` : 'not recorded'}
                </span>
              </div>
              <div className="kv">
                <span>Journal</span>
                <span className="mono">
                  {x.journal_state} · {x.actuation} · {x.recovery} · {x.recovery_mode}
                </span>
              </div>
              <div className={`at-cursor-pill ${active ? 'active' : ''}`}>{active ? 'Fault active at cursor' : 'Fault not active at cursor'}</div>
            </div>
          )
        })}
        <div className="truth-row" data-testid="factory-verdict">
          <div className="kv">
            <span>Execution validity</span>
            <b>{f.verdict.execution_validity}</b>
          </div>
          <div className="kv">
            <span>Fault manifestation</span>
            <b>{f.fault_manifestation}</b>
          </div>
          <div className="kv">
            <span>Recovery · cleanup</span>
            <b>
              {f.verdict.recovery} · {f.cleanup_status}
            </b>
          </div>
          <div className="kv">
            <span>Training eligibility</span>
            <b>{f.training_eligibility}</b>
          </div>
          <div className="kv">
            <span>Scientific qualification</span>
            <b>{f.scientific_qualification}</b>
          </div>
          <div className="kv">
            <span>Dataset disposition</span>
            <code>
              {f.dataset_disposition} {f.dataset_reasons.length ? `(${f.dataset_reasons.join(', ')})` : ''}
            </code>
          </div>
        </div>
        <ol className="lc-list" aria-label="Factory lifecycle">
          {f.phases.map((p) => (
            <li key={p.phase}>
              <span className="mono">{p.phase}</span> {p.status}
            </li>
          ))}
        </ol>
        <p className="note restoration">
          Recovery is <b>{f.restoration_role}</b> by the Factory. Brain remediation under test: <b>{f.brain_remediation_under_test}</b> ({f.remediation_status}{' '}
          {f.remediation_reason}). Scientific admission and external data-quality validation belong to the case workflow of the earlier single-VM lab and do not apply to a Factory episode: <code>{f.q01}</code>.
        </p>
        {ev ? (
          <div className="kv" data-testid="factory-sequence-evaluation">
            <span>Sequence evaluation · {sequenceEvalVersion(ev.evaluator_version)}</span>
            <span>
              <b>{ev.overall}</b> · {ev.blinding} · {ev.decisions_bound}/{ev.decisions} decisions bound ({ev.sequence_binding}) · sealed before truth:{' '}
              {String(ev.sealed_before_truth)}
              {detection ? ` · detection ${detection.detected ? `after ${detection.delay_s} s` : 'none'}` : ''}
              {ev.evaluator_version ? (
                <span data-testid="factory-sequence-evaluation-version">
                  {' '}
                  · {ev.evaluator_version} on the {ev.bound_cadence} view{' '}
                  <code title={ev.bound_view_sha256}>{ev.bound_view_sha256?.slice(0, 12)}</code>
                  {ev.bound_view_sha256 !== f.brainview_sha256 ? (
                    <span className="dim">
                      {' '}
                      (15 s view <code title={f.brainview_sha256}>{f.brainview_sha256?.slice(0, 12)}</code> kept as provenance)
                    </span>
                  ) : null}
                </span>
              ) : null}
              <br />
              <SequenceEvalScope version={ev.evaluator_version} />
              <br />
              <span className="dim">{ev.blinding_note}</span>
            </span>
          </div>
        ) : null}
        {ev ? (
          <PostSealVerdicts ps={ev.post_seal} />
        ) : (
          <p className="note">No sequence evaluation was exported for this episode.</p>
        )}
      </div>
    </Panel>
  )
}
