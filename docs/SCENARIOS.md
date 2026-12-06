# Scenarios: execution and remediation capability

ODYS has 14 fault scenarios: nine single-fault families and five compounds of two faults. This page states, for each
one, whether it can be executed from this repository and what remediation capability exists for it. Both tables were
established by reading the source; **no scenario was executed to produce them**, and the tables say so where it
matters. The ids are stable identifiers; `./odys scenarios` lists them.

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
<SCENARIO>|--all` hands every one of the 14 to the Factory's own runner on a cluster that `./odys up` created
([QUICKSTART.md](QUICKSTART.md#odys-run)); there is no approval record, release binding, lift or opt-in to write first. In the
offline tests, with the episode runner and the cluster replaced, each scenario reaches the runner
(`factory/tests/test_odys_spine.py`, `test_local_env.py`).

| Id | Fault | Actuator | World needs | Before the episode | Status |
|---|---|---|---|---|---|
| F01 | pod crash and restart | `F-POD-CRASH` | - | - | `IMPLEMENTED_NOT_TESTED` |
| F02 | service latency | `F-SERVICE-LATENCY` | - | the pre-injection gate (below) | `IMPLEMENTED_NOT_TESTED` |
| F03 | application error rate | `F-ERROR-RATE` | - | - | `IMPLEMENTED_NOT_TESTED` |
| F04 | database lock contention | `F-PG-LOCK-CONTENTION` | PostgreSQL | the bounded-lock rule | `IMPLEMENTED_NOT_TESTED` |
| F05 | Redis latency | `F-REDIS-LATENCY` | Redis | - | `IMPLEMENTED_NOT_TESTED` |
| F06 | bad deployment | `F-BAD-DEPLOY` | the faulty image on every node | built, loaded and verified automatically | `IMPLEMENTED_NOT_TESTED` |
| F07 | Kafka consumer slowdown | `F-KAFKA-CONSUMER-SLOWDOWN` | Kafka | the provider image, pre-pulled | `IMPLEMENTED_NOT_TESTED` |
| F08 | RabbitMQ consumer slowdown | `F-RABBIT-CONSUMER-SLOWDOWN` | RabbitMQ | the provider image, pre-pulled | `IMPLEMENTED_NOT_TESTED` |
| F09 | object-storage latency | `F-MINIO-LATENCY` | MinIO | the provider image, pre-pulled | `IMPLEMENTED_NOT_TESTED` |
| DC-1v2 | latency, then pod crash | F02 then F01 | - | the pre-injection gate | `IMPLEMENTED_NOT_TESTED` (rare worlds, below) |
| DC-2v2 | error rate, then pod crash | F03 then F01 | - | - | `IMPLEMENTED_NOT_TESTED` |
| IC-1 | error rate and bad deployment, unrelated services | F03 and F06 | the faulty image | built, loaded and verified automatically | `IMPLEMENTED_NOT_TESTED` |
| IC-2v2 | error rate and pod crash, unrelated services | F03 and F01 | - | - | `IMPLEMENTED_NOT_TESTED` |
| QW-1v2 | Kafka consumer slowdown, then pod crash | F07 then F01 | Kafka | the provider image, pre-pulled | `IMPLEMENTED_NOT_TESTED` |

- **The pre-injection gate (F02, DC-1v2).** Rule F02-MTA-1: the executor measures the episode's own healthy baseline B
  immediately before it injects and refuses unless B x A x 1.25 < 300 rps. A is 6.43, the largest amplification ever
  sealed, until a measured value exists for this build on this cluster (`factory/rules/f02_screen.py`).
  `factory_episode.run` records each F02 episode's measured amplification (`f02_screen.record_episode`: the guard's peak
  internal request rate during the fault over B), so A = max(6.43, measured); a lower measurement never lowers A.
- **DC-1v2 worlds are rare.** Most generated candidates fail the front-door ceiling, the traffic projection or the
  causal-chain pairing of cause and direct callee. In offline planning (not a run), the planner found one eligible
  small-sparse world (dc-1v2.549) among about 1,092 judged, counted under the earlier balloon rule; the first live run re-measures it ([known limitations](QUICKSTART.md#known-limitations)).
- **The faulty image (F06, IC-1).** Built offline from `arena/Dockerfile.bad-deploy`, loaded on every node and
  verified against this build, its runtime image, the cluster's nodes and its kube-system UID before the episode
  (`factory/world_images.py`, `f06_image_verify.py`). `odys run --plan` skips that preparation: it plans F06 and IC-1
  up to the world selection and reports the image as `WOULD_BUILD` until an executed run has built it
  ([known limitations](QUICKSTART.md#known-limitations)).
- **The provider images (Kafka, RabbitMQ, MinIO, PostgreSQL, Redis)** are pulled and loaded on the nodes by `./odys up`.
- **No opt-in.** The arena executor (`arena/cmd/arena-gate/factoryrun.go`) reads no provider opt-in and no F04 approval
  variable: the PostgreSQL lock and provider actuators run under the same caps, STOP and cleanup as every other.

What exists for every scenario in the source, without having been run here: the fault actuator
(`arena/internal/fault/actuator/`), world generation from a seed (`arena/internal/worldgen`), fault removal and
cleanup by the executor, telemetry capture, evidence sealing and the evaluators. The seed of an episode is derived
from the cluster identity and the scenario, so a new cluster generates different worlds than the lab did
([QUICKSTART.md](QUICKSTART.md#seeds)). IC-1 and IC-2v2 also draw candidates from the larger `small-dense` regime, which needs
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
| Remediable only with human approval | **1** | F06 (rollback). Not executed today even when approved |
| Recommendation only | **9** | F02, F03 (restart); F07, F08 (scale); and the five compounds, for one of their two faults |
| No application remediation defined | **4** | F01, F04, F05, F09 (the Brain escalates to a human) |

| Id | Brain's selected action | Executor catalogue | Governance | Execution | Evidence | Blockers |
|---|---|---|---|---|---|---|
| F01 | escalate (page): the workload controller already replaces crashed pods | observe platform self-healing | no approval needed; nothing to execute | none defined | none | none: no application action is intended |
| F02 | restart the workload | restart workload | LOW: rules only, no approval | the Engine's `rollout restart`; not executed by `odys run` today | stand-ins only | no execution path from `odys run`; restarting replaces the faulted pod, which removes the fault rather than repairing it |
| F03 | restart the workload | restart workload | rules only | as F02 | stand-ins only | as F02 |
| F04 | escalate: no application action restores a datastore | none | - | not implemented | none | no action defined |
| F05 | escalate | none | - | not implemented | none | no action defined |
| F06 | roll back to the previous revision | rollout undo | HIGH: needs rollout evidence and an approval (`odys approve`, Mission Control, or `--approve-high auto`) | the Engine's `rollout undo`; not executed by `odys run` today | stand-ins only | no execution path from `odys run`; an approval is a file, not a signature |
| F07 | scale consumers by one | restart workload | LOW: rules and the scale bounds (1 to 5 replicas, at most 2 per step) | the Engine's `scale`; not executed by `odys run` today | stand-ins only | the Brain's action and the family catalogue disagree; no execution path from `odys run` |
| F08 | scale consumers by one | restart workload | as F07 | as F07 | stand-ins only | as F07 |
| F09 | escalate | none | - | not implemented | none | no action defined |
| DC-1v2 | one action, for the fault its leading hypothesis names (restart or escalate) | restart, then self-healing | per action | per action | none | one action per decision and one per episode; which fault leads is not determined |
| DC-2v2 | restart or escalate | restart, then self-healing | per action | per action | none | as DC-1v2 |
| IC-1 | restart or rollback | restart and rollout undo | approval if rollback | per action | none | as DC-1v2, and F06's |
| IC-2v2 | restart or escalate | restart and self-healing | per action | per action | none | as DC-1v2 |
| QW-1v2 | scale or escalate | restart, then self-healing | per action | per action | none | as DC-1v2, and F07's |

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
