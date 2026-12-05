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
([LOCAL.md](LOCAL.md#odys-run)); there is no approval record, release binding, lift or opt-in to write first. In the
offline tests, with the episode runner and the cluster replaced, each scenario reaches the runner
(`ops/factory/v2/tests/test_odys_spine.py`, `test_v2_local_env.py`).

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
| DC-1v2 | latency, then pod crash | F02 then F01 | - | the pre-injection gate | `IMPLEMENTED_NOT_TESTED` |
| DC-2v2 | error rate, then pod crash | F03 then F01 | - | - | `IMPLEMENTED_NOT_TESTED` |
| IC-1 | error rate and bad deployment, unrelated services | F03 and F06 | the faulty image | built, loaded and verified automatically | `IMPLEMENTED_NOT_TESTED` |
| IC-2v2 | error rate and pod crash, unrelated services | F03 and F01 | - | - | `IMPLEMENTED_NOT_TESTED` |
| QW-1v2 | Kafka consumer slowdown, then pod crash | F07 then F01 | Kafka | the provider image, pre-pulled | `IMPLEMENTED_NOT_TESTED` |

- **The pre-injection gate (F02, DC-1v2).** Rule F02-MTA-1: the executor measures the episode's own healthy baseline B
  immediately before it injects and refuses unless B x A x 1.25 < 300 rps. A is 6.43, the largest amplification ever
  sealed, until a measured value exists for this build on this cluster (`ops/factory/v2/rules/f02_screen.py`).
  `factory_episode.run` records each F02 episode's measured amplification (`f02_screen.record_episode`: the guard's peak
  internal request rate during the fault over B), so A = max(6.43, measured); a lower measurement never lowers A.
- **The faulty image (F06, IC-1).** Built offline from `arena/Dockerfile.bad-deploy-v1`, loaded on every node and
  verified against this build, its runtime image, the cluster's nodes and its kube-system UID before the episode
  (`ops/factory/v2/world_images.py`, `f06_image_verify.py`).
- **The provider images (Kafka, RabbitMQ, MinIO, PostgreSQL, Redis)** are pulled and loaded on the nodes by `./odys up`.
- **No opt-in.** The arena executor (`arena/cmd/arena-gate/factoryrun.go`) reads no provider opt-in and no F04 approval
  variable: the PostgreSQL lock and provider actuators run under the same caps, STOP and cleanup as every other.

What exists for every scenario in the source, without having been run here: the fault actuator
(`arena/internal/fault/actuator/`), world generation from a seed (`arena/internal/worldgen`), fault removal and
cleanup by the executor, telemetry capture, evidence sealing and the evaluators. The seed of an episode is derived
from the cluster identity and the scenario, so a new cluster generates different worlds than the lab did
([LOCAL.md](LOCAL.md#seeds)). IC-1 and IC-2v2 draw their candidates from the larger `small-dense` regime, which needs
about 14 CPUs and 23 GiB.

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

Steps 1 to 5 are implemented. Step 6 is off on every product path, and no execution or recovery evidence exists for
any scenario: the tests of the executors use stand-ins. So the result is:

| Class | Count | Scenarios |
|---|---|---|
| Automatically remediable and verified | **0** | - |
| Remediable only with human approval | **1** | F06 (rollback). Not executed today even when approved |
| Recommendation only | **9** | F02, F03 (restart); F07, F08 (scale); and the five compounds, for one of their two faults |
| No application remediation defined | **4** | F01, F04, F05, F09 (the Brain escalates to a human) |

| Id | Brain's selected action | Executor catalogue | Governance | Execution | Evidence | Blockers |
|---|---|---|---|---|---|---|
| F01 | escalate (page): the workload controller already replaces crashed pods | observe platform self-healing | no approval needed; nothing to execute | none defined | none | none: no application action is intended |
| F02 | restart the workload | restart workload | rules only; no human approval | implemented in the executor, off; observe-only in the current action catalogue | stand-ins only | execution not authorized; restarting replaces the faulted pod, which removes the fault rather than repairing it |
| F03 | restart the workload | restart workload | rules only | as F02 | stand-ins only | as F02 |
| F04 | escalate: no application action restores a datastore | none | - | not implemented | none | no action defined |
| F05 | escalate | none | - | not implemented | none | no action defined |
| F06 | roll back to the previous revision | rollout undo | **human approval required**; the default configuration has no approver, so the verdict is `REFUSED` | implemented in both executors, off; never executed through the Brain handoff | stand-ins only | execution not authorized; approval is a file, not a signature |
| F07 | scale consumers by one | restart workload | rules and capacity headroom | scale exists only in the connector; not in the executor's catalogue | stand-ins only | the Brain's action and the executor's catalogue disagree; execution not authorized |
| F08 | scale consumers by one | restart workload | as F07 | as F07 | stand-ins only | as F07 |
| F09 | escalate | none | - | not implemented | none | no action defined |
| DC-1v2 | one action, for the fault its leading hypothesis names (restart or escalate) | restart, then self-healing | per action | per action | none | one action per decision and one per episode; which fault leads is not determined |
| DC-2v2 | restart or escalate | restart, then self-healing | per action | per action | none | as DC-1v2 |
| IC-1 | restart or rollback | restart and rollout undo | approval if rollback | per action | none | as DC-1v2, and F06's |
| IC-2v2 | restart or escalate | restart and self-healing | per action | per action | none | as DC-1v2 |
| QW-1v2 | scale or escalate | restart, then self-healing | per action | per action | none | as DC-1v2, and F07's |

Sources: the Brain's action table (`apps/odys-brain/odys_brain/decide.py`), the family table
(`ops/factory/v2/families.py`), governance (`ops/factory/v2/governance.py`, `connector/policy.py`) and the executors
(`ops/factory/v2/connector/executor.py`).

### Permissions an execution would need

Restart and rollback patch a Deployment (`get`, `patch` on `deployments`; rollback also lists ReplicaSets); scale
updates `deployments/scale`. The connector can generate namespaced RBAC for exactly these, but no such role is
applied anywhere, and an executor would run with whatever the operator's context allows.

### Where "off" is enforced

There is no single switch. Automatic remediation is off because each of these defaults holds, and each is tested:

| Layer | Default | Code |
|---|---|---|
| Brain | decides in OBSERVE or SHADOW only | `apps/odys-brain/odys_brain/decide.py` |
| Governance | submits only in OBSERVE or SHADOW, through `NoExecutor`, which refuses and counts; an automatic-recovery configuration is refused | `ops/factory/v2/governance.py` |
| Connector | a missing or invalid configuration means OBSERVE; the executor is built only under an operator-owned configuration that enables it | `ops/factory/v2/connector/engine.py` |
| Factory | a Factory episode is prepared with remediation `false` | `ops/factory/v2/family_inputs.py`, `arena_episode.py` |
| Executor | the arena executor has no remediation controller and no Brain handoff path | `arena/cmd/arena-gate/factoryrun.go` |
| Local profile | OBSERVE, remediation off, no option to change it | `ops/factory/v2/local_env.py` |

The one executing path is the connector executor, behind governance and the remediation mode of `odys run`
(`--mode`, `--approve-high`; `ops/factory/v2/governance.py`).

### A single control

Today "off" is a conjunction of defaults in five layers and two languages. One fail-closed control for every
scenario, bad deployments included, would be a single record that every executor reads before acting and treats as
"off" when it is absent, unreadable, expired or not bound to the cluster at hand. The Python connector could read
such a record with an ordinary change; the arena executor no longer has a controller of its own. Until then, the
per-layer defaults above are the control.

### What remains open

Live application remediation has a governed path in code: one governed decision on LIVE data goes once to the
operator's own connector Engine, which re-checks everything before its bounded executor may act, and the executed
action is measured and evaluated afterwards (`odys govern outcome`). It is proven offline against stand-ins only and is
closed: it stays off until the executor's applied permissions are verified on a cluster, an action is proven in a
supervised test on a disposable world, and the operator separately authorizes it
([SAFETY.md](SAFETY.md#why-actions-are-not-executed)). `odys rbac` prepares and verifies the executor's
least-privilege permissions on the ODYS-owned local cluster and leaves the executor off. Running an action there would
first need a scenario that has run locally.
