# Observability of ODYS itself

ODYS watches a world's telemetry. This page is about ODYS's own telemetry: how long each pipeline stage took, what the
Brain and governance decided, how the models behaved, how the incident-report narrator did and whether a safety guard
fired. It is kept apart from the world's telemetry and never reaches the Brain.

Nothing here has run against a real cluster yet. The metrics, traces and Mission Control panels are tested on synthetic
runs only (`factory/tests/test_self_observability.py`, `factory/tests/test_self_observability_separation.py`, the
Mission Control Go and web tests). The SLOs below are targets, not measured results.

## How it is produced

ODYS's telemetry is derived after the fact from the records ODYS already writes. No code runs inside the Brain, the
policy, governance or the executor to produce it.

- `apps/odys-cli/pipeline.py` `run_seq` times the governance and evaluation stages and, at the end of the run, calls
  `factory/self_observability.py` to collect everything else from the run's records:
  - `SUMMARY.brain.json`;
  - `brain/run.json` and `brain/dNNN/{decision.json, run.json}`;
  - `models/scores/*.json`;
  - `governance-seq/dNNN/{VERDICT.json, CONNECTOR.json}`;
  - `_governance/approvals/`;
  - the post-seal `reports/` and the conformance checker's `run/<episode>/CONFORMANCE.json`.
- The output goes to `<run>/self-telemetry/`:
  - `odys-self.prom`: Prometheus text exposition;
  - `SELF-TELEMETRY.json`: the `odys.self-telemetry.v1` record that Mission Control serves, stamped with `content_sha256`;
  - `STAGE-TIMINGS.jsonl`;
  - `traces/<trace_id>.json`: OTLP JSON.
- The collect step has a 10 s budget. It covers every reader: episodes, score records, approvals, reports and
  conformance files. When it runs out, the record says `partial: true`.
- **Data state of the record:** the weakest state its runs state, in the order SYNTHETIC < REPLAY < LIVE. A run that
  states none, or an unknown state, counts as SYNTHETIC. A collect that read no episode writes an explicit empty
  record with data state `NONE`, and Mission Control shows it as an empty state.
- **Inference log:** a subject id longer than 128 UTF-8 bytes is folded to its first bytes, `~` and 16 hex digits of
  its sha256. The producer (`INFERENCE_SUBJECT_MAX`) and the Mission Control loader (`maxSelfInferenceSubject`) cite
  the same limit.

After each episode's post-seal conformance step, `factory/local_env.py` (`self_telemetry_refresh`) runs the collector
again as a child process (bounded at 30 s, never imported, so no module of the decision path reads what the incident
reports write), so the record and `odys-self.prom` carry that episode's conformance result. The incident report step runs
detached after that, so its result appears at the next collect; `serve` collects again every 15 s.

To collect again by hand, or to serve the metrics to Prometheus:

    python3 -m factory.self_observability collect --run <run-seq output> [--out DIR]
    python3 -m factory.self_observability serve --run <run-seq output> --port 9469    # loopback /metrics

### Passivity

A metrics or tracing failure never changes, delays or blocks a decision. Each hook in the pipeline looks up its
function when it is called and swallows any exception, counting it in `odys_self_telemetry_errors_total`. The flush
runs after every decision, verdict and summary has been written.

`Passivity::test_a_raising_telemetry_changes_no_decision_record_or_return_value` in
`factory/tests/test_self_observability.py` runs the same synthetic run three times: with telemetry off, on, and forced
to raise at every hook. It checks that every decision, verdict and summary record is byte-identical across the three
runs and that the return value is unchanged.

## Metrics

There are 30 families, all prefixed `odys_`. Every label value comes from a fixed enumeration in
`factory/self_metrics.py` (`LABEL_VALUES`), and anything else is folded to `other`. No label carries an id, a pod name,
a hash or free text. The model families that already exist (`odys_anomaly_score`, `odys_model_abstain`,
`odys_model_window_end_seconds`) are unchanged.

