# factory/iface: interface changes

Every schema name and version is unchanged. Revisions 1.1 to 1.11 add optional fields only (1.5 also adds the record amplification-evidence.v1). The exceptions are the changes listed under "Tightening" (1.1 I8) and
"FIX / tightening" (1.2 to 1.11). Every older record still validates unless a later FIX rule refuses it. The frozen examples a test reads are
kept in `examples-1.0/` to `examples-1.5/`; the later sets (1.6 to 1.10) were removed because no test read them. tests/test_iface.py `Revision11.test_v10_examples_still_validate`
pins exactly which are refused, each for its documented FIX reason:
- 1.2 FIX: the non-cumulative latency maps of world-measurement (1.0, 1.1) and the I7 chain order of compound-spec (1.0, 1.1);
- 1.3 FIX: experiment-contract.v2 (1.0, 1.1, 1.2), for its free-text `rank_rule`. Past that refusal its recorded
  `scientific_sha256` no longer matches, because the 1.3 scientific view excludes `acceptance.tolerances.path`; being ADMITTED it
  also lacks `measurement_seal` (`Revision11.test_old_i4_examples_fix_reasons`);
- 1.3 FIX: executor-config.v1 (1.2), for a drain_policy looser than the arena DefaultPolicy with no `derivation`.
- 1.4 refuses no older example: its FIX changes a catalogue definition, not a validation rule.
- 1.5 refuses no older example: its FIX changes catalogue text and families, and its new rules apply to new optional fields only.
- 1.6 FIX: executor-config.v1 (1.2, 1.3, 1.4, 1.5), whose recovery_anchor lacks `max_inflight_s` and `max_inflight_provenance`.
  This structural refusal now comes first for the 1.2 I5 example; once its anchor is completed, the 1.3 drain refusal still
  holds (pinned in the same test).
- 1.7 refuses no older example. Every frozen world-measurement example (1.0 to 1.6) conserves its queue under the enforced
  same-window indexing, and none carries latency_windows beside a latency map of the same series.
- 1.8 refuses no older example: no frozen I4 example carries on_fail INCONCLUSIVE on a non-guard check.
- 1.9 refuses no older example: it changes the guard precedence semantics and text only.
- 1.10 refuses no older example: the X-1 change loosens a 1.7 rule, and its other changes are additive or documentation.
- 1.11 refuses no older example: no frozen I2 example carries a suffixed or comma-listed evidence_id.

## Rule 4: no policy adoption record (I4 loosened; revision unchanged)
I4 experiment-contract.v2 no longer writes or reads `policy_adoption`, which is an operator approval record. The 1.3 rules on it
are withdrawn: ADOPTED status, `adoption_record`, `decided_at` before `freeze_at`, and `policy_sha256` equal to the tolerances
policy. A frozen contract pins its policy by `acceptance.tolerances.policy_sha256`. A record written earlier may still carry the
field. It is accepted whatever it states and ignored, as the Go binding (q01 sealRule) decodes it. It stays inside that record's
scientific view, so the recorded identity still verifies. The measurement seal rules are unchanged. The current examples carry no
`policy_adoption`; the frozen `examples-1.x/` keep theirs and still validate.

## 1.0 (gen-iface 1548546, frozen as factory-v2-gen e5116be)
This is the first freeze of I1-I10.

## 1.1
Requesters as corrected by the LEAD after the 1.1 merge (factory-v2-gen dc0180b).

### Additive (optional fields)
| Interface | Change | Requested by |
|---|---|---|
| I1 world-profile.v2 | `dependency_graph.edges[].timeout_ms`: the caller's timeout on the edge, int 1..600000 | C-F05 |
| I1 world-profile.v2 | top-level `datastores[] {name, technology, lock_timeout_ms}`. `lock_timeout_ms` mirrors world-overrides `lock_timeouts`: db.postgres only, (250, 1000) ms exclusive. Each `name` must be a datastore slot of a service | C (Family Lead) |
| I1 world-profile.v2 | `telemetry_cadence.histogram_bounds_s {series family: [ascending bounds]}`, used for B's bucket refinement | B |
| I1 world-measurement.v1 | `segments[].slots {"service/slot": {kind datastore\|queue, ops, timeouts, latency, latency_windows, histogram_bounds_s, depth, consumed, handler_s, arrival_counts, handler_mean_s}}`: per-slot series. Latency needs bounds; a datastore slot carries no queue series and a queue slot no datastore series | C-F05 |
| I1 world-measurement.v1 | `segments[].design_effect {value > 0, method}` | C-F05 |
| I1 world-measurement.v1 | `segments[].queue.arrival_counts`: per-window counts, the same length as `consumed` | C-F07 |
| I1 world-measurement.v1 | `segments[].queue.handler_mean_s`, also allowed per queue slot in `slots` | C-F07 |
| I2 fault-requirements.v1 | `derivation {method, inputs [refs], formula}` | C-F07 |
| I2 fault-requirements.v1 | `produced_at`: no change in shape. It was already required as RFC 3339 Z; 1.1 clarifies that it may equal `world_profile.produced_at` | C-F07 |
| I2 fault-requirements.v1 | `compound_roles_allowed`: `['A']`, `['B']`, `['A','B']` or `['any']`. Absent means `['any']`, and `'any'` must stand alone | D-b (compound F06+F08) |
| I2 fault-requirements.v1 | `effect_window_s`: the per-member effect window of a remediated member, in (0, 3599] s | D-b (compound F06+F08) |
| I3 science-policy.v1 | `attenuation {value in (0,1], justification}` | A |
| I3 science-policy.v1 | `count_assurance {level in (0,1)}` | A |
| I3 science-policy.v1 | `telemetry_alpha` in (0,1) | A |
| I5 executor-config.v1 | the wrapped world-overrides.v1 gains `latency_buckets {rule: "arena.telemetry.latency-buckets.log.v1", min_s >= 0.0001, max_s <= 30, relative_width in [0.02, 1.0], bounds_s: 4..64}`. Validation: `bounds_s[0] == min_s`; consecutive ratios are 1 + relative_width within 1e-5; the last bound is the first one >= max_s; every value is rounded to 6 significant digits. `executor.log_buckets()` is the reference construction | B |
| I10 metric-catalogue.v1 | `ns_http_p95_rel_delta` (judged inside Q01 Stationarity.P95RelDelta, but not a criterion name), `ns_request_rate`, `baseline_non2xx_level`, `baseline_queue_level`; all `q01_v3_supported: false`. New statistic values: `quantile_rel_delta`, `rate`, `level`, `count`, `counter_advance` | A |
| I10 metric-catalogue.v1 | `kafka_offset_lag_growth`, `kafka_position_advance`, `queue_arrival_count`; all `q01_v3_supported: false` | C-F07 |
| I10 metric-catalogue.v1 | `slot_queue_handler_mean_s` now lists families F07 and F08 (it listed F08 only) | C-F07 |
| I10 metric-catalogue.v1 | `slot_lock_timeout_rate` and `slot_lock_wait_fraction` were already present in 1.0; no change | (none needed) |
| I4 experiment-contract.v2 | `executor` may be the placeholder `{schema, sha256: 64 zeros}` only while `status` is DRAFT; the validator enforces this | A |

