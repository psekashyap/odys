# Scenarios: execution and remediation capability

ODYS has 14 fault scenarios: nine single-fault families and five compounds of two faults. This page states, for each
one, whether it can be executed from this repository and what remediation capability exists for it. Both tables were
established by reading the source; **no scenario was executed to produce them**, and the tables say so where it
matters. The catalog ids are stable identifiers; `./odys scenarios` lists them for the pinned Factory release.

## Status values

| Status | Meaning |
|---|---|
| `RUNNABLE_AND_VERIFIED` | completed on the claimed configuration, with its evidence |
| `IMPLEMENTED_NOT_TESTED` | every part exists and can start, but no run has completed |
| `BLOCKED_BY_DEPENDENCY` | cannot start: something it needs is missing or not accepted here |
| `UNSUPPORTED` | not offered on this configuration by design |
| `FAILED` | started and did not complete |

## Execution from this repository, on the local profile

**0 of 14 are `RUNNABLE_AND_VERIFIED`. 14 of 14 are `BLOCKED_BY_DEPENDENCY`.** `./odys local run --all --json` prints
this table from the same data (`ops/factory/v2/local_env.py`).

Four blockers apply to every scenario; they are described in [LOCAL.md](LOCAL.md#what-does-not-work-yet-local-run):
`RELEASE_BUILD`, `LOCAL_ADMISSION`, `CAPACITY_CALIBRATION` and `WORLD_SIZE`. The table lists what the planner refuses
in addition, for a release built from this repository. F01, F03 and F05 have nothing in that column: once the four
common blockers are resolved, they are the first scenarios that can run.

| Id | Fault | Actuator | World needs | Additional blockers | Status |
|---|---|---|---|---|---|
| F01 | pod crash and restart | `F-POD-CRASH` | - | - | `BLOCKED_BY_DEPENDENCY` |
| F02 | service latency | `F-SERVICE-LATENCY` | - | `PRE_INJECTION_GATE` | `BLOCKED_BY_DEPENDENCY` |
| F03 | application error rate | `F-ERROR-RATE` | - | - | `BLOCKED_BY_DEPENDENCY` |
| F04 | database lock contention | `F-PG-LOCK-CONTENTION` | PostgreSQL | `LOCK_CONTENTION_LANE` | `BLOCKED_BY_DEPENDENCY` |
| F05 | Redis latency | `F-REDIS-LATENCY` | Redis | - | `BLOCKED_BY_DEPENDENCY` |
| F06 | bad deployment | `F-BAD-DEPLOY` | the faulty image on every node | `BAD_DEPLOY_IMAGE` | `BLOCKED_BY_DEPENDENCY` |
| F07 | Kafka consumer slowdown | `F-KAFKA-CONSUMER-SLOWDOWN` | Kafka | `PROVIDER_ACTUATOR` | `BLOCKED_BY_DEPENDENCY` |
| F08 | RabbitMQ consumer slowdown | `F-RABBIT-CONSUMER-SLOWDOWN` | RabbitMQ | `PROVIDER_ACTUATOR` | `BLOCKED_BY_DEPENDENCY` |
| F09 | object-storage latency | `F-MINIO-LATENCY` | MinIO | `PROVIDER_ACTUATOR` | `BLOCKED_BY_DEPENDENCY` |
| DC-1v2 | latency, then pod crash | F02 then F01 | - | `RELEASE_BINDING`, `PRE_INJECTION_GATE` | `BLOCKED_BY_DEPENDENCY` |
| DC-2v2 | error rate, then pod crash | F03 then F01 | - | `RELEASE_BINDING` | `BLOCKED_BY_DEPENDENCY` |
| IC-1 | error rate and bad deployment, unrelated services | F03 and F06 | the faulty image | `BAD_DEPLOY_IMAGE` | `BLOCKED_BY_DEPENDENCY` |
| IC-2v2 | error rate and pod crash, unrelated services | F03 and F01 | - | `RELEASE_BINDING` | `BLOCKED_BY_DEPENDENCY` |
| QW-1v2 | Kafka consumer slowdown, then pod crash | F07 then F01 | Kafka | `RELEASE_BINDING`, `PROVIDER_ACTUATOR` | `BLOCKED_BY_DEPENDENCY` |

| Additional blocker | What is in the way |
|---|---|
| `PRE_INJECTION_GATE` | The latency scenario is held until its measurement rule is adopted, with measured observations of the release in use. |
| `LOCK_CONTENTION_LANE` | The lock scenario is held until its bounded-lock rule is adopted (decision, independent review, lift) for one cluster. On the local profile the decision names the owned cluster's context and kube-system UID, and the human release authorization must be for that same cluster; a replaced cluster of the same name, or a lift for another cluster, keeps F04 closed. Verified offline only. |
| `BAD_DEPLOY_IMAGE` | The bad-deployment scenarios need a verified faulty image on every node. `ops/factory/v2/f06_image_verify.py` records the verification (`images`, then `nodes`) after the operator builds the image from `arena/Dockerfile.bad-deploy-v1` and loads it onto every node; the planner refuses F06 when the records do not match this release, its runtime image, the cluster's nodes and its kube-system UID, or when the node list or the UID cannot be read. `odys local run --execute` offers F06 and IC-1 once the records verify for the installed release and the session's runtime image; the Factory then checks them against the nodes and UID before the episode. Verified offline only. |
| `PROVIDER_ACTUATOR` | The Kafka, RabbitMQ and MinIO actuators are implemented but not qualified; each run needs an explicit operator opt-in. |
| `RELEASE_BINDING` | The versioned compound scenarios are offered only on releases listed for them; a release built from this repository is not listed. On the Factory's current releases they are bound through the catalog and run under a catalog authorization. |

What exists for every scenario in the source, without having been run here: the fault actuator
(`arena/internal/fault/actuator/`), world generation from a seed (`arena/internal/worldgen`), fault removal and
cleanup by the executor, telemetry capture, evidence sealing and the evaluators.

What works locally for every scenario today is the first step of the chain: `./odys local run` allocates and
reserves a seed, records a sealed plan, and releases the seed again ([LOCAL.md](LOCAL.md#seeds)). F01, F03 and F05 can
be handed to the Factory's own runner with `--execute` on the Factory-topology local cluster
([LOCAL.md](LOCAL.md#executing-scenarios-local-run---execute)); that path is verified in tests only. The seed of an
episode is derived from the cluster identity and the scenario, so a new cluster generates different worlds than the
lab did; `--seed` plans a named world on any cluster. IC-1 and IC-2v2 draw their candidates from the larger
`small-dense` regime, which needs about 14 CPUs and 23 GiB.

| Step of one episode | Local state |
|---|---|
| 1. Select and reserve a seed; record the plan | implemented and tested |
| 2. Generate, judge and admit the world | blocked: `RELEASE_BUILD`, `LOCAL_ADMISSION`, `CAPACITY_CALIBRATION`, `WORLD_SIZE` |
| 3 to 6. Workload, healthy baseline, fault injection, telemetry capture | blocked: needs the executor build and its release binding |
| 7 to 9. Brain-safe observation, sealed decision, governance | implemented and tested on synthetic and recorded views; not run on a local episode |
| 10 to 11. Recovery verification, episode seal | blocked with the executor |
| 12. Evaluation against the withheld truth | implemented and tested on synthetic fixtures; not run on a local episode |
| 13 to 14. Cleanup and result record | cluster teardown implemented; episode cleanup blocked with the executor |

On the Factory lab (private release build and human approvals), the catalog of the pinned release supports 12 of the
14; F02 and DC-1v2 need a new release. The one recorded 14-scenario campaign, on an earlier release, launched 9 and
completed 8 as valid experiments ([EVALUATION.md](EVALUATION.md#private-records)). So 14 of 14 has not been completed
on any configuration.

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
(`ops/factory/v2/connector/executor.py`, `arena/internal/remediation/`).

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
| Executor | `arena-gate factory-run` refuses to start with remediation on or with a Brain handoff directory | `arena/cmd/arena-gate/factoryrun.go` |
| Local profile | OBSERVE, remediation off, no option to change it | `ops/factory/v2/local_env.py` |

The code that could execute is in the repository and is not reachable from `./odys`: the connector server with an
enabling configuration, and the executor's own remediation mode outside a Factory run
(`ARENA_FACTORY_AUTO_REMEDIATION`). Both are deliberate, separately gated paths, and neither has a recorded live use.

### A single control

Today "off" is a conjunction of defaults in five layers and two languages. One fail-closed control for every
scenario, bad deployments included, would be a single record that every executor reads before acting and treats as
"off" when it is absent, unreadable, expired or not bound to the cluster at hand. The Python connector could read
such a record with an ordinary change. The executor's own controller reads only its environment
(`arena/internal/remediation`), so making it read the same record changes the frozen `arena` tree and is a release
change. Until both read one record, the per-layer defaults above are the control, and they stay as they are.

### What remains open

Live application remediation has a governed path in code: one governed decision on LIVE data goes once to the
operator's own connector Engine, which re-checks everything before its bounded executor may act, and the executed
action is measured and evaluated afterwards (`odys govern outcome`). It is proven offline against stand-ins only and is
closed: it stays off until the executor's applied permissions are verified on a cluster, an action is proven in a
supervised test on a disposable world, and the operator separately authorizes it
([SAFETY.md](SAFETY.md#why-actions-are-not-executed)). `odys local rbac` prepares and verifies the executor's
least-privilege permissions on the ODYS-owned local cluster and leaves the executor off. Running an action there would
first need a scenario that runs locally.
