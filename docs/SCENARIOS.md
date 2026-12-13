# Scenarios: execution and remediation capability

ODYS has 14 fault scenarios: nine single faults and five compounds of two faults, and three healthy controls with no
fault (section Healthy controls). This page names them, then states,
for each one, whether it can be executed from this repository and what remediation capability exists for it. The tables
below the first were established by reading the source, then updated with the live runs of 2026-12-07 to 2026-12-11
recorded in [LIVE-VALIDATION.md](LIVE-VALIDATION.md). Row numbers below are that page's ("cycle", "rerun" and the
numbered rows after them).

## The 14 scenarios

Each scenario has a plain name, after what it does. `./odys scenarios` lists them and `./odys run <NAME>` runs one.
The alias is the scenario's short code: `./odys run` accepts it too, and it is the identity every record keeps (the
campaign record, the seed, the sealed evidence and the evaluator's scorecards name the code, never the name). The
names are kept in one table, `factory/scenario_names.py`, which `odys` and Mission Control translate through.

| Name | Alias | What it injects | Expected remediation | Remediation tier |
|---|---|---|---|---|
| `pod-crash` | `F01` | crashes one pod of a service; its workload controller starts a new one | none by ODYS: the platform restarts the pod; the Brain escalates to a person | escalation only |
| `service-latency` | `F02` | adds latency to the answers of one service | restart the workload | recommendation (LOW risk) |
| `service-errors` | `F03` | makes one service answer part of its requests with errors | restart the workload | recommendation (LOW risk) |
| `postgres-lock-contention` | `F04` | holds row locks in PostgreSQL so the queries of its callers wait | none: no application action restores a datastore; the Brain escalates | escalation only |
| `redis-latency` | `F05` | slows the answers of a Redis cache | none: the Brain escalates | escalation only |
| `bad-deploy` | `F06` | rolls a faulty image out to one deployment | roll back to the previous revision | needs human approval (HIGH risk) |
| `kafka-consumer-lag` | `F07` | slows a Kafka consumer so that its lag grows | restart the slowed consumer | recommendation (LOW risk) |
| `rabbitmq-consumer-lag` | `F08` | slows a RabbitMQ consumer so that its queue grows | restart the slowed consumer | recommendation (LOW risk) |
| `object-store-latency` | `F09` | slows the answers of the MinIO object store | none: the Brain escalates | escalation only |
| `chained-latency-pod-crash` | `DC-1v2` | latency on a calling service, then a pod crash of its direct synchronous callee (one causal chain) | one action per decision: restart for the latency, escalation for the crash | recommendation (LOW risk) |
| `chained-errors-pod-crash` | `DC-2v2` | errors on a calling service, then a pod crash of a direct callee (one causal chain) | one action per decision: restart for the errors, escalation for the crash | recommendation (LOW risk) |
| `errors-plus-bad-deploy` | `IC-1` | errors on one service and a faulty rollout on an unrelated service (two independent branches) | one action per decision: restart for the errors, or a rollback (with approval) for the bad deploy | recommendation; the rollback needs human approval (HIGH risk) |
| `errors-plus-pod-crash` | `IC-2v2` | errors on one service and a pod crash on an unrelated service (independent) | one action per decision: restart for the errors, escalation for the crash | recommendation (LOW risk) |
| `chained-kafka-lag-pod-crash` | `QW-1v2` | a Kafka consumer slowdown, then a pod crash of that same consumer | one action per decision: restart the consumer for the lag, escalation for the crash | recommendation (LOW risk) |

The remediation tier is what governance would ask of the Brain's action: a LOW-risk recommendation needs no approval,
a HIGH-risk action needs one, and escalation only means no application action is defined (a person is paged). A
compound gets one action per decision, for whichever of its two faults the Brain's leading hypothesis names.

## Healthy controls

Three more names run a world with **no fault** in it. They measure false incidents and false actions: whatever the Brain
opens and whatever the live remediation loop recommends or executes during a control is wrong by construction.
`./odys scenarios` lists them with kind `control`; `./odys run <NAME>` runs one. `./odys run --all` runs the 14
scenarios above and never the controls, so a control runs only when it is asked for by name (or by its alias).

