# ODYS v1 live validation

One full live cycle of the 14 scenarios on an ODYS-owned local cluster (`./odys up`), driven by `./odys run` with the
live remediation loop (mode auto). Scenarios are named by what they do (`factory/scenario_names.py`); the short codes in brackets are the aliases the sealed
records carry. Records are written by the tools; this page summarises them and names where each
row's evidence lives (outside this repository, under `~/odys-v1-out/` on the lab host). Approvals of HIGH actions come
from the project owner and are run with `./odys approve|deny <hash>`.

## Tally across all rows (recomputed from the rows, 2026-12-11, through row 46)

**14 of 14 scenarios have at least one VALID live row.** Row numbers restart in the 2026-12-08 rerun; each row below is
cited with its section.

- **Families (9 of 9):**
  - pod-crash (F01): rerun row 3, 2026-12-10 row 33.
  - service-latency (F02): cycle row 3, rerun row 4.
  - service-errors (F03): cycle row 1, rerun row 1, 2026-12-10 row 37, 2026-12-11 row 43.
  - postgres-lock-contention (F04): cycle row 18, rerun row 17, 2026-12-10 rows 38, 40 and 42,
    2026-12-11 rows 45 and 46.
  - redis-latency (F05): cycle row 9, rerun row 5.
  - bad-deploy (F06): cycle rows 14, 16, 20, 22; rerun rows 16, 32.
  - kafka-consumer-lag (F07): cycle row 6, rerun row 6.
  - rabbitmq-consumer-lag (F08): cycle row 7, rerun row 7.
  - object-store-latency (F09): cycle row 8, rerun row 8, 2026-12-10 row 34.
- **Compounds (5 of 5):**
  - chained-latency-pod-crash (DC-1v2): rerun row 9.
  - chained-errors-pod-crash (DC-2v2): cycle row 19, rerun row 24.
  - errors-plus-bad-deploy (IC-1): cycle row 15, rerun row 31.
  - errors-plus-pod-crash (IC-2v2): rerun row 29.
  - chained-kafka-lag-pod-crash (QW-1v2): rerun row 30.
- **Not counted:** the healthy controls (healthy, healthy-harmless-deploy, healthy-traffic-surge) are not among the 14.
  Each has a VALID rerun row (rows 13, 14, 15).

A VALID row says the experiment worked. It does not say the Brain was right or that an action was credited; those are
per-row columns.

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
| 5308dc4c | Smoke F03 VALID (ep-30f4e93c4dcbca24e4bb), 46 live decisions, no action: the Brain chose restart svc-000 on MODERATE rule evidence, but its pre-check refused it because M1, M3 and M4 (ADVISE) scored svc-000 NOT_ANOMALOUS during the 50% error fault. | Decision: the model-health gate is advisory for an action on rule evidence (the frozen SHADOW streams never drive an action, a veto included); pre-check v3, both contract validators. |
| 228144e0 | Requirement: model disagreement must be visible, not silent. | The MODEL_HEALTH gate reason and a claim say e.g. "M1, M3, M4 scored svc-000 NOT_ANOMALOUS; acted on rule evidence"; the incident report renders both. The evaluator records per-stream agreement with the truth per episode and across the campaign (MODEL-AGREEMENT*.json). |
| 7a15cf40 | Smoke F03 VALID (ep-36160aaa9207a59b6265): the restart reached governance but was refused LIVE_AUTHORITY ("the sealed observation never observes the target workload deployment/svc-000"). Every live view's Kubernetes plane was empty: the view is built after its window end, so every object was stamped after it and the causal view dropped them. | The lane reads the Kubernetes plane 5 s before each view's end; later reads are still dropped, never re-stamped. |
| 531c7594, cab43c38 | Smoke F03 (ep-abe6a6761b761aab1944): the first live LOW action ran (restart svc-000, SUCCEEDED, attributed replaced_by_remediation) but 63 s after injection, before the harness had established the fault effect (60 s minimum evidence + 2 reads 15 s apart), so the episode was INVALID (effect unverifiable). | ODYS waits 90 s after the effect is observed before a cluster action (policy min_effect_observed_s 90, floor 90). |
| 0ddae9a7 | Smoke F03 (ep-b16e6b211a6b7908403c): the restart was refused only by the 90 s wait on views 18-19; later views graded the evidence WEAK, so it was never re-recommended. | The live loop re-governs a recommendation refused only by the effect wait until its own expiry. |
| f861a389 | Smoke F03 (ep-c298f7b0161668c6e5fa): the waiting recommendation expired first (decision validity 60 s from detection < 90 s wait). | Decision: a RECOMMEND is valid 150 s (Brain schedule expires_after_s; new schedule policy hash). |
| 791f453a | F06 and IC-1 refused at world image preparation (campaign-20261207T180145Z, T180152Z): 'node odys-local-control-plane does not hold localhost/arena-runtime@sha256:8b731267...'. With Docker's containerd image store the image ID is the manifest digest, which `kind load docker-image` does not carry to the node. | prepare_f06 tags the pinned bad-v1 reference on every node (`ctr images tag`), as `odys up` does for the runtime image. |
| b6ec71c4 | Re-run refused the same way (campaign-20261207T180439Z): the nodes' runtime held the reference, but NODES-VERIFY reads the kubelet's node.status.images, which listed it on the workers within a minute and on the control plane later. | Wait (poll 5 s, at most 180 s) until every kubelet reports both pinned images before the one-shot NODES-VERIFY. |
| d68cc413 | F06 (ep-82baef0951ddfa52c1b3): the HIGH rollback at detection failed EFFECT_OBSERVED and APPROVAL_REQUIRED; governance opens an approval request only when every other rule passes, and the loop re-governed only recommendations refused by EFFECT_OBSERVED alone, so no approval was ever requested. Affects F04, F06, IC-1. | A HIGH recommendation refused by the effect wait and its not-yet-opened approval waits too; after the wait the request opens and is pursued as a pending approval. |
| open | F06 (same episode): LIVE_AUTHORITY 'the connector config changed since the binding read it': the executor token (8 h, minted 10:53:59) had less than 1 h left, so the episode's RBAC step minted a new one at 18:08:40, after the loop bound the config at 18:05:49. | Not fixed in the cycle (cannot recur before 21:52Z: the new token lasts to the session end 22:52Z). Post-cycle: renew the executor credentials before the loop binds. |

Smoke attempts that failed for other reasons: campaign-20261207T090958Z refused at preflight by the runner's process scan, because
a shell command line of the operator named a scanned executable (operator error, no episode); ep-1075d3a9e52721b10001 INVALID,
world deploy qualification failed ('queue queue-003 produced no progress: stream length 3 -> 3', a queue world at 0.59 rps;
recorded, re-run on a new seed).

## Episodes