| Area | Families |
|---|---|
| Pipeline | `odys_stage_duration_seconds{stage}` (histogram; 11 stages) |
| Brain | `odys_incidents_total{severity}`, `odys_decisions_total{mode,tier}`, `odys_investigation_rounds`, `odys_investigation_queries` (histograms), `odys_investigation_end_total{reason}` |
| Governance | `odys_governance_verdicts_total{verdict,reason}`, `odys_approvals_pending`, `odys_approval_wait_seconds`, `odys_approval_expires_in_seconds`, `odys_approvals_total{outcome}`, `odys_token_bucket_tokens{action}`, `odys_cooldown_active{action}`, `odys_actions_total{action,outcome}`, `odys_recovery_seconds` |
| Models | `odys_model_inference_seconds{stream}`, `odys_model_input_completeness_ratio{stream}`, `odys_model_scored_total{stream}`, `odys_model_abstained_total{stream,reason}`, `odys_model_authority_level{stream}`, `odys_model_score{stream}` (summary), `odys_model_score_drift{stream}` |
| Reports | `odys_reports_total{result}`, `odys_llm_request_seconds`, `odys_llm_tokens_total{direction}`, `odys_llm_cost_estimate` (an estimate from the recorded tokens and the price table, not a bill) |
| Safety | `odys_guard_events_total{kind}`, `odys_conformance_violations_total`, `odys_conformance_status{status}` |
| Telemetry | `odys_self_telemetry_errors_total` |

### How each stage is measured

The 11 stages are measured from the records each one leaves.

| Stage | Measured as |
|---|---|
| `ingest` | Brain wall time minus the investigate run |
| `features` | models wall time minus the summed inference time |
| `scoring` | summed inference time of the score records |
| `detection` | investigate run minus the summed per-decision time |
| `investigation` | per decision, `investigation_wall_s` |
| `decision` | per decision, `wall_s` minus `investigation_wall_s` |
| `governance` | timed around the governance step in `run_seq` |
| `execution` | connector `decided_at` minus `received_at`, for executed actions only |
| `verification` | outcome `evaluated_at` minus connector `decided_at` |
| `evaluation` | timed around the evaluation step in `run_seq` |
| `report` | the report step's `finished_at` minus `started_at` |

In a replay, the connector projection carries no timestamps, so `execution` and `verification` have no samples.
Mission Control shows them as "not recorded in this run".

Severity is the policy tier of the strongest action the Brain selected: `high`, `low` or `none`. Drift is report-only:
the shift of the mean score after the first eight distinct windows a stream scored in each episode (every subject of
those windows), measured in baseline standard deviations. It never changes a model's authority.

`odys_approval_expires_in_seconds` is a LIVE fact only: for a LIVE record it is the time from the wall clock to the
closest expiry of an open request. A REPLAY or SYNTHETIC record has no sample, and the panel says "not applicable".
Whether a recorded request had expired is judged against the run's last governance verdict.

## Traces

There is one trace per incident, written as an OTLP JSON `ExportTraceServiceRequest`. The OpenTelemetry SDK is not
needed.

- **Trace id:** the first 32 hex digits of `sha256("odys-self-trace:" + incident_id)`, so an incident always gets the
  same trace.
- **Root span:** `odys.incident`.
- **Child spans:** `odys.stage.<stage>`, one per measured stage and decision. Start times are reconstructed from the
  recorded durations.
- **Root attributes:**
  - `incident_id`, `episode_ref`, `data_state`;
  - `policy_sha256` (governance policy) and `brain_policy_sha256` (Brain schedule policy);
  - `model_versions`.
- **Span attributes:**
  - every span: `stage`;
  - decision spans: `decision_id`, `mode`, `action`, `tier`;
  - investigation spans: `rounds`, `queries`, `termination`;
  - governance spans (one per verdict): `verdict`, `refusals`, and, only when the verdict opened an approval request,
    `approval_id` (the decision hash an approval is bound to) and `approval_sha256`.
- `policy_sha256` on the root span is the first non-empty policy hash of the incident's verdicts.

## Kept apart from the world's telemetry

| | World | ODYS |
|---|---|---|
| Scrape job | `arena-node`, `kubernetes_sd`, arena namespaces and arena-owned pods only (`infra/arena-observability/configmap.yaml`) | `odys-self`, one static loopback target `127.0.0.1:9469` (`infra/odys-observability/prometheus-odys-self.yaml`) |
| Prometheus | the world's, in `arena-observability` | a separate one, loaded with the `odys-self` config |
| Trace store | the arena trace sink | `<run>/self-telemetry/traces/`, under ODYS's own run output |
| Resource `service.name` | world service names | `odys.self`, which the BrainView projector's service-name rule refuses |