### Tightening
| Interface | Change | Source |
|---|---|---|
| I8 experiment-remediation-grant.v1 | RECOVERY_EVALUATION is removed from `allowed_lifecycle_states`, which now allows only OBSERVATION and REMEDIATION, so that no action overlaps the independent evaluation | the connector review, REVIEW-CONNECTOR-GEN-E-e8934d7 |

## 1.2

### Additive (optional fields)
| Interface | Change | Requested by |
|---|---|---|
| I1 world-profile.v2 | `services[].queue_slots[].consumer_concurrency` (prefetch) and `consumer_rps`, each a `{value, provenance}` number (`source` optional). Both are allowed on consumer slots only | C-F08 |
| I1 world-profile.v2 | `dependency_graph.edges[].amplification_evidence`: a nullable reference `{schema, sha256, path?, id?}`, on sync_http edges only | C-F02 |
| I1 world-profile.v2 | `dependency_graph.edges[].retries` and `ops_per_request`, each `{value, provenance}` | C-F09 |
| I1 world-profile.v2 | `services[].runtime_control {value: bool, provenance}`, per workload | C-F09 |
| I1 world-profile.v2 | `release_runtime {schema, sha256}`: a reference | C-F06 |
| I1 world-measurement.v1 | `segments[].services {service: {requests, errors, latency (cumulative le map), histogram_bounds_s}}`. This is THE per-target / per-service convention, documented in the world.py docstring. requests and errors are equal-length series with errors <= requests; latency needs bounds | C-F03, C-F08, C-F02 (convention: C-F06) |
| I1 world-measurement.v1 | `gate_a {rollout_s, undo_s, crash_to_ready_s, pod_churn_per_min, kube_state_scrape_gaps_s}`: pre-injection Gate-A timings of the same world, each `{value, provenance}` | C-F06, C-F01 |
| I1 world-measurement.v1 | documentation: `segments[].slots {"service/slot"}` is THE per-slot convention, and family adapters use it instead of an evidence_id suffix. No schema change | C-F09 |
| I2 fault-requirements.v1 | `measures[] {id, role effect\|recovery, metric (I10), direction, window, definition, params}`, `safety_screens[] {id, class, enforced_at, description, metric?, limit?, ref?}` (an AUTHORIZATION screen is enforced at the LIVE_GATE), and `contract_bounds {name: {lo?, hi?, unit, class (contract_builder.CLASSES), detail}}` | C-F02, D |
| I2 fault-requirements.v1 | `compound_roles_allowed`: confirmed, already present since 1.1 and unchanged | D |
| I7 compound-spec.v1 | `observation_window_s` (every member ends inside it); per member `effect_window_s` (<= duration_s); signal parameters `min_growth` (queue_backlog), `slow_threshold_s` (latency / datastore_latency) and `match` (label selector), as in the compound.py contract | D |
| I5 executor-config.v1 | the wrapped experiment-options.v2 gains four optional keys, each with its own rule: `recovery_anchor {mode: "after_restore_tail", tail_s 1..300}` (onset + jitter + ttl + tail_s + recovery_observation_s <= window); `drain_policy {queue_depth_floor [0,500], queue_depth_factor [1,10], rate_factor [1,10], rate_slack_rps [0,300], lookback_s int [10,300]}`; `pre_injection_screen {metric: "internal_http_rps", amplification [1,1000], stress [1,1000], ceiling_rps (0,300]}`; `scrape_interval_s` (plan-declared, (0, 60]), where onset_jitter_s < scrape_interval_s is refused | B |
| I10 metric-catalogue.v1 | `queue_redelivered_total` (F08). This series is NOT exported by the arena runtime today: it needs a counter on RabbitMQ `delivery.Redelivered` (queue/rabbitmq.go), and `queue_retry_total{reason}` is the nearest exported series. That gap is for B / C-F08 | C-F08 |
| I10 metric-catalogue.v1 | `binomial_fraction_consistency` (F03): a two-sided exact binomial consistency test of the non-2xx fraction against the injected error fraction | C-F03 |
| I10 metric-catalogue.v1 | `latency_exceedance_fraction` (F02): the fraction of target requests above a threshold, which must be a bucket bound | C-F02 |

