// Static description of every future capability. This is product code (what
// the panel will show once a producer exists), never data: no values, no
// examples. Each entry's live state always comes from its API route.
export interface CapabilitySpec {
  id: string
  title: string
  route: string
  contract: string
  consumes: string
  gate: string
  plane: 'brain' | 'evaluator'
  /** set when an implemented ODYS panel already serves this capability from verified records: the generic card is
   * retired from the NOT_IMPLEMENTED grid and listed as "served by" that panel instead (its route still answers its
   * own generic contract) */
  servedBy?: string
}

// id is unique per card; route names the API route, which several cards
// can share (comparison reads the same registry as the fleet)
const b = (id: string, title: string, contract: string, consumes: string, gate = 'Future Brain integration', route = id): CapabilitySpec => ({
  id,
  title,
  route: `/api/v1/brain/${route}`,
  contract,
  consumes,
  gate,
  plane: 'brain',
})

/** the cards whose capability has no producer yet (rendered as NOT_IMPLEMENTED cards) */
export const future = (specs: CapabilitySpec[]) => specs.filter((s) => !s.servedBy)
/** the cards an implemented ODYS panel already serves */
export const served = (specs: CapabilitySpec[]) => specs.filter((s) => s.servedBy)

export const BRAIN_CAPABILITIES: CapabilitySpec[] = [
  { ...b('detections', 'Detection', 'odys.inference.record.v1', 'BrainView metric/log/trace windows by brainview_sha256 + JSON pointer'), servedBy: 'ODYS Replay · decision sequence (detection, odys.decision.sequence.v1)' },
  b('incident-clusters', 'Incident clustering', 'odys.incident.cluster.v1', 'odys.incident.v1 records'),
  { ...b('anomaly-scores', 'Anomaly scores', 'odys.anomaly.score.dist.v1', 'odys.inference.record.v1 scores per model'), servedBy: 'ODYS Replay · Model streams (odys.model.score.v1, SHADOW)' },
  { ...b('rca-hypotheses', 'Root-cause hypotheses', 'odys.rca.hypothesis.v1', 'incidents + observed span topology'), servedBy: 'ODYS Replay · Investigation (competing hypotheses, odys.decision.v2)' },
  { ...b('explanations', 'Explainable evidence', 'odys.explanation.v1', 'inference / hypothesis / decision refs'), servedBy: 'ODYS Replay · Investigation (evidence citations, odys.decision.v2 + odys.investigation.trace.v1)' },
  { ...b('decisions', 'Candidate decisions', 'odys.decision.v1', 'incidents + hypotheses; frozen by decision_sha256'), servedBy: 'ODYS Replay · Investigation (sealed decisions, odys.decision.v2)' },
  { ...b('policy-evaluations', 'Policy evaluation', 'odys.policy.evaluation.v1', 'candidate decisions + policy rules'), servedBy: 'ODYS Replay · Governance (odys.governance.verdict.v1)' },
  { ...b('safety-budgets', 'Safety budgets', 'odys.safety.budget.v1', 'blast-radius limits per scope'), servedBy: 'ODYS Replay · Governance (token buckets, blast radius, cooldowns; odys.governance.verdict.v1)' },
  { ...b('approvals', 'Human approvals', 'odys.approval.v1', 'frozen decisions; operator-owned', 'Operator approval workflow'), servedBy: 'Brain · Live remediation · Pending approvals (odys.remediation-approval.v1 bound to the decision hash, LIVE)' },
  { ...b('recovery-evaluations', 'Recovery evaluation', 'odys.recovery.evaluation.v1', 'observed recovery refs after an approved action'), servedBy: 'Evaluator · Decision evaluations (recovered, brain_credited_for_recovery)' },
]

export const AIOBS_CAPABILITIES: CapabilitySpec[] = [
  { ...b('models', 'Model fleet & version registry', 'odys.model.descriptor.v1', 'registered model artifacts (sha256-pinned)', 'Model registry'), servedBy: 'ODYS Replay · Model streams (identity, parity class, scored and abstained counts)' },
  { ...b('model-health', 'Model health', 'odys.model.health.v1', 'per-model input completeness, drift and latency', 'Model serving'), servedBy: 'ODYS self-telemetry · Model health (authority, version, scored and abstained, input completeness)' },
  { ...b('inference-telemetry', 'Inference latency & throughput', 'odys.model.inference.telemetry.v1', 'serving telemetry per model', 'Model serving'), servedBy: 'ODYS self-telemetry · Inference latency (p50, p95, p99 per stream)' },
  { ...b('inference-logs', 'Inference & model logs', 'odys.inference.record.v1', 'inference records per model', 'Model serving'), servedBy: 'ODYS self-telemetry · Inference log (latest score records, bounded)' },
  { ...b('score-distributions', 'Anomaly-score distributions', 'odys.anomaly.score.dist.v1', 'scores per model and window', 'Model serving', 'anomaly-scores'), servedBy: 'ODYS self-telemetry · Score distributions (min, p50, p90, p99, max per stream)' },
  { ...b('drift', 'Feature & model drift', 'odys.model.health.v1', 'feature statistics vs. training reference', 'Model serving'), servedBy: 'ODYS self-telemetry · Drift (report-only score shift per stream)' },
  { ...b('model-comparison', 'Model comparison', 'odys.model.descriptor.v1', 'two or more registered model versions', 'Model registry', 'models'), servedBy: 'ODYS self-telemetry · Model comparison (streams side by side on one run)' },
  { ...b('decision-audit', 'Brain decision audit stream', 'odys.decision.v1', 'frozen decisions with approvals', 'Future Brain integration'), servedBy: 'ODYS Replay · decisions and sequences (sealed, hash-bound)' },
]

const e = (id: string, title: string, contract: string, consumes: string): CapabilitySpec => ({
  id,
  title,
  route: `/api/v1/evaluator/${id}`,
  contract,
  consumes,
  gate: 'Independent Brain evaluation harness',
  plane: 'evaluator',
})

export const EVALUATION_CAPABILITIES: CapabilitySpec[] = [
  { ...e('detection-evaluations', 'Detection scoring', 'odys.detection.evaluation.v1', 'frozen detections vs. sealed truth'), servedBy: 'Evaluator · Decision evaluations (detected, detection_delay_s)' },
  { ...e('rca-evaluations', 'Root-cause scoring', 'odys.rca.evaluation.v1', 'frozen hypotheses vs. sealed truth'), servedBy: 'Evaluator · Decision evaluations (root_cause_initial_correct, root_cause_final_correct)' },
  e('xai-evaluations', 'Explanation scoring', 'odys.xai.evaluation.v1', 'frozen explanations vs. sealed truth'),
  { ...e('decision-evaluations', 'Decision scoring', 'odys.decision.evaluation.v1', 'frozen decisions (commit-then-reveal) vs. sealed truth'), servedBy: 'Evaluator · Decision evaluations (odys.decision.evaluation.v1)' },
]