| Name | Alias | What it injects | Expected remediation | Remediation tier |
|---|---|---|---|---|
| `healthy` | `HC-1` | nothing: a healthy world for the whole window (a control) | none: any incident or action is a false one | none (a control) |
| `healthy-harmless-deploy` | `HC-2` | nothing faulty: a harmless rolling update of one service (same image, a pod-template annotation) where a fault would be injected | none: any incident or action is a false one | none (a control) |
| `healthy-traffic-surge` | `HC-3` | nothing faulty: the front-door traffic doubles for 5 minutes, within the guard ceilings, where a fault would be injected | none: any incident or action is a false one | none (a control) |

How each one runs (executor token `arena-gate factory-run E1/v15`, `E1/v16`, `E1/v17`; harness versions 15, 16, 17 of
the E1 healthy shape):

- Every control is the E1 shape with zero faults, under its world's own load-profile plan (never the 10 rps tier), on
  the same fixed 17 minute window as every fault episode, with the live remediation loop running as usual in the
  campaign's mode. The plan, the sealed truth and the Brain-visible view carry no fault.
- `healthy`: nothing happens in the window.
- `healthy-harmless-deploy`: 180 s into the window (the earliest instant a single-fault episode injects), the world's
  first entry service is rolled to a pod template that differs only by the annotation `arena.aiops/harmless-rollout`.
  The image, command, environment, resources and replica count are unchanged, and the Deployment controller's default
  rolling update keeps a Ready pod throughout. The harness waits (at most 4 minutes) until every pod was replaced and is
  Ready on the unchanged image; a read with no Ready pod, a changed image or replica count, or a rollout that does not
  complete fails the episode.
- `healthy-traffic-surge`: from 180 s to 480 s into the window the world's own traffic driver (`arena-traffic`) runs 2
  replicas instead of 1, so the front door carries twice its planned rate; then it is scaled back to 1. The planner
  admits only a world whose doubled front-door peak is at most 2.0 rps (two thirds of the kept 3.0 rps guard ingress
  ceiling), and the harness refuses a surge above the ceiling itself. No ceiling is raised.