All new I10 entries are `q01_v3_supported: false`, because none is in tolerances.go `Metrics`.

### FIX / tightening
| Interface | Change | Source |
|---|---|---|
| I1 world-measurement.v1 | latency `le` maps are CUMULATIVE (derive.quantile_from_buckets). The convention is stated in the docstring and enforced for latency, latency_windows, slots[*] and services[*]: +Inf present, counts non-decreasing in le. The 1.0 / 1.1 example maps were per-bucket (non-cumulative) and are corrected | LEAD; C-F09 |
| I1 world-profile.v2 | technology tags are a canonical vocabulary `TECH_TAGS` = the discovery.py TECH_HINTS values. Worldgen kinds map onto them through `WORLDGEN_KIND_TAGS` (postgres, redis, minio -> objectstore.s3, kafka, rabbitmq -> queue.amqp). Neither discovery nor worldgen uses `object.minio`, so it is not canonical: it is listed in `TAG_ALIASES` and refused with its canonical name `objectstore.s3` | C-F09 (requested `object.minio`; see the LEAD decision note below) |
| I7 compound-spec.v1 | the causal_chain order rule of plan.go. The member listing order is the schedule order and is the causal order: each member starts strictly after the previous one starts and before it ends, and every propagation edge runs from an earlier (cause) member to a later (effect) member. The example, which listed a, b, c in schedule order a, c, b with edge b -> c, is corrected to a -> b -> c | LEAD (FIX) |

LEAD decision note: C-F09 asked for a vocabulary that includes `object.minio` and that uses the discovery / worldgen tag names.
Both sources call MinIO `objectstore.s3` (discovery) or `minio` (worldgen kind), so 1.2 keeps `objectstore.s3` canonical.
Making `object.minio` canonical instead would need a discovery.py change (owner C) and would be a 1.3 bump.

## 1.3
Requested by A and F, from REVIEW-STATISTICAL-GEN-A (ede1bcf, r6 r1) M-3 / M-6 / M-10 / m-4; by the LEAD for B, from
REVIEW-GO-SEMANTICS-GEN-B-2ffda60. `iface.REVISION` is `'1.3'`.