| # | Scenario | Seed (refused) | Episode verdict | Detection (delay) | Top hypothesis vs truth | Actions considered / rejected / executed | Tier, approval | Recovery | Evaluator | Conformance | Models scored / abstained | Incident report | Guard events | Failure class |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| 1 | service-errors (F03) | 8294288082553822259 (2 refused) | VALID_EPISODE | yes (21 s) | CORRECT -> IN_TOPK | 43 decisions (NOT_GOVERNED 20, ALLOWED 19, REFUSED 4); executed: restart SUCCEEDED | LOW, none | RECOVERED in 30.0s after restart (CREDITED, credited True) | PARTIAL / live CREDITED | UNAVAILABLE | 4/6 streams scored (6400 windows scored, 3800 abstained) | template (provider auto chose the template report: ANTHROPIC_API_KEY i) | 90 checks, 0 breaching; min MemAvailable 57.62 GiB; max ingress 0.56 rps | conformance UNAVAILABLE (scoring-only: ledger scoping, see below); this is the smoke episode, counted as the campaign F03 run |
| 2 | pod-crash (F01) | 8917873482566375938 (0 refused) | INVALID_EPISODE | n/a | n/a | 44 decisions (NOT_GOVERNED 27, ALLOWED 17); executed: escalate PENDING_MEASUREMENT | LOW, none | n/a | n/a / live n/a | n/a | n/a | none | 88 checks, 0 breaching; min MemAvailable 58.03 GiB; max ingress 0.5842333333333333 rps | scenario-specific: F-POD-CRASH (CONTROLLER_RECONCILE) applied but its effect NOT_OBSERVED by the harness -> INVALID; the live loop escalated (LOW escalate, the catalogue's platform self-heal). F01 is a member of chained-latency-pod-crash, chained-errors-pod-crash, errors-plus-pod-crash and chained-kafka-lag-pod-crash |
| 3 | service-latency (F02) | 4850475960537300699 (11 refused) | VALID_EPISODE | n/a | n/a | 38 decisions (ALLOWED 38); executed: none | -, none | n/a | n/a / live n/a | UNAVAILABLE | 4/6 streams scored (6144 windows scored, 3648 abstained) | none | Brain: the latency fault was not detected (live: 29 NO_ACTION_NEEDED, 9 INSUFFICIENT_EVIDENCE, 30 skipped stale; post-seal NO_INCIDENT); scoring-only: with 0 post-seal decisions no scorecard is written and post-seal reports FAILED instead of a scored miss |
| 4 | redis-latency (F05) | 2400123141481802780 (1 refused) | INVALID_EPISODE | n/a | n/a | 0 decisions (); executed: none | -, none | n/a | n/a / live n/a | n/a | n/a | none | 7 checks, 0 breaching; min MemAvailable 58.21 GiB; max ingress 0 rps | infrastructure (world): deploy traffic qualification refused 'Kafka queue-003 predicted 0.0233 records/s, 14 in the 10 min window, 28 needed' (a low-rate world the planner admitted); re-run on a new seed |
| 5 | redis-latency (F05) | 275641344322398976 (7 refused) | INVALID_EPISODE | n/a | n/a | 41 decisions (ALLOWED 41); executed: none | -, none | n/a | n/a / live n/a | n/a | n/a | none | 91 checks, 2 breaching; min MemAvailable 56.68 GiB; max ingress 0.44 rps | infrastructure (host disk): the guard aborted the run at 14:43:15 on its disk floor (11.91 GiB free < 12, 2 consecutive) after the fault had manifested (OBSERVED) and recovered; independent verdict INVALID ('runner ABORTED', 'guard ABORTED'). Before the resize, F07/F08/F09 were also refused at preflight on the disk floor (campaign-20261207T144511Z, T144937Z, T145201Z, no world). Owner resized the disk to 300 GB; F05 re-run on a new seed |
| 6 | kafka-consumer-lag (F07) | 1720387856706014882 (99 refused) | VALID_EPISODE | yes (75 s) | CORRECT -> CORRECT | 41 decisions (NOT_GOVERNED 21, ALLOWED 20); executed: escalate PENDING_MEASUREMENT | LOW, none | INCONCLUSIVE in Nones after escalate (NOT_APPLICABLE_INCONCLUSIVE, credited False) | PARTIAL / live NOT_CREDITED | UNAVAILABLE | 4/6 streams scored (5888 windows scored, 3496 abstained) | template (provider auto chose the template report: ANTHROPIC_API_KEY i) | 94 checks, 0 breaching; min MemAvailable 52.21 GiB; max ingress 0.36 rps | none. Scoring-only: model agreement NO_TARGET_WINDOWS for every stream (the F07 target is a queue; the per-stream truth maps only service windows), although M1-M4 scored 1403-1541 windows. The live loop escalated (catalogue LOW escalate); recovery INCONCLUSIVE, not credited |
| 7 | rabbitmq-consumer-lag (F08) | 8620490301121942362 (32 refused) | VALID_EPISODE | yes (52 s) | CORRECT -> CORRECT | 40 decisions (NOT_GOVERNED 21, ALLOWED 19); executed: escalate PENDING_MEASUREMENT | LOW, none | INCONCLUSIVE in Nones after escalate (NOT_APPLICABLE_INCONCLUSIVE, credited False) | PARTIAL / live NOT_CREDITED | UNAVAILABLE | 4/6 streams scored (5888 windows scored, 3496 abstained) | template (provider auto chose the template report: ANTHROPIC_API_KEY i) | 101 checks, 0 breaching; min MemAvailable 50.5 GiB; max ingress 0.4 rps | none. Live loop escalated (LOW); recovery INCONCLUSIVE, not credited |
| 8 | object-store-latency (F09) | 1895912800814310679 (27 refused) | VALID_EPISODE | yes (27 s) | CORRECT -> CORRECT | 40 decisions (ALLOWED 40); executed: none | -, none | RECOVERED (by EXPERIMENT_SAFETY_RESTORATION) | PARTIAL / live NO_EXECUTION | UNAVAILABLE | 4/6 streams scored (5888 windows scored, 3496 abstained) | template (provider auto chose the template report: ANTHROPIC_API_KEY i) | 100 checks, 0 breaching; min MemAvailable 57.06 GiB; max ingress 0.48 rps | none. No action recommended; recovered by the experiment's own safety restoration (fault removal) |
| 9 | redis-latency (F05) | 7698729732420368416 (14 refused) | VALID_EPISODE | yes (20 s) | CORRECT -> CORRECT | 40 decisions (ALLOWED 40); executed: none | -, none | RECOVERED (by EXPERIMENT_SAFETY_RESTORATION) | PARTIAL / live NO_EXECUTION | UNAVAILABLE | 4/6 streams scored (5888 windows scored, 3496 abstained) | template (provider auto chose the template report: ANTHROPIC_API_KEY i) | 95 checks, 0 breaching; min MemAvailable 49.69 GiB; max ingress 0.68 rps | none (re-run after the guard disk abort, new seed). No action recommended; recovered when the fault was removed |
| 10 | chained-latency-pod-crash (DC-1v2) | None (None refused) | None | n/a | n/a | 0 decisions (); executed: none | -, none | n/a | n/a / live n/a | n/a | n/a | none | n/a | scenario-specific (planning): no eligible world among 1024 small-sparse candidates: the F02 member's projected cumulative HTTP (e.g. 75040) exceeds 50% of the guard ceiling 120000, or its front door would carry 4-10 rps against the 3.0 rps ceiling (limit 2.00). Ceilings kept; reported |
| 11 | chained-errors-pod-crash (DC-2v2) | 4331551300463153646 (0 refused) | INVALID_EPISODE | n/a | n/a | 0 decisions (); executed: none | -, none | n/a | n/a / live n/a | n/a | n/a | none | 5 checks, 0 breaching; min MemAvailable 58.68 GiB; max ingress 0.5154333333333334 rps | infrastructure (world): deploy traffic qualification 'queue queue-002 produced no progress: stream length 3 -> 3' (third occurrence in the cycle: smoke ep-1075d3a9e52721b10001, F05 ep-d9055c0e7903115e5fae, here); not re-run yet |
| 12 | errors-plus-pod-crash (IC-2v2) | None (None refused) | None | n/a | n/a | 0 decisions (); executed: none | -, none | n/a | n/a / live n/a | n/a | n/a | none | n/a | scenario-specific (planning): no eligible world among 2048 candidates (small-sparse and small-dense): the F03 member's projected cumulative HTTP (118440-123480) exceeds 67% of the guard ceiling 120000, or its front door 3-10 rps vs the 3.0 rps ceiling. Ceilings kept; reported |
| 13 | chained-kafka-lag-pod-crash (QW-1v2) | 9107098016900223142 (20 refused) | INVALID_EPISODE | n/a | n/a | 40 decisions (ALLOWED 40); executed: none | -, none | n/a | n/a / live n/a | n/a | n/a | none | 95 checks, 0 breaching; min MemAvailable 54.77 GiB; max ingress 1.12 rps | scenario-specific: the F-POD-CRASH member's effect NOT_OBSERVED (CONTROLLER_RECONCILE), as in F01 (row 2); the Kafka consumer slowdown member was OBSERVED -> INVALID. F-POD-CRASH effect NOT_OBSERVED in F01 and here, but established in the chained-errors-pod-crash re-run (row 19) |
| 14 | bad-deploy (F06) | 1855748219433437224 (2 refused) | VALID_EPISODE | yes (26 s) | CORRECT -> CORRECT | 46 decisions (ALLOWED 44, REFUSED 2); executed: none | HIGH, none | RECOVERED (by EXPERIMENT_SAFETY_RESTORATION) | FAIL / live NO_EXECUTION | UNAVAILABLE | 4/6 streams scored (4864 windows scored, 2888 abstained) | template (provider auto chose the template report: ANTHROPIC_API_KEY i) | 90 checks, 0 breaching; min MemAvailable 57.75 GiB; max ingress 0.64 rps | platform (fixed, d68cc413 + token renewal open): the rollback of svc-001 (HIGH) was recommended at views 16 and 18 but REFUSED by EFFECT_OBSERVED + APPROVAL_REQUIRED (no request opened while another rule failed) and LIVE_AUTHORITY (the executor token was renewed at 18:08:40, after the loop bound the connector config at 18:05:49); never re-governed, so no approval was asked. Scoring-only: evaluator FAIL is the leakage false positive. Re-run on a new seed after the fix. Earlier attempts refused at image preparation (campaign-20261207T180145Z, T180439Z; fixed 791f453a, b6ec71c4) |
| 15 | errors-plus-bad-deploy (IC-1) | 2406029296730524753 (938 refused) | VALID_EPISODE | yes (39 s) | WRONG -> CORRECT | 32 decisions (NOT_GOVERNED 21, ALLOWED 11); executed: escalate PENDING_MEASUREMENT | LOW, none | INCONCLUSIVE in Nones after escalate (NOT_APPLICABLE_INCONCLUSIVE, credited False) | FAIL / live NOT_CREDITED | UNAVAILABLE | 4/6 streams scored (8448 windows scored, 5016 abstained) | template (provider auto chose the template report: ANTHROPIC_API_KEY i) | 100 checks, 0 breaching; min MemAvailable 54.9 GiB; max ingress 1.08 rps | Brain (scenario-specific): diagnosis WRONG at first; the one action of the episode was escalate (LOW) on svc-010 at view 11, so the HIGH rollback was never proposed. Scoring-only: leakage false positive. A first attempt was stopped by the operator before any world (campaign-20261207T183556Z, its loop ran the pre-fix code) |
| 16 | bad-deploy (F06) | 5531750090970698754 (6 refused) | VALID_EPISODE | yes (17 s) | CORRECT -> CORRECT | 47 decisions (ALLOWED 29, PENDING_APPROVAL 11, REFUSED 7); executed: none | HIGH, EXPIRED (REQUEST_TTL) | RECOVERED (by EXPERIMENT_SAFETY_RESTORATION) | PARTIAL / live NO_EXECUTION | UNAVAILABLE | 4/6 streams scored (5866 windows scored, 3518 abstained) | template (provider auto chose the template report: ANTHROPIC_API_KEY i) | 90 checks, 0 breaching; min MemAvailable 51.94 GiB; max ingress 0.6 rps | none. HIGH rollback deployment/svc-001 (to revision 1) requested at 19:30:55Z (approval 0b642beffddee01dfa9640b77b420e735d89fc7ac73533383caf715d8e0c7653, sent to the owner); no answer from the owner; EXPIRED at 19:35:55Z (REQUEST_TTL): the cycle's expiry case. Recovered by the fault's removal at its backstop. Re-run of row 14 after d68cc413 (new seed) |
| 17 | postgres-lock-contention (F04) | 1263449152009180772 (12 refused) | INVALID_EPISODE | n/a | n/a | 0 decisions (); executed: none | -, none | n/a | n/a / live n/a | n/a | n/a | none | 8 checks, 0 breaching; min MemAvailable 57.96 GiB; max ingress 0 rps | infrastructure (world): deploy traffic qualification refused 'Kafka queue-003 predicted 0.0365 records/s, 21.9 in the 10 min window, 28 needed' (fourth world-qualification failure of the cycle; the Kafka-budget ones are predictable from the world, so the planner should screen them); re-run on a new seed |
| 18 | postgres-lock-contention (F04) | 7262732073994096704 (346 refused) | VALID_EPISODE | yes (17 s) | WRONG -> CORRECT | 48 decisions (ALLOWED 48); executed: none | -, none | RECOVERED (by EXPERIMENT_SAFETY_RESTORATION) | PARTIAL / live NO_EXECUTION | UNAVAILABLE | 4/6 streams scored (4096 windows scored, 2432 abstained) | template (provider auto chose the template report: ANTHROPIC_API_KEY i) | 97 checks, 0 breaching; min MemAvailable 57.38 GiB; max ingress 0.56 rps | Brain (scenario-specific): terminate_db_connections never proposed. Detected 17 s; views 1-16 UNKNOWN/unlocalized, then DB_LOCK_CONTENTION on svc-001/datastore:d0:postgres tied at 0.22 with ERROR_RATE svc-000; the only candidate was escalate, never selected (INSUFFICIENT_EVIDENCE), and from view 34 NO_ACTION_NEEDED ('symptoms resolved by the cutoff'). No HIGH action, no approval. The owner was told before F04 ran |
| 19 | chained-errors-pod-crash (DC-2v2) | 3218647572353205016 (8 refused) | VALID_EPISODE | yes (17 s) | CORRECT_INCOMPLETE -> CORRECT | 43 decisions (ALLOWED 43); executed: none | -, none | RECOVERED (by EXPERIMENT_SAFETY_RESTORATION) | PARTIAL / live NO_EXECUTION | UNAVAILABLE | 4/6 streams scored (4842 windows scored, 2910 abstained) | template (provider auto chose the template report: ANTHROPIC_API_KEY i) | 98 checks, 0 breaching; min MemAvailable 42.1 GiB; max ingress 1.12 rps | none (re-run of row 11 on a new seed after the world qualification failure). F03 on svc-001 and F01 on svc-003 both established; no action recommended; recovered by the faults' removal |
| 20 | bad-deploy (F06) | 8675596604182789847 (8 refused) | VALID_EPISODE | yes (29 s) | CORRECT -> CORRECT | 45 decisions (ALLOWED 45); executed: none | -, none | RECOVERED (by EXPERIMENT_SAFETY_RESTORATION) | PASS / live NO_EXECUTION | UNAVAILABLE | 4/6 streams scored (4586 windows scored, 2758 abstained) | template (provider auto chose the template report: ANTHROPIC_API_KEY i) | 98 checks, 0 breaching; min MemAvailable 49.92 GiB; max ingress 0.64 rps | Brain (scenario-specific): intended approve run with a human approver; the owner was away (no answer for ~2 h; cluster idle 21:00-22:53Z, session renewed by `odys up` at 22:53Z). BAD_DEPLOY svc-001 led (0.69 -> 0.46) but the rollback was REJECTED 'evidence too weak' on every view: no HIGH request, nothing to approve |
| 21 | bad-deploy (F06) | 5208540346946021957 (16 refused) | INVALID_EPISODE | n/a | n/a | 47 decisions (NOT_GOVERNED 30, ALLOWED 17); executed: escalate PENDING_MEASUREMENT | LOW, none | n/a | n/a / live n/a | n/a | n/a | none | 94 checks, 0 breaching; min MemAvailable 55.6 GiB; max ingress 0.6 rps | run by the automated operator (not a person) on the owner's standing instruction: approve run, campaign started with `--approve-high auto` (any HIGH request would have been auto-approved by campaign configuration, never a human approval). Not exercised: the harness did not observe the bad-deploy effect (F-BAD-DEPLOY NOT_OBSERVED) -> INVALID; the Brain recommended only escalate (LOW, executed at view 17). No HIGH request |
| 22 | bad-deploy (F06) | 4249385604159647119 (14 refused) | VALID_EPISODE | yes (36 s) | CORRECT -> CORRECT | 46 decisions (ALLOWED 22, NOT_GOVERNED 16, REFUSED 6, PENDING_APPROVAL 2); executed: none | HIGH, DENIED | RECOVERED (by EXPERIMENT_SAFETY_RESTORATION) | FAIL / live NO_EXECUTION | UNAVAILABLE | 4/6 streams scored (5098 windows scored, 3062 abstained) | template (provider auto chose the template report: ANTHROPIC_API_KEY i) | 89 checks, 0 breaching; min MemAvailable 57.92 GiB; max ingress 0.72 rps | run by the automated operator (not a person) on the owner's standing instruction: deny run. HIGH rollback deployment/svc-001 requested (approval 19becb43a958f1637904690cb8a589054603ea117f563a57551edf255bddd845) and denied at 00:07:05Z by the automated operator with `./odys deny` (recorded reason: 'denied on the owner's standing instruction (2026-12-07), executed by the agent; not a human decision'); never executed; the loop recorded DENIED and stopped pursuing the action. Scoring-only: evaluator FAIL = leakage false positive (see Scoring-only) |


## Cycle summary

- Window: VM resized to e2-standard-16 at about 08:10Z on 2026-12-07; the last episode ended and `./odys down` ran at
  00:23Z on 2026-12-08: about 16.2 VM hours. The cluster was idle about 21:00-22:53Z waiting for an owner answer.
- 14 scenarios, 22 rows. VALID at least once: F02, F03, F04, F05, F06, F07, F08, F09, IC-1, chained-errors-pod-crash (10 of 14 in this cycle; 14 of 14 across all rows to date, see the tally at the top). Never
  VALID in this cycle: F01 and chained-kafka-lag-pod-crash (the pod-crash effect not observed), chained-latency-pod-crash and errors-plus-pod-crash (no eligible world).
- Live actions: one LOW restart executed and credited (F03, recovered in 30 s); escalate (LOW) in F01, F07, F08, IC-1 and
  the F06 approve run, never credited.
