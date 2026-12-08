# Scenarios: execution and remediation capability

ODYS has 14 fault scenarios: nine single faults and five compounds of two faults, and three healthy controls with no
fault (section Healthy controls). This page names them, then states,
for each one, whether it can be executed from this repository and what remediation capability exists for it. The tables
below the first were established by reading the source; **no scenario was executed to produce them**, and the tables
say so where it matters.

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

**0 of 14 are `RUNNABLE_AND_VERIFIED`: none has been run on a real cluster from this repository.** `./odys run
<NAME>|--all` hands every one of the 14 to the Factory's own runner on a cluster that `./odys up` created
([QUICKSTART.md](QUICKSTART.md#odys-run)); there is no approval record, release binding, lift or opt-in to write first. In the
offline tests, with the episode runner and the cluster replaced, each scenario reaches the runner
(`factory/tests/test_odys_spine.py`, `test_local_env.py`).

| Name | Fault | Actuator | World needs | Before the episode | Status |
|---|---|---|---|---|---|
| `pod-crash` | pod crash and restart | `F-POD-CRASH` | - | - | `IMPLEMENTED_NOT_TESTED` |
| `service-latency` | service latency | `F-SERVICE-LATENCY` | - | the pre-injection gate (below) | `IMPLEMENTED_NOT_TESTED` |
| `service-errors` | application error rate | `F-ERROR-RATE` | - | - | `IMPLEMENTED_NOT_TESTED` |
| `postgres-lock-contention` | database lock contention | `F-PG-LOCK-CONTENTION` | PostgreSQL | the bounded-lock rule | `IMPLEMENTED_NOT_TESTED` |
| `redis-latency` | Redis latency | `F-REDIS-LATENCY` | Redis | - | `IMPLEMENTED_NOT_TESTED` |
| `bad-deploy` | bad deployment | `F-BAD-DEPLOY` | the faulty image on every node | built, loaded and verified automatically | `IMPLEMENTED_NOT_TESTED` |
| `kafka-consumer-lag` | Kafka consumer slowdown | `F-KAFKA-CONSUMER-SLOWDOWN` | Kafka | the provider image, pre-pulled | `IMPLEMENTED_NOT_TESTED` |
| `rabbitmq-consumer-lag` | RabbitMQ consumer slowdown | `F-RABBIT-CONSUMER-SLOWDOWN` | RabbitMQ | the provider image, pre-pulled | `IMPLEMENTED_NOT_TESTED` |
| `object-store-latency` | object-storage latency | `F-MINIO-LATENCY` | MinIO | the provider image, pre-pulled | `IMPLEMENTED_NOT_TESTED` |
| `chained-latency-pod-crash` | latency, then pod crash | `service-latency` then `pod-crash` | - | the pre-injection gate | `IMPLEMENTED_NOT_TESTED` (rare worlds, below) |
| `chained-errors-pod-crash` | error rate, then pod crash | `service-errors` then `pod-crash` | - | - | `IMPLEMENTED_NOT_TESTED` |
| `errors-plus-bad-deploy` | error rate and bad deployment, unrelated services | `service-errors` and `bad-deploy` | the faulty image | built, loaded and verified automatically | `IMPLEMENTED_NOT_TESTED` |
| `errors-plus-pod-crash` | error rate and pod crash, unrelated services | `service-errors` and `pod-crash` | - | - | `IMPLEMENTED_NOT_TESTED` |
| `chained-kafka-lag-pod-crash` | Kafka consumer slowdown, then pod crash | `kafka-consumer-lag` then `pod-crash` | Kafka | the provider image, pre-pulled | `IMPLEMENTED_NOT_TESTED` |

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

What exists for every scenario in the source, without having been run here: the fault actuator
(`arena/internal/fault/actuator/`), world generation from a seed (`arena/internal/worldgen`), fault removal and
cleanup by the executor, telemetry capture, evidence sealing and the evaluators. The seed of an episode is derived
from the cluster identity and the scenario, so a new cluster generates different worlds than the lab did
([QUICKSTART.md](QUICKSTART.md#seeds)). `errors-plus-bad-deploy` and `errors-plus-pod-crash` also draw candidates from the larger `small-dense` regime, which needs
about 8 CPUs and 13.2 GiB ([SCALE.md](SCALE.md)).

The one recorded 14-scenario campaign, on an earlier private release, launched 9 and completed 8 as valid experiments
([EVALUATION.md](EVALUATION.md#private-records)). So 14 of 14 has not been completed on any configuration.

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

Steps 1 to 5 are implemented. Step 6 does not happen from `odys run` today: it governs each episode after the seal
and hands allowed actions to an executor that refuses. The connector Engine can execute only through a direct
`governance.py govern` call on live data, which has never run against a real cluster
([SAFETY.md](SAFETY.md#the-executor)). No execution or recovery evidence exists for any scenario; the tests of the
executor use stand-ins. So the result is:

| Class | Count | Scenarios |
|---|---|---|
| Automatically remediable and verified | **0** | - |
| Remediable only with human approval | **1** | `bad-deploy` (rollback). Not executed today even when approved |
| Recommendation only | **9** | `service-latency`, `service-errors` (restart); `kafka-consumer-lag`, `rabbitmq-consumer-lag` (scale); and the five compounds, for one of their two faults |
| No application remediation defined | **4** | `pod-crash`, `postgres-lock-contention`, `redis-latency`, `object-store-latency` (the Brain escalates to a human) |

| Name | Brain's selected action | Executor catalogue | Governance | Execution | Evidence | Blockers |
|---|---|---|---|---|---|---|
| `pod-crash` | escalate (page): the workload controller already replaces crashed pods | observe platform self-healing | no approval needed; nothing to execute | none defined | none | none: no application action is intended |
| `service-latency` | restart the workload | restart workload | LOW: rules only, no approval | the Engine's `rollout restart`; not executed by `odys run` today | stand-ins only | no execution path from `odys run`; restarting replaces the faulted pod, which removes the fault rather than repairing it |
| `service-errors` | restart the workload | restart workload | rules only | as `service-latency` | stand-ins only | as `service-latency` |
| `postgres-lock-contention` | escalate: no application action restores a datastore | none | - | not implemented | none | no action defined |
| `redis-latency` | escalate | none | - | not implemented | none | no action defined |
| `bad-deploy` | roll back to the previous revision | rollout undo | HIGH: needs rollout evidence and an approval (`odys approve`, Mission Control, or `--approve-high auto`) | the Engine's `rollout undo`; not executed by `odys run` today | stand-ins only | no execution path from `odys run`; an approval is a file, not a signature |
| `kafka-consumer-lag` | scale consumers by one | restart workload | LOW: rules and the scale bounds (1 to 5 replicas, at most 2 per step) | the Engine's `scale`; not executed by `odys run` today | stand-ins only | the Brain's action and the family catalogue disagree; no execution path from `odys run` |
| `rabbitmq-consumer-lag` | scale consumers by one | restart workload | as `kafka-consumer-lag` | as `kafka-consumer-lag` | stand-ins only | as `kafka-consumer-lag` |
| `object-store-latency` | escalate | none | - | not implemented | none | no action defined |
| `chained-latency-pod-crash` | one action, for the fault its leading hypothesis names (restart or escalate) | restart, then self-healing | per action | per action | none | one action per decision and one per episode; which fault leads is not determined |
| `chained-errors-pod-crash` | restart or escalate | restart, then self-healing | per action | per action | none | as `chained-latency-pod-crash` |
| `errors-plus-bad-deploy` | restart or rollback | restart and rollout undo | approval if rollback | per action | none | as `chained-latency-pod-crash`, and `bad-deploy`'s |
| `errors-plus-pod-crash` | restart or escalate | restart and self-healing | per action | per action | none | as `chained-latency-pod-crash` |
| `chained-kafka-lag-pod-crash` | scale or escalate | restart, then self-healing | per action | per action | none | as `chained-latency-pod-crash`, and `kafka-consumer-lag`'s |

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
| `odys run` | governs after the seal, with no connector binding | `apps/odys-cli/pipeline.py` |
| Connector Engine | executes only for a live decision whose `LIVE_AUTHORITY` passes, after its own re-checks, once, with no retry | `factory/connector/engine.py` |
| Factory | every episode is prepared with `ARENA_FACTORY_AUTO_REMEDIATION` set to `false` | `factory/family_inputs.py`, `arena_episode.py` |
| Arena executor | has no remediation controller and no Brain handoff path | `arena/cmd/arena-gate/factoryrun.go` |

`odys run --mode` (default `auto`) and `--approve-high` set the remediation policy mode and the campaign's approval
setting; they decide what governance allows, not whether the run executes.

### What remains open

The live path is implemented: one governed decision on live data goes once to the connector Engine, which re-checks
everything before its bounded executor may act, and the executed action can be measured and evaluated afterwards
(`odys govern outcome`). It has been tested offline against stand-ins only. No `odys` command submits a live decision,
and the path has not run against a real cluster. Running an action there would first need a scenario that has run locally.