### Additive (optional fields)
| Interface | Change | Requested by |
|---|---|---|
| I4 experiment-contract.v2 | `policy_adoption {policy_sha256, status PROPOSED\|ADOPTED, proposal {id, sha256}}`, optional `adoption_record {schema, sha256}`, `decided_at`, `decided_by`. Inside the scientific view, so adopting a PROPOSED policy gives a new identity | A, F (M-6) |
| I4 experiment-contract.v2 | `measurement_seal {sealed_at, stage_sums_sha256}` (the sha256 of the sealed stage's SHA256SUMS file), optional `stage_id`, `evidence_ids`. Inside the scientific view | A, F (M-3) |
| I4 experiment-contract.v2 | rules: if `measurement_seal` is present, `sealed_at` < `freeze_at` (strict, every status) and `sealed_at` <= `lifecycle.derivation.at`. FROZEN / ADMITTED require `policy_adoption` and `measurement_seal`, `policy_adoption.status` ADOPTED, `adoption_record` and `decided_at`, and `decided_at` < `freeze_at` (strict). A DRAFT may carry a PROPOSED policy or none. `policy_adoption.policy_sha256` == `acceptance.tolerances.policy_sha256` | A, F (M-3, M-6) |
| I4 examples | the canonical example is now a DRAFT under a PROPOSED policy (`V2-SC-1-r6-CLASS-B.r3`), with the 1.1 executor placeholder and a relative tolerances path. `examples/experiment-contract.v2.FROZEN-SYNTHETIC.json` (`contract.example_frozen()`, `iface.extra_examples()`) satisfies every rule: an ADOPTED policy, a SYNTHETIC adoption record sha and no path. It is SYNTHETIC: no real approval is implied. The I5 / I6 / I8 / I9 examples pin its identity | LEAD |
| I5 executor-config.v1 | the wrapped experiment-options.v2 `phase_policy` gains `discovery_lag_s` (number in (0, 60]) and `discovery_lag_provenance` (MEASURED \| DECLARED \| ESTIMATE); each is present exactly when the other is | B |
| I5 executor-config.v1 | `drain_policy.derivation {method, evidence_ids (>= 1), quantile in (0, 1)}`. It is REQUIRED when any field is looser than the arena drainprobe DefaultPolicy (queue_depth_floor 5, queue_depth_factor 2, rate_factor 1.5, rate_slack_rps 2, lookback_s 30): a larger floor, factor or slack, or a lookback other than 30 s | B (MAJOR-3) |

### FIX / tightening
| Interface | Change | Source |
|---|---|---|
| I4 experiment-contract.v2 | `acceptance.tolerances.path` is OPTIONAL and, if present, RELATIVE (no leading `/`, no `..` segment). `scientific_view` drops it: the tolerances are bound by sha only, so the same inputs built in two directories have one `scientific_sha256` (the content stamp still binds the path) | A, F (M-10) |
| I4 experiment-contract.v2 | `acceptance.family_wise.method` is `Enum('holm', 'bonferroni')` (was `Const('holm')`). `checks[].alpha_allocated.rank_rule` is `Enum('bonferroni', 'holm_stepdown')` (was free text). Under `bonferroni` every check's rank_rule is `bonferroni`; under `holm` a family may use `holm_stepdown`, with one rank_rule per family. Fixed per-check thresholds at alpha / m are Bonferroni, not Holm, and the docstring says so. `holm_stepdown` is valid only where every check of the family is a p-value test: F's Q01 v4 refuses Holm on threshold families; the interface cannot see test type and does not enforce it. The examples use `bonferroni` with `contract.CONTROLLED_BONFERRONI` | A, F (m-4) |
| I5 executor-config.v1 | the recovery closing rule mirrors Go (experiment_options.go, gen-b 2ffda60) and executor_config: `recovery_observation_s >= recovery_min_evidence_s + (recovery_consecutive - 1) x recovery_poll_s + max(20 s, discovery_lag_s + recovery_poll_s)`, with discovery_lag_s = 2 s when absent. It replaces the weaker 1.0 rule `min_evidence + consecutive x poll <= recovery_observation_s` | B (F TestF101) |
| I5 executor-config.v1 | `drain_policy` caps (non-vacuity): queue_depth_floor <= 100 (0.2 x the 500 guard queue ceiling), rate_slack_rps <= 60 (0.2 x the 300 rps internal ceiling), queue_depth_factor and rate_factor <= 5, lookback_s <= 300. They were 500 / 300 / 10 / 300 | REVIEW-GO-SEMANTICS-GEN-B-2ffda60 MAJOR-3 |
| I10 metric-catalogue.v1 | the `queue_redelivered_total` note no longer says "NOT exported". It is exported by arena/internal/telemetry/metrics.go as `queue_redelivered_total{service,queue_slot}` (`QueueRedeliveredMetric`, from gen-b) and counts RabbitMQ `delivery.Redelivered`. `Revision12.test_new_metrics` holds in both trees: once metrics.go defines the series the note must not say "NOT exported"; before gen-b merges, the note must name gen-b as the source | REVIEW-GO-SEMANTICS-GEN-B-2ffda60 (merge BLOCKER) |

Not changed in 1.3: I3 science-policy.v1 `family_wise.method` is still `Const('holm')`, and `derivation.CONTROLLED` describes Holm
step-down. Aligning I3 with the I4 naming would be a later bump.

## 1.4
`iface.REVISION` is `'1.4'`. Every 1.3 example still validates (`examples-1.3/`, 13 files including the SYNTHETIC FROZEN I4).

### Additive (optional fields)
| Interface | Change | Requested by |
|---|---|---|
| I2 fault-requirements.v1 | refusal class `POLICY`: a science-policy entry the family requires (an I3 minimum_effect entry for its metric, or another policy field it needs) is missing or invalid. It is distinct from `STATISTICAL_POWER`, which refuses under a valid policy because the world cannot reach the required power at the minimum effect. It replaces the interim STATISTICAL_POWER + "POLICY:" reason prefix | C-F01 (64d2abf), C-F07 (30e5a7b) |
| I1 world-measurement.v1 | `gate_a.per_service {service: {crash_to_ready_s?, rollout_s?, undo_s?}}`, each a `{value, provenance}` number like the other gate_a timings. Each service names at least one timing | C-F01 |
| I1 world-measurement.v1 | documentation: `gate_a.kube_state_scrape_gaps_s` is the measured UPPER BOUND (the max gap between consecutive kube-state-metrics scrapes over the segment), not a median. `gate_a.pod_churn_per_min` is the namespace-wide pod churn rate over the healthy pre-injection segment. The example's source text, which said "median", is corrected. No schema change | C-F01 |

### FIX / tightening
| Interface | Change | Source |
|---|---|---|
| I10 metric-catalogue.v1 | `target_http_p95_delta_s` lists families F02 and F05 (it listed F02 only), so I3 accepts an F05 minimum_effect entry on it | C-F05 (ca96cf3) |
| I10 metric-catalogue.v1 | `kafka_offset_lag_growth` is `queue_kafka_partition_offset{offset="log_end"} - {offset="position"}`, the unread backlog (it was `log_end - committed`). The description is updated. For a fetch pause the position is the mechanism-proximal quantity; the committed offset lags the position by the commit interval, which adds noise unrelated to the mechanism. Any consumer of the 1.3 definition must recompute | LEAD ruling; C-F07 |

## 1.5
`iface.REVISION` is `'1.5'`. Every older example still validates. `examples-1.4/` is frozen with 13 files; `examples/` now holds
14 (one new schema).

### Additive
| Interface | Change | Requested by |
|---|---|---|
| I1 amplification-evidence.v1 (new record, world.py) | `{schema, edge {from, to}, method, measured {ops_per_request, retries: each {value, ci_lo, ci_hi}}, evidence_ids (>= 1, unique), segment_ref {schema, sha256}, at, content_sha256}`. Rules: ci_lo <= value <= ci_hi; from != to. It is the record the 1.2 profile edge `amplification_evidence` reference names; the example profile edge now references `world.example_amplification()`. Its segment_ref is illustrative (building the segment record would close a hash cycle through the profile) | C-F02 |
| I1 world-measurement.v1 | `segments[].slots{"svc/slot"}.ops_by_kind {query\|update\|insert\|delete\|other: [per-window counts]}`, for datastore slots only. Each series has the `ops` length and, per window, the kinds sum to `ops` | C-F04 |
| I1 world-measurement.v1 | `segments[].services{svc}.latency_windows`: per-window cumulative le maps, the same shape as the namespace `latency_windows`. They require the service's `histogram_bounds_s`, and every finite le is one of those bounds | C-F02 |
| I1 world-measurement.v1 | `gate_a.harness_check_latency_s {value, provenance}`, also allowed in `gate_a.per_service`: the measured UPPER BOUND on one recovery / verification check from issue to verdict, in the same world before injection. It is an input to the phase-policy discovery and slack rules (I5 `discovery_lag_s`, recovery closing slack); F06 otherwise assumes each check fits within one 10 s poll | C-F06 (gen-c-f06 7f3a4a0) |
| I10 metric-catalogue.v1 | `ns_non2xx_ratio_delta` lists families F03, F04 and F06 (it listed F04 only) | C-F03, C-F06 (gen-c-f06 7f3a4a0) |
| I10 metric-catalogue.v1 | `slot_lock_wait_fraction` is the share of slot lock waits above b, the first PLANNED histogram bound >= 0.25 s (0.25033 on the log layouts, e.g. `log_buckets(0.005, 2.0, 0.15)`). When no bound lies in [0.25, 1.0) s the metric is not measurable and the family refuses TELEMETRY. `metrics.lock_wait_bound_s(bounds)` is the reference (None = not measurable) | C-F04 |

### FIX / tightening
| Interface | Change | Source |
|---|---|---|
| I10 metric-catalogue.v1 | `binomial_fraction_consistency`: the expected non-2xx fraction under injection is `p + (1 - p) * p0`, with p = error_ppm / 1e6 the injected error fraction and p0 the measured healthy baseline fraction. It was `p0 + error_ppm / 1e6`, which counts a request that is both injected and a baseline error twice. The definition and aggregation text are corrected | C-F03 |
| I1 world-measurement.v1 | message only: the "a queue slot carries no [...] series" refusal now names the datastore series found on the queue slot, not the slot's own queue series | LEAD (found while adding ops_by_kind) |

## 1.6
`iface.REVISION` is `'1.6'`. `examples-1.5/` is frozen (14 files).

### FIX / tightening
| Interface | Change | Source |
|---|---|---|
| I5 executor-config.v1 | `experiment_options.recovery_anchor` now REQUIRES `max_inflight_s`, a number in (0, 300], and `max_inflight_provenance`, MEASURED \| DECLARED \| ESTIMATE. Rule: `tail_s <= max_inflight_s`, so the excluded post-removal tail never outlasts the world's longest in-flight call. `max_inflight_s` is the world-derived maximum in-flight call duration computed by executor_config: the max over synchronous paths from the front door of the sum over the path's edges of timeout_ms x (retries + 1) + backoff x retries, plus the lock_timeout_ms of datastores on the path, plus the measured queue handler_mean_s of queues fed on the path. Its provenance is the weakest of its inputs. The I5 example is now tail_s 2 with max_inflight_s 2.75 DECLARED. Every older I5 example since 1.2 carries an anchor without these keys and is refused | B, REVIEW-GO-SEMANTICS-GEN-B-DELTA-149edc6 N-1 |
| I10 metric-catalogue.v1 | `binomial_upper` semantics (LEAD ruling). Under H0: p_w <= p_B + d the baseline is estimated, never a known plug-in. U_B is the one-sided Clopper-Pearson upper bound of p_B at alpha_i / 2, and the window is tested exactly against Binomial(n_w, min(1, U_B + d)) at alpha_i / 2, so the size is <= alpha_i by the union bound. No I10 entry has the statistic name `binomial_upper`: it is the Q01 v4 test type the evaluators apply to `target_non2xx_exact_binomial`, whose aggregation said "vs the baseline p0" (the plug-in). That entry's aggregation is now the shared `metrics.BINOMIAL_UPPER_AGGREGATION`, and the module docstring states the ruling. The statistic name `exact_binomial` is unchanged | REVIEW-GEN-F-2960a99 M-2 |

### Additive / documentation
| Interface | Change | Source |
|---|---|---|
| I10 metric-catalogue.v1 | note: no I10 query filters endpoints. `NON_BUSINESS_ENDPOINTS` filtering (health / readiness / metrics paths) is NOT part of any I10 query unless an entry says so, and no entry does in 1.6. An evaluator that filters must request an I10 change. Stated in the module docstring and in the catalogue record's `notes` (`metrics.ENDPOINT_FILTER_NOTE`) | REVIEW-GEN-F-2960a99 MINOR-5 |

Consumer impact: factory/executor_config.py (owner B) builds recovery_anchor as {mode, tail_s} and validates through
iface.executor. On this revision 5 of the 27 tests in test_executor_config.py are refused with "recovery_anchor.max_inflight_s:
is required" until B computes and emits max_inflight_s / max_inflight_provenance. The Go ExperimentOptions decoder needs the
same two keys. F's evaluators (q01_contract.py, generalized.go) already implement the binomial_upper ruling; their provisional
NonBusinessEndpoints filter is not part of I10.

## 1.7
`iface.REVISION` is `'1.7'`. `examples-1.6/` was frozen (14 files; removed, no test read it).

### FIX / tightening
| Interface | Change | Source |
|---|---|---|
| I1 world-measurement.v1 | latency windows sum to the segment. Where a segment carries a latency map and latency_windows for one series (namespace `latency.<which>` / `latency_windows.<which>`, `services[svc]`, `slots[key]`), the windows sum bucket by bucket to the segment map. Each window's `+Inf` equals that window's requests where a requests series is present (`target` / `namespace` requests for the namespace maps, `services[svc].requests`), with one window per requests window. Buckets are compared on the union of the le keys, reading an omitted le as the map's cumulative step value (its count at the largest present le below; 0 if none), so `{}` counts 0. When every window map is empty the series has no per-window data and is not summed | C-F02 (fixture defect) |
| I1 world-measurement.v1 | queue conservation, on `segment.queue` and every queue slot that carries `arrival_counts`, `consumed` and `depth` of one length: `arrival_counts[i] == consumed[i] + depth[i] - depth[i-1]` for i >= 1, within 1 message. The indexing follows the existing per-window convention (I10 `queue_arrival_count`: depth(end) - depth(start) + consumed, per window; the I1 example; C's world generator): `depth[i]` is the depth at the END of window i, and `consumed[i]` and `arrival_counts[i]` are counted IN window i. Window 0 is unchecked because its start depth is not in the series. The literal `arrival_counts[i-1] == ...` of the request would refuse every frozen example since 1.1, which conserve exactly under the same-window reading; LEAD to confirm | C-F08 (fixture defect) |

### Additive (optional fields)
| Interface | Change | Requested by |
|---|---|---|
| I4 experiment-contract.v2 | `checks[].on_fail` REJECT \| INCONCLUSIVE (absent = REJECT) and `checks[].guard` (bool, absent = false). A guard compares the episode's own pre-injection baseline with the Gate-A distribution of the same world. A departure means the Gate-A was not representative (r6 assumption N-3), so the result is INCONCLUSIVE, never REJECT [superseded by the 1.8 precedence FIX: only effect FAILs are downgraded]. Rules: only a `baseline` check may be a guard (amended, see below; effect, recovery and stationarity checks may not); a guard has `on_fail: INCONCLUSIVE`; a check on `gate_a_departure` is a baseline guard with on_fail INCONCLUSIVE. The examples carry one guard (`F04-GATE-A-GUARD`, baseline, its own holm_family `guard`, m = 1) | A |
| I4 experiment-contract.v2 | `checks[].disposition_rules.inconclusive {n_below: 'n_required_x_inflation', max_gap_s > 0, resolution: 'bucket_width'}`, every key optional, beside the INFEASIBLE / INCONCLUSIVE prose. Each condition gives INCONCLUSIVE: the observed n is below n_required x n_effective_rule.inflation; a scrape gap in the judged window exceeds max_gap_s; the criterion lies within the full bucket widths of the histogram around the estimate | F (REVIEW-GEN-F MINOR-6) |
| I10 metric-catalogue.v1 | `gate_a_departure`: unit `dimensionless` (new unit), statistic `two_sample_departure` (new), series `judged` (new: the series of the guarded check), families all of F01-F09 (the ALL convention), `q01_v3_supported: false`. Query: the judged check's per-window statistic over the episode's own pre-injection baseline windows, against the same statistic over the Gate-A windows. Aggregation: a two-sided two-sample test at the check's alpha; the variance includes the between-segment term and the degrees of freedom are the effective blocks. Its I4 use is enforced as above | A |

Consumer impact: B's measure_export synthetic stage (tests/test_measure_export.py: test_healthy_stage, test_deterministic;
13 tests, 2 errors; OK on 21f9d14) is refused by the new +Inf == requests rule. Its namespace and target latency_windows sum to
the segment maps, but in many windows their +Inf differs from the http_requests_total increase of the same window. The arena
runtime increments both in ObserveHTTP, so the cause is in the exporter or its fixture (for example a counter series that
first appears mid-segment, whose first sample measure_export counts as no increase). This is for B.

### 1.7 amended (statistical re-review #3, REVIEW-STATISTICAL-GEN-A-c964f5f-r6r4)
| Interface | Change | Source |
|---|---|---|
| I4 experiment-contract.v2 | a guard (`guard: true`) must have `role: 'baseline'` only, a PRE-INJECTION window; `stationarity` is dropped from `GUARD_ROLES`. A recovery or post-recovery window must never be a guard, because its departure would turn a genuine non-recovery into INCONCLUSIVE (the probe: a persisting post-fault latency shift gave INCONCLUSIVE 1.000, REJECT 0.000). A guard departure takes precedence and gives INCONCLUSIVE; no other check is ever downgraded [superseded by 1.8: I6 cannot satisfy this wording]. The example guard is now `role: baseline` | D-STAT-2 (NEW-1) |
| I10 metric-catalogue.v1 | every binomial statistic (the tests binomial_upper, binomial_band, binomial_two_sided, and the exact_binomial entries `target_non2xx_exact_binomial` and `binomial_fraction_consistency`) is evaluated on dispersion-deflated effective counts `k_eff = floor(k / infl)`, `n_eff = floor(n / infl)` [rounding superseded by the 1.8 directional rule]. Here infl is the check's I4 `n_effective_rule.inflation` (>= 1, the upper-CI phi x tau), applied to the baseline and window counts alike. The shared text is `metrics.BINOMIAL_EFFECTIVE_COUNTS`, appended to both entries' aggregation and stated in the module docstring. The union-bound Clopper-Pearson rule stays the r3 test; Chan's exact unconditional test is deferred | D-STAT-1 (NEW-2) |

## 1.8
`iface.REVISION` is `'1.8'`. `examples-1.7/` was frozen (14 files; removed, no test read it). Source: REVIEW-GEN-F-DELTA2-037054e (L-1, MINOR, D-1, D-2).

### FIX / tightening
| Interface | Change | Source |
|---|---|---|
| I4 experiment-contract.v2 | **[SUPERSEDED by 1.9, D-STAT-5: under this rule the disposition false-REJECT rate was uncontrolled, 0.10-0.91]** guard precedence (LEAD ruling, replaces the 1.7-amended "a guard departure ... gives INCONCLUSIVE; no other check is ever downgraded", which I6 cannot satisfy). A MEASURED guard departure downgrades ONLY effect-role FAILs to MISSING, so the disposition is INCONCLUSIVE unless another FAIL stands. ALL OTHER FAILs STAND: recovery, post-recovery, baseline, pre-injection, stationarity, identity, lifecycle, windows and telemetry. A guard departure together with a recovery FAIL is therefore REJECT. An UNMEASURED guard is MISSING and is never a departure. Rationale: a non-representative Gate-A invalidates the effect thresholds but must never mask a non-recovery. This is consistent with I6 (INCONCLUSIVE needs MISSING and no FAIL), and erring toward REJECT is the conservative choice. It matches F's implementation (only `Q01-EFFECT:*` FAILs downgraded). The example guard's INCONCLUSIVE prose and the I10 `gate_a_departure` description are reworded to match | L-1 |
| I4 experiment-contract.v2 | `on_fail: INCONCLUSIVE` is allowed ONLY on a guard check. A non-guard check (effect, recovery, stationarity or non-guard baseline) with on_fail INCONCLUSIVE is refused, so a contract can never declare a recovery or effect FAIL away. `on_fail: REJECT` stays allowed everywhere | REVIEW-GEN-F-DELTA2 MINOR (on_fail) |
| I10 metric-catalogue.v1 | the effective counts use directional, conservative rounding (replacing floor for both counts). binomial_upper (PASS = H0 rejected): k_w and n_B are floored, n_w and k_B are ceiled. binomial_two_sided (FAIL = not consistent): n_eff = ceil(n / infl); the test is evaluated at both floor and ceil of k / infl and the LARGER p-value is used. binomial_band: the decision is on the raw k / n; feasibility uses n_eff = floor(n / infl). `metrics.BINOMIAL_EFFECTIVE_COUNTS` (on both binomial entries) and the module docstring state this; `metrics.effective_counts(test, infl, ...)` is the reference | D-1 |
| I10 metric-catalogue.v1 | every division is `floor(x / infl + 1e-9)` / `ceil(x / infl - 1e-9)` in IEEE double (`metrics.eff_floor` / `eff_ceil`), so exact multiples are not off by one (33 / 1.1 is 30, where IEEE floor gives 29). A test checks that these equal the exact rational floor / ceil for x in 0..2000 at infl 1.0, 1.1, 1.2, 1.3, 1.4, 2.4 and 3.0 | D-2 |

Consumer impact (F, evaluator/tests; both OK on 0cab68f):
- `test_q01_contract.GuardCheck.test_non_guard_on_fail_inconclusive_is_honoured` asserts the 1.7 behaviour (a non-guard on_fail
  INCONCLUSIVE is honoured). Under 1.8 the contract is INVALID, which is the intended FIX.
- `test_evaluator.FixtureDeterminism.test_regenerated_bytes_identical`: the fixture contract bytes embed iface example shas, and
  these change with the 1.8 I10 text (pass/contract.json). F regenerates its fixtures.

## 1.9
`iface.REVISION` is `'1.9'`. `examples-1.8/` was frozen (14 files; removed, no test read it). Source: REVIEW-STATISTICAL-GEN-A-3b04036-r6r5 (7fb7d307),
D-STAT-5. This revision REVERSES the 1.8 L-1 guard-precedence ruling. Everything else in 1.8 is kept: on_fail INCONCLUSIVE is
guard-only, guards are baseline-only, and the effective counts use directional, exact-at-multiples rounding.

### FIX / tightening
| Interface | Change | Source |
|---|---|---|
| I4 experiment-contract.v2 | guard precedence, superseding 1.8 L-1. A MEASURED pre-injection guard departure (the guard check FAILs) downgrades EVERY FAIL to MISSING with detail `GUARD_DEPARTURE`, so the disposition is INCONCLUSIVE, consistent with I6 (INCONCLUSIVE needs MISSING and no FAIL). A guard departure together with a recovery FAIL is therefore INCONCLUSIVE, not REJECT. An UNMEASURED guard is MISSING and is never a departure (nothing is downgraded; the other FAILs stand). Rationale: guards are baseline / pre-injection only (D-STAT-2), so a departure is measured before injection and cannot be caused by the fault. It means the Gate-A did not represent this episode, which invalidates every Gate-A-derived threshold, recovery included. The NEW-1 masking concern was about recovery-window guards, which are forbidden. Reason for the reversal: under the 1.8 effect-only rule the disposition false-REJECT rate was uncontrolled (0.10-0.91), because recovery thresholds are Gate-A-derived too. `contract.guard_precedence(c, verdicts)`, `contract.guard_disposition(c, verdicts)` and `contract.GUARD_DEPARTURE` are the reference. The example guard's INCONCLUSIVE prose and the I10 `gate_a_departure` description are reworded | D-STAT-5 (r6r5) |

Consumer impact: F's evaluators implement the 1.8 / L-1 behaviour (only `Q01-EFFECT:*` FAILs downgraded) and must move to
downgrading every FAIL, with detail GUARD_DEPARTURE, on a measured guard departure.

## 1.10
`iface.REVISION` is `'1.10'`. `examples-1.9/` was frozen (14 files; removed, no test read it).

### FIX / tightening
| Interface | Change | Source |
|---|---|---|
| I1 world-measurement.v1 | the 1.7 window rule's `+Inf` check gets a +-1 tolerance (`world.INF_WINDOW_TOLERANCE`). Each window's `+Inf` equals that window's requests within +-1, and the segment totals (the segment map's `+Inf` against the sum of requests) agree within +-1. Cause: the runtime increments the request counter before the histogram observation, so one request can land in adjacent windows of the two series; the skew telescopes over the segment to s(last) - s(first) in [-1, +1]. The bucket-sum rule is unchanged and EXACT | REVIEW-GO-SEMANTICS-GEN-B-DELTA5-6a93fa8 X-1 |
| I4 experiment-contract.v2 | clarification of the 1.9 guard precedence (D-STAT-5a). The guard downgrade applies ONLY to scientific checks: kind `scientific` with role effect, recovery, post_recovery, baseline, stationarity or pre_injection. Integrity and precondition checks (kinds freeze, identity, lifecycle, seal, binding = tolerances / contract binding, telemetry, window = window integrity) are never downgraded, and an integrity FAIL makes the disposition INVALID even with a departure. The helpers now take each row's role and kind: `contract.contract_rows(c, verdicts, integrity)` builds rows, `guard_precedence(rows)` and `guard_disposition(rows)` apply the rule (they replace the 1.9 `(c, verdicts)` signatures), and `SCIENTIFIC_ROLES` / `INTEGRITY_KINDS` are the vocabularies. A guard departure plus a FREEZE FAIL is INVALID, never INCONCLUSIVE | D-STAT-5a (LEAD) |

