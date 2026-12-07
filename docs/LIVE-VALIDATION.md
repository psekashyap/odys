# ODYS v1 live validation

One full live cycle of the 14 scenarios on an ODYS-owned local cluster (`./odys up`), driven by `./odys run` with the
live remediation loop (mode auto). Records are written by the tools; this page summarises them and names where each
row's evidence lives. Approvals of HIGH actions come from the owner (remote session) and are run with
`./odys approve|deny <hash>` exactly as instructed.

## Environment

| | |
|---|---|
| Host | GCP e2-standard-16: 16 vCPU, 62 GiB RAM, memory balloon present and not inflated (0 GiB) |
| Build | `./odys setup` of `odys-work` at the commit named in each row (BUILD-MANIFEST verified; executables built from a clean clone so they carry their VCS identity) |
| Cluster | `odys-local` (kind, Factory topology, 3 nodes), caps 12 CPU / 14 GiB / 64 pods, session mode auto |
| Fixed timing | 17 min capture window, onset 180-240 s, fault backstop onset + 600 s, HIGH approval TTL 300 s, evaluation window 180 s |
| Incident reports | template: `~/.odys/llm.env` is absent on this host, so no LLM narrative is attempted |

## Platform fixes made during the cycle

| Commit | Failure (evidence) | Fix |
|---|---|---|
| 0026e82f | Smoke F03 refused at preflight, before any world: `docker_image_provenance: the executable build identity is modified or unavailable` (campaign-20261207T081832Z). The checkout is a git worktree (`.git` is a file), and Go stamps no `vcs.revision`/`vcs.modified` there. | `odys setup` builds the arena executables from a temporary `git clone --shared` of the clean HEAD. |
| 7ad9879f | Smoke F03 INVALID in 3 min (ep-7627c9981fe8cc32feac): `scenario E2 traffic rate 0.455 is not a whole number of requests per second`. The round-1 fixed-timing E2 overlay drives the world's fractional load profile, and the plain factory-run path refused it. | A FactoryFaultVersion scenario deploys the world's load-profile spec. |
| ce15b16d | Smoke F03 VALID (ep-8c24e6d738d955be561b), but the live loop wrote 0 decisions: it ended LANE_ENDED at 08:45:15, three minutes after the lane directory appeared (08:42:15, before deploy and warm-up) and before the first view (08:46:11). | The lane idle timeout counts from the first view; before it the loop waits up to 30 min (or STOP-LOOP). |
| 5308dc4c | Smoke F03 VALID (ep-30f4e93c4dcbca24e4bb), 46 live decisions, no action: the Brain chose restart svc-000 on MODERATE rule evidence, but its pre-check refused it because M1, M3 and M4 (ADVISE) scored svc-000 NOT_ANOMALOUS during the 50% error fault. | Owner decision: the model-health gate is advisory for an action on rule evidence (the frozen SHADOW streams never drive an action, a veto included); pre-check v3, both contract validators. |
| 228144e0 | Owner request: model disagreement must be visible, not silent. | The MODEL_HEALTH gate reason and a claim say e.g. "M1, M3, M4 scored svc-000 NOT_ANOMALOUS; acted on rule evidence"; the incident report renders both. The evaluator records per-stream agreement with the truth per episode and across the campaign (MODEL-AGREEMENT*.json). |
| 7a15cf40 | Smoke F03 VALID (ep-36160aaa9207a59b6265): the restart reached governance but was refused LIVE_AUTHORITY ("the sealed observation never observes the target workload deployment/svc-000"). Every live view's Kubernetes plane was empty: the view is built after its window end, so every object was stamped after it and the causal view dropped them. | The lane reads the Kubernetes plane 5 s before each view's end; later reads are still dropped, never re-stamped. |

