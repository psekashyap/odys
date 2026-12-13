import type { Envelope } from '../api/client'
import type { Schemas } from '../api/client'
import { useCatalogue, useEvaluatorRoute, useODYS, useQuality, useSummary } from '../api/hooks'
import { useApp } from '../app/context'
import FutureContracts from '../components/FutureContracts'
import { ModelStatus } from '../components/ModelOps'
import { OdysStreams } from '../components/Odys'
import { ModelTelemetry } from '../components/SelfTelemetry'
import { Loading, Panel } from '../components/DataState'
import { AIOBS_CAPABILITIES } from '../contracts'
import { count } from '../lib/format'
import { CadenceTag } from '../components/Cadence'

const roleGate = (route: string): Envelope<never> => ({ state: 'UNAVAILABLE', reason: 'EVALUATOR_SERVICE_REQUIRED', route })

export default function AIObsView() {
  const { scope, episode, evaluator } = useApp()
  const quality = useQuality(scope, episode)
  const catalogue = useCatalogue(evaluator)
  const lineage = useEvaluatorRoute(evaluator, '/api/v1/evaluator/model-lineage')
  const prom = useEvaluatorRoute(evaluator, '/api/v1/evaluator/live-status/arena-prometheus')
  const q = quality.data && 'data' in quality.data ? quality.data.data : undefined
  const cat = catalogue.data && 'data' in catalogue.data ? catalogue.data.data : undefined
  // the sealed view of the projection on screen, and its window start (the
  // episode clock of the score timeline), from Brain-safe answers only
  const summary = useSummary(scope, episode)
  const viewSha = summary.data && 'data' in summary.data ? summary.data.data.origin.brainview_sha256 : null
  const replays = useODYS<Schemas['ODYSBrainViewRef'][]>(scope, '/api/v1/brain/odys/replays')
  const viewStart = (replays.data && 'data' in replays.data ? replays.data.data.find((v) => v.sha256 === viewSha)?.window.start : undefined) ?? null

  return (
    <div className="view view-aiobs" data-testid="view-aiobs">
      <div className="view-head">
        <div>
          <h1>AI Observability</h1>
          <CadenceTag what="feature quality" />
          <p className="view-sub">
            Model operations for the Brain. The six frozen streams run in <b>SHADOW</b> only: their verified score records (or honest NOT_SCOREABLE reasons)
            are shown below, labelled with the state of the data they scored. No model is deployed and none drives an action. Model health, inference latency
            and logs, score distributions, drift and model comparison come from ODYS&apos;s own telemetry record of a run, labelled with the data state it states.
          </p>
        </div>
      </div>

      <div className="aiobs-top">
        <Panel
          title="Feature data quality"
          subtitle="What a model would receive for this episode: plane completeness, sample coverage and step conformance of the Brain-safe input"
          env={quality.data}
          testId="feature-quality"
          className="fq-panel"
        >
          {q ? (
            <div className="fq">
              <div className="fq-head">
                <div className="fq-stat">
                  <span>Series complete</span>
                  <b data-src={`${quality.data?.route}#/data/series_complete`}>
                    {count(q.series_complete)}
                    <i> / {count(q.series)}</i>
                  </b>
                </div>
                <div className="fq-stat">
                  <span>Step-conformant</span>
                  <b data-src={`${quality.data?.route}#/data/series_step_conformant`}>{count(q.series_step_conformant)}</b>
                </div>
                <div className="fq-stat">
                  <span>Expected samples / series</span>
                  <b data-src={`${quality.data?.route}#/data/expected_samples_per_series`}>{q.expected_samples_per_series}</b>
                </div>
                <div className="fq-stat">
                  <span>Traces · orphan spans</span>
                  <b>
                    {count(q.traces)}
                    <i> · {count(q.orphan_spans)}</i>
                  </b>
                </div>
              </div>
              <div className="fq-bars" role="list" aria-label="Metric family coverage">
                {q.families.map((f, i) => (
                  <div className="fq-bar" role="listitem" key={f.family}>
                    <span className="mono">{f.family}</span>
                    <div className="bar-track">
                      <div className="bar-fill" style={{ width: `${(f.series_complete / Math.max(1, f.series)) * 100}%` }} />
                    </div>
                    <span className="mono" data-src={`${quality.data?.route}#/data/families/${i}/series_complete`}>
                      {f.series_complete}/{f.series}
                    </span>
                  </div>
                ))}
              </div>
            </div>
          ) : (
            <Loading />
          )}
        </Panel>

        <Panel
          title="Dataset lineage"
          subtitle="Sealed factory catalogue: the dataset a future model would be trained on"
          env={evaluator ? catalogue.data : roleGate('role')}
          testId="dataset-lineage"
        >
          {cat ? (
            <div className="lineage">
              <div className="kv">
                <span>Catalogue</span>
                <code>{cat.version}</code>
              </div>
              <div className="kv">
                <span>Rows</span>
                <b data-src={`${catalogue.data?.route}#/data/dataset/rows`}>{count(cat.dataset.rows)}</b>
              </div>
              <div className="kv">
                <span>Leakage · boundary · selection</span>
                <span className="mono">
                  {cat.dataset.leakage_check} · {cat.dataset.boundary_check} · {cat.dataset.selection_check}
                </span>
              </div>
              <p className="note">{cat.dataset.sufficiency}</p>
              <p className="note dim">{cat.dataset.split_rule}</p>
            </div>
          ) : evaluator ? (
            <Loading />
          ) : null}
        </Panel>
      </div>

      <ModelStatus scope={scope} viewSha={viewSha} viewStart={viewStart} />

      <OdysStreams scope={scope} />

      <ModelTelemetry scope={scope} />

      {evaluator ? (
        <div className="aiobs-status">
          <Panel title="Historical model lineage" subtitle="Optional read-only adapter; never shows a historical artifact as deployed" env={lineage.data} testId="model-lineage" />
          <Panel title="arena-prometheus" subtitle="Documented as deployed in the cluster of the earlier single-VM lab; no ODYS live check" env={prom.data} testId="arena-prometheus" />
        </div>
      ) : null}

      <FutureContracts
        label="Model operations capabilities"
        title="Model operations (future producers)"
        note={
          <>
            Contract-backed panels for future model registry and serving producers that have none yet state NOT IMPLEMENTED. The six frozen SHADOW streams
            above are the models that exist today.
            {evaluator ? null : ' Historical model lineage and the arena-prometheus status are evaluator-only adapters: they are served on the evaluator origin only.'}
          </>
        }
        specs={AIOBS_CAPABILITIES}
      />
    </div>
  )
}