### Additive (optional fields) and documentation
| Interface | Change | Requested by |
|---|---|---|
| I4 experiment-contract.v2 | `members.by_step.<id>.planning` is a typed object `{actuator_params?: {}, schedule?: the I7 member schedule {duration_s, clear, at_s? \| after?}}`. Its other keys stay D's compound.py content (open: signal, separation, contaminated_by, ...), so current planning records still validate. `actuator_params` is optional here, since no producer emits it yet; it can be made required in a later bump once D does. The example member carries both | D |
| I2 fault-requirements.v1 | `v1_reference {governing: false (forced), note, record?: {schema, sha256}}`: a V1 value or record the family is compared against. It is a comparison label only, never a floor, fallback or veto | C-F07 |
| I2 fault-requirements.v1 | `compound_roles_allowed` takes role labels `^([A-Z]\|any)$`, one capital letter per compound member role, so an N >= 3 compound names A, B, C, ... (1..26 distinct labels, or exactly `['any']`; absent = `['any']`). The 1.1 values keep their meaning | D |
| I10 metric-catalogue.v1 | the compound_only entries are judged in the compound record `arena.d9.q01-tolerances.v4` with `fault_count` N (the number of members). Every compound_only aggregation is a test at the check's design_alpha, using (1 - design_alpha) intervals where the text said a fixed 95 % | D |
| I2 / I10 | `iface.fault.MAX_EFFECT_WINDOW_S` (3599) is pinned by a test against `arena/internal/episodeharness/experiment_options.go` MaxExperimentWindow, and equals `executor.MAX_WINDOW_S` | LEAD |