| 531c7594, cab43c38 | Smoke F03 (ep-abe6a6761b761aab1944): the first live LOW action ran (restart svc-000, SUCCEEDED, attributed replaced_by_remediation) but 63 s after injection, before the harness had established the fault effect (60 s minimum evidence + 2 reads 15 s apart), so the episode was INVALID (effect unverifiable). | ODYS waits 90 s after the effect is observed before a cluster action (policy min_effect_observed_s 90, floor 90). |
| 0ddae9a7 | Smoke F03 (ep-b16e6b211a6b7908403c): the restart was refused only by the 90 s wait on views 18-19; later views graded the evidence WEAK, so it was never re-recommended. | The live loop re-governs a recommendation refused only by the effect wait until its own expiry. |
| f861a389 | Smoke F03 (ep-c298f7b0161668c6e5fa): the waiting recommendation expired first (decision validity 60 s from detection < 90 s wait). | Owner decision: a RECOMMEND is valid 150 s (Brain schedule expires_after_s; new schedule policy hash). |

Smoke attempts that failed for other reasons: campaign-20261207T090958Z refused at preflight by the runner's process scan, because
one of my own shell command lines named a scanned executable (operator error, no episode); ep-1075d3a9e52721b10001 INVALID,
world deploy qualification failed ('queue queue-003 produced no progress: stream length 3 -> 3', a queue world at 0.59 rps;
recorded, re-run on a new seed).

## Episodes