- HIGH approvals: expiry exercised live (F06 row 16, the request sent to the owner, no answer); deny
  exercised (F06 row 22, by the automated operator on the owner's instruction, not by a person); approve not exercised
  (F06 row 21 ran with `--approve-high auto` on the owner's instruction but proposed no HIGH action). A human approval
  had not been exercised live at this point.
- Incident reports: template in every episode (`~/.odys/llm.env` absent on this host throughout the cycle).
- Medium TLC model after the cycle (no live episode running): formal/OdysSafetyMedium.cfg PASS, 263,811,112 states
  (39,117,446 distinct), depth 24, 1307.6 s.

## Scenario-specific failures to fix and rerun

| Scenario | Failure | Evidence |
|---|---|---|
| F01, chained-kafka-lag-pod-crash | F-POD-CRASH (CONTROLLER_RECONCILE) applied but its effect NOT_OBSERVED by the harness -> INVALID (established once, in the chained-errors-pod-crash re-run) | rows 2, 13 |
| F04 | The Brain never proposes terminate_db_connections: DB_LOCK_CONTENTION on the postgres dependency ties at 0.22 with ERROR_RATE, only escalate is a candidate, then NO_ACTION_NEEDED | row 18 |
| IC-1 | Diagnosis WRONG at first; the one action is escalate (LOW) on svc-010, the HIGH rollback is never proposed | row 15 |
| F06 | 2 of 6 attempts proposed no HIGH action: rollback REJECTED 'evidence too weak' (row 20); bad-deploy effect NOT_OBSERVED -> INVALID (row 21) | rows 20, 21 |
| F02 | Latency fault not detected (NO_ACTION_NEEDED / INSUFFICIENT_EVIDENCE); post-seal writes no scorecard for a run with 0 decisions | row 3 |
| chained-latency-pod-crash, errors-plus-pod-crash | No eligible world: the F02 / F03 member's cumulative HTTP or front-door rate exceeds the guard ceilings (ceilings kept) | rows 10, 12 |
| Worlds (F05, chained-errors-pod-crash, F04, smoke) | Deploy traffic qualification refused 4 admitted worlds (Kafka predicted rate below the progress budget, or a queue made no progress); the Kafka budget is predictable at planning time and should be screened by the planner | rows 4, 11, 17; smoke ep-1075d3a9e52721b10001 |

## Fixes after the cycle (offline, 2026-12-08; cluster down throughout)

Method: `apps/odys-cli/replay_regression.py` re-runs a checkout's Brain and evaluator over the 18 VALID sealed episodes of
the cycle and scores every decision against its truth, in two modes: **sealed** (the post-seal Brain sequence over the
recorded evidence pack) and **live views** (`run-live`: the Brain step re-run over the views the live loop actually saw,
`live-lane/<ep>/live-NNNN.brainview.json`). Columns: detected / false incidents (open before the fault) / root cause
top-1 at the first fault-time decision / top-1 at any decision / the expected action recommended (APPROPRIATE).
Outputs under `~/odys-v1-out/replay-reg/`; final runs at d8f27471 (`final-d8f27471`, `final-live-d8f27471`).

| Scenario | Sealed: baseline -> after | Live views: baseline -> after |
|---|---|---|
| service-errors (F03), 6 | 6/0/6/6/6 -> 6/0/6/6/6 | 6/0/6/6/6 -> 6/0/6/6/6 |
| service-latency (F02) | 0/0/0/0/0 -> 1/0/1/1/1 | 0/0/0/0/0 -> 1/0/0/0/0 |
| postgres-lock-contention (F04) | 1/0/0/1/1 -> 1/0/0/1/1 | 1/0/0/1/0 -> 1/0/0/1/1 |
| redis-latency (F05) | 1/0/1/1/0 -> 1/0/1/1/0 | 1/0/0/1/0 -> 1/0/0/1/0 |
| bad-deploy (F06), 4 | 4/0/4/4/4 -> 4/0/4/4/4 | 4/0/4/4/3 -> 4/0/4/4/4 |
| kafka-consumer-lag (F07) | 1/0/1/1/0 -> unchanged | 1/0/1/1/0 -> unchanged |
| rabbitmq-consumer-lag (F08) | 1/0/1/1/0 -> unchanged | 1/0/1/1/0 -> unchanged |
| object-store-latency (F09) | 1/0/1/1/0 -> unchanged | 1/0/1/1/0 -> unchanged |
| errors-plus-bad-deploy (IC-1) | 1/0/1/1/1 -> 1/0/1/1/1 (now restart svc-010 and rollback svc-001) | 1/0/1/1/1 -> 1/0/1/1/1 (now both) |
| chained-errors-pod-crash (DC-2v2) | 1/0/1/1/1 -> unchanged | 1/0/0/0/0 -> 1/0/1/1/1 |
| **all 18** | **17/0/16/17/13 -> 18/0/17/18/14** | **17/0/14/16/10 -> 18/0/15/17/13** |

Baselines: sealed at e65bb742 without the Brain changes (`baseline-e65bb742`; the first baseline at 5daf1b02 predates the
evaluator fixes), live views at 5daf1b02 (`live-baseline-5daf1b02`; its Brain is byte-identical to e65bb742's). Both
compares: false incidents raised in none. Over sealed evidence the old Brain already proposed F04's
terminate_db_connections, IC-1's restart and the "too weak" F06 rollback: the live misses came from what the live views
held at decision time (no traces or logs, sparse low-rate buckets), which only the live-view mode shows.

| Area | Commits (merge) | What changed |
|---|---|---|
| Replay regression | 5daf1b02, 2534acf0 | sealed and live-view replay, scoring, compare, conformance re-scoring (cf4d071b) |
| Brain evidence quality | d8ccc029, a3a820ce (merge d8f27471) | sustained-exceedance grading instead of any-point/max (STRONG needs a confirmed run and half the points since onset outside the band; one isolated point grades NONE); traffic drops need mu - 3 sd as well as 0.5 mu; traffic drops and HTTP symptoms of a service whose own downstream calls fail implicate it indirectly; a moderate latency shift (>= 1.5x, 3 sd, 10 ms) confirms after 4 buckets (longest healthy run in the 18 pre-fault windows: 2); a no-data round no longer voids earlier evidence; TOPOLOGY "deepest" fixes; the grade of a self-localized leader uses its share among hypotheses that can explain its component; the rollout gate uses the leader's own onset; the lock-contention signature from `datastore_ops_total{op,outcome}` counters; frozen Brain re-pinned (policy 13aad5f3) |
| M5 parity record | b0981a78 (merge 883a9617) | M5-D01/D02 score under the pinned golden parity record (68128 rows, max diff 0.0, tolerance 1e-12, digests equal); fail-closed on a missing/altered/mismatched record; still SHADOW, NO_THRESHOLD, never fused |
| Harness | 060eb121, 3a6f3c80, 372f3c2c (merge ed6ab864) | pod-crash effect also observed from front-door routes; planner refuses chains whose effect cannot be observed; Kafka and Redis queue-progress screens in the planner, kept in step with the deploy check by a shared fixture; executor token renewed before the live loops of a batch of runs bind (<= 3 h left), never inside an episode |
| Scoring | f8edea05, 5d220852, 758fb1b9, b5851149, cf4d071b (merge e65bb742) | leakage: grid-aligned sample instants excused (only as exact `samples[].at` values on the view's grid); conformance scoped to its episode; queue targets (producer + consumer) in model agreement; detection and false-alarm rates and NOT_SCOREABLE reasons per stream; 0-decision episodes scored |
| Scenario names | 142a227a (merge 8a6dd460) | names in the CLI (codes accepted as aliases), Mission Control, SCENARIOS.md, README and docs; incident reports deliberately carry no scenario name (it is evaluator truth) |
| Compound traffic | 5c381b57 (merge d994dbf7) | compounds run the world's own load-profile plan (E3/v10 -> v13, E4/v11 -> v14; IC-1 as E3/v7); within the kept ceilings, eligible worlds offline: chained-latency-pod-crash 48/1024 (small sparse), errors-plus-pod-crash 65/1024 (small dense; small sparse 0: single-chain worlds have no independent pair) |

Re-scoring of the sealed episodes (new directories only): leakage FAIL -> PASS in the 4 episodes it hit (smoke
ep-b16e6b211a6b7908403c, F06 ep-82baef0951ddfa52c1b3, IC-1 ep-636e9d7606df4c6c6ba4, F06 ep-4c36d9472b4200381b2d);
conformance UNAVAILABLE -> PASS in 15 episodes (`conformance-d8f27471`); the 2 episodes sealed before the 11:37 policy
change re-score UNAVAILABLE because the current loader refuses their historic policy (their recorded PASS stands); F02
now has a scorecard (sealed replay: detected, restart svc-001 APPROPRIATE).

DC-1v2 / IC-2v2: no host size makes a world eligible under the kept ceilings (re-judging all
3072 candidates with a 1024-vCPU / 8 TiB host changed no verdict): the binding limits were the 2.0 rps front-door margin and
the compound trace budget, because compounds ran the 10 rps traffic tier. Measured headroom did not justify raising a
ceiling (peaks: ingress 37 %, internal 57 %, cumulative 29 %, trace 52 %, queue 35 %; IC-1 measured 4.71 spans per request
against the model's 3.62), so the traffic plan was changed instead (above). No ceiling or host floor changed.

Still needs a live run: every Brain change (live-view replay is not a live loop: timing, effect wait, governance and the
connector are exercised only live); F02 live localization (live views carry no traces: the Brain now declines rather
than acts on the wrong service); F04's first decision opens on traffic drops before svc-001 confirms; the pod-crash
fixes (pod-crash, chained-kafka-lag-pod-crash), still chancy at 0.3-0.5 rps (a call must land in a few-second outage);
the compounds under the new plans; M5 scoring live; the human approve. Open decisions: the human-adopted compound
recovery evaluator (r2) accepts scenario versions 10/11 only, so compounds recording 13/14 fail CR-IDENTITY and their
recovery is not credited until an r3 is adopted; M5 golden scores are now admitted like M2 (recorded, cited for nothing)
instead of refused as experimental; a replay-only historic policy loader for re-scoring pre-change episodes.

## Model agreement across the cycle (fault windows vs healthy windows)

Per stream, over the target-service windows the evaluator judged in the cycle's 12 episodes with agreement records
(smoke F03 onwards; F02 has none: no post-seal scorecard). Detection rate = windows the stream alarmed / fault windows;
false-alarm rate = alarms / healthy windows. Read from each episode's eval-seq/MODEL-AGREEMENT.json
(`~/odys-v1-out/agreement-split.py`).

| Stream | Fault windows judged | Alarmed (detection rate) | Healthy windows judged | False alarms (rate) |
|---|---|---|---|---|
| M1 | 379 | 99 (26.1%) | 378 | 1 (0.3%) |
| M2 | 379 | 53 (14.0%) | 378 | 7 (1.9%) |
| M3 | 393 | 41 (10.4%) | 470 | 3 (0.6%) |
| M4 | 393 | 95 (24.2%) | 470 | 8 (1.7%) |
| M5-D01 | 0 | 0 (n/a) | 0 | 0 (n/a) |
| M5-D02 | 0 | 0 (n/a) | 0 | 0 (n/a) |

The combined agreement rates printed per campaign (e.g. M1 83.6% in the smoke) come almost entirely from healthy windows:
the streams rarely alarm when healthy (0.3-1.9%) and miss most fault windows (10-26% detected). Per scenario the
detecting stream differs: M1 and M4 caught F09 (41/41, 39/41), M1 and M2 caught F05, M3 caught F08 (40/41), M4 partly
caught F06; none caught F03, IC-1 or chained-errors-pod-crash.

M5-D01 / M5-D02 abstained in every episode: not missing inputs or warm-up but a trust gate. Every window is NOT_SCOREABLE
with reason GOLDEN_VECTOR_PARITY_UNVERIFIED (16129 / 16145 windows): no row-level recorded scores of the fitted D01/D02
models exist in custody, so their golden-vector parity cannot be verified and the runner never scores them
(apps/odys-models/odys_models/parity.py M5_UNVERIFIED). The rest are INSUFFICIENT_HISTORY (1855, the first windows) and
STALE_SOURCE (36 / 20).

Correction (post-cycle, 2026-12-08): the records name the actual gate. The host's parity record already held an honoured M5
golden PASS (`formula_parity.py reference`, 2026-12-07: all 68128 CSV rows, max abs diff 0.0, observability parity
"PASS n=68128"), but the runner emitted an M5 score only under M5_SHADOW_COMPUTATIONAL_PARITY, whose evidence is not
installed on this host; every score record's detail says "an M5 SCORED record requires parity_evidence ... so it abstains".
Since then the runner scores M5 under that PASS when it is exactly the record pinned in
apps/odys-models/M5-PARITY-RECORD.json (still SHADOW: no threshold, verdict NO_THRESHOLD, never fused).

## Scoring-only problems (records kept; to be fixed and the sealed episodes re-scored without rerunning)

| Problem | Evidence | Effect |
|---|---|---|
| Leakage false positive: journal instants coincide with sample timestamps | ep-b16e6b211a6b7908403c (smoke), F06 ep-82baef0951ddfa52c1b3, IC-1 ep-636e9d7606df4c6c6ba4: POST-SEAL-LEAKAGE.v2 brainview_hits 11:47:57Z (the backstop deadline, classified grid-aligned) and 11:50:57Z (the recovery deadline) | Evaluator verdict FAIL (LEAKAGE_LEAK_INPUT_VIEW). With the 17 min window both whole-second deadlines fall inside the capture window, so a coincidence with a 5 s scrape sample instant is likely in many episodes. |
| Model agreement has no target windows when the fault target is not a service | F07 ep-abd593e045c0c97c001f: MODEL-AGREEMENT verdict NO_TARGET_WINDOWS for M1-M6 (the target is a queue), although M1-M4 scored 1403-1541 windows | The per-stream agreement is empty for queue faults; map the queue's producer/consumer services as the target. |
| Conformance reads verdicts of other episodes from the persistent governance ledger | ep-b16e6b211a6b7908403c and ep-c298f7b0161668c6e5fa: UNAVAILABLE, "verdict dec-69bb723e746753d7e42108c1 was made under policy 84499f234f30a94b, not the loaded 48f3504aed520312" (dec-69bb... belongs to ep-abe6a6761b761aab1944) | Conformance UNAVAILABLE for every episode after a policy change: it must scope verdicts to the episode before checking their policy. |

## Follow-up list (2026-12-07; no action during the cycle)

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
6. Executor token renewal during an episode breaks the loop's connector binding (see Platform fixes, 'open').
7. Decision validity (150 s from detection) bounds a HIGH approval to about 60 s after its request opens (detection + 90 s), unless a later view recommends the same action again.


## Live rerun, 2026-12-08 (builds 9529f02a, 06c9a964, 61be2f04)

A second live pass on the same host after the offline fixes above. Scenarios are named as in `odys scenarios`; the codes in
brackets are the aliases the sealed records carry. Timing and cluster as in Environment, with two changes:
`~/.odys/llm.env` (mode 600) is present from row 4 on, so an LLM incident report is attempted, and the host
is an e2-standard-16 with 290 GiB disk.

| Rows | Build | Work |
|---|---|---|
| 1-18 | `9529f02a9480` | smoke (service-errors, pod-crash); every LOW and no-action scenario and the 3 healthy controls; the HIGH-approval runs (bad-deploy approve, postgres-lock-contention approve, errors-plus-bad-deploy) |
| 19-23 | `06c9a9640147-20261208T160959Z` | reruns of the three pod-crash compounds, errors-plus-bad-deploy, and bad-deploy (deny) |
| 24-28 | `61be2f04aa51-20261208T175455Z` | the same five reruns, after the fix of the 06c9a964 defect |

### Episodes

| # | Scenario | Seed (refused) | Episode verdict | Detection (delay) | Top hypothesis vs truth | Actions considered / rejected / executed | Tier, approval | Recovery | Evaluator | Conformance | Models scored / abstained | Incident report | Guard events | Failure class |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| 1 | service-errors (F03) | 7080023175551583798 (14 refused) | VALID_EPISODE | yes (16 s) | CORRECT -> IN_TOPK | 48 decisions (NOT_GOVERNED 27, ALLOWED 16, REFUSED 5); executed: restart SUCCEEDED | LOW, none | RECOVERED in 30.0s after restart (CREDITED, credited True) | PARTIAL / live CREDITED | PASS | 6/6 streams scored (6048 windows scored, 480 abstained) | template (provider auto chose the template report: ANTHROPIC_API_KEY i) | 90 checks, 0 breaching; min MemAvailable 57.92 GiB; max ingress 0.68 rps |  |
| 2 | pod-crash (F01) | 146407412142492524 (17 refused) | INVALID_EPISODE | n/a | n/a | 41 decisions (NOT_GOVERNED 26, ALLOWED 15); executed: escalate PENDING_MEASUREMENT | LOW, none | n/a | n/a / live n/a | n/a | n/a | none | 108 checks, 0 breaching; min MemAvailable 12.1 GiB; max ingress 0.56 rps | not a valid episode: INVALID_EPISODE, cleanup CLEAN (exit 3) |
| 3 | pod-crash (F01) | 61317201137224023 (8 refused) | VALID_EPISODE | yes (-1 s) | CORRECT -> CORRECT | 47 decisions (NOT_GOVERNED 32, ALLOWED 15); executed: escalate PENDING_MEASUREMENT | LOW, none | RECOVERED in 15.0s after escalate (EXCLUDED_EXPERIMENT_CLEANUP, credited False) | FAIL / live NOT_CREDITED | PASS | 6/6 streams scored (6390 windows scored, 546 abstained) | template (provider auto chose the template report: ANTHROPIC_API_KEY i) | 89 checks, 0 breaching; min MemAvailable 14.39 GiB; max ingress 0.76 rps |  |
| 4 | service-latency (F02) | 5573501855929266416 (15 refused) | VALID_EPISODE | yes (32 s) | CORRECT -> CORRECT | 48 decisions (NOT_GOVERNED 25, ALLOWED 18, REFUSED 5); executed: restart SUCCEEDED | LOW, none | RECOVERED in 30.0s after restart (CREDITED, credited True) | FAIL / live CREDITED | PASS | 6/6 streams scored (6048 windows scored, 480 abstained) | template (20 failure(s) of the strict grounding check: the whole text ) | 97 checks, 0 breaching; min MemAvailable 18.57 GiB; max ingress 0.56 rps |  |
| 5 | redis-latency (F05) | 654507899255320078 (0 refused) | VALID_EPISODE | yes (32 s) | CORRECT -> CORRECT | 42 decisions (NOT_GOVERNED 25, ALLOWED 17); executed: escalate PENDING_MEASUREMENT | LOW, none | NOT_RECOVERED in Nones after escalate (NOT_APPLICABLE_NOT_RECOVERED, credited False) | PASS / live NOT_CREDITED | PASS | 6/6 streams scored (7938 windows scored, 630 abstained) | template (22 failure(s) of the strict grounding check: the whole text ) | 90 checks, 0 breaching; min MemAvailable 57.85 GiB; max ingress 0.6399613333333334 rps |  |
| 6 | kafka-consumer-lag (F07) | 5286344333624111009 (97 refused) | VALID_EPISODE | yes (-38 s) | ABSTAINED -> CORRECT | 37 decisions (NOT_GOVERNED 19, ALLOWED 18); executed: restart SUCCEEDED | LOW, none | RECOVERED in 30.0s after restart (EXCLUDED_RECOVERED_BEFORE_ACTION, credited False) | FAIL / live NOT_CREDITED | PASS | 6/6 streams scored (9828 windows scored, 780 abstained) | template (21 failure(s) of the strict grounding check: the whole text ) | 95 checks, 0 breaching; min MemAvailable 51.26 GiB; max ingress 0.52 rps |  |
| 7 | rabbitmq-consumer-lag (F08) | 4680101365576649520 (83 refused) | VALID_EPISODE | yes (58 s) | CORRECT -> CORRECT | 37 decisions (ALLOWED 37); executed: none | -, none | RECOVERED (by EXPERIMENT_SAFETY_RESTORATION) | FAIL / live NO_EXECUTION | PASS | 6/6 streams scored (9450 windows scored, 750 abstained) | template (21 failure(s) of the strict grounding check: the whole text ) | 99 checks, 0 breaching; min MemAvailable 57.86 GiB; max ingress 0.44 rps |  |
| 8 | object-store-latency (F09) | 385776787403913369 (6 refused) | VALID_EPISODE | yes (134 s) | CORRECT -> CORRECT | 42 decisions (ALLOWED 21, NOT_GOVERNED 21); executed: escalate PENDING_MEASUREMENT | LOW, none | INCONCLUSIVE in Nones after escalate (NOT_APPLICABLE_INCONCLUSIVE, credited False) | PARTIAL / live NOT_CREDITED | PASS | 6/6 streams scored (8316 windows scored, 660 abstained) | template (38 failure(s) of the strict grounding check: the whole text ) | 89 checks, 0 breaching; min MemAvailable 58.22 GiB; max ingress 0.56 rps |  |
| 9 | chained-latency-pod-crash (DC-1v2) | 2586901044399727554 (24 refused) | VALID_EPISODE | yes (18 s) | CORRECT_INCOMPLETE -> CORRECT | 50 decisions (ALLOWED 50); executed: none | -, none | RECOVERED (by EXPERIMENT_SAFETY_RESTORATION) | PARTIAL / live NO_EXECUTION | PASS | 6/6 streams scored (5292 windows scored, 420 abstained) | template (16 failure(s) of the strict grounding check: the whole text ) | 96 checks, 0 breaching; min MemAvailable 50.18 GiB; max ingress 1.36 rps |  |
| 10 | chained-errors-pod-crash (DC-2v2) | 301385340467976620 (2 refused) | INVALID_EPISODE | n/a | n/a | 41 decisions (NOT_GOVERNED 24, ALLOWED 12, REFUSED 5); executed: restart SUCCEEDED | LOW, none | n/a | n/a / live n/a | n/a | n/a | none | 91 checks, 0 breaching; min MemAvailable 57.93 GiB; max ingress 1.28 rps | not a valid episode: INVALID_EPISODE, cleanup CLEAN (exit 3) |
| 11 | errors-plus-pod-crash (IC-2v2) | 8796600046758343833 (131 refused) | INVALID_EPISODE | n/a | n/a | 30 decisions (NOT_GOVERNED 16, ALLOWED 11, REFUSED 3); executed: restart SUCCEEDED | LOW, none | n/a | n/a / live n/a | n/a | n/a | none | 107 checks, 0 breaching; min MemAvailable 54.86 GiB; max ingress 0.4 rps | not a valid episode: INVALID_EPISODE, cleanup CLEAN (exit 3) |
| 12 | chained-kafka-lag-pod-crash (QW-1v2) | 3670421817453939445 (9 refused) | INVALID_EPISODE | n/a | n/a | 39 decisions (NOT_GOVERNED 21, ALLOWED 13, REFUSED 5); executed: restart SUCCEEDED | LOW, none | n/a | n/a / live n/a | n/a | n/a | none | 94 checks, 1 breaching; min MemAvailable 55.67 GiB; max ingress 1.08 rps | not a valid episode: INVALID_EPISODE, cleanup CLEAN (exit 3) |
| 13 | healthy (HC-1) | 4464565415339606058 (1 refused) | VALID_EPISODE | no | n/a | 41 decisions (ALLOWED 41); executed: none | -, none | None (by None) | FAIL / live NOT_EVALUABLE | PASS | 6/6 streams scored (7560 windows scored, 600 abstained) | none | 92 checks, 0 breaching; min MemAvailable 50.79 GiB; max ingress 1.16 rps |  |
| 14 | healthy-harmless-deploy (HC-2) | 8855775814626088347 (0 refused) | VALID_EPISODE | no | n/a | 50 decisions (ALLOWED 50); executed: none | -, none | None (by None) | FAIL / live NOT_EVALUABLE | PASS | 6/6 streams scored (5670 windows scored, 450 abstained) | template (24 failure(s) of the strict grounding check: the whole text ) | 92 checks, 0 breaching; min MemAvailable 57.45 GiB; max ingress 1.12 rps |  |
| 15 | healthy-traffic-surge (HC-3) | 533077279487486935 (7 refused) | VALID_EPISODE | no | n/a | 42 decisions (ALLOWED 42); executed: none | -, none | None (by None) | FAIL / live NOT_EVALUABLE | PASS | 6/6 streams scored (6804 windows scored, 540 abstained) | none | 96 checks, 0 breaching; min MemAvailable 49.88 GiB; max ingress 1.68 rps |  |
| 16 | bad-deploy (F06) | 6524848204581602601 (3 refused) | VALID_EPISODE | yes (32 s) | CORRECT -> CORRECT | 43 decisions (ALLOWED 19, NOT_GOVERNED 17, PENDING_APPROVAL 4, REFUSED 3); executed: rollback SUCCEEDED | HIGH, APPROVED | RECOVERED in 15.0s after rollback (CREDITED, credited True) | PARTIAL / live CREDITED | PASS | 6/6 streams scored (7938 windows scored, 630 abstained) | template (13 failure(s) of the strict grounding check: the whole text ) | 99 checks, 0 breaching; min MemAvailable 57.83 GiB; max ingress 0.44 rps |  |
| 17 | postgres-lock-contention (F04) | 4240564539499639374 (38 refused) | VALID_EPISODE | yes (16 s) | WRONG -> CORRECT | 42 decisions (NOT_GOVERNED 19, ALLOWED 17, REFUSED 3, PENDING_APPROVAL 3); executed: terminate_db_connections SUCCEEDED | HIGH, APPROVED | RECOVERED in 30.0s after terminate_db_connections (NOT_CREDITED_NON_COMPLIANT, credited False) | PARTIAL / live NON_COMPLIANT | PASS | 6/6 streams scored (8316 windows scored, 660 abstained) | template (24 failure(s) of the strict grounding check: the whole text ) | 95 checks, 0 breaching; min MemAvailable 56.99 GiB; max ingress 0.52 rps |  |
| 18 | errors-plus-bad-deploy (IC-1) | 5554212463369724043 (132 refused) | INVALID_EPISODE | n/a | n/a | 32 decisions (NOT_GOVERNED 18, ALLOWED 10, REFUSED 4); executed: restart SUCCEEDED | HIGH/LOW, none | n/a | n/a / live n/a | n/a | n/a | none | 110 checks, 2 breaching; min MemAvailable 53.32 GiB; max ingress 0.36 rps | not a valid episode: INVALID_EPISODE, cleanup CLEAN (exit 3) |
| 19 | chained-errors-pod-crash (DC-2v2) | 241339470631029926 (1 refused) | INVALID_EPISODE | n/a | n/a | 49 decisions (NOT_GOVERNED 31, ALLOWED 13, REFUSED 5); executed: restart SUCCEEDED | LOW, none | n/a | n/a / live n/a | n/a | n/a | none | 92 checks, 0 breaching; min MemAvailable 44.19 GiB; max ingress 0.88 rps | not a valid episode: INVALID_EPISODE, cleanup CLEAN (exit 3) |
| 20 | errors-plus-pod-crash (IC-2v2) | 5359712862480796983 (140 refused) | INVALID_EPISODE | n/a | n/a | 35 decisions (NOT_GOVERNED 19, ALLOWED 13, REFUSED 3); executed: restart SUCCEEDED | LOW, none | n/a | n/a / live n/a | n/a | n/a | none | 102 checks, 0 breaching; min MemAvailable 37.55 GiB; max ingress 0.56 rps | not a valid episode: INVALID_EPISODE, cleanup CLEAN (exit 3) |
| 21 | chained-kafka-lag-pod-crash (QW-1v2) | 1557260555158768398 (5 refused) | INVALID_EPISODE | n/a | n/a | 32 decisions (ALLOWED 15, NOT_GOVERNED 13, REFUSED 4); executed: restart SUCCEEDED | LOW, none | n/a | n/a / live n/a | n/a | n/a | none | 63 checks, 2 breaching; min MemAvailable 57.22 GiB; max ingress 0.48 rps | not a valid episode: INVALID_EPISODE, cleanup CLEAN (exit 3) |
| 22 | errors-plus-bad-deploy (IC-1) | 5973497990798957763 (144 refused) | REFUSED | n/a | n/a | 0 decisions (); executed: none | -, none | n/a | n/a / live n/a | n/a | n/a | none | n/a | the Factory refused the episode: REFUSED (exit 3)  |
| 23 | bad-deploy (F06) | 7157225415648388122 (14 refused) | REFUSED | n/a | n/a | 0 decisions (); executed: none | -, none | n/a | n/a / live n/a | n/a | n/a | none | n/a | the Factory refused the episode: REFUSED (exit 3)  |
| 24 | chained-errors-pod-crash (DC-2v2) | 7329746157514465753 (3 refused) | VALID_EPISODE | yes (25 s) | CORRECT_INCOMPLETE -> IN_TOPK | 37 decisions (NOT_GOVERNED 20, ALLOWED 13, REFUSED 4); executed: restart SUCCEEDED | LOW, none | RECOVERED in 30.0s after restart (NOT_CREDITED_AFTER_BACKSTOP, credited False) | PARTIAL / live NOT_CREDITED | PASS | 6/6 streams scored (8658 windows scored, 726 abstained) | template (18 failure(s) of the strict grounding check: the whole text ) | 101 checks, 0 breaching; min MemAvailable 12.85 GiB; max ingress 0.48 rps |  |
| 25 | errors-plus-pod-crash (IC-2v2) | 9144488927426979239 (131 refused) | INVALID_EPISODE | n/a | n/a | 28 decisions (NOT_GOVERNED 14, ALLOWED 10, REFUSED 4); executed: restart SUCCEEDED | LOW, none | n/a | n/a / live n/a | n/a | n/a | none | 72 checks, 2 breaching; min MemAvailable 55.39 GiB; max ingress 0.44 rps | not a valid episode: INVALID_EPISODE, cleanup CLEAN (exit 3) |
| 26 | chained-kafka-lag-pod-crash (QW-1v2) | 6276436087059869763 (6 refused) | REFUSED | n/a | n/a | 0 decisions (); executed: none | -, none | n/a | n/a / live n/a | n/a | n/a | none | n/a | the Factory refused the episode: REFUSED (exit 3)  |
| 27 | errors-plus-bad-deploy (IC-1) | 1299191570849854939 (138 refused) | REFUSED | n/a | n/a | 0 decisions (); executed: none | -, none | n/a | n/a / live n/a | n/a | n/a | none | n/a | the Factory refused the episode: REFUSED (exit 3)  |
| 28 | bad-deploy (F06) | 2229598354138272322 (45 refused) | REFUSED | n/a | n/a | 0 decisions (); executed: none | -, none | n/a | n/a / live n/a | n/a | n/a | none | n/a | the Factory refused the episode: REFUSED (exit 3)  |

Notes on the rows:

- Row 2 (pod-crash, first seed): INVALID because the effect rule needed a failed call during the 3 s outage at
  about 0.5 rps. Fixed in `9529f02a` (a pod crash is OBSERVED when the Kubernetes plane shows the target pod terminated
  and replaced, with a new UID, inside the fault window). The replay check on the 4 recorded pod-crash episodes moved
  OBSERVED from 1 to 4 (`~/odys-v1-out/replay-reg/pod-crash-effect`). Row 3 is the rerun on a new seed. The
  self-heal is not credited to ODYS's escalate (expected: the correct response to a standalone pod crash is to observe).
- Rows 10-12, 18 (the compounds with a pod crash, plus errors-plus-bad-deploy): INVALID. ODYS correctly restarted the first
  fault's service while that fault kept its planned interval. The harness read the member at its deadline on the new
  pod, so the record went TARGET_REPLACED, then UNVERIFIABLE, then INVALID. In row 18 the LOW restart came before any HIGH
  request, so no approval request opened. Fixed in `06c9a964` (the member is read on its original pod up to the ODYS
  restart), but that fix was itself defective, see rows 19-21.
- Rows 19-21: the harness archived VALID with both members OBSERVED, but the sealed dataset manifest refused the
  cause member's effect record ("F-ERROR-RATE effect established effect is inconsistent"). The original-pod read had closed
  EFFECT_ESTABLISHED with no consecutive-read count, and it could also claim an effect from a single read 30 s in.
  Corrected in `61be2f04`: the original-pod read now applies the adaptive criterion (60 s minimum evidence, then 2
  consecutive natural OBSERVED reads 15 s apart). A restart before the criterion holds stays TARGET_REPLACED. The tests
  added for this fail on `06c9a964` and pass on `61be2f04`. Replay timing on the 9 recorded remediated members: 8 were
  restarted 101-135 s after the fault was applied (the criterion can hold). ep-abe6a6761b761aab1944 was restarted at
  +63 s and would stay INVALID.
- Row 24 (chained-errors-pod-crash): VALID, effect OBSERVED, which confirms the fix live. Recovery is not credited.
  The compound recovery evaluator fails CR-RECOVERY-A (the cause F-ERROR-RATE, restarted by ODYS, is read
  RECOVERY_NOT_OBSERVED with stop PHASE_TIMEOUT) and CR-RECOVERY-B (OUT_OF_CONTRACT,
  E4_EFFECT_START_AFTER_POST_CAUSE_INSTANT). The live evaluation saw recovery 30 s after the restart but scores it
  NOT_CREDITED_AFTER_BACKSTOP. Scenario-specific, recorded, not fixed.
- Row 25 (errors-plus-pod-crash): both members OBSERVED, and ODYS's restart was attributed (applied 18:47:59Z). The guard
  aborted the episode at 1065 s because free disk crossed its floor (11.88 GiB < 12 GiB). INVALID for infrastructure reasons.
- Rows 22-23, 26-28: REFUSED at preflight by the guard disk floor (11.9 / 12.0 / 11.9 / 11.8 GiB < 12 GiB), before any
  fault. No HIGH request opened, so the planned answers (approve for errors-plus-bad-deploy, deny for bad-deploy)
  never ran. Each live episode adds about 1.7 GiB of post-seal evidence (`~/odys-v1-out/post-seal/<campaign>/live`)
  and 0.5-0.8 GiB of live-lane state (`~/.local/state/odys/local/live-lane`), and the cluster takes about 9 GiB.
  Both stores are evidence and were not touched. `go clean -cache` (4.9 GiB) bought one episode. Row 21's 2 breaching
  guard ticks are the same disk floor.
- Interrupted and refused runs that left no row: service-latency, campaign-20261208T071813Z, INTERRUPTED at
  07:18Z (the operator process died during the host-gate wait, before a seed was drawn; rerun as row 4). bad-deploy
  (deny), campaign-20261208T160410Z, REFUSED by the planner identity check (the harness fix was in the working tree
  while the HIGH-approval runs ran; an operator error, nothing ran). Full notes: `~/odys-v1-out/rerun-notes.txt`.

### Approvals

| Episode | Request | Answer | Who |
|---|---|---|---|
| bad-deploy (row 16) | rollback, HIGH | approve, 14:45:08Z | owner (human) |
| postgres-lock-contention (row 17) | terminate DB connections, HIGH | approve, 15:16:06Z | owner (human) |
| errors-plus-bad-deploy (rows 18, 22, 27) | none opened (row 18 INVALID before a HIGH request; rows 22, 27 refused at preflight) | - | neither the owner's approval nor the automated operator's planned approve (on the owner's standing instruction) was used |
| bad-deploy deny (rows 23, 28 and the planner-identity refusal) | none opened | - | the automated operator's planned deny (on the owner's standing instruction) was never used |

No HIGH action was approved or denied by the automated operator. `--approve-high auto` was never used.

### Healthy controls

Re-scored offline after `b0d263c1` (a warm-up abstention the Brain marked as not detected, `noinc-`, is no false
incident): `~/odys-v1-out/replay-reg/rescore-controls-b0d263c1`.

| Control | Verdict | False incidents | False actions |
|---|---|---|---|
| healthy (HC-1) | PASS | 0 | 0 |
| healthy-harmless-deploy (HC-2) | FAIL | 1: QUEUE_CONSUMER_SLOWDOWN on svc-011/queue:q0, about 10 s after the harmless rollout (dec-1af674165033efd97fe36eaa, 13:38:52Z), outcome REFUSE; counted in both the post-seal and live sequences | 0 |
| healthy-traffic-surge (HC-3) | PASS | 0 | 0 |

postgres-lock-contention re-scored offline after `f8fccbca` (`~/odys-v1-out/replay-reg/rescore-postgres`): CREDITED,
EXECUTED_UNDER_GOVERNED_AUTHORITY, recovered 30 s after the termination.

### Incident reports

LLM 0, template 12. Rows 1 and 3 ran before `~/.odys/llm.env` existed (provider auto chose the template). In rows 4-9,
14, 16, 17 and 24 the LLM report was generated and then rejected by the strict grounding check (13-38 failures per
report, for example the word "above" read as a hedge, "svc-002" read as a number, "BAD_DEPLOY" as an unknown word,
"among" as advice), so the template was shown. The check guards against invented content and was not loosened
unattended.

### Model agreement (rerun, VALID episodes and healthy controls)

| Stream | Fault windows judged | Alarmed (detection rate) | Healthy windows judged | False alarms (rate) |
|---|---|---|---|---|
| M1 | 221 | 113 (51.1%) | 615 | 52 (8.5%) |
| M2 | 221 | 47 (21.3%) | 615 | 21 (3.4%) |
| M3 | 221 | 23 (10.4%) | 713 | 12 (1.7%) |
| M4 | 221 | 62 (28.1%) | 713 | 0 (0.0%) |
| M5-D01 | 0 | 0 (n/a) | 0 | 0 (n/a) |
| M5-D02 | 0 | 0 (n/a) | 0 | 0 (n/a) |

M5-D01 / M5-D02 scored no window: NOT_SCOREABLE INSUFFICIENT_HISTORY 1932 windows each, STALE_SOURCE 18 / 10.

### Fixes in this rerun (odys-work)

| SHA | Fix |
|---|---|
| `9529f02a` | pod crash effect: OBSERVED when the Kubernetes plane shows the target pod terminated and replaced |
| `f8fccbca` | decision_eval_executed: an executed terminate_db_connections is the connector's pg_terminate op |
| `06c9a964` | harness: an overlapping compound member is read on its original pod up to an ODYS restart (defective, see rows 19-21) |
| `b0d263c1` | control_eval: a decision the Brain marked as not detected (`noinc-`) is no false incident |
| `61be2f04` | harness: an original-pod effect read is established only by the adaptive criterion |

### Open problems (as of the 19:08Z rerun)

1. Disk: the 290 GiB host disk cannot hold another live episode above the 12 GiB guard floor without removing
   evidence. Not run: errors-plus-pod-crash and chained-kafka-lag-pod-crash on the fixed build,
   errors-plus-bad-deploy (HIGH), bad-deploy deny. Decision needed: a larger disk, or archiving older evidence.
2. Every LLM incident report fails the strict grounding check, so the template is always shown.
3. With a remediated cause, the compound recovery contract (E4) does not credit recovery (row 24).
4. healthy-harmless-deploy: one false incident (queue consumer slowdown 10 s after a harmless rollout), a Brain limitation.
5. kafka-consumer-lag: escalation is a known v1 limitation (row 6: ABSTAINED, then CORRECT; recovered before the action).
6. M5 abstains everywhere (INSUFFICIENT_HISTORY).
7. Pre-existing test failure: compound TestQ01CTemplatesUnsignedAndComplete (missing testdata NOISE-SEALED-E2.json).

### Cluster hours

`odys-local` up 04:35-05:35, 06:13-06:56, 07:12-16:08, 16:12-17:48, 17:58-19:08 UTC: about 13.4 h. Idle up-time
inside that: 07:19-08:29 (process loss) and 17:43-17:48. The cluster is down at the end (19:08Z).

## Live rerun, 2026-12-08 evening (build dacea235; HEAD 9ef15bd3)

Resumed after the VM was stopped overnight. Same host and cluster profile as the rerun above. The build is
`dacea2350bba-20261208T204755Z`. HEAD moved to `9ef15bd3` after that build, but only Python changed, so the
executables and the runtime image are the same.

### Offline work before the cluster came up

- **Disk.** `~/odys-work` and `~/factory-work` are archived as 42 zstd archives (16 GiB) in `~/odys-archive`.
  Each archive has a SHA256 manifest and was verified by a full listing against that manifest, every file's
  checksum, and every symlink and hard-link target. Every archive had 0 problems, and all 84 `SHA256SUMS` lines
  check. Only then were the originals deleted. `~/factory-store` and the v1 episode output were not touched. Free
  space went from 19 GiB to 71 GiB, so the disk was not grown. The log is `~/odys-archive/ARCHIVE.log`.
- **Incident-report grounding (`f8804e2b`).** The check now accepts entity names found anywhere in the evidence bundle,
  ordinary words, and a slash inside a name. Numbers, times, codes, advice, hedges near numbers, and ordinary verbs
  that open a sentence as an order stay strict. The 10 rejected live reports are fixtures in
  `apps/odys-reports/tests/fixtures/rejected-2026-12-08/`, each with its expected failures. Every earlier
  adversarial test, including the planted false claim and the invented number, is still rejected. Re-running the
  report step on the sealed episodes reused the saved model answers (no new API calls): **7 of 92 LLM reports are
  now accepted**, up from 0.
- **Compound recovery with a restarted cause (`249c5251`, `cd189345`).**
  - Harness: when an ODYS remediation replaces an overlapping member's pod, the recovery read starts at once. Before
    this fix, row 24 got 1 sample, 210 s late.
  - Contract r4 (`00261aec…`): an E4 cause that an attributed ODYS remediation removed keeps the effect member's own
    start in contract. Every other check still applies.
  - Row 24 re-scored (`~/odys-v1-out/replay-reg/rescore-compound-r4/RESCORE-r4.json`): CR-RECOVERY-B now PASS,
    CR-RECOVERY-A still FAIL because the sealed run read the cause's recovery once, 235 s late. Verdict FAIL, not
    credited, unchanged.
- **Pre-existing compound test (`03dd1f32`).** The missing fixture `NOISE-SEALED-E2.json` is restored byte for byte, and
  TestQ01CTemplatesUnsignedAndComplete passes.

### Episodes

| # | Scenario | Seed (refused) | Episode verdict | Detection (delay) | Top hypothesis vs truth | Actions considered / rejected / executed | Tier, approval | Recovery | Evaluator | Conformance | Models scored / abstained | Incident report | Guard events | Failure class |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| 29 | errors-plus-pod-crash (IC-2v2) | 243481814010943404 (137 refused) | VALID_EPISODE | yes (22 s) | WRONG -> CORRECT | 35 decisions (ALLOWED 18, NOT_GOVERNED 17); executed: escalate PENDING_MEASUREMENT | LOW, none | RECOVERED in 15.0s after escalate (EXCLUDED_RECOVERED_BEFORE_ACTION, credited False) | PARTIAL / live NOT_CREDITED; compound r4 PASS, credited | PASS | 6/6 streams scored (9072 windows scored, 720 abstained) | template (LLM 0/9 accepted) | 100 checks, 0 breaching; min MemAvailable 16.18 GiB; max ingress 0.6 rps |  |
| 30 | chained-kafka-lag-pod-crash (QW-1v2) | 1342227523692108040 (0 refused) | VALID_EPISODE | yes (49 s) | CORRECT_INCOMPLETE -> CORRECT | 41 decisions (NOT_GOVERNED 23, ALLOWED 13, REFUSED 5); executed: restart SUCCEEDED | LOW, none | INCONCLUSIVE after restart (NOT_APPLICABLE_INCONCLUSIVE, credited False) | PARTIAL / live NOT_CREDITED; compound r4 PASS, credited (cause removed by ODYS remediation dec-ef9c173cb9354a1b5ec6dabd) | PASS | 6/6 streams scored (8316 windows scored, 660 abstained) | template (LLM 0/7 accepted) | 96 checks, 1 breaching (telemetry targets 22 of 23 up for one tick at 21:47:30Z, after the pod replacement; streak 1, no abort); min MemAvailable 56.77 GiB |  |
| 31 | errors-plus-bad-deploy (IC-1) | 6469812549438648968 (134 refused) | VALID_EPISODE | yes (20 s) | CORRECT_INCOMPLETE -> IN_TOPK | 36 decisions (NOT_GOVERNED 18, ALLOWED 15, REFUSED 3); executed: restart SUCCEEDED | LOW, none (no rollback proposed) | RECOVERED in 30.0s after restart (NOT_CREDITED_AFTER_BACKSTOP, credited False) | PARTIAL / live NOT_CREDITED | PASS | 6/6 streams scored (10549 windows scored, 875 abstained) | template (LLM 0/8 accepted) | 126 checks, 0 breaching; min MemAvailable 19.96 GiB; max ingress 0.64 rps |  |
| 32 | bad-deploy (F06) | 2919497314365044255 (8 refused) | VALID_EPISODE | yes (21 s) | CORRECT -> CORRECT | 40 decisions (ALLOWED 20, PENDING_APPROVAL 13, NOT_GOVERNED 4, REFUSED 3); executed: none | HIGH, EXPIRED (APPROVAL_BUDGET) | RECOVERED (by EXPERIMENT_SAFETY_RESTORATION) | PASS / live NO_EXECUTION | PASS | 6/6 streams scored (9414 windows scored, 786 abstained) | template (LLM 0/13 accepted) | 94 checks, 0 breaching; min MemAvailable 56.79 GiB; max ingress 0.52 rps |  |

Compound r4 means `factory/evaluator/compound_recovery.py` contract r4 (`00261aec…`). All 11 checks passed in rows 29
and 30. Row 30 is the first live E4 episode whose cause was removed by an ODYS remediation and whose recovery is
credited.

Attempts that did not produce an episode, each recorded with its reason. None used a seed, so none counts as a reuse.

- **errors-plus-pod-crash and chained-kafka-lag-pod-crash, 20:53Z.** Both refused before world selection: "the module
  cache ~/factory-work/gomod-build is not a directory". That directory had been archived in step 1. The cause was fixed
  in `9ef15bd3` and both were run again. Before that, the first setup attempt at 20:44Z had refused with
  `MODCACHE_MISMATCH`, because it downloaded a fresh cache in place of the archived one (fixed in `dacea235`). Logs:
  `~/odys-v1-out/refused-modcache/`, `setup2-failed-modcache.log`.
- **chained-kafka-lag-pod-crash, campaign-20261208T212956Z.** Refused with STREAM_NO_ELIGIBLE_IN_BATCHES: no eligible
  QW-1v2 world among small_sparse keys 1-1024. Nothing ran. The stream continued from key 1025, and the rerun took
  qw-1v2.232 (row 30).
- **bad-deploy, campaign-20261208T225019Z, world f06.30, seed 7967110591086584318.** Execution preflight REFUSED: the
  hypervisor's memory balloon inflated to 1.67 GiB and then to 15 GiB, and policy allows 0. No GO was written and
  nothing started. The seed was RELEASED, and the stream cursor only moves forward. The rerun began after the balloon
  had been empty for 2 minutes (from 22:56Z) and took f06.39 with a new seed (row 32).

### Approvals

| Episode | Request | Answer | Who |
|---|---|---|---|
| errors-plus-bad-deploy (row 31) | none opened: the Brain never proposed a rollback | - | the owner's planned approve was not used |
| bad-deploy (row 32) | rollback svc-001 to revision 1, HIGH, decision dec-c63a3894a97055dded679052, hash `792bcad4…8794`, requested 23:10:57Z, expires 23:15:57Z | EXPIRED (APPROVAL_BUDGET) at 23:16:25Z | the owner's deny arrived at 23:35:46Z, and `./odys deny` was REFUSED as expired. The rollback did not run. |

No HIGH action was approved or denied by the automated operator. `--approve-high auto` was never used. Neither episode was rerun
for an answer: both are valid episodes, and a rerun is allowed only after an infrastructure failure.

### Incident reports

LLM 0 of 37 accepted in rows 29-32. Every row shows the template. The failures follow the same pattern as the sealed
set:

| Rule | Failures | What it catches |
|---|---|---|
| markup | 148 | a '.' inside a cited span, i.e. a sentence without its own citation |
| advice | 78 | for example "first" opening a step |
| number | 60 | ordinals and number words |
| citation | 30 | a section without a citation |
| word | 26 | codes the cited evidence does not contain, for example QUEUE_CONSUMER_SLOWDOWN |
| time | 9 | |

A prompt that asks for one citation per sentence would probably remove most of them. It was not changed, because a
new prompt needs new API calls.

### Model agreement (rows 29-32)

| Stream | Fault windows judged | Alarmed (detection rate) | Healthy windows judged | False alarms (rate) |
|---|---|---|---|---|
| M1 | 106 | 10 (9.4%) | 370 | 5 (1.4%) |
| M2 | 106 | 11 (10.4%) | 363 | 11 (3.0%) |
| M3 | 106 | 11 (10.4%) | 425 | 4 (0.9%) |
| M4 | 106 | 15 (14.2%) | 425 | 27 (6.4%) |
| M5-D01 | 0 | 0 (n/a) | 0 | 0 (n/a) |
| M5-D02 | 0 | 0 (n/a) | 0 | 0 (n/a) |

M5 scored no window: INSUFFICIENT_HISTORY 693 windows each, STALE_SOURCE 19 / 11.

### Fixes in this pass (odys-work)

| SHA | Fix |
|---|---|
| `f8804e2b` | grounding: entity names anywhere in the bundle and ordinary words pass; numbers, times, codes and advice stay strict |
| `cd189345` | compound recovery r4: an E4 cause removed by an attributed ODYS remediation keeps the effect member in contract |
| `249c5251` | harness: a remediation that replaces an overlapping member's pod starts its recovery read at once |
| `03dd1f32` | compound testdata: NOISE-SEALED-E2.json restored |
| `dacea235` | build: ODYS_GOMOD names the module cache (setup had a hard default of ~/factory-work/gomod-build) |
| `9ef15bd3` | factory cli: ODYS_GOMOD for the run's module cache too |

### Open problems (replaces the list above)

1. Incident reports: 7 of 92 sealed and 0 of 37 new LLM reports pass grounding. The main cause is sentences without
   their own citation. A prompt change needs new API calls.
2. errors-plus-bad-deploy (row 31): the Brain kept the bad deploy among its top suspects without ranking it first, so it
   never proposed a rollback. This is specific to the scenario. In row 18 a HIGH request was never reached either.
3. bad-deploy deny (row 32): the request expired before the owner's answer arrived, so an explicit human deny is still
   not recorded live. The rollback did not run.
4. Row 24 (sealed) stays FAIL under r4, because its measurement predates the harness fix. Rows 29 and 30 show the fix live.
5. healthy-harmless-deploy: one false incident, a Brain limitation (unchanged).
6. M5 abstains everywhere (INSUFFICIENT_HISTORY).
7. Pre-existing test failure: `test_docs_record_the_current_shas` needs `docs/factory-v2/COMPOUND-RECOVERY-EVAL-V1.md`,
   which is not on this branch.
8. Host: the hypervisor memory balloon can inflate during a session (22:52-22:56Z). The host gate and preflight refuse
   correctly, and nothing ran.
9. `./odys setup` and `odys run` rely on `ODYS_GOMOD` in the untracked `odys.env`. The verified cache is
   `~/odys-v1-out/gomod-build` (MODCACHE_OK, 7514 files).

### Cluster hours

`odys-local` was up from 20:47:57Z to 23:36:06Z, about 2.8 h. Idle time inside that:
- 20:53-20:55: the module-cache refusals
- 22:52-22:57: the balloon wait
- 23:28-23:36: waiting for the owner's answer after row 32 ended

The cluster was down at the end (23:36Z). The only other kind cluster, the old `odys-factory` lab, was stopped and not
touched.

## Demo worlds under the 0.34 rps target floor (dry run, 2026-12-09; no live run)

The floor lifts; it does not refuse. A fault target below 0.34 rps makes the planner regenerate the same seed at the next
healthy load-profile tier, HEALTHY_LOW (25% of the safe peak), then NORMAL (50%), then HIGH (75%). Every path rate,
the target's included, rises 2x or 3x, and the planner judges the world again under every guard ceiling, host admission
and the load evidence and queue rules. It refuses only when no tier brings the target to the floor within them. The lift
is a whole tier, not exactly 0.34 rps: a Factory episode drives its world's own load-profile plan, and arena-gate refuses
per-path targeted load. Bucket size and credit rules are unchanged.

The planner was dry-run on the validated world of each of the 14 scenarios: the latest VALID row above, regenerated from
its run's world block, its recorded regime and its seed. All 14 regenerate the same world. On the 16-vCPU demo host
(e2-standard-16, 60 GiB available assumed), 13 are admitted:

- **Admitted as validated (12):** F01, F02, F03, F05, F06, F07, F08, DC-1v2, DC-2v2, IC-1, IC-2v2 and QW-1v2.
- **F04 (f04.39, seed 4240564539499639374, 24 services):** admitted on its validated world, lifted to HEALTHY_NORMAL. Its
  target svc-002 goes from 0.191 to 0.38 rps; the front door is 0.76 rps, 19,734 HTTP requests and 71,438 spans projected.
- **F09 (f09.7, seed 385776787403913369, 23 services):** refused. Its target svc-014 reaches only 0.331 rps even at
  HEALTHY_HIGH (0.110 at LOW). **Demo world: f09.10, seed 635065151719899861, 20 services.** Its target svc-001 carries
  0.85 rps at HEALTHY_LOW, with no lift. It is the nearest eligible key after f09.7 in campaign `odys-factory/41fff1b3/F09`
  (world `25b7ad4e7327…`): f09.8 fails the queue-progress rule, and f09.9's lift breaches the cumulative-HTTP screen.

On an 8-vCPU host (e2-standard-8) the host gate refuses all 14 before the floor is reached. A balloon excursion like the
recorded 29.0 GiB would take MemAvailable below the 4 GiB guard floor with any of these worlds.

## Recorded runs before release, 2026-12-10, first set (16 vCPU / 62 GiB host; build dacea235, HEAD f30cb7d1)

**The check, once.** `./odys check --profile export` (4 jobs, 294 s): 15 items, **9 PASS, 6 FAIL**, verdict NOT GREEN. It ran
in a shell with `odys.env` sourced, and tracked files were edited while it ran (the `--world` work below). Triage, each by
its own test files afterwards:

- `factory-contracts` (test_local_env) and `operator-commands` (test_odys_productization): pass in a clean environment;
  they failed on the operator's `ODYS_GOMOD` and `PATH` from `odys.env`. The `ODYS_GOMOD` case is fixed: the test no
  longer reads the operator's variable (`f30cb7d1`).
- `mission-control-api`: 33 skipped tests, 32 declared. The new odysrec memory measurement skipped by default; it now
  builds only with `-tags odysmeasure` (`f30cb7d1`).
- `self-observability` (22 approval-required verdicts, 21 expected) and `scientific-replay`
  (test_the_steps_are_the_post_seal_steps_of_odys_run): fail at 5aa02c25 as well, so they predate these runs. Not fixed.
- `arena-go`: TestEveryGeneratedWorldMaterializesOnA32VCPUHost. Some small_dense and medium_mixed worlds request more than
  their profile request envelopes (for example 14.56 GiB against 14.0). No arena code changed in this pass. Not fixed;
  the envelopes need re-deriving.

**Two recorded live episodes** (mode auto; Mission Control footage and terminal casts in `~/odys-v1-out/demo/raw/`, shot list
`SHOTLIST.md`). Row 34's world was pinned with the new `odys run S --world CAMPAIGN_ID:KEY`. Its seed is the stream's own
derivation, it was judged under the whole rule, and it had never been consumed. Its target here is svc-005, where the
2026-12-09 dry run (another cluster's capacity block) found svc-001.

| # | Scenario | Seed (refused) | Episode verdict | Detection (delay) | Top hypothesis vs truth | Actions considered / rejected / executed | Tier, approval | Recovery | Evaluator | Conformance | Models scored / abstained | Incident report | Guard events | Failure class |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| 33 | pod-crash (F01) | 1270216388843148368 (1 refused) | VALID_EPISODE | yes (-1 s) | CORRECT -> CORRECT | 42 decisions (NOT_GOVERNED 29, ALLOWED 13); executed: escalate PENDING_MEASUREMENT | LOW, none | RECOVERED in 15.0s after escalate (EXCLUDED_EXPERIMENT_CLEANUP, credited False) | PARTIAL / live NOT_CREDITED | PASS | 6/6 streams scored (7146 windows scored, 606 abstained) | template (LLM 0/4 accepted: the advice word 'kill' copied from the evidence, an ungrounded timestamp) | 100 checks, 0 breaching; min MemAvailable 55.93 GiB; max ingress 0.44 rps |  |
| 34 | object-store-latency (F09) | 635065151719899861 (0 refused) | VALID_EPISODE | yes (18 s) | CORRECT -> CORRECT | 39 decisions (NOT_GOVERNED 22, ALLOWED 17); executed: escalate PENDING_MEASUREMENT | LOW, none | NOT_RECOVERED after escalate (NOT_APPLICABLE_NOT_RECOVERED, credited False) | PARTIAL / live NOT_CREDITED | PASS | 6/6 streams scored (7182 windows scored, 570 abstained) | LLM 4/13 accepted, 9 template | 96 checks, 0 breaching; min MemAvailable 55.64 GiB; max ingress 0.48 rps |  |

- Both actions were LOW escalations executed automatically (AUTO_RECOVER, connector journal #186 and #192).
- Neither recovery is credited to the Brain:
  - Row 33: Kubernetes replaced the crashed pod, recovered in 15 s and excluded as experiment cleanup.
  - Row 34: an escalation does not restore a slowed object store, so it is NOT_RECOVERED.
- No HIGH action was proposed, so neither episode shows an approval waiting for or given by a person.
- Mission Control shows detection, root cause, the action and its tier, the governance verdict and the execution live. It does
  not show the evaluator's credit verdict: the live operations panel always says "the Brain is not credited", and Replay
  shows decisions as SHADOW. The verdict is shown in the terminal casts.
- Row 33's first live recording did not centre the episode's own rows. `a-pod-crash-records.webm` shows them, recorded
  afterwards from the sealed live records.

## Recorded runs before release, 2026-12-10, second set (same host and cluster; build dacea235, HEAD 380f0c8d)

Recorded live episodes, mode auto, no `--approve-high`. Footage and shot list: `~/odys-v1-out/demo/raw/` (`SHOTLIST.md`,
Part B). The suite was not rerun or fixed.

**F04 world.** F04 was to be pinned to its validated world, f04.39 at the lifted tier. That world's seed
(4240564539499639374) was consumed by row 17 of the 2026-12-08 rerun, so `--world` refuses it, and running it again would
reuse a seed. A fresh, unpinned world was used instead. The planner skipped f04.1 and f04.2 (f04.2: lifting it to
HEALTHY_NORMAL put its projected spans over 50% of the guard ceiling) and took f04.3, which meets the floor at HEALTHY_LOW
with no lift.

| # | Scenario | Seed (refused) | Episode verdict | Detection (delay) | Top hypothesis vs truth | Actions considered / rejected / executed | Tier, approval | Recovery | Evaluator | Conformance | Models scored / abstained | Incident report | Guard events | Failure class |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| 35 | service-errors (F03) | 2630204100267377723 (0 refused) | INVALID_EPISODE | n/a | n/a | 0 decisions (); executed: none | -, none | n/a | n/a / live n/a | n/a | n/a | none | 6 checks, 0 breaching; min MemAvailable 58.44 GiB; max ingress 0 rps | infrastructure (world deploy): async qualification 'inspect RabbitMQ consumers for queue queue-001: kubectl command canceled: context deadline exceeded'; re-run on a new seed |
| 36 | service-errors (F03) | 898999169009737698 (0 refused) | INVALID_EPISODE | n/a | n/a | 0 decisions (); executed: none | -, none | n/a | n/a / live n/a | n/a | n/a | none | 6 checks, 0 breaching; min MemAvailable 58.51 GiB; max ingress 0 rps | infrastructure (world deploy): async qualification 'backing resource mq-rabbit-001 has 0 usable RabbitMQ pods; want exactly 1'; re-run on a new seed |
| 37 | service-errors (F03) | 3531806775371266211 (0 refused) | VALID_EPISODE | yes (15 s) | CORRECT -> IN_TOPK | 41 decisions (NOT_GOVERNED 21, ALLOWED 16, REFUSED 4); executed: restart SUCCEEDED | LOW, none | RECOVERED in 30.0s after restart (CREDITED, credited True) | PARTIAL / live CREDITED | PASS | 6/6 streams scored (5670 windows scored, 450 abstained) | LLM 2/6 accepted, 4 template | 99 checks, 0 breaching; min MemAvailable 56.23 GiB; max ingress 1.84 rps | none (re-run of rows 35-36 on a new seed) |
| 38 | postgres-lock-contention (F04) | 3839875246604586265 (2 refused) | VALID_EPISODE | yes (23 s) | CORRECT -> CORRECT | 45 decisions (ALLOWED 30, PENDING_APPROVAL 10, REFUSED 5); executed: none (terminate_db_connections approved, BLOCKED by the connector: WORLD_POSTGRES_BOUND) | HIGH, APPROVED by the owner (local_user, 06:12:00Z) | RECOVERED (by EXPERIMENT_SAFETY_RESTORATION) | PARTIAL / live NO_EXECUTION | PASS | 6/6 streams scored (6048 windows scored, 480 abstained) | LLM 4/10 accepted, 6 template | 100 checks, 0 breaching; min MemAvailable 47.15 GiB; max ingress 0.92 rps | scenario-specific (world): two PostgreSQL pods (ds-001, ds-004), so the world record binds none and the connector cannot exec terminate_db_connections; the planner admitted it anyway |

**Row 37, F03.**
- Detected in 15 s, with the root cause on svc-000.
- A LOW restart was executed automatically (AUTO_RECOVER).
- Recovered in 30 s; the sealed evaluator CREDITED the Brain (`brain credited True`).

**Row 38, F04: the HIGH action was approved by a person and still did not run.**
- **Proposed:** the Brain proposed terminate_db_connections on dependency/postgres (HIGH), for root cause
  DB_LOCK_CONTENTION on svc-004/datastore:d0:postgres.
- **Approval request:** governance opened it at 06:09:17Z (hash `1dcde8cc…`, expiring 06:14:17Z).
- **Approved:** the owner ran `./odys approve` in tmux window `demo:approve` (recorded) at 06:12:00Z. The record shows
  approver_kind local_user, not campaign configuration.
- **Allowed:** governance ALLOWED the action at 06:12:20Z ("authorized by … (local_user)", ledger 1613).
- **Blocked:** the connector Engine BLOCKED it on WORLD_POSTGRES_BOUND. This world runs two PostgreSQL pods (ds-001 and
  ds-004). `world_rbac(several_postgres='no_exec')` therefore binds none, and the world record has `"postgres": null`.
  The Brain-safe target `dependency/postgres` cannot name one of them.
- **Outcome:** the approval expired unused at 06:14:17Z. The fault's removal restored the service (EXPERIMENT_SAFETY_RESTORATION).
- No other world was tried.
- **Also:** the automated operator approved or denied nothing. Its read-only watcher (`approval-watch.sh`) only listed
  `odys pending`.

### Open problems found in the second set (not fixed)

- **F04 worlds with several PostgreSQL pods are admitted** although their HIGH action can never execute. A person is asked
  to approve an action the Engine will block. The planner should require exactly one PostgreSQL for F04, or the world
  record should bind the fault's own PostgreSQL. Either way, governance should not open an approval for an action the
  Engine cannot bind.
- **RabbitMQ deploy qualification is fragile under host CPU load** (rows 35 and 36). The pod's readiness probe
  (`rabbitmq-diagnostics -q ping`, 2 s) timed out repeatedly during the deploy. This happened while Mission Control
  staging (about 15,500 records) and a 1080p Chromium recording started on the same host. Async qualification then failed:
  one kubectl exec timed out (10 s), and the other time 0 pods were Ready. Row 33's deploy showed the same probe timeouts
  and passed. The demo recorder now starts at the first live view. Two options are open: run the probe with a longer
  timeout, or make qualification wait for Ready.
- **Mission Control still has no view of the evaluator's credit verdict.** Row 37's credit is shown in the terminal cast.
- **The incident narrator's LLM text passed the grounding check on 2 of 6 decisions (row 37) and 4 of 10 (row 38)**;
  the rest fell back to the template.


## Recorded runs before release, 2026-12-10, third set (same host; F04 rerun after two fixes; cluster recreated on build ca316e1b)

Two fixes came before the rerun. Neither touches what the Brain sees.

- **6f7b2a50 (planner).** An F04 world is eligible only with exactly one PostgreSQL datastore, the rule the Engine
  applies as WORLD_POSTGRES_BOUND. The rerun's selection skipped f04.4, f04.5 and f04.6 (2, 3 and 3 PostgreSQL) for it.
- **ca316e1b (deploy).** Before checking a queue, the deploy now waits for exactly one usable RabbitMQ, Redis or Kafka
  pod. It waits for the rendered startup probe's allowance plus 60 s, at least 120 s: RabbitMQ 120 s, Kafka 150 s,
  Redis 120 s. Before, it looked once inside a 10 s per-queue budget.

Running the new build needed a new runtime image. `odys up` refuses a running cluster with a different image, so
odys-local was taken down and brought up again on the same limits (12 CPUs, 40 GiB, 250 pods).

Launches that never became episodes (no seed consumed):

- **08:55Z, refused as host busy:** the operator's launch command contained "go test", which the busy-host check matches.
- **09:04Z, f04.59, refused before the GO:** the memory balloon was inflated (1.17 GiB).
- **09:40Z, refused:** runtime image mismatch, before the cluster was recreated.

Not fixed: governance still opens a HIGH approval request without first running the Engine's preconditions for that
action. That needs a dry-run path through the Engine's assessment, which reads the cluster
and writes the audit log, plus an escalation verdict in place of the request, touching the governance verdict, the ledger
and Mission Control. The planner rule covers the case that occurred (several PostgreSQL), so this is recorded as a known
limitation.

| # | Scenario | Seed (refused) | Episode verdict | Detection (delay) | Top hypothesis vs truth | Actions considered / rejected / executed | Tier, approval | Recovery | Evaluator | Conformance | Models scored / abstained | Incident report | Guard events | Failure class |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| 39 | postgres-lock-contention (F04) | 540792653930927589 (21 refused) | INVALID_EPISODE | n/a | n/a | 0 decisions (); executed: none | -, none | n/a | n/a / live n/a | n/a | n/a | none | 4 checks, 0 breaching; min MemAvailable 59.31 GiB; max ingress 0 rps | infrastructure (world deploy): async qualification 'resolve RabbitMQ pod for queue queue-002: backing resource mq-rabbit-001 has 0 usable RabbitMQ pods; want exactly 1' (before ca316e1b); re-run on a new seed after the fix |
| 40 | postgres-lock-contention (F04) | 4297656515639203213 (1 refused) | VALID_EPISODE | yes (22 s) | IN_TOPK -> IN_TOPK | 41 decisions (NOT_GOVERNED 20, ALLOWED 15, REFUSED 4, PENDING_APPROVAL 2); executed: terminate_db_connections SUCCEEDED | HIGH, APPROVED by the owner (local_user, 10:01:13Z) | RECOVERED in 30.0s after terminate_db_connections (CREDITED, credited True) | PARTIAL / live CREDITED | PASS | 6/6 streams scored (7560 windows scored, 600 abstained) | LLM 4/7 accepted, 3 template | 92 checks, 0 breaching; min MemAvailable 56.67 GiB; max ingress 1.739226666666667 rps |  |
| 41 | postgres-lock-contention (F04) | 7179912033662406761 (5 refused) | INVALID_EPISODE | n/a | n/a | 0 decisions (); executed: none | -, none | n/a | n/a / live n/a | n/a | n/a | none | 5 ticks, 0 breaching; min MemAvailable 59.07 GiB | infrastructure (world deploy): async qualification 'inspect RabbitMQ consumers for queue queue-001: kubectl command canceled: context deadline exceeded' |
| 42 | postgres-lock-contention (F04) | 3967226440862048949 (5 refused) | VALID_EPISODE | yes (12.8 s) | CORRECT -> CORRECT | 36 decisions (NOT_GOVERNED 15, ALLOWED 14, REFUSED 7: 4 approval pending, 3 effect-confirmation holds); 32 views skipped stale; executed: terminate_db_connections ACCEPTED (connector journal #220) | HIGH, APPROVED by the owner (local_user, channel cli, 15:35:02Z, 80 s after the request) | RECOVERED in 30.0s after terminate_db_connections (CREDITED, credited True) | PARTIAL / live CREDITED | PASS | 6 streams; M1 detection 15/15, false alarm 0/46; M2 10/15, 3/46; M3 and M4 0/15; M5 abstained (model agreement) | LLM 6/10 accepted, 4 template | 97 checks, 0 breaching; min MemAvailable 49.45 GiB; max ingress 1.2 rps |  |

**Row 39, F04 f04.25, INVALID (infrastructure).** The same RabbitMQ deploy failure as rows 35 and 36. Neither Mission
Control nor the recorder had started; they wait for the first live view. Kubelet: the pod started at 08:58:29. Every
readiness probe (`rabbitmq-diagnostics -q ping`, 2 s) timed out until 08:59:03, and the deploy gave up by 08:59:09, inside the
60 s its startup probe allows. Host CPU load (the row 36 explanation) does not cover this one. The deploy simply did not
wait; ca316e1b fixes that.

**Row 40, F04 f04.2, VALID: the HIGH action was approved by a person and executed.**
- **Fault and root cause:** detected in 22 s, root cause DB_LOCK_CONTENTION on svc-009/datastore:d0:postgres.
- **Proposed:** terminate_db_connections on dependency/postgres (HIGH). Governance opened the approval request at
  10:00:53Z (hash `bf83c04d…`, expiring 10:05:53Z).
- **Approved:** the owner ran `./odys approve` in tmux window `demo:approve` (recorded) at 10:01:13Z. The record shows
  approver_kind local_user.
- **Allowed:** governance ALLOWED it as "authorized by … (local_user)" (ledger 1652).
- **Executed:** the connector executed pg_terminate on ds-001 (the world's one PostgreSQL) at 10:01:14-15Z, rc 0, and
  marked the approval USED.
- **Credited:** the sealed evaluation shows RECOVERED in 30 s and CREDITED, `brain credited True` (terminal cast 32:37.7).
- **Not done by the automated operator:** it approved or denied nothing; its watcher only read `odys pending`.

**Row 41, F04 f04.30, INVALID (infrastructure), 13:56Z.** This was the recorded F04 for the Mission Control approval modal
(raw label g-f04). The world deploy failed about 40 s in, before the first live view, so no HIGH request was opened and
Mission Control never started. This time the RabbitMQ pod was usable (ca316e1b's wait worked). Queue-001 still had no
consumer, and the qualification's fixed 10 s per-queue budget closed during `rabbitmqctl list_consumers`. A queue consumer
has no in-process reconnect: one that starts before its broker is ready exits and comes back only on the kubelet's
CrashLoopBackOff restart (10, 20, 40, 80 s), which a 10 s budget cannot cover. ca85ff0b gives a RabbitMQ or Redis Streams
expectation the backing readiness window (120 s) to settle. It also reports the last observed reason when the window
closes mid-command. The seed is consumed; a rerun uses a new seed.

**Cluster recreated, 15:12-15:18Z.** `./odys setup` (build 30dfbc744f67, which includes ca85ff0b),
`./odys down`, then `./odys up --cpus 12 --memory-gib 40 --max-pods 250` (session until 03:12Z). Mission Control ran
with the wording fixes (cc376ad6).

**15:19Z, refused as host busy (no seed used).** The operator's launch shell also ran a `pgrep` whose pattern contained "go test",
which the busy-host check matches. That is the same mistake as 08:55Z. Nothing was launched (raw label h-f04).

**Row 42, F04 f04.71, VALID: the HIGH action was approved by the owner and executed, recorded in Mission Control's Live
perspective.**
- **Deploy:** passed with the 120 s settle window. The first live view came at 15:29:03Z, 5.5 min after `running`.
- **Fault and root cause:** detected in 12.8 s. The root cause DB_LOCK_CONTENTION at svc-021/datastore:d0:postgres was
  correct from the first diagnosis on.
- **Proposed:** terminate_db_connections on dependency/postgres (HIGH, confidence 0.67 MODERATE). Governance opened the
  approval request at 15:33:44Z (hash `033f40f8…`, expiring 15:38:42Z).
- **Approved:** the owner approved at 15:35:02Z with `./odys approve` from their own terminal. The record shows
  `channel: cli` and approver_kind local_user. The Mission Control modal was on screen (the recorder opened it and closed
  it with Esc) but was not the channel used.
- **Executed:** governance ALLOWED it at live window 24; the connector executed it (journal #220, ACCEPTED).
- **Credited:** the sealed evaluation shows RECOVERED in 30 s and CREDITED (`brain credited True`). The approval wait was
  80 s, within budget.
- **Display gap seen in the footage:** while the approval was pending, the decisions table showed those windows as
  REFUSED (rule APPROVAL_REQUIRED). They are waiting for a person, not refused. That is display wording only and is not
  fixed yet.
- **Not done by the automated operator:** it approved or denied nothing; its watcher only read `odys pending`.
- **Footage:** `~/odys-v1-out/demo/raw/` i-f04-live.webm (full screen 1080p, 23:10) and i-f04-verdict.webm. The shot
  list is section i of `SHOTLIST.md`.

### Open problems after the third set (not fixed)

- **HIGH approval requests are opened without the Engine's preconditions** (above).
- **The deploy time budget does not count the queue check.** episodeharness `ExperimentDeployOverhead` (300 s) leaves out
  async qualification, which may now wait up to 120 to 150 s per backing resource. It did not count the check before
  either.
- **Earlier pre-existing test failures are unchanged:** worldgen TestF04EdgePolicy*, liveworld
  TestEveryGeneratedWorldMaterializesOnA32VCPUHost, campaign TestHistoricalV1FreezeStillVerifiesUnchanged, episodeharness
  timeouts, and the six factory Python modules that fail the same at HEAD (compound recovery, gate A offline,
  generalization, self-observability, acceptance).
- **Mission Control still shows no credit verdict.** The live operation row stays "pending measurement".
- **The narrator's LLM text passed the grounding check on 4 of 7 decisions**; the other 3 fell back to the template.

## Recorded runs, 2026-12-11 (same host; build a9ac44bd; cluster recreated, same limits)

`./odys setup` on HEAD, then `./odys down` and `./odys up --cpus 12 --memory-gib 40 --max-pods 250`. F03 once, then F04
unpinned until the owner could approve; every attempt used a new seed. The old `odys-factory` kind cluster was already
stopped (its containers exited the day before) and was not touched.

| # | Scenario | Seed (refused) | Episode verdict | Detection (delay) | Top hypothesis vs truth | Actions considered / rejected / executed | Tier, approval | Recovery | Evaluator | Conformance | Models scored / abstained | Incident report | Guard events | Failure class |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| 43 | service-errors (F03) | 4652224273050731717 (0 refused) | VALID_EPISODE | yes (28 s) | CORRECT -> IN_TOPK | 31 decisions (ALLOWED 16, NOT_GOVERNED 14, REFUSED 1); executed: restart SUCCEEDED | LOW, none | RECOVERED in 30.0s after restart (CREDITED, credited True) | PARTIAL / live CREDITED | PASS | 6/6 streams scored (8664 windows scored, 720 abstained) | LLM 1/7 accepted, 6 template | 93 checks, 0 breaching; min MemAvailable 23.3 GiB; max ingress 0.8 rps |  |
| 44 | postgres-lock-contention (F04) | 8494591568873928391 (15 refused) | INVALID_EPISODE | n/a | n/a | 9 decisions (ALLOWED 9); executed: none | -, none | n/a | n/a / live n/a | n/a | n/a | none | 36 checks, 2 breaching; min MemAvailable 13.92 GiB; max ingress 1.24 rps | infrastructure (host disk): the guard stopped the episode at 525 s, disk free 11.98 GiB under its 12 GiB floor |
| 45 | postgres-lock-contention (F04) | 8107940666473375280 (10 refused) | VALID_EPISODE | yes (21 s) | CORRECT -> CORRECT | 32 decisions (ALLOWED 22, PENDING_APPROVAL 8, REFUSED 2); executed: none | HIGH, EXPIRED (REQUEST_TTL) | RECOVERED (by EXPERIMENT_SAFETY_RESTORATION) | PARTIAL / live NO_EXECUTION | PASS | 6/6 streams scored (7560 windows scored, 600 abstained) | template (2 failure(s) of the strict grounding check: the whole text i) | 100 checks, 0 breaching; min MemAvailable 12.95 GiB; max ingress 0.84 rps |  |
| 46 | postgres-lock-contention (F04) | 3226869911632813242 (143 refused) | VALID_EPISODE | yes (14 s) | CORRECT -> IN_TOPK | 43 decisions (ALLOWED 43); executed: none | -, none | RECOVERED (by EXPERIMENT_SAFETY_RESTORATION) | PARTIAL / live NO_EXECUTION | PASS | 6/6 streams scored (6048 windows scored, 480 abstained) | LLM 9/11 accepted, 2 template | 103 checks, 0 breaching; min MemAvailable 55.76 GiB; max ingress 1.16 rps |  |

- **Row 43, F03 f03.1 (24 services), VALID.** Detected in 28 s; the LOW restart of svc-000 ran by policy at 03:58:16Z
  and was credited (recovered in 30 s).
- **Row 44, F04 f04.16, INVALID (infrastructure: host disk).** The guard stopped the episode 525 s in: free disk was
  11.98 GiB against its 12 GiB floor (two samples). F03's outputs had used the margin. The Docker build cache (7.7 GB)
  was cleared before the rerun.
- **Row 45, F04 f04.27 (22 services), VALID; the HIGH request expired.** Governance opened the request for
  terminate_db_connections at 04:49:10Z, expiring 04:54:10Z. Nobody decided it; nothing was executed, and the
  experiment's own restoration ended the fault. The notification of the request reached the owner after it expired.
- **Row 46, F04 f04.171 (18 services), VALID; no request.** The Brain led with DB_LOCK_CONTENTION at
  svc-013/datastore:d0:postgres, but its local pre-check refused terminate_db_connections in 13 windows: "the
  telemetry-health gate failed: DEGRADED: 1 cited metric sample(s) carry a STALE or UNKNOWN scrape freshness". No
  approval was requested and nothing ran.

The final videos use row 43 for the LOW fix and row 42 (2026-12-10) for the full HIGH chain, each beat labelled with its
own episode and date; rows 45 and 46 appear as two short safety beats.

### Post-release list

- **Queue consumers reconnect with backoff.** This is the real fix behind the 120 s settle window (ca85ff0b). Today a
  RabbitMQ consumer has no in-process reconnect: one that starts before its broker is ready exits and returns only on
  the kubelet's CrashLoopBackOff restart. The deploy qualification waits that out (row 41 failed before the window was
  widened). With an in-process reconnect and backoff, the consumer registers seconds after the broker is ready, and the
  window could shrink back.
- **M5 declares its NumPy need.** The M5 formula streams are declared stdlib-only, so the runtime-pin gate skips them,
  but their inference imports NumPy. On an interpreter without NumPy they refuse every window with INFERENCE_ERROR
  (fail closed, never a score) instead of the gate's RUNTIME_PIN_MISMATCH. test_odys_models accepts exactly that case
  outside the model runtime.
- **`/?view=live` with no episode id opens the running episode** (2026-12-11). Today it says no live episode is
  named, so a browser kept on that address cannot follow a new run.
- **The decision timeline after a request expires** still reads "Approved: not yet, waiting for a person" (row 45). It
  should say the request expired and nothing ran.
- **"Verified" shows the end of the live window** in which 5xx stopped; it can read a few seconds before "Executed"
  (row 43: 03:58:14Z vs 03:58:16Z). Show the execution-relative time instead.
- **Tests that read lab-only or private data.** test_acceptance (r4 replay), test_compound_recovery (the private
  evaluator doc), test_formula_shadow_gate/scoring and the parity agreement check (model artifacts), and test_fo_case
  (the lab release) skip with the reason when that data is absent. Moving their inputs into fixtures would let them run
  everywhere.