## 1.11
`iface.REVISION` is `'1.11'`. `examples-1.10/` was frozen (14 files; removed, no test read it). Source: REVIEW-GEN-C-ea36232 MAJOR-2.

### Additive and FIX
| Interface | Change | Source |
|---|---|---|
| I2 fault-requirements.v1 | `mechanism.params.<p>` gains an optional `evidence_key` (a selector into the segment's sub-series: `slots["svc/slot"]`, `services["svc"]`, `gate_a.crash_to_ready_s`, `gate_a.per_service["svc"].undo_s`; pattern `fault.EVIDENCE_KEY_RE`) and an optional `evidence_ids` list (one exact segment id per entry, unique) for a parameter derived from several segments | C (via the review) |
| I2 fault-requirements.v1 | FIX: a parameter's `evidence_id`, and every `evidence_ids` entry, must be exactly one I1 segment evidence_id (`fault.SEGMENT_ID_RE`). Refused: a selector suffix (`<seg> slots[...]`, `#gate_a.<k>`), `[`, `,`, whitespace, or a second `#`. `evidence_key` is accepted only with provenance MEASURED and only together with an `evidence_id`. With both `evidence_id` and `evidence_ids`, evidence_id is one of them. Consumers (A's check_inputs) match evidence_id exactly against the segment ids | MAJOR-2 |

Deviation from the request, for the LEAD: the request says to refuse any `evidence_id` containing `#`. The exact segment ids the
exporters write are `<stage relpath>#<phase>` (measure_export.py, derive.py; the I1 example `small-sparse-s4711/gate-a#healthy`),
so refusing every `#` would refuse every real segment id. 1.11 therefore allows at most one `#`, followed by a plain phase word
(`[a-z][a-z0-9_]*`), and refuses the `#gate_a.<k>` form (its fragment contains `.`) and any second `#`.

Consumer impact: the gen-c family adapters (F01, F06, F07, F08) that write suffixed or comma-listed evidence ids are refused by
fault.validate until they move the selector to evidence_key and the lists to evidence_ids. This is the intended fix.