The separation does not rest on names alone. The BrainView projector (`arena/internal/brainview`, `worldSeries`) refuses
any series whose `job` label is not the world's `arena-node` and any `odys_*` series, so an ODYS series that copies a
world family name and labels is still refused (`TestOnlyTheWorldScrapeJobReachesTheBrainView`). A series without a `job`
label was produced by no Prometheus scrape (recorded and fixture inputs) and stays projectable. The Brain's own
pre-decision check (`apps/odys-brain/odys_brain/view.py` `leakage_problems`) refuses a view that carries any `odys_*`
series.

`factory/tests/test_self_observability_separation.py` proves the separation on three points.

**(a) Selectors**

- `Selectors::test_no_brainview_family_is_an_odys_family`
- `Selectors::test_the_world_scrape_job_keeps_only_arena_namespaces_and_arena_owned_pods`
- `Selectors::test_the_episode_query_selects_one_arena_namespace_and_the_brainview_families`

**(b) A world view polluted with ODYS series and spans**

- `BrainInput::test_odys_series_in_a_world_view_change_no_brain_decision`: four scenarios.
- `BrainInput::test_a_view_carrying_odys_series_is_refused_before_any_decision`
- `BrainInput::test_no_span_of_the_odys_trace_store_can_become_a_brainview_span`

**(c) Disjoint stores**

- `Stores::test_the_odys_self_job_is_another_job_on_a_loopback_target`
- `Stores::test_the_trace_store_is_under_odys_run_output_never_the_world_or_the_brain_input`
- `Stores::test_conformance_reading_skips_odys_own_output`

## Mission Control

`odys-brain-server --self-telemetry <run>/self-telemetry` serves the record on `/api/v1/brain/odys/self-telemetry`.

- **Data state:** the panels show the record's own data state: REPLAY, SYNTHETIC (only with `--allow-synthetic`), or
  LIVE served as LIVE_NOT_VERIFIED.
- **Release mode:** the flag is refused.
- **Brain view:** the Brain health panel shows:
  - stage latency;
  - decisions and incidents;
  - governance verdicts;
  - the approval queue;
  - token budgets and cooldowns;
  - incident reports (acceptance rate, tokens, cost estimate);
  - conformance status (PASS, VIOLATION, UNAVAILABLE or none) and guard events.
- **AI Observability view:** six capabilities that were cards without a producer now have panels: model health,
  inference latency, inference log, score distributions, drift and model comparison.
- **Without a record:** every panel is UNAVAILABLE NOT_CONFIGURED and says how to load one.
- **An empty record** (no episode): every panel is UNAVAILABLE NO_EPISODES and says the run read none.

## SLOs for the Brain itself

These are targets. None has been measured on a real run.

| Objective | Target | Alert |
|---|---|---|
| Decision latency | p95 of `odys_stage_duration_seconds{stage="decision"}` ≤ 5 s | `OdysBrainDecisionSlow` (15 m) |
| Model coverage | at least one stream scores whenever the streams run | `OdysEveryModelAbstaining` (30 m) |
| Approvals | no HIGH-action approval expires unseen | `OdysApprovalCloseToExpiry` (less than 120 s left; LIVE records only) |
| Governance capacity | no token bucket stays empty | `OdysTokenBucketExhausted` (5 m) |
| Incident reports | at most half fall back to the template over an hour | `OdysIncidentReportFallbackHigh` (info) |
| Safety | zero conformance violations; every guard refusal visible | `OdysConformanceViolation` (critical), `OdysGuardEvents` |
| Telemetry | `odys_self_telemetry_errors_total` stays 0; collect finishes inside its 10 s budget | none (shown on the dashboard) |

## Alerts and dashboard

- **`infra/odys-observability/odys-alerts.rules.yaml`:** the 7 alerts above, in group `odys-self`. Every expression
  names only metrics that `factory/self_metrics.py` defines, and
  `factory/tests/test_self_observability.py::AlertRules` checks this.
- **`infra/odys-observability/odys-brain-dashboard.json`:** one Grafana dashboard, `odys-brain-health`, with 20 panels
  over the `odys-self` job.
- **`infra/odys-observability/prometheus-odys-self.yaml`:** the scrape and rule configuration for a Prometheus that
  scrapes ODYS only.