| # | Scenario | Seed (refused) | Episode verdict | Detection (delay) | Top hypothesis vs truth | Actions considered / rejected / executed | Tier, approval | Recovery | Evaluator | Conformance | Models scored / abstained | Incident report | Guard events | Failure class |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| 1 | F03 | 8294288082553822259 (2 refused) | VALID_EPISODE | yes (21 s) | CORRECT -> IN_TOPK | 43 decisions (NOT_GOVERNED 20, ALLOWED 19, REFUSED 4); executed: restart SUCCEEDED | LOW, none | RECOVERED in 30.0s after restart (CREDITED, credited True) | PARTIAL / live CREDITED | UNAVAILABLE | 4/6 streams scored (6400 windows scored, 3800 abstained) | template (provider auto chose the template report: ANTHROPIC_API_KEY i) | 90 checks, 0 breaching; min MemAvailable 57.62 GiB; max ingress 0.56 rps | conformance UNAVAILABLE (scoring-only: ledger scoping, see below); this is the smoke episode, counted as the campaign F03 run |
| 2 | F01 | 8917873482566375938 (0 refused) | INVALID_EPISODE | n/a | n/a | 44 decisions (NOT_GOVERNED 27, ALLOWED 17); executed: escalate PENDING_MEASUREMENT | LOW, none | n/a | n/a / live n/a | n/a | n/a | none | 88 checks, 0 breaching; min MemAvailable 58.03 GiB; max ingress 0.5842333333333333 rps | scenario-specific: F-POD-CRASH (CONTROLLER_RECONCILE) applied but its effect NOT_OBSERVED by the harness -> INVALID; the live loop escalated (LOW escalate, the catalogue's platform self-heal). F01 is a member of DC-1v2, DC-2v2, IC-2v2 and QW-1v2 |
| 3 | F02 | 4850475960537300699 (11 refused) | VALID_EPISODE | n/a | n/a | 38 decisions (ALLOWED 38); executed: none | -, none | n/a | n/a / live n/a | UNAVAILABLE | 4/6 streams scored (6144 windows scored, 3648 abstained) | none | Brain: the latency fault was not detected (live: 29 NO_ACTION_NEEDED, 9 INSUFFICIENT_EVIDENCE, 30 skipped stale; post-seal NO_INCIDENT); scoring-only: with 0 post-seal decisions no scorecard is written and post-seal reports FAILED instead of a scored miss |
| 4 | F05 | 2400123141481802780 (1 refused) | INVALID_EPISODE | n/a | n/a | 0 decisions (); executed: none | -, none | n/a | n/a / live n/a | n/a | n/a | none | 7 checks, 0 breaching; min MemAvailable 58.21 GiB; max ingress 0 rps | infrastructure (world): deploy traffic qualification refused 'Kafka queue-003 predicted 0.0233 records/s, 14 in the 10 min window, 28 needed' (a low-rate world the planner admitted); re-run on a new seed |
| 5 | F05 | 275641344322398976 (7 refused) | INVALID_EPISODE | n/a | n/a | 41 decisions (ALLOWED 41); executed: none | -, none | n/a | n/a / live n/a | n/a | n/a | none | 91 checks, 2 breaching; min MemAvailable 56.68 GiB; max ingress 0.44 rps | infrastructure (host disk): the guard aborted the run at 14:43:15 on its disk floor (11.91 GiB free < 12, 2 consecutive) after the fault had manifested (OBSERVED) and recovered; independent verdict INVALID ('runner ABORTED', 'guard ABORTED'). Before the resize, F07/F08/F09 were also refused at preflight on the disk floor (campaign-20261207T144511Z, T144937Z, T145201Z, no world). Owner resized the disk to 300 GB; F05 re-run on a new seed |
| 6 | F07 | 1720387856706014882 (99 refused) | VALID_EPISODE | yes (75 s) | CORRECT -> CORRECT | 41 decisions (NOT_GOVERNED 21, ALLOWED 20); executed: escalate PENDING_MEASUREMENT | LOW, none | INCONCLUSIVE in Nones after escalate (NOT_APPLICABLE_INCONCLUSIVE, credited False) | PARTIAL / live NOT_CREDITED | UNAVAILABLE | 4/6 streams scored (5888 windows scored, 3496 abstained) | template (provider auto chose the template report: ANTHROPIC_API_KEY i) | 94 checks, 0 breaching; min MemAvailable 52.21 GiB; max ingress 0.36 rps | none. Scoring-only: model agreement NO_TARGET_WINDOWS for every stream (the F07 target is a queue; the per-stream truth maps only service windows), although M1-M4 scored 1403-1541 windows. The live loop escalated (catalogue LOW escalate); recovery INCONCLUSIVE, not credited |
| 7 | F08 | 8620490301121942362 (32 refused) | VALID_EPISODE | yes (52 s) | CORRECT -> CORRECT | 40 decisions (NOT_GOVERNED 21, ALLOWED 19); executed: escalate PENDING_MEASUREMENT | LOW, none | INCONCLUSIVE in Nones after escalate (NOT_APPLICABLE_INCONCLUSIVE, credited False) | PARTIAL / live NOT_CREDITED | UNAVAILABLE | 4/6 streams scored (5888 windows scored, 3496 abstained) | template (provider auto chose the template report: ANTHROPIC_API_KEY i) | 101 checks, 0 breaching; min MemAvailable 50.5 GiB; max ingress 0.4 rps | none. Live loop escalated (LOW); recovery INCONCLUSIVE, not credited |
| 8 | F09 | 1895912800814310679 (27 refused) | VALID_EPISODE | yes (27 s) | CORRECT -> CORRECT | 40 decisions (ALLOWED 40); executed: none | -, none | RECOVERED (by EXPERIMENT_SAFETY_RESTORATION) | PARTIAL / live NO_EXECUTION | UNAVAILABLE | 4/6 streams scored (5888 windows scored, 3496 abstained) | template (provider auto chose the template report: ANTHROPIC_API_KEY i) | 100 checks, 0 breaching; min MemAvailable 57.06 GiB; max ingress 0.48 rps | none. No action recommended; recovered by the experiment's own safety restoration (fault removal) |
| 9 | F05 | 7698729732420368416 (14 refused) | VALID_EPISODE | yes (20 s) | CORRECT -> CORRECT | 40 decisions (ALLOWED 40); executed: none | -, none | RECOVERED (by EXPERIMENT_SAFETY_RESTORATION) | PARTIAL / live NO_EXECUTION | UNAVAILABLE | 4/6 streams scored (5888 windows scored, 3496 abstained) | template (provider auto chose the template report: ANTHROPIC_API_KEY i) | 95 checks, 0 breaching; min MemAvailable 49.69 GiB; max ingress 0.68 rps | none (re-run after the guard disk abort, new seed). No action recommended; recovered when the fault was removed |
| 10 | DC-1v2 | None (None refused) | None | n/a | n/a | 0 decisions (); executed: none | -, none | n/a | n/a / live n/a | n/a | n/a | none | n/a | scenario-specific (planning): no eligible world among 1024 small-sparse candidates: the F02 member's projected cumulative HTTP (e.g. 75040) exceeds 50% of the guard ceiling 120000, or its front door would carry 4-10 rps against the 3.0 rps ceiling (limit 2.00). Ceilings kept (owner decision); reported |
| 11 | DC-2v2 | 4331551300463153646 (0 refused) | INVALID_EPISODE | n/a | n/a | 0 decisions (); executed: none | -, none | n/a | n/a / live n/a | n/a | n/a | none | 5 checks, 0 breaching; min MemAvailable 58.68 GiB; max ingress 0.5154333333333334 rps | infrastructure (world): deploy traffic qualification 'queue queue-002 produced no progress: stream length 3 -> 3' (third occurrence in the cycle: smoke ep-1075d3a9e52721b10001, F05 ep-d9055c0e7903115e5fae, here); not re-run yet |
| 12 | IC-2v2 | None (None refused) | None | n/a | n/a | 0 decisions (); executed: none | -, none | n/a | n/a / live n/a | n/a | n/a | none | n/a | scenario-specific (planning): no eligible world among 2048 candidates (small-sparse and small-dense): the F03 member's projected cumulative HTTP (118440-123480) exceeds 67% of the guard ceiling 120000, or its front door 3-10 rps vs the 3.0 rps ceiling. Ceilings kept; reported |
| 13 | QW-1v2 | 9107098016900223142 (20 refused) | INVALID_EPISODE | n/a | n/a | 40 decisions (ALLOWED 40); executed: none | -, none | n/a | n/a / live n/a | n/a | n/a | none | 95 checks, 0 breaching; min MemAvailable 54.77 GiB; max ingress 1.12 rps | scenario-specific: the F-POD-CRASH member's effect NOT_OBSERVED (CONTROLLER_RECONCILE), as in F01 (row 2); the Kafka consumer slowdown member was OBSERVED -> INVALID. F-POD-CRASH effect detection fails in every episode that has it |

## Scoring-only problems (records kept; to be fixed and the sealed episodes re-scored without rerunning)

| Problem | Evidence | Effect |
|---|---|---|
| Leakage false positive: journal instants coincide with sample timestamps | ep-b16e6b211a6b7908403c: POST-SEAL-LEAKAGE.v2 brainview_hits 11:47:57Z (the backstop deadline, classified grid-aligned) and 11:50:57Z (the recovery deadline) | Evaluator verdict FAIL (LEAKAGE_LEAK_INPUT_VIEW). With the 17 min window both whole-second deadlines fall inside the capture window, so a coincidence with a 5 s scrape sample instant is likely in many episodes. |
| Model agreement has no target windows when the fault target is not a service | F07 ep-abd593e045c0c97c001f: MODEL-AGREEMENT verdict NO_TARGET_WINDOWS for M1-M6 (the target is a queue), although M1-M4 scored 1403-1541 windows | The per-stream agreement is empty for queue faults; map the queue's producer/consumer services as the target. |
| Conformance reads verdicts of other episodes from the persistent governance ledger | ep-b16e6b211a6b7908403c and ep-c298f7b0161668c6e5fa: UNAVAILABLE, "verdict dec-69bb723e746753d7e42108c1 was made under policy 84499f234f30a94b, not the loaded 48f3504aed520312" (dec-69bb... belongs to ep-abe6a6761b761aab1944) | Conformance UNAVAILABLE for every episode after a policy change: it must scope verdicts to the episode before checking their policy. |

## Post-cycle list (owner, 2026-12-07; no action during the cycle)

1. Model agreement: report per stream the agreement split into fault-active windows (detection rate) and healthy windows
   (false-alarm rate), not one combined number.
2. M5-D01 / M5-D02 abstained in the smoke (0/0): record the reason per episode (missing inputs, warm-up, other).
3. Brain fix: anomaly signals graded on the maximum sample over the growing post-onset window flag single bursts on
   low-rate services (smoke F03, ep-b16e6b211a6b7908403c: svc-009 request rate mean 0.95 vs baseline 1.03, max 2.867
   graded STRONG -> spurious POD_CRASH hypotheses, the leader's prior 0.432 -> 0.153, evidence WEAK on later views). Use a
   robust statistic instead of the max; note per scenario whether its root-cause ranking was affected (column "Top
   hypothesis vs truth": IN_TOPK where the leader slipped).
4. Conformance: scope the persistent governance ledger to the episode before checking each verdict's policy (see
   Scoring-only problems); re-score the cycle's sealed episodes.
5. Leakage false positive on whole-second journal deadlines inside the capture window; re-score.

