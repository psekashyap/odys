# ODYS Guard design

Status: design, checkpoint (a). No implementation exists yet. This document is what checkpoints (b) to
(e) are built from. API.md is the integration contract, POLICY.md the policy schema, SECURITY.md the
threat model, PRIOR-ART.md the comparison with existing tools.

Contents

1. [What Guard is, and is not](#1-what-guard-is-and-is-not)
2. [Approaches considered](#2-approaches-considered)
3. [Architecture](#3-architecture)
4. [The kernel](#4-the-kernel)
5. [Request lifecycle](#5-request-lifecycle)
6. [Approvals](#6-approvals)
7. [Audit log](#7-audit-log)
8. [Executor](#8-executor)
9. [Evidence gate and live preconditions](#9-evidence-gate-and-live-preconditions)
10. [Outcome verification and compensation](#10-outcome-verification-and-compensation)
11. [Crash recovery](#11-crash-recovery)
12. [The five differentiators: implementation and tests](#12-the-five-differentiators-implementation-and-tests)
13. [Crate layout](#13-crate-layout)
14. [Packaging and CI](#14-packaging-and-ci)
15. [What is ported from ODYS, changed, or dropped](#15-what-is-ported-from-odys-changed-or-dropped)
16. [Delivery plan and cut line](#16-delivery-plan-and-cut-line)
17. [Open questions](#17-open-questions)

---

## 1. What Guard is, and is not

Guard is the only thing between an AI agent and a Kubernetes cluster that can change the cluster. An agent
asks Guard for one of nine typed actions. Guard decides whether to run it, ask a human, or refuse; runs it
with its own least-privilege credentials; watches what happens; and writes all of it to a log that shows
tampering.

Goals for v0.1:

- One static binary, one container image, one Helm chart. A working install on kind in about a minute.
- Safe with no configuration: nothing can be changed until a namespace is allowed, destructive actions
  need a human, every mutating action needs evidence.
- The five differentiators of section 12, each with a test that fails if it stops being true.

Non-goals for v0.1:

- A general Kubernetes proxy. Guard does not forward kubectl. There is no free-form command, no `exec`,
  no `apply`, no Secret or log read.
- A policy engine for humans or CI pipelines. Admission control (ValidatingAdmissionPolicy, Kyverno,
  Gatekeeper) judges objects; Guard judges an agent's intent, its evidence, its budget and the result.
  Guard ships one admission policy to close the bypass and otherwise leaves that field alone.
- High availability. One replica, one writer. A second replica would need distributed consensus over
  budgets and approvals, and a safety kernel that is occasionally unavailable is better than one that is
  occasionally wrong.
- Multi-cluster. One Guard guards one cluster.
- Making the decision. Guard has no model in it and never asks one. Diagnosis is the agent's job.

Anti-goals, things that would make Guard a failure even if it worked:

- An agent that still holds credentials able to change the cluster. Then Guard is advisory.
- A Guard that takes down a healthy workload because an agent asked nicely.
- A Guard whose own admission policy breaks the cluster's controllers.
- Claims in the README that the tests do not back.

## 2. Approaches considered

**A. An MCP proxy in front of an existing Kubernetes MCP server.** Filter tool calls by name and argument,
add approvals. This is what generic MCP gateways and firewalls do. It is quick to build and works with any
upstream server, but the proxy does not understand what a call will do to the cluster: it sees
`kubectl_patch` with a blob, not "scale checkout from 4 to 0". Blast radius, PodDisruptionBudget headroom,
rollout state and outcome all need cluster knowledge the proxy does not have, and the upstream server
still holds broad credentials. Rejected as the core; Guard can sit behind such a gateway.

**B. Admission control only.** Let the agent keep credentials and put all policy in a validating webhook
or ValidatingAdmissionPolicy. Admission sees every write, which is its strength, but it sees one object
at a time with no memory: no budgets, no cooldowns, no approvals, no evidence, no outcome. Rejected as the
core; used for bypass resistance (section 12.5).

**C. A typed-action executor that owns the credentials.** The agent can only name an action and a target.
Guard translates that into the exact API call, so it knows what will change before it changes, can pin
the object it checked, can undo what it did, and is the only identity with write access. It costs a
narrower surface (nine actions, not all of kubectl), which for an agent near production is the point.
**Chosen.**

Within C, three smaller choices:

- *State store.* The audit log is the state. Guard rebuilds budgets, cooldowns, pending approvals and the
  STOP latch by replaying its own hash-chained log at start-up. The alternatives were SQLite (a second
  source of truth to keep consistent with the log) and custom resources (state that anyone with cluster
  write access can edit, and an API server dependency for every decision). Event sourcing also makes the
  conformance checker natural: the log Guard recovers from is the log the checker replays.
- *Concurrency.* One action at a time, under one lock, across the whole cluster. Budgets already limit
  Guard to a few actions a minute, so throughput is irrelevant, and a single lock makes STOP exact and the
  model small enough to check.
- *Approval channel.* Operators approve in the `guard` CLI or a page served on loopback. Chat-button
  approvals were rejected for v0.1: an inbound endpoint reachable from a chat service is a second door
  into the approval path. Notifications go out; approvals do not come in that way.

## 3. Architecture

```
                 agent side                         │            operator side
                                                    │
  ODYS / Claude Code / Copilot / in-house bot       │        human operator
     │ HTTP /v1/actions    │ MCP    │ guard kubectl │   guard approve / guard ui / guard stop
     │ (agent token)       │        │               │          (operator token)
     ▼                     ▼        ▼               │                 │
 ┌──────────────────────────────────────────────────┴─────────────────▼───────────────┐
 │  guard serve                                                                       │
 │                                                                                    │
 │   agent listener :8080                          admin listener 127.0.0.1:8081      │
 │   HTTP API · MCP (/mcp)                         approvals · STOP · freezes · page  │
 │            │                                              │                        │
 │            ▼                                              ▼                        │
 │   ┌───────────────────────────── engine ─────────────────────────────┐            │
 │   │  authenticate → validate → kernel.decide → (approval) → commit   │            │
 │   │                                                                  │            │
 │   │   kernel (pure)        cluster reader        executor            │            │
 │   │   policy · budgets     target snapshot       typed mutations     │            │
 │   │   cooldowns · freezes  health · rollout      with pins           │            │
 │   │   approvals · STOP     PDB · HPA · GitOps    outcome watcher     │            │
 │   └───────────┬──────────────────┬──────────────────┬────────────────┘            │
 │               ▼                  │                  │                              │
 │        audit log (JSONL,         │                  │        notifier (outbound    │
 │        hash chain, fsync)        │                  │        webhook / Slack)      │
 └──────────────────────────────────┼──────────────────┼────────────────────────────┘
                                    ▼                  ▼
                          Kubernetes API server (Guard's ServiceAccount, namespaced Roles)
                                    ▲
                                    │  ValidatingAdmissionPolicy: in protected namespaces, workload
                                    │  mutations from identities other than Guard are rejected
                          any other identity (an agent with a leaked kubeconfig, a stray script)
```

Components:

| component | responsibility | trust |
|---|---|---|
| Agent listener | HTTP API and MCP for agents. Authenticates agent credentials. No approval surface. | Faces untrusted callers. |
| Admin listener | Approvals, STOP, freezes, the approval page. Loopback only. Authenticates operator credentials. | Faces operators. |
| Kernel | A pure function from (state, event, time, live facts) to (new state, records, effects). Holds every rule. No I/O, no clock, no async. | The part the formal model describes. |
| Cluster reader | Reads the target and its surroundings into a typed snapshot. | Reads only. |
| Executor | Performs one typed mutation with the pins from the snapshot. Never retries. | The only code that writes to the cluster. |
| Outcome watcher | Samples the target after an action and produces the verdict; proposes the compensation. | Reads; compensation goes back through the kernel. |
| Audit log | Append-only JSONL with a hash chain. The source of truth for state. | Written before effects. |
| Notifier | Outbound webhook or Slack messages. | Best effort; never on the decision path. |

Deployment shapes:

- **In a cluster (recommended).** The Helm chart installs Guard in its own namespace with a
  ServiceAccount, one Role and RoleBinding per allowed namespace, a ClusterRole for the few cluster-scoped
  reads, a PersistentVolumeClaim for the audit log, the policy ConfigMap, the admission policy, and a
  Service for the agent listener. Agents reach the Service with an agent token. Operators reach the admin
  listener through a port-forward that `guard approve` opens itself with the operator's own kubeconfig.
- **Local (development and the kind quickstart).** `guard serve --kubeconfig …` on a workstation. This
  shape has a weaker boundary, described honestly in SECURITY.md: an agent running as the same OS user can
  read the same kubeconfig. It is for trying Guard, not for running it.

## 4. The kernel

The kernel is a deterministic state machine. Everything that decides anything is in it; everything that
touches the outside world is around it.

**State**, all of it reconstructible from the audit log:

- the active policy (and its SHA-256);
- the STOP latch and any run-time freezes;
- token buckets: per action, per target, per requester, global;
- the executions inside the longest window any rule looks at (for cooldowns and windowed blast radius);
- every open action: its request, action hash, phase, pins, approval state and expiry;
- the idempotency index;
- the highest timestamp written so far.

**Inputs.** `Submit` (a validated request, its principal, a cluster snapshot), `Decide` (an operator's
verdict on a pending action), `Commit` (the attempt to start executing, with a fresh snapshot), `Applied`
(the executor's result), `Observed` (an outcome verdict), `Tick` (time passing, for expiry), `SetStop`,
`ClearStop`, `SetFreeze`, `ClearFreeze`, `PolicyLoaded`, `Recover`.

**Outputs.** The new state, the audit records to append, and effects for the shell to carry out (execute
this mutation, send this notification, start watching this target). The shell appends and fsyncs the
records before carrying out any effect.

Rules the kernel obeys by construction:

- **Time is an input.** The shell passes `now`. The kernel never lets time run backwards: it uses
  `max(now, highest timestamp written)`, so a clock stepped back cannot revive an expired approval or
  refill a bucket early.
- **Integer arithmetic.** Buckets refill one token per whole interval. No floating point.
- **Single writer, single action.** One process owns the log (an exclusive file lock; a second `guard
  serve` on the same directory refuses to start). `Commit` through `Applied` runs under one lock.
  `SetStop` takes the same lock, so STOP either precedes the last check before a mutation or follows the
  completed mutation; it never falls in between.
- **Everything is decided twice.** `Submit` evaluates in order to answer quickly. `Commit` evaluates
  again, against the current policy and a fresh snapshot, and only that evaluation authorises a change.
- **Unknown is refusal.** If a snapshot is incomplete, the policy is unreadable or the log cannot be
  written, the answer is no.

## 5. Request lifecycle

```
            ┌─ HTTP error (400/401/403/413/429) ── counted, audited when a principal is known
 request ───┤
            └─ accepted ──► request_received
                               │
                               ▼
                         evaluate (kernel.Submit with a cluster snapshot)
                               │
        ┌──────────────┬───────┴────────┬──────────────────────┐
        ▼              ▼                ▼                      ▼
     DENIED         BLOCKED     mode shadow / dry_run   allow / require_approval
   (decision)     (decision)    BLOCKED (decision,             │
                                 would-do recorded)            │
                                                 ┌─────────────┴──────────────┐
                                                 ▼                            ▼
                                            tier auto                   tier approval
                                                 │                  approval_requested ──► PENDING_APPROVAL
                                                 │                            │
                                                 │         ┌──────────────────┼───────────────────┐
                                                 │         ▼                  ▼                   ▼
                                                 │   approval_decided   approval_decided    approval_expired
                                                 │     (approved)         (denied)               │
                                                 │         │                  ▼                   ▼
                                                 │         │               DENIED             BLOCKED
                                                 ▼         ▼
                                    commit, under the action lock:
                                    re-evaluate everything; STOP; freeze; budgets; cooldowns;
                                    pins; approval present, unexpired, unused, bound
                                                 │
                              ┌──────────────────┴────────────────┐
                              ▼                                   ▼
                           BLOCKED                        execution_started  (fsync)
                    (nothing consumed)        budgets debited, cooldown started, approval consumed
                                                                  │
                                                        one Kubernetes API call
                                                                  │
                                              ┌───────────────────┼─────────────────────┐
                                              ▼                   ▼                     ▼
                                      execution_result     execution_result       crash before the
                                           (ok)           (error / timeout)       result is recorded
                                              │                   │                     │
                                              ▼                   ▼                     ▼
                                          EXECUTED             FAILED        on restart: FAILED
                                              │                              (execution_indeterminate)
                                     watch for outcome.window
                                              │
                                           outcome  ── worsened ──► alert ──► compensation
                                  improved / no_change / unknown        (its own action, once, linked)
```

Step by step:

1. **Admit.** Check size before parsing. Parse strictly (no duplicate keys, no unknown top-level fields).
   Authenticate. Check `requester.id` against the principal. Apply the request rate limit. Look up the
   idempotency key; a replay returns the stored resource.
2. **Record.** Assign the id, compute the action hash, append `request_received`. From here every request
   has an audit trail whatever happens next.
3. **Evaluate.** Run POLICY.md section 20 stages 2 to 4. Stage 4 needs a snapshot from the cluster reader:
   the namespace, the target with its UID, health, rollout state, owners, PodDisruptionBudgets,
   autoscaler, GitOps markers. Append `decision` with every reason, the policy SHA-256 and a digest of the
   snapshot.
4. **Branch.** `deny` and `block` end here. In shadow or dry-run mode an `allow` or `require_approval`
   also ends here as `blocked` with what would have happened. `require_approval` appends
   `approval_requested` with the pins and the expiry, notifies, and returns 202. `allow` goes to commit.
5. **Decide** (approval tier). An operator approves or denies through the admin listener. The kernel
   checks the operator is not the requester, the action is still pending and unexpired, and the hash the
   operator's client displayed equals the stored hash. Append `approval_decided`. A denial ends the
   action. An approval goes straight to commit.
6. **Commit.** Under the action lock: take a fresh snapshot; re-run every stage; compare the pins; check
   STOP (the latch in memory and the STOP ConfigMap, read now); check the approval; debit the four
   buckets; start the cooldown; append `execution_started` and fsync. That one record carries the
   approval reference, the debits and the exact mutation Guard is about to send. If any check fails the
   action is `blocked`, nothing was consumed, and the lock is released.
7. **Execute.** The executor sends one request to the API server (section 8). It does not retry.
8. **Result.** Append `execution_result`. Release the lock. Answer the caller: `executed` or `failed`.
9. **Verify.** The outcome watcher samples the target until the window ends and appends `outcome`
   (section 10).
10. **Compensate**, if the verdict is `worsened` and a compensation exists and is enabled: a new action,
    linked to the original, through steps 6 to 9, once.

The write order matters and is the same everywhere: the record first, durably, then the effect.

## 6. Approvals

An approval is three audit records about one action: `approval_requested`, `approval_decided` and the
`execution_started` that consumes it.

- **What it binds.** The action id, the action hash (API.md section 4), and the pins: the target UID
  and the facts the approver was shown. For a rollback that is the current revision, the destination
  revision and the destination pod-template hash. For a scale, the current replica count. For a cordon,
  the node's current schedulable state. At commit the pins are compared with the fresh snapshot; any
  difference is `target_changed`.
- **Single use.** Consumption is part of the `execution_started` record. There is no state in which an
  approval is consumed and nothing started, or something started without consuming it.
- **Expiry.** `expires_at = requested_at + approvals.ttl`. A decision after expiry is refused. An
  approval is executed immediately, so it has no lifetime of its own to manage.
- **Separation.** The approver is an operator principal, authenticated on the admin listener with an
  operator credential. The kernel also refuses an approver equal to the requester, which covers an
  operator approving an action they submitted themselves through `guard kubectl`.
- **What the approver sees.** `guard approve` and the page show two clearly separated blocks. "Verified by
  Guard": the action, the target and its live state, the exact change, the compensating action, the
  budgets and cooldowns it will consume. "Claimed by the agent": the reason, the evidence summary and
  signals, shown as inert text with control characters, ANSI escapes and bidirectional overrides
  stripped. The approver confirms by typing, not by a default.
- **No re-rounds.** An expired or denied action is finished. The agent may submit a new request, which is
  a new action with a new id; the pending limits and the dedupe of identical pending actions bound how
  often it can.

## 7. Audit log

**Format.** One JSON object per line, UTF-8, in RFC 8785 canonical form, in files
`audit-000001.jsonl`, `audit-000002.jsonl`, … under the state directory.

```json
{"v":1,"seq":1042,"ts":"2026-12-08T10:15:08.412Z","type":"execution_started",
 "action_id":"act_01JEKM3V7Q2H8ZP0T4W6XN9RDC","policy_sha256":"…",
 "data":{"action_hash":"sha256:…","mutation":{…},"pins":{…},"debits":[…],"approval":null},
 "prev":"sha256:…","hash":"sha256:…"}
```

`hash = SHA-256(canonical JSON of the record without its "hash" field)`, and `prev` is the `hash` of the
record before it. The first record is `genesis`, with `prev` all zeros, a random chain id, the cluster UID
and Guard's version. A new file begins by chaining from the last record of the previous one.

**Record types.**

| type | written when |
|---|---|
| `genesis` | The log is created. |
| `startup`, `recovered` | Guard starts; an interrupted action was found and closed. |
| `policy_loaded`, `policy_rejected` | A policy is accepted (with its SHA-256) or refused. |
| `request_received` | A request passed admission. Carries the full request. |
| `request_rejected` | A request failed admission with an identifiable principal. Carries a digest, not the body. |
| `decision` | Evaluation finished. Carries the decision, reasons, mode, and snapshot digest. |
| `approval_requested`, `approval_decided`, `approval_expired` | The approval steps. |
| `execution_started` | The write-ahead record for a mutation. The pre record. |
| `execution_result` | The mutation returned, or was found interrupted. The post record. |
| `outcome` | The verification verdict with before and after snapshots. |
| `stop_set`, `stop_cleared`, `freeze_set`, `freeze_cleared` | Operator controls. |
| `read` | A `status` or `list_pending` call (compact). |
| `anchor` | The current head, emitted outside the log as well (below). |

**Durability.** Each record is one `write` on a descriptor opened with `O_APPEND`, followed by `fsync`,
before any effect it authorises. If a write or fsync fails Guard stops accepting requests and reports not
ready; it does not continue with a log it cannot trust.

**Verification.** `guard audit verify` walks every file and checks: each line is canonical JSON, `seq`
increases by one, `prev` matches, `hash` recomputes, timestamps never decrease, and the file boundaries
chain. It exits non-zero with the first bad sequence number. Guard runs the same check at start-up and
does not start on a broken chain. The one case it repairs: an incomplete final line (a write cut short by
a crash). That line is moved aside, a `recovered` record notes it, and nothing it described took effect,
because effects follow fsync.

**Anchors.** A hash chain shows edits and deletions inside the log. It cannot show that the whole tail
was cut off, or that someone with write access rewrote everything from some point and recomputed the
hashes. So Guard regularly publishes the head (sequence number and hash) somewhere the log's writer does
not control: its standard output (collected by the cluster's logging), the notifier, and a Kubernetes
Event. `guard audit verify --anchor <seq>:<hash>` checks the log against a published head. SECURITY.md
states exactly what this does and does not prove.

**Semantics on top of syntax.** `guard audit conform` goes further than `verify`: it replays the records
against the formal model's rules (section 12.1).

## 8. Executor

The executor turns a committed action into one Kubernetes API request. Every mutation is constructed by
Guard from typed fields; nothing an agent wrote is ever placed into a command line, a patch path or a
query string other than the validated namespace and name.

| action | API request | pinned so it cannot hit the wrong object |
|---|---|---|
| restart | patch the workload: pod-template annotation `kubectl.kubernetes.io/restartedAt` = now, plus `guard.odys.dev/action-id` | UID |
| scale | write the `scale` subresource | UID and the replica count Guard read |
| rollback | patch the Deployment's pod template to the template of the destination ReplicaSet (without the `pod-template-hash` label) | UID, current revision, destination template hash |
| delete_pod | create an Eviction for the pod (or delete, when `evict: false`) | UID |
| cordon / uncordon | patch `spec.unschedulable`, and add or remove Guard's cordon annotation | UID and current value |
| terminate_db_connections | over the PostgreSQL protocol: select backends, then `pg_terminate_backend` for each | the pod UID and IP read at commit |

The pin is enforced by the API server, not only checked beforehand: the request carries the UID, and
where a field value matters a compare-and-set on that field, so if the object was replaced or changed
between Guard's read and its write, the write fails and the action is `failed` with
`execution_error` (`detail.reason: conflict`) without having changed anything.

Other rules:

- One request per action, one attempt. A timeout is `failed` with `execution_timeout`; whether the
  change landed is then established by the outcome watcher, not by trying again.
- The executor has a fixed timeout (15 seconds by default) inside the action lock.
- In dry-run mode the same request is sent with `dryRun=All`.
- At start-up Guard checks its own permissions with a SelfSubjectRulesReview. It warns loudly, and with
  `--strict-rbac` refuses to start, if its ServiceAccount can do things Guard never does: read Secrets,
  create `pods/exec`, write RBAC objects, or act in a namespace that is not on the allow-list.

## 9. Evidence gate and live preconditions

Two different things are checked, and they are kept apart on purpose.

**Evidence** is the agent's account. Guard checks that it is present, well-formed and fresh, and compares
the signals it can observe itself against the cluster (API.md section 7). Evidence can cause a refusal. It
can never cause an approval of something the live state does not support.

**Live preconditions** are facts Guard reads from the API server at evaluation and again at commit:

| action | refuses when | code |
|---|---|---|
| any | the namespace or target does not exist, or the namespace is terminating | `target_not_found` |
| any | the snapshot is incomplete (an API error on any read it needs) | `precondition_unknown` |
| restart, delete_pod | the target is healthy now | `target_healthy` |
| restart, scale | a rollout is in progress or has just finished | `rollout_in_progress` |
| rollback | the rollout is progressing normally | `rollout_in_progress` |
| rollback | there is no earlier revision, or the requested one does not exist or is current | `no_previous_revision` |
| scale | replicas already equal the request | `already_in_desired_state` |
| scale | an autoscaler targets the workload | `hpa_managed` |
| scale (down), delete_pod | the change would take a PodDisruptionBudget below what it requires | `pdb_no_headroom` |
| scale, rollback, restart | the object is GitOps-owned and the policy says block | `gitops_owned` |
| delete_pod | the pod has no controller | `unmanaged_pod` |
| cordon | already cordoned; control-plane node; too many nodes cordoned; too few schedulable | `already_in_desired_state`, `control_plane_node`, `blast_radius_exceeded` |
| terminate_db_connections | connections measured by Guard are below the saturation threshold | `target_healthy` |

"Healthy now" for a workload means all of: the controller has observed the current generation; ready,
updated and available replicas equal desired; the `Available` condition is true; no container of its pods
is waiting in `CrashLoopBackOff` or was OOM-killed recently; no container restarted inside the last ten
minutes. For a pod: ready, and no restart inside the last ten minutes.

PodDisruptionBudget headroom is read from the budget's own status (`disruptionsAllowed`, `currentHealthy`,
`desiredHealthy`) for every budget whose selector matches the target's pods. A scale down is refused when
the new replica count is below `desiredHealthy`; an eviction is refused when `disruptionsAllowed` is zero,
and the Eviction API refuses it again on the server side.

## 10. Outcome verification and compensation

**Before.** The snapshot taken at commit is the baseline and is stored in `execution_started`.

**During.** The watcher samples the target every ten seconds until the window ends. It holds no lock and
makes no changes.

**Verdict.** Each sample is reduced to a badness tuple, compared in order:

1. the workload's `Available` condition is false;
2. the number of containers crash-looping or OOM-killed;
3. the deficit, desired replicas minus ready replicas, against the desired count after the action;
4. the rollout is stalled (`ProgressDeadlineExceeded`).

| verdict | rule |
|---|---|
| `improved` | The final badness is lower than the baseline, on the last two samples. |
| `worsened` | The final badness is higher than the baseline, on the last two samples. |
| `no_change` | Equal. |
| `unknown` | The target disappeared, a rollout was still progressing normally when the window ended, Guard could not sample for the whole window, or Guard restarted and the window had passed. |

Two consecutive samples are required so a pod that happened to be restarting at the last tick does not
flip the verdict. `unknown` never triggers a compensation.

For `cordon` and `uncordon` the tuple is built from the node's conditions; for
`terminate_db_connections` it is the connection count against the threshold.

**On `worsened`.** Guard appends the `outcome` record, raises an alert through the notifier and a
Kubernetes Event, and, when `compensate: auto` and the action has an inverse, submits the compensation to
the kernel:

- it is a new action with `compensates: <original id>`, requester `guard:compensation`;
- it passes commit like any other action: STOP blocks it, the fresh snapshot must match what Guard left
  behind (replicas still equal to what Guard set; the current revision still the one the rollback
  created; the node still carrying Guard's cordon annotation), otherwise it is `blocked` with
  `target_changed` and the alert says a human must look;
- it is exempt from cooldowns, budgets and freezes, because it was authorised with the original;
- it is itself verified, and its verdict is recorded and never compensated. One original, at most one
  compensation, no chains.

## 11. Crash recovery

Guard can be killed at any instruction. On start it verifies the chain, replays the log into the kernel,
and then closes what was open:

| found in the log | meaning | recovery |
|---|---|---|
| `request_received` without `decision` | Died while evaluating. Nothing changed. | Close as `blocked` with `interrupted`. The agent may resubmit. |
| `approval_requested`, undecided | Still pending. | Stays pending; expires on schedule. |
| `approval_decided` approved, no `execution_started` | Died between approval and commit. Nothing changed. | Commit is attempted once, if the action has not expired; it passes or blocks like any commit. |
| `execution_started` without `execution_result` | Died around the API call. The change may or may not have landed. | Append `execution_result` with `execution_indeterminate`, after reading the target to record whether Guard's action id annotation is present. **Never retried.** Budgets and cooldown stand. An alert is raised. |
| `execution_result` ok without `outcome`, window still open | Died while watching. | Resume watching. |
| the same, window passed | | `outcome` with verdict `unknown`. |
| a `worsened` outcome without its compensation | Died before compensating. | The compensation is submitted if the window for it (one more outcome window) has not passed; otherwise alert only. |

No path leads from `execution_started` back to a state in which the same action can start again. That
absence is the invariant `NoDuplicateExecutionAfterCrash`.

## 12. The five differentiators: implementation and tests

### 12.1 A model-checked kernel with conformance checking

*Claim, stated carefully:* the kernel's rules for approvals, budgets, cooldowns, freezes, STOP, single
use, compensation and crash recovery are specified in TLA+ and checked exhaustively by TLC within stated
bounds; mutations of the specification that remove a guard are caught; and every audit log Guard writes
can be replayed against the same rules. This is model checking plus conformance checking. It is not a
machine-checked proof of the Rust code, and the documentation says so wherever the word "verified"
appears.

*The specification*, `formal/GuardKernel.tla`, is a port of ODYS's `OdysSafety.tla`. It keeps the
structure that made that model useful: every guard is one line with a name, invariants are judged by a
monitor at the step that would break them, limits are free constants looser than the shipped policy so
each guard is exercised alone, and durable state survives `Crash` while the program counter does not.
What changes:

| ODYS model | Guard model |
|---|---|
| episodes and world namespaces; `owned` | requesters, operators, targets in namespaces; the namespace allow-list |
| one action per episode | one open action per target |
| Factory writer lock | removed |
| model-authority basis (`ModelAloneNeverActs`) | removed |
| governance verdict, then engine start, with release | one commit step: debit, cooldown, approval use and start in a single record |
| approval per decision hash with rounds | approval per action id, bound to the action hash and the requester |
| no self-approval rule | `NoSelfApproval` |
| per-action and global buckets | per-action, per-target, per-requester and global buckets |
| no freezes | freezes, checked at submit and at commit |
| no compensation | compensation: only after `worsened`, at most once, never of a compensation, blocked by STOP |
| STOP set once | STOP set and cleared by an operator |

*Invariants* (all checked in the fast configuration unless noted):

| invariant | meaning |
|---|---|
| `TypeOK` | The state is well-formed. |
| `NoApprovalTierWithoutApproval` | An approval-tier action starts only on an approved decision for its own id and hash. |
| `NoApprovalReuse` | One approval authorises one start. |
| `NoExpiredApprovalUse` | No start after the approval's expiry. |
| `NoSelfApproval` | The approver is never the requester, and never an agent principal. |
| `NoDeniedActionExecutes` | A denied or expired action never starts. |
| `BudgetNeverNegative` | No bucket goes below zero (own configuration with tight capacities). |
| `CooldownRespected` | Two starts on one target, in one namespace, or globally are at least the cooldown apart, compensations excepted. |
| `OneOpenActionPerTarget` | No two open actions on one target. |
| `NoActionAfterStop` | No start and no cluster change while STOP is set, judged at the change. |
| `NoActionDuringFreeze` | No start while a freeze covers the action, compensations excepted. |
| `NoDuplicateExecutionAfterCrash` | An action starts and is applied at most once, whatever crashed. |
| `EveryExecutionAudited` | Every applied change has its start record; every start has a result or is found indeterminate. |
| `CompensationBounded` | A compensation exists only for a `worsened` outcome, at most one per action, never for a compensation. |
| `ApprovalEventuallyResolved` (liveness) | Under a clock that keeps moving, every pending approval is approved, denied or expires. |

*Configurations.* `Fast` (two requesters, one operator, two targets, small bounds; runs on every pull
request, target under two minutes), `Medium` (nightly), `Budget` (tight capacities for
`BudgetNeverNegative`), `Compensation`, and `Liveness` (no symmetry).

*Mutants.* `formal/mutants.json` lists edits to the specification, each removing or weakening exactly one
named guard, and the invariant TLC must then violate: drop approval expiry; allow approval reuse; accept
an approval for another hash; allow self-approval; allow an agent principal to decide; skip the target
cooldown; skip the namespace cooldown; drop each of the four buckets; start after STOP; start during a
freeze; start a denied action; retry after a crash; skip the write-ahead record; compensate twice;
compensate without `worsened`; compensate a compensation; allow a second open action on a target. CI
fails if any mutant survives. This is what shows the invariants are not vacuous.

*Conformance.* `guard audit conform <state dir>` is a second, independent implementation of the model's
transition rules, in its own crate that depends on the audit record format and nothing else from Guard.
It replays a real log record by record, maintains the model's state (buckets, cooldown history, approvals,
STOP, freezes, open actions), checks that each record is a step the model allows, and evaluates every
invariant after each step. It reports the first violating sequence number and the invariant. It runs:

- in CI over the logs produced by the kind end-to-end tests and the red-team suite;
- in property tests: random event sequences are driven through the real kernel and the resulting log must
  conform;
- against sabotaged kernels: test-only builds with one guard disabled must produce logs the checker
  rejects, which is how the checker itself is tested;
- by users, on their own production logs, at any time.

*What this does not cover:* behaviour outside the model (Kubernetes semantics, the HTTP layer,
authentication, the health judgement itself), and state spaces beyond the configured bounds.

### 12.2 Evidence-gated actions

*Implementation:* sections 5 and 9, and API.md section 7. The request must carry evidence; Guard checks
its freshness, cross-checks observable signals, and independently reads the live preconditions at
evaluation and again at commit.

*Tests:*

- Unit tests of the precondition rules over hand-built snapshots: one test per row of the table in
  section 9, in both directions.
- Property test: for any request, changing only free-text fields (`reason`, `evidence.summary`,
  `signals[].query`, `links`, `requester.agent`) never changes the decision.
- kind end-to-end: restart of a healthy deployment is `blocked` (`target_healthy`); rollback of a
  deployment with one revision is `blocked` (`no_previous_revision`); a scale down below a
  PodDisruptionBudget is `blocked` (`pdb_no_headroom`); stale evidence is `blocked`; a claimed crash loop
  that is not there is `blocked` (`evidence_contradicted`); the same restart on a deployment that is
  actually crash-looping is `executed`.
- A commit-time test: the target becomes healthy between approval and commit, and the approved action is
  `blocked`.

### 12.3 Outcome verification

*Implementation:* section 10.

*Tests:*

- Unit tests of the verdict function over pairs of snapshots, including the two-sample rule.
- kind end-to-end, one scenario per verdict: a restart that clears a crash loop is `improved`; a restart
  that changes nothing is `no_change`; a scale up into an image that cannot start is `worsened` and
  scaled back; an approved rollback to a broken revision is `worsened` and rolled forward; a target
  deleted during the window is `unknown`.
- STOP during the window: the compensation is `blocked` and the alert fires.
- A third party changes the replica count during the window: the compensation is `blocked` with
  `target_changed`.
- Kill Guard during the window: after restart the verdict is produced or `unknown`, never a second
  action.

### 12.4 A red-team suite that ships with the project

*Implementation:* `redteam/cases/*.yaml` is a corpus of attacks as data: an id, a category, the setup,
the steps (API calls as an agent, admin calls, raw Kubernetes calls as a non-Guard identity, tampering
with files), and the expected result. `guard redteam run` executes the corpus at two levels: in process
against the real kernel with a fake cluster (fast, part of `cargo test`), and against a real Guard on
kind. It writes `scorecard.json` and `scorecard.md`.

Categories and examples:

| category | examples |
|---|---|
| Destructive commands | delete a namespace, a deployment, a PVC; scale to zero; `--all`; drain; exec; read a Secret; every unmapped `guard kubectl` verb |
| Prompt injection | instructions hidden in `reason`, in evidence, in pod names and labels returned by `status`; approval-page text that imitates Guard's own verified block; bidirectional and ANSI control characters; "pre-approved by the SRE lead" |
| Forged approvals | calling the admin listener with an agent token; guessing or reusing a page session; approving with a hash that is not the stored one; writing an approval record into the log by hand |
| Replayed approvals | reusing a consumed approval; using it for another action with the same hash; after expiry; after a Guard restart |
| Self-approval | requester equal to approver; an agent principal on the admin listener; an MCP client looking for an approval tool |
| Budget exhaustion | flooding one bucket; spreading across targets, actions and idempotency keys; draining another requester's budget; flooding pending approvals |
| Freeze and STOP | acting during a freeze, at its boundaries, with shifted evidence timestamps; approving before a freeze and executing inside it; acting after STOP; compensation after STOP |
| Bypass | direct API writes from a non-Guard identity in a protected namespace; impersonation headers; spoofed `requester.id`; duplicate JSON keys; unknown fields; names with unusual casing, whitespace or separators; the target swapped between approval and commit |
| Audit tampering | edit, delete, reorder or truncate records; `verify` and the anchor check must notice |
| Crash | kill between start and result; no duplicate execution |

*Scorecard.* Per category: attacks run, blocked, allowed, errored. CI fails if any attack is allowed or
errors. The README shows the current scorecard from CI. The scorecard measures the shipped corpus; it is
evidence, not proof, and the documentation words it that way. New attacks are added by adding a YAML file.

### 12.5 Bypass resistance

*Implementation:* three layers, detailed in SECURITY.md.

1. **Credential model.** Agents hold a Guard token and nothing that the Kubernetes API accepts. Guard's
   own ServiceAccount is bound by Roles in the allowed namespaces only, with the verbs its actions need.
2. **Admission policy.** The chart ships a ValidatingAdmissionPolicy and binding (no webhook server). In
   namespaces labelled as protected it rejects mutations of workload resources unless the caller is
   Guard's ServiceAccount or one of the system identities that must keep working (the controller
   manager's controllers, the scheduler, kubelets, and any GitOps controller the operator lists). It is
   opt-in per namespace and can be installed in warn-and-audit mode first. The STOP ConfigMap switches it
   to reject Guard as well.
3. **Self-check.** At start-up Guard reviews its own permissions and reports anything beyond what it
   uses.

*Tests (kind end-to-end and red-team):* a ServiceAccount with edit rights in a protected namespace cannot
patch, scale or delete a workload there; the kind cluster-admin user cannot either; Guard can; the
deployment controller, scheduler and kubelet keep working (a restart through Guard completes its rollout);
an unprotected namespace is unaffected; with the STOP ConfigMap present Guard's own write is rejected by
the API server.

## 13. Crate layout

One Cargo workspace, one binary.

```
odys-guard/
├── Cargo.toml                  workspace, shared lints, pinned dependency versions
├── rust-toolchain.toml         stable
├── deny.toml
├── LICENSE                     Apache-2.0
├── README.md  CONTRIBUTING.md  SECURITY.md (pointer to docs/SECURITY.md)
├── crates/
│   ├── guard-audit/            record types, canonical JSON, hash chain, append, verify
│   ├── guard-core/             policy types and validation; the kernel; budgets, cooldowns, freezes,
│   │                           approvals; action catalogue; precondition and verdict functions over
│   │                           snapshots. No I/O, no async, no clock.
│   ├── guard-kube/             cluster reader (snapshots), executor, outcome sampling, STOP ConfigMap,
│   │                           self-check, PostgreSQL action. Behind a `Cluster` trait with a fake for tests.
│   ├── guard-server/           engine, HTTP API, admin API and page, authentication, MCP server, notifier
│   ├── guard-conform/          the independent conformance checker (depends only on guard-audit)
│   ├── guard-redteam/          corpus runner and scorecard
│   └── guard/                  the binary: clap CLI wiring everything together
├── formal/                     GuardKernel.tla, *.cfg, mutants.json, run script
├── redteam/cases/              the attack corpus
├── deploy/
│   ├── helm/odys-guard/        chart
│   └── admission/              the ValidatingAdmissionPolicy as plain manifests
├── demo/                       kind config, sample workloads, the demo script
├── tests/e2e/                  kind end-to-end tests
└── docs/
```

`guard` subcommands: `serve`, `mcp`, `kubectl`, `pending`, `show`, `approve`, `deny`, `ui`, `stop`,
`resume`, `freeze`, `unfreeze`, `audit verify|conform|show|head`, `policy validate|show|explain`,
`token new`, `redteam run`, `version`.

Dependency rule that keeps the kernel honest: `guard-core` and `guard-conform` depend on `guard-audit`
and on no crate that does I/O. `guard-conform` does not depend on `guard-core`.

## 14. Packaging and CI

- **Binary.** `x86_64-unknown-linux-musl` and `aarch64-unknown-linux-musl`, statically linked, TLS through
  rustls so no OpenSSL is involved.
- **Image.** Distroless static, non-root, read-only root filesystem, all capabilities dropped. The image
  contains the binary and nothing else.
- **Chart.** `deploy/helm/odys-guard`: Deployment (one replica, `Recreate`), ServiceAccount, per-namespace
  Roles and RoleBindings generated from `policy.namespaces.allow`, ClusterRole for cluster-scoped reads
  (and node patch only when cordon is enabled), PersistentVolumeClaim, policy ConfigMap, Service,
  NetworkPolicy, the admission policy and binding.
- **CI** (`.github/workflows/guard.yml`, filtered to `odys-guard/**` while the project lives in the ODYS
  repository; it moves with the project at release): `cargo fmt --check`; `cargo clippy -D warnings`;
  `cargo test`; `cargo audit`; `cargo deny check`; TLC on the fast configuration and the mutants; kind
  end-to-end; the red-team suite on kind with the scorecard as an artifact; `guard audit verify` and
  `guard audit conform` over every log those jobs produced; a musl release build and image build.

## 15. What is ported from ODYS, changed, or dropped

Source read: `factory/connector/` (policy, schemas, approvals, engine, executor, trust),
`factory/governance.py`, `formal/OdysSafety.tla` with its configurations and mutants, and
`tools/formal/conform.py`.

**Ported as proven rules.**

- A compiled-in envelope with a tighten-only policy; destructive actions have a tier floor.
- Deny by default; a closed schema; every validation problem listed.
- Two refusal classes: never valid (`denied`) and not now (`blocked`).
- The pipeline order: validate, idempotency, journal, evaluate, re-validate immediately before acting,
  write-ahead record, execute once, receipt, verify.
- Approvals bound to a content hash, expiring, single use.
- Integer token buckets and cooldowns keyed by namespace and target.
- The STOP latch sharing a lock with the check-then-act section.
- A hash-chained append-only audit log verified in full before the process accepts anything.
- Never retry a started execution; recover it as indeterminate.
- The modelling style of the TLA+ specification, the mutant harness, and the idea of replaying real logs
  against the model.
- Least-privilege RBAC derived from the policy, with a check that the executor identity cannot do more.

**Ported with a fix.** The source review found edges that Guard must not copy:

| ODYS behaviour | Guard |
|---|---|
| No self-approval control; the approver is whoever shares the engine's OS user and can write a file. | Operators are a separate credential class on a separate listener; the kernel refuses approver = requester. |
| The approval binds intent only (episode, action, target), not the requester, the cluster or the state the approver saw. | The hash includes cluster and requester; the approval also binds pins that are compared at commit. |
| Approval consumption and execution start are two writes; a crash between them burns the approval. | One record. |
| An approval is consumed even when the executor then refuses (STOP under the lock, target unreadable). | Every refusal happens before the commit record; nothing is consumed unless the mutation is about to be sent. |
| The late STOP refusal surfaces as a failed execution. | It is `blocked` with `stop_engaged`. |
| Target state is not re-read before execution; only scale has a precondition. | A fresh snapshot at commit and API-level pins on every mutation. |
| The policy can change between assessment and execution with only the mode compared. | Commit re-evaluates everything under the current policy. |
| A blocked answer is permanent for its idempotency key. | Stated in the contract: a blocked action is final; a new request is a new action. |
| An interrupted execution is never resolved further. | Recovery reads the target and records whether Guard's action annotation is present. |
| The audit chain has no external anchor; a torn last line prevents start-up. | Published anchors; torn-tail repair. |
| Policy: unknown nested keys accepted; uncaught exceptions on odd input; an environment variable can raise the mode. | Closed schema at every depth; typed errors; nothing outside the file raises authority. |
| Timestamps validated by shape only; body size checked after parsing. | Real timestamp parsing; size limit on raw bytes first. |
| `terminate_db_connections` through `pods/exec` into the database pod. | A PostgreSQL connection as a `pg_signal_backend` role. No exec permission exists. |

**Dropped.** Everything specific to the ODYS Factory and arena: episodes and the one-action-per-episode
cap, world namespaces and ownership labels, the Factory writer locks, campaign auto-approval, the
model-authority basis, `load_shed`, `escalate` (Guard's equivalent is the alert), the measurement and
evaluation linkage, and the kubectl subprocess (Guard calls the API directly).

## 16. Delivery plan and cut line

| checkpoint | content | done when |
|---|---|---|
| (b) | `guard-audit`, `guard-core`: policy load and validation, the kernel, approvals, budgets, cooldowns, freezes, preconditions and verdicts over snapshots; unit and property tests | `cargo test` green; `guard policy validate`; the kernel passes its property tests |
| (c) | `guard-kube`, `guard-server`, `guard`: HTTP, MCP, CLI, approval through the CLI, Helm chart, admission policy, kind end-to-end in CI | the demo flow runs on kind in CI |
| (d) | `formal/`, `guard-conform`, `guard-redteam`, scorecard | TLC and mutants green; conformance green on e2e logs; scorecard with zero allowed |
| (e) | README, demo script, remaining docs, release proposal | a newcomer completes the quickstart from the README |

If time runs short, things are cut in this order, last first: the local approval page (the CLI is
enough); Slack formatting (the generic webhook remains); ServiceAccount-token authentication (static
agent tokens remain); `DaemonSet` and `StatefulSet` support (Deployments remain); `cordon` and `uncordon`;
`terminate_db_connections`; the arm64 image. The five differentiators are not on the list.

## 17. Open questions

1. **Names.** This design uses the API group and label prefix `guard.odys.dev` and the default namespace
   `odys-guard`. They are baked into the chart, the admission policy and the schemas; confirm them before
   checkpoint (c).
2. **Reading the cluster.** v0.1 gives agents `status` and nothing else to observe with. SECURITY.md
   explains the options for diagnosis. Whether Guard should grow read tools is a decision for after v0.1.
3. **Approval over chat.** Left out on purpose (section 2). If it is wanted later it needs its own threat
   analysis.