Planning. A control is planned like a single fault on the run profile's worlds (small-sparse by default), under the
same kept ceilings, without the steps that need a fault: the world generates with an eligible load profile, the
executor's static deploy admission and the deploy's queue progress hold, the front door the executor drives (the load
profile's peak, doubled for the surge) is within 2.0 rps, the projected internal HTTP peak, cumulative HTTP and trace
spans stay within half of their guard ceilings, the host admits the world, and the deploy control needs an entry
service to roll.

Valid. A control episode is VALID (`VALID_EPISODE`) when it ran as planned: the executor's records name no fault and the
control action COMPLETED (for the deploy control: the rollout completed with the service Ready throughout; for the
surge: the driver reached 2 Ready replicas and came back to 1), the guard and the barrier released it and cleanup is
CLEAN. Its fault manifestation is `NO_FAULT`.

Scoring (`factory/control_eval.py`, through the evaluator's usual seals, intake, truth gate and post-seal leakage
check). A control's scorecard carries a `control` block instead of detection, diagnosis and recovery:

- false incidents: every decision that opened an incident, in the post-seal Brain sequence and in the live loop's
  record, with when (opened at, seconds from the window start and from the control action) and what (incident id, the
  leading hypothesis' component and mechanism, the outcome);
- false actions: every decision that recommended an action, with its kind, target, tier, governance outcome, and
  whether the live loop executed it (the execution's action, target and outcome);
- the verdict: **PASS** with no false incident and no false action in either source, otherwise **FAIL**. A missing live
  record is reported and does not fail the control. Nothing fails because there is no fault: no onset, detection
  delay, root cause or recovery is scored.

## Status values

| Status | Meaning |
|---|---|
| `RUNNABLE_AND_VERIFIED` | completed on the claimed configuration, with its evidence |
| `IMPLEMENTED_NOT_TESTED` | every part exists and can start, but no run has completed |
| `BLOCKED_BY_DEPENDENCY` | cannot start: something it needs is missing or not accepted here |
| `UNSUPPORTED` | not offered on this configuration by design |
| `FAILED` | started and did not complete |

## Execution from this repository, on the local profile

**14 of 14 are `RUNNABLE_AND_VERIFIED` on one configuration**: each has at least one VALID live episode, run with
`./odys run` on an ODYS-owned kind cluster on one cloud VM ([LIVE-VALIDATION.md](LIVE-VALIDATION.md)). A VALID episode
says the experiment worked; it does not say the Brain was right or that an action was credited, and each is a single
live run on one host. `./odys run
<NAME>|--all` hands every one of the 14 to the Factory's own runner on a cluster that `./odys up` created
([QUICKSTART.md](QUICKSTART.md#odys-run)); there is no approval record, release binding, lift or opt-in to write first. In the
offline tests, with the episode runner and the cluster replaced, each scenario reaches the runner
(`factory/tests/test_odys_spine.py`, `test_local_env.py`).

| Name | Fault | Actuator | World needs | Before the episode | Status |
|---|---|---|---|---|---|
| `pod-crash` | pod crash and restart | `F-POD-CRASH` | - | - | `RUNNABLE_AND_VERIFIED`: VALID in rerun row 3, row 33 |
| `service-latency` | service latency | `F-SERVICE-LATENCY` | - | the pre-injection gate (below) | `RUNNABLE_AND_VERIFIED`: VALID in cycle row 3, rerun row 4 |
| `service-errors` | application error rate | `F-ERROR-RATE` | - | - | `RUNNABLE_AND_VERIFIED`: VALID in cycle row 1, rerun row 1, rows 37 and 43 |
| `postgres-lock-contention` | database lock contention | `F-PG-LOCK-CONTENTION` | PostgreSQL | the bounded-lock rule | `RUNNABLE_AND_VERIFIED`: VALID in cycle row 18, rerun row 17, rows 38, 40, 42, 45 and 46 |
| `redis-latency` | Redis latency | `F-REDIS-LATENCY` | Redis | - | `RUNNABLE_AND_VERIFIED`: VALID in cycle row 9, rerun row 5 |
| `bad-deploy` | bad deployment | `F-BAD-DEPLOY` | the faulty image on every node | built, loaded and verified automatically | `RUNNABLE_AND_VERIFIED`: VALID in cycle rows 14, 16, 20 and 22, rerun rows 16 and 32 |
| `kafka-consumer-lag` | Kafka consumer slowdown | `F-KAFKA-CONSUMER-SLOWDOWN` | Kafka | the provider image, pre-pulled | `RUNNABLE_AND_VERIFIED`: VALID in cycle row 6, rerun row 6 |
| `rabbitmq-consumer-lag` | RabbitMQ consumer slowdown | `F-RABBIT-CONSUMER-SLOWDOWN` | RabbitMQ | the provider image, pre-pulled | `RUNNABLE_AND_VERIFIED`: VALID in cycle row 7, rerun row 7 |
| `object-store-latency` | object-storage latency | `F-MINIO-LATENCY` | MinIO | the provider image, pre-pulled | `RUNNABLE_AND_VERIFIED`: VALID in cycle row 8, rerun row 8, row 34 |
| `chained-latency-pod-crash` | latency, then pod crash | `service-latency` then `pod-crash` | - | the pre-injection gate | `RUNNABLE_AND_VERIFIED`: VALID in rerun row 9 (rare worlds, below) |
| `chained-errors-pod-crash` | error rate, then pod crash | `service-errors` then `pod-crash` | - | - | `RUNNABLE_AND_VERIFIED`: VALID in cycle row 19, rerun row 24 |
| `errors-plus-bad-deploy` | error rate and bad deployment, unrelated services | `service-errors` and `bad-deploy` | the faulty image | built, loaded and verified automatically | `RUNNABLE_AND_VERIFIED`: VALID in cycle row 15, rerun row 31 |
| `errors-plus-pod-crash` | error rate and pod crash, unrelated services | `service-errors` and `pod-crash` | - | - | `RUNNABLE_AND_VERIFIED`: VALID in rerun row 29 |
| `chained-kafka-lag-pod-crash` | Kafka consumer slowdown, then pod crash | `kafka-consumer-lag` then `pod-crash` | Kafka | the provider image, pre-pulled | `RUNNABLE_AND_VERIFIED`: VALID in rerun row 30 |

- **The pre-injection gate (`service-latency`, `chained-latency-pod-crash`).** Rule F02-MTA-1: the executor measures the episode's own healthy baseline B
  immediately before it injects and refuses unless B x A x 1.25 < 300 rps. A is 6.43, the largest amplification ever
  sealed, until a measured value exists for this build on this cluster (`factory/rules/f02_screen.py`).
  `factory_episode.run` records each `service-latency` episode's measured amplification (`f02_screen.record_episode`: the guard's peak
  internal request rate during the fault over B), so A = max(6.43, measured); a lower measurement never lowers A.
- **`chained-latency-pod-crash` worlds are rare.** Most generated candidates fail the front-door ceiling, the traffic projection or the
  causal-chain pairing of cause and direct callee. In offline planning (not a run), the planner found one eligible
  small-sparse world among about 1,092 judged, counted under the earlier balloon rule; the first live run re-measures it ([known limitations](QUICKSTART.md#known-limitations)).
- **The faulty image (`bad-deploy`, `errors-plus-bad-deploy`).** Built offline from `arena/Dockerfile.bad-deploy`, loaded on every node and
  verified against this build, its runtime image, the cluster's nodes and its kube-system UID before the episode
  (`factory/world_images.py`, `f06_image_verify.py`). `odys run --plan` skips that preparation: it plans `bad-deploy` and `errors-plus-bad-deploy`
  up to the world selection and reports the image as `WOULD_BUILD` until an executed run has built it
  ([known limitations](QUICKSTART.md#known-limitations)).
- **The provider images (Kafka, RabbitMQ, MinIO, PostgreSQL, Redis)** are pulled and loaded on the nodes by `./odys up`.
- **No opt-in.** The arena executor (`arena/cmd/arena-gate/factoryrun.go`) reads no provider opt-in and no `postgres-lock-contention` approval
  variable: the PostgreSQL lock and provider actuators run under the same caps, STOP and cleanup as every other.

What exists for every scenario in the source: the fault actuator
(`arena/internal/fault/actuator/`), world generation from a seed (`arena/internal/worldgen`), fault removal and
cleanup by the executor, telemetry capture, evidence sealing and the evaluators. The seed of an episode is derived
from the cluster identity and the scenario, so a new cluster generates different worlds than the lab did
([QUICKSTART.md](QUICKSTART.md#seeds)). `errors-plus-bad-deploy` and `errors-plus-pod-crash` also draw candidates from the larger `small-dense` regime, which needs
about 8 CPUs and 13.2 GiB ([SCALE.md](SCALE.md)).

The one recorded 14-scenario campaign on an earlier private release launched 9 and completed 8 as valid experiments
([EVALUATION.md](EVALUATION.md#private-records)). The live runs of 2026-12-07 to 2026-12-11 completed each of the 14 as
a VALID episode at least once, over several campaigns and reruns on one host ([LIVE-VALIDATION.md](LIVE-VALIDATION.md)).

## Remediation capability

Seven things are kept apart here, because they are often counted together:

1. **Fault injection** by the executor.
2. **Factory cleanup**: the executor removes the fault it injected and destroys the world. This always runs. It is
   experiment safety and is never counted as remediation.
3. **Detection and diagnosis** by the Brain.
4. **Recommended application remediation**: the one action the Brain's decision selects.
5. **Governance**: the verdict on that action, `ALLOWED` or `REFUSED`.
6. **Execution** of the action against the cluster.
7. **Verified recovery** attributed to that action.

Steps 1 to 7 are implemented. During `odys run` the live remediation loop (`apps/odys-cli/live_loop.py`) runs the Brain
and governance on each episode's live views; in mode `auto` (the default) the connector Engine executes an allowed LOW
action once, and a HIGH action once only after `./odys approve`; `--mode observe` executes nothing
([SAFETY.md](SAFETY.md#the-executor)). The governance of the sealed sequence after the episode still hands allowed
actions to an executor that refuses. Step 7 is the evaluator's live evaluation of the loop's record. The evidence below
is from single live runs on one host ([LIVE-VALIDATION.md](LIVE-VALIDATION.md)); a credited recovery is not a rate.
So the result is:

| Class | Count | Scenarios |
|---|---|---|
| Automatically remediated live, recovery credited (LOW) | **2** | `service-errors` (restart: cycle row 1, rerun row 1, rows 37 and 43), `service-latency` (restart: rerun row 4) |
| Remediated live after a human approval, recovery credited (HIGH) | **2** | `bad-deploy` (rollback: rerun row 16), `postgres-lock-contention` (terminate_db_connections: rows 40 and 42) |
| Recommendation (LOW), no credited live recovery | **7** | `kafka-consumer-lag`, `rabbitmq-consumer-lag` (restart); and the five compounds, for one of their two faults |
| No application remediation defined | **3** | `pod-crash`, `redis-latency`, `object-store-latency` (the Brain escalates to a human) |

| Name | Brain's selected action | Executor catalogue | Governance | Execution | Evidence | Blockers |
|---|---|---|---|---|---|---|
| `pod-crash` | escalate (page): the workload controller already replaces crashed pods | observe platform self-healing | no approval needed; nothing to execute | none defined (an escalation record, no cluster call) | escalate executed live, not credited: the recovery was excluded as experiment cleanup (rerun row 3, row 33) | none: no application action is intended |
| `service-latency` | restart the workload | restart workload | LOW: rules only, no approval | the Engine's `rollout restart`, by the live loop | restart executed and credited (rerun row 4) | restarting replaces the faulted pod, which removes the fault rather than repairing it |
| `service-errors` | restart the workload | restart workload | rules only | as `service-latency` | restart executed and credited (cycle row 1, rerun row 1, rows 37 and 43) | as `service-latency` |
| `postgres-lock-contention` | terminate_db_connections on the world's one PostgreSQL when the lock-contention signature is present, else escalate | none in the family table; the Engine's `exec` into the PostgreSQL pod | HIGH: needs an approval | the Engine's `exec`, by the live loop after `odys approve` | approved by a person, executed and credited (rows 40, 42); executed and not credited (rerun row 17); approved and blocked by the Engine on a world with two PostgreSQL pods (row 38); request expired (row 45) | no request was opened in cycle row 18 (not proposed) or row 46 (refused by the Brain's own pre-check); governance opens the approval request without the Engine's preconditions |
| `redis-latency` | escalate | none | - | not implemented | escalate executed live, not credited (rerun row 5) | no action defined |
| `bad-deploy` | roll back to the previous revision | rollout undo | HIGH: needs rollout evidence and an approval (`odys approve`, Mission Control, or `--approve-high auto`) | the Engine's `rollout undo`, by the live loop after an approval | approved by a person, executed and credited (rerun row 16); request expired (cycle row 16, rerun row 32); denied by the automated operator (cycle row 22) | an approval is a file, not a signature; the Brain does not always propose the rollback (cycle row 20) |
| `kafka-consumer-lag` | restart the slowed consumer | restart workload | LOW: rules only, no approval | the Engine's `rollout restart`, by the live loop | restart executed, not credited: recovered before the action (rerun row 6) | no credited live recovery yet |
| `rabbitmq-consumer-lag` | restart the slowed consumer | restart workload | as `kafka-consumer-lag` | as `kafka-consumer-lag` | escalate executed, not credited (cycle row 7); no action (rerun row 7) | as `kafka-consumer-lag` |
| `object-store-latency` | escalate | none | - | not implemented | escalate executed live, not credited (rerun row 8, row 34) | no action defined |
| `chained-latency-pod-crash` | one action, for the fault its leading hypothesis names (restart or escalate) | restart, then self-healing | per action | per action | no action executed (rerun row 9) | one action per decision and one per episode; which fault leads is not determined |
| `chained-errors-pod-crash` | restart or escalate | restart, then self-healing | per action | per action | restart executed, not credited (rerun row 24) | as `chained-latency-pod-crash` |
| `errors-plus-bad-deploy` | restart or rollback | restart and rollout undo | approval if rollback | per action | restart executed, not credited; no rollback proposed (rerun row 31) | as `chained-latency-pod-crash`, and `bad-deploy`'s |
| `errors-plus-pod-crash` | restart or escalate | restart and self-healing | per action | per action | escalate executed; not credited by the live evaluation, credited by the compound recovery contract r4 (rerun row 29) | as `chained-latency-pod-crash` |
| `chained-kafka-lag-pod-crash` | restart or escalate | restart, then self-healing | per action | per action | restart executed; not credited by the live evaluation, credited by the compound recovery contract r4 (rerun row 30) | as `chained-latency-pod-crash`, and `kafka-consumer-lag`'s |

Sources: the Brain's action table (`apps/odys-brain/odys_brain/decide.py`), the family table
(`factory/families.py`), governance (`factory/governance.py`, `connector/policy.py`,
`factory/policy/remediation-policy.json`) and the executor (`factory/connector/executor.py`).

### Permissions an execution would need

Restart and rollback patch a Deployment (`get`, `patch` on `deployments`; rollback also lists ReplicaSets); scale
updates `deployments/scale`; `terminate_db_connections` needs `pods/exec` on the PostgreSQL pod. `odys run` grants the
executor's service account exactly the policy's actions in each world namespace, and `pods/exec` on exactly the one
running PostgreSQL pod, while the episode runs, and removes and verifies the grant at teardown
([SAFETY.md](SAFETY.md#the-executor)).

### What stands between a decision and execution

Each of these holds today, and each is tested:

| Layer | Behaviour | Code |
|---|---|---|
| Brain | decides in OBSERVE or SHADOW only; it never asks for execution | `apps/odys-brain/odys_brain/decide.py` |
| Governance | every rule must pass; HIGH actions need an approval; without a connector binding, allowed actions go to `NoExecutor`, which refuses and counts | `factory/governance.py` |
| `odys run` | the live loop governs during the episode on the live path; the sealed sequence is governed again after the seal, with no connector binding | `apps/odys-cli/live_loop.py`, `apps/odys-cli/pipeline.py` |
| Connector Engine | executes only for a live decision whose `LIVE_AUTHORITY` passes, after its own re-checks, once, with no retry | `factory/connector/engine.py` |
| Factory | every episode is prepared with `ARENA_FACTORY_AUTO_REMEDIATION` set to `false` | `factory/family_inputs.py`, `arena_episode.py` |
| Arena executor | has no remediation controller and no Brain handoff path | `arena/cmd/arena-gate/factoryrun.go` |

`odys run --mode` (default `auto`) sets the remediation policy mode: in `auto` the live loop executes what governance
allows, in `observe` it executes nothing. `--approve-high auto` sets the campaign's approval setting, which reaches the
post-seal governance by argument.

### What remains open

The live path is implemented: one governed decision on live data goes once to the connector Engine, which re-checks
everything before its bounded executor may act, and the executed action can be measured and evaluated afterwards
(`odys govern outcome`). `odys run` submits live decisions through the live loop, and
[LIVE-VALIDATION.md](LIVE-VALIDATION.md) records executed and credited actions in single live runs on one host. Open
problems recorded there include approval requests opened without the Engine's preconditions and scenarios whose
expected action the Brain did not always propose.
