# ODYS Guard design

Status: v0.1 as built in this tree. The present tense means built and tested; anything else is
marked planned, v0.2 or experimental (off by default). Section 16.1 and the README's "Feature status"
table give the state of each feature. API.md is the
integration contract, POLICY.md the policy schema, SECURITY.md the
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

Guard is the one path by which an AI agent can change a Kubernetes cluster. An agent asks
Guard for one of nine typed actions. Guard decides whether to run it, ask a human, or refuse; runs it with
its own least-privilege credentials; watches what happens; and writes all of it to a hash-chained log
(section 7 says what that log can and cannot show).

Three policy switches (POLICY.md section 21) gate parts of this: `experimental.statefulset_daemonset`
(default on: StatefulSet and DaemonSet targets of `restart`, `scale` and `delete_pod`),
`experimental.cordon` (default off: `cordon` and `uncordon`) and `experimental.terminate_db_connections`
(default off). While a switch is off, Guard denies the action with `action_not_permitted`, or a
StatefulSet or DaemonSet target with `kind_not_supported`, both with `detail.reason: not_implemented`.
The switch is judged at submit and again at commit. The `cordon`, `uncordon` and
`terminate_db_connections` rows of sections 8 to 10 describe what happens once the switch is on.

Most of these mechanisms exist in other tools, and this design does not present them as new. PRIOR-ART.md
compares the design with eight projects, of which kube-handrail is the closest. Section 12 states narrowly
what Guard's design adds.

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
  Guard ships a small set of admission policies to narrow the bypass (section 12.5) and otherwise leaves
  that field alone.
- High availability. One replica, one writer. A second replica would need distributed consensus over
  budgets and approvals, and a safety kernel that is occasionally unavailable is better than one that is
  occasionally wrong.
- Multi-cluster. One Guard guards one cluster.
- Making the decision. Guard has no model in it and never asks one. Diagnosis is the agent's job.

Anti-goals, things that would make Guard a failure even if it worked:

- An agent that still holds credentials able to change the cluster. Then Guard is advisory.
- A Guard that takes down a healthy workload because an agent asked nicely.
- A Guard whose own admission policies break the cluster's controllers.
- Claims in the README that the tests do not back.

## 2. Approaches considered

**A. An MCP proxy in front of an existing Kubernetes MCP server.** Filter tool calls by name and argument,
add approvals. This is what generic MCP gateways and firewalls do. It is quick to build and works with any
upstream server, but the proxy does not understand what a call will do to the cluster: it sees
`kubectl_patch` with a blob, not "scale checkout from 4 to 0". Blast radius, PodDisruptionBudget headroom,
rollout state and outcome all need cluster knowledge the proxy does not have, and the upstream server
still holds broad credentials. Rejected as the core; Guard can sit behind such a gateway.

**B. Admission control only.** Let the agent keep credentials and put all policy in a validating webhook
or ValidatingAdmissionPolicy. Admission sees every write, which is its strength, but it judges one request
at a time: budgets, cooldowns, approvals, evidence and outcome are not part of it and would have to be
built beside it (PRIOR-ART.md section 5). Rejected as the core; used for bypass resistance (section 12.5).

**C. A typed-action executor that owns the credentials.** The agent can only name an action and a target.
Guard translates that into the exact API call, so it knows what will change before it changes, can pin
the object it checked, can undo what it did, and holds the write credentials so that the agent does not.
It costs a narrower surface (nine actions, not all of kubectl), which for an agent near production is the
point. **Chosen.** kube-handrail made the same choice before Guard (PRIOR-ART.md section 4.2).

Within C, three smaller choices:

- *State store.* The audit log is the state. Guard rebuilds budgets, cooldowns, pending approvals and the
  STOP latch by replaying its own hash-chained log at start-up. The alternatives were SQLite (a second
  source of truth to keep consistent with the log) and custom resources (state that anyone with cluster
  write access can edit, and an API server dependency for every decision). Event sourcing also makes the
  conformance checker natural: the log Guard recovers from is the log the checker replays. The cost is
  that whoever can roll the log back, or add to it while Guard is down, changes the state; the in-cluster
  anchor of section 7 is there for both.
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
| Executor | Performs one typed mutation, pinned to the object read at commit. Never repeats a request whose result is unknown. | The only code that changes workloads or nodes. |
| Outcome watcher | Samples the target after an action and produces the verdict; proposes the compensation. | Reads; compensation goes back through the kernel. |
| Audit log | Append-only JSONL with a hash chain. The source of truth for state. | Written before effects. A record that grants something takes effect only after its head is in the in-cluster anchor (section 7). |
| Notifier | Outbound webhook or Slack messages: identifiers and typed fields only, no agent free text (API.md section 14 has the events). | Best effort; never on the decision path. |

Deployment shapes:

- **In a cluster (recommended).** The Helm chart installs Guard in its own namespace; section 14 lists
  what the chart contains and section 12.5 what Guard's ServiceAccount may do. Agents reach the Service
  with an agent token. Operators reach the admin listener by running `kubectl port-forward` to the Guard
  pod with their own kubeconfig and pointing `guard --server` (or `GUARD_SERVER`) at the forwarded port;
  the `guard` CLI holds an operator token, never a kubeconfig. The kind quickstart and the demo use this shape: the
  chart installed into a kind cluster with `admission.validationActions: [Deny]` and one labelled
  namespace, so Guard runs there under its ServiceAccount. Section 16 has the demo flow.
- **Local (development only).** `guard serve --kubeconfig …` on a workstation. This shape has a weaker
  boundary, described honestly in SECURITY.md section 6.4: an agent running as the same OS user can read
  the same kubeconfig, and Guard's own writes arrive under that kubeconfig's identity, which the
  admission policies do not treat as Guard. It also runs without the in-cluster anchor by default
  (`audit.anchor: none`), so nothing section 7 builds on the anchor holds there. It is for developing
  Guard, not for running it.

## 4. The kernel

The kernel is a deterministic state machine. Everything that decides anything is in it; everything that
touches the outside world is around it.

**State**, all of it reconstructible from the audit log:

- the active policy (and its SHA-256), which each `policy_loaded` record carries in full (section 7);
- the STOP latch and any run-time freezes;
- token buckets: per action, per target, per requester, global (for `delete_pod` the target key of the
  bucket, of the cooldown and of the one-open-action rule is the workload that owns the pod; POLICY.md
  section 10);
- the executions inside the longest window any rule looks at (for cooldowns and windowed blast radius);
- every open action: its request, action hash, phase, pins, approval state and expiry;
- the idempotency index;
- the highest timestamp written so far.

**Inputs.** `Submit` (a validated request, its principal, a cluster snapshot), `Decide` (an operator's
verdict on a pending action), `Commit` (the attempt to start executing, with a fresh snapshot), `Applied`
(the executor's result), `Observed` (an outcome verdict), `Tick` (time passing, for expiry), `SetStop`,
`ClearStop`, `SetFreeze`, `ClearFreeze`, `PolicyLoaded`, `Recover` (replay at start-up, given the
sequence number the in-cluster anchor names; section 11), `StateReset` (section 7), `Unconfirmed(seq)`.
For a granting record the shell installs the kernel's new state only after the anchor write succeeds;
when it fails the shell appends `unconfirmed` and feeds `Unconfirmed(seq)`, which is also what replay
does with an `unconfirmed` record.

**Outputs.** The new state, the audit records to append, and effects for the shell to carry out (execute
this mutation, send this notification, start watching this target). The shell appends and fsyncs the
records before carrying out any effect. Seven record types are *anchored* (section 7): for those the
order is record, fsync, anchor, effect, and a grant the anchor does not confirm is void.

Rules the kernel obeys by construction:

- **Time is an input.** The shell passes `now`. The kernel never lets time run backwards: it uses
  `max(now, highest timestamp written)`, so a clock stepped back cannot revive an expired approval or
  refill a bucket early.
- **Integer arithmetic.** Buckets refill one token per whole interval (POLICY.md section 9 has the
  formula). No floating point.
- **Single writer, single action.** One process owns the log (an exclusive file lock; a second `guard
  serve` on the same directory refuses to start). `Commit` through `Applied` runs under one lock.
  `SetStop` takes the same lock, so STOP either precedes the last check before a mutation or follows the
  completed mutation; it never falls in between. Every input that writes an anchored record takes the
  same lock (section 7). The lock is held for a bounded time (section 8), so
  `SetStop` waits about half a minute at most, and at most the executor timeout behind a request
  already in flight.
- **Everything is decided twice.** `Submit` evaluates in order to answer quickly. `Commit` evaluates
  again, against the current policy and a fresh snapshot, and only that evaluation authorises a change
  (evidence freshness is the one check judged once, at submit; section 5, step 6).
  Nothing is held for an action between the two: no budget token and no cooldown slot is reserved while
  an approval waits.
- **Consumption is final.** Budget tokens, the cooldown and the approval are taken in one step, the one
  that records the start of the execution, and are never given back, whatever the API server then
  answers. A bucket level rises only through refill.
- **Unknown is refusal.** If a snapshot is incomplete, the policy is unreadable, the log cannot be
  written or the head cannot be anchored (section 7), the answer is no. A STOP ConfigMap that cannot be
  read (any answer other than found or not found) counts as STOP engaged: `blocked` with `stop_engaged`
  and `detail.reason: stop_unreadable`. Restrictions go the other way: setting STOP, setting a freeze
  and denying an approval take effect whether or not their anchor write succeeds.

### 4.1 Kernel state machine as built

This section describes the kernel in `guard-core/src/kernel/` as it is implemented. Where it is more
specific than the rest of section 4, this section describes the code.

**One transition.** `Kernel::apply(&Record)` is the only function that changes state. Every step
function (`receive`, `evaluate`, `decide`, `commit`, `applied`, `observed`, `tick`, `recover`, ...) is a
pure function of `(&self, inputs, now)` and returns the record bodies to write. The shell seals and
appends each body, fsyncs it, anchors it when its type is anchored, and then applies the written record.
Replay at start-up is `apply` over the whole log, so the live state and the replayed state are equal by
construction. The property tests check this equality on every sequence they generate. Time is
`max(now, high_ts)`, where `high_ts` is the highest record timestamp applied so far.

**The shell's contract.**

- It applies every record it writes, in log order.
- When the anchor write fails for a grant (`approval_decided` with `approved: true`, `stop_cleared` or
  `freeze_cleared`), it writes `Kernel::unconfirmed(seq)` next, before it releases the lock, and applies
  that record too. Applying `unconfirmed` voids the grant and undoes it if it was applied.
- An `execution_started` is always applied, and its debits stand. When its anchor write fails, the shell
  writes `Kernel::applied` with `anchor_unavailable` and sends nothing: the action ends failed. No
  `unconfirmed` record is written for it; the failed result is what closes it.

**Replay.** `Kernel::replay(records, anchored_seq)` first checks that the log starts with `genesis` and
that sequence numbers are contiguous. It then marks as void:

- every seq that an `unconfirmed` record names, when that seq is an earlier record of an anchored type
  that the anchor does not cover (a marker that names anything else is read and changes nothing);
- with `Some(anchored_seq)`, every anchored grant after `anchored_seq`. These grants are also listed in
  `pending_unconfirmed`, and `recover` writes an `unconfirmed` record for each.

A void grant grants nothing: it is skipped at apply and leaves the same bookkeeping as the live revert. A
void restriction (`stop_set`, `freeze_set`, `state_reset`, a denial) is honoured. A void
`execution_started` is applied with `confirmed: false`: each bucket it names loses one token, with no
refill at that record and nothing read from the levels the record states, and when its action already
has an execution or is closed it changes nothing else. The shell passes the sequence number it read
from `guard-anchor`, and passes `None` only with `audit.anchor: none`.

**State variables** (`State`, serialisable apart from the parsed policy):

| variable | meaning |
|---|---|
| `chain_id`, `cluster_uid` | From `genesis`. `cluster_uid` enters every action hash. |
| `policy`, `policy_sha256`, `mode_floor` | From the latest `policy_loaded`. Without one, the built-in default applies. |
| `stop` | The STOP latch `{by, since}`. |
| `runtime_freeze` | `{by, until}`. A second `freeze_set` can only extend it. |
| `buckets` | Bucket id to `{level, last}`. A bucket that was never debited is full. Levels are clamped to capacity when a policy is loaded. |
| `starts` | One fact per execution start: action, target key, namespace, pods affected, time, cooldown. Used for cooldowns and the windowed blast radius. |
| `actions` | Action id to `ActionEntry`: the redacted request, the hash, the decision, the status, `step`, the approval, the execution, the outcome and the compensation links. |
| `idempotency` | Digest to `(action id, action hash)`. Kept for 24 hours. |
| `high_ts`, `head` | The latest record time and the chain head. `head` is shown as `audit_ref`. |
| `anchored`, `void_seqs`, `pending_unconfirmed` | Seqs of anchored records with their types, void seqs, and grants after the anchor that still need an `unconfirmed` record. |
| `stop_cleared_from`, `freeze_cleared_from` | The latch or freeze that the latest clear removed, so that `unconfirmed` can restore it. |

**Per-action states** (`Step`; the API's `phase` is derived from it):

| step | phase | holds the target |
|---|---|---|
| `Received` | `executing` | no |
| `Allowed` (auto, judged at submit, commit next) | `executing` | no |
| `AwaitingApproval` | `awaiting_approval` | yes |
| `Approved` (granted and confirmed, not yet committed) | `awaiting_approval` | yes |
| `Executing` (`execution_started` written) | `executing` | yes |
| `Verifying` (result recorded, outcome window open) | `verifying` | yes |
| `Compensating` (`worsened`, compensation due or running) | `compensating` | yes, while the compensation runs or until the compensation deadline |
| `Closed` | `closed` | no |

**Transitions.** Each transition is caused by applying one record. The guard is what the step function
checks before it returns that record. `apply` checks the starred guards again, so a forged or replayed
record changes nothing.

| from | record | guard | to |
|---|---|---|---|
| (none) | `request_received` | `receive`: hash; idempotency hit (`Replay`, `Conflict`) and an identical pending action (`DuplicatePending`) return without a record | `Received` (status hidden) |
| `Received` | `decision` (stage `submit`, closing) | `evaluate`: stages 2 to 5 of POLICY.md section 20 deny or block; or shadow mode; or a pending limit | `Closed` (`denied` or `blocked`) |
| `Received` | `decision` (submit, `allow`, not closing) | auto tier, every gate passes, mode `enforce` | `Allowed` |
| `Received` | `decision` (submit, `require_approval`) then `approval_requested` | an approval rule holds, the pending limits are not reached; pins and `expires_at = t + ttl` are recorded | `AwaitingApproval` |
| `Received` | `decision` (submit, not closing), then `decision` (stage `dry_run`, closing) | mode `dry_run`: the mutation is planned and sent with `dryRun=All` | `Closed` (`blocked`, `dry_run`) |
| `AwaitingApproval` | `approval_decided` approved | `decide`, and at apply*: the principal is an operator and not the requester, `shown_hash` equals the action hash, the action is pending and unexpired | `Approved` (`Pending` again if the grant is void) |
| `AwaitingApproval` | `approval_decided` denied | the same guards*, except that a denial needs no hash | `Closed` (`denied`, `approval_denied`) |
| `AwaitingApproval`, `Approved` | `approval_expired` | `tick`: `t >= expires_at` and not consumed | `Closed` (`blocked`, `approval_expired`) |
| `Allowed`, `Approved` | `decision` (stage `commit`, closing) | `commit`: a gate fails on the current policy and a fresh snapshot (STOP latch or ConfigMap, freeze, busy, cooldowns, budgets, blast window, live preconditions, mode); or the approval was voided, expired or is unusable; or an auto action now needs approval (`approval_now_required`); or the pins differ (`target_changed`); or the mutation cannot be planned | `Closed` (`blocked` or `denied`) |
| `Allowed`, `Approved` | `execution_started` (anchored) | every gate passes; the debits are computed at apply* and must equal the recorded `level_before` and be at least 1 | `Executing`; the approval is consumed; four buckets are debited; a start fact is added |
| `Executing` | `execution_result` `executed`, `timeout` or `indeterminate` | `applied` or `interrupted_result` | `Verifying`, `window_ends_at = ts + window` |
| `Executing` | `execution_result` `failed` | the same | `Closed` (`failed`); the debit and cooldown stand |
| `Verifying` | `outcome` | `observed`; or `tick` after the window plus 60 s grace (`unknown`) | `Compensating` if `worsened`, the action has a compensation (scale, rollback, cordon), `compensate: auto` and it is not itself a compensation; otherwise `Closed` |
| `Compensating` | `request_received` with `compensates` (principal `guard:compensation`) | `wants_compensation`: before the deadline, none yet | the original stays `Compensating`; the new action is `Received` |
| new compensation | `decision` (commit, closing) or `execution_started` | `commit_compensation`: STOP, mode, tier `deny`, namespace, snapshot, and Guard's own change still in place; no budget, no cooldown, no approval | `Closed` (`blocked`), or `Executing`; the original is marked `compensated` |
| any open | `decision` (stage `recovery`, `interrupted`) | `recover` | `Closed` (`blocked`) |
| any | `unconfirmed` | the shell, after a failed anchor write, or `recover` | the grant named is void and undone |

Records that are not about an action: `stop_set` and `state_reset` set the latch. `state_reset` also voids
every unconsumed approval. `stop_cleared` clears the latch unless it is void. `freeze_set` sets or extends
the freeze, and `freeze_cleared` clears it unless it is void. `policy_loaded` replaces the policy, clamps
the buckets and records the mode floor. A `read` creates a closed entry with status `executed` or
`denied` and `result: None`.

**Recovery** (`recover(now)`, section 11) writes nothing itself. It returns a `RecoveryPlan`:

- `unconfirmed` records for the grants in `pending_unconfirmed`;
- `interrupted` for `Received` and `Allowed` actions, and for actions whose approval was voided;
- `approval_expired` for actions that expired while Guard was down;
- `commit_once` for an approval that was granted and confirmed but not yet used;
- `indeterminate` for a confirmed start without a result (the shell reads the target, then calls
  `interrupted_result`); an unconfirmed start is `interrupted` (`not_anchored`);
- `resume_watch` for windows still open, and `outcome: unknown` for windows that passed;
- `rejudge_worsened` for a compensation still inside its deadline.

**Invariants checked by the property tests** (`tests/kernel_props.rs`; random sequences of requests,
decisions, forged decision records, failed anchor writes, STOP, freezes, policy changes (a new
`policy_loaded`, as at a restart with a changed policy), outcomes, compensations and time):

1. Replaying the log reproduces the live state.
2. No approval is used twice, and no action starts twice.
3. The requester never approves its own action. Every approval used was decided by an `operator:`
   principal that differs from the requester.
4. Nothing starts while the STOP latch is set or the STOP ConfigMap is present or unreadable. No action
   other than a compensation starts inside a policy freeze or a run-time freeze.
5. Every bucket level stays within `[0, capacity]`.
6. An action that required approval starts only on a confirmed `approval_decided` for the same action and
   hash, made before the approval expired.
7. A request that passed every gate at submit is refused at commit, with no debit, when any one gate fails
   in between. The test covers the STOP latch, a present or unreadable ConfigMap, a run-time freeze, the
   tier becoming `deny` or `approval`, the namespace or requester leaving the policy, a spent budget, a
   busy target, a cooldown, an incomplete or mismatched snapshot, a missing target, and a target that is
   now healthy.

**Additions for the shell** (pure reads, no state change):

- `action_hash_of(req)`: the hash that `receive` records. The engine passes it to `idempotency_digest`.
- `snapshot_request(id)`: what to read before `evaluate` (target, ReplicaSet history for a rollback,
  GitOps markers). `None` for reads, closed actions and actions already denied at stage 2.
- `stop_configmap()`: the name of the STOP ConfigMap in the current policy.
- `read_allowed(req, ctx)`: the gate for `status` and `list_pending`. `read(id, req, allowed, now)`
  records the read.
- `decide_rejected(id, operator, refusal, now)`: the `request_rejected` record for a refused decision.
- `Evaluated::DryRun { record, mutation }`: in dry-run mode the decision record comes before the
  `dryRun=All` request, and `finish_dry_run` closes the action.
- `outcome_plan(id) -> OutcomePlan { target, ends_at, before, desired_after }` (for `delete_pod`, the
  target is the owning workload) and `started_mutation(id)`. These serve the watcher and recovery.
- `verified_view(id)`, `claimed_view(id)` and `live_gates(id, now)` for the approval card (section 6).
  The verified block is built from Guard's own records. The claimed block is the redacted agent text,
  with ANSI escapes, control characters and bidirectional controls stripped, and each string capped at
  1 KiB. The live gates list what would refuse the commit now.
- `ActionEntry::is_pending()`.

**Choices made while building:**

- A `worsened` action waits in `Compensating` for one more outcome window at most. After that its
  target is free, so a worsened action without a compensation cannot block its target forever.
- The params of an unknown action, and params of a known action that fail validation, are hashed in
  full after redaction. The record, and with it the kernel's state, keeps at most 1 KiB of them: the
  prefix, the length and the SHA-256 of the full value (API.md section 16). The problems recorded for
  refused params are bounded too. One refused request therefore never costs more than its body, in the
  log or in memory.
- A decision record that the rules refuse (wrong principal, self-approval, wrong hash, not pending,
  expired) is ignored at apply, even when it is well formed.

## 5. Request lifecycle

```
            ┌─ HTTP error (API.md section 9) ── counted; 400/401/403 audited when a principal is known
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
                                    re-evaluate (step 6); STOP; freeze; budgets; cooldowns;
                                    pins; approval present, unexpired, unused, bound
                                                 │
                              ┌──────────────────┴────────────────┐
                              ▼                                   ▼
                     BLOCKED or DENIED                    execution_started  (fsync)
                  (closed: no token taken,    budgets debited, cooldown started, approval consumed
                    no cooldown started)                 (final: nothing is refunded later)
                                                                  │
                                                  head {seq, hash} written to the anchor ── fails ──► FAILED
                                                                  │                  (anchor_unavailable;
                                                                  │                   no mutation sent)
                                                        the Kubernetes mutation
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
   Authenticate. Check `requester.id` against the principal. Apply the request rate limit. Compute the
   action hash, then look up the idempotency key; a replay returns the stored resource, and a repeat that
   arrives while the first request with that key is still being processed waits for it. The key is a
   digest computed from the request as sent, before redaction (section 7): of the principal and the
   `Idempotency-Key` header, which is stored only as that digest, or without a header of (principal,
   `decision_ref`, action hash, options). API.md section 10 is the contract.
2. **Record.** Assign the id and append `request_received`. The key is claimed in the same kernel step
   that records the request, so two requests with one key cannot both proceed. From here every request
   has an audit trail whatever happens next.
3. **Evaluate.** Run POLICY.md section 20 stages 2 to 4. The snapshot is read from the cluster reader
   before the stages are judged: the namespace, the target with its UID, health, rollout state, owners,
   PodDisruptionBudgets, autoscaler, GitOps markers. STOP is read here and again at commit, both times
   as Guard's own latch plus a `get` of the STOP ConfigMap, with nothing cached. Append `decision` with
   every reason, the policy SHA-256 and a digest of the snapshot.
4. **Branch.** `deny` and `block` end here. In shadow or dry-run mode an `allow` or `require_approval`
   also ends here as `blocked` with what would have happened. `require_approval` appends
   `approval_requested` with the pins and the expiry, notifies, and returns 202. `allow` goes to commit.
5. **Decide** (approval tier). An operator approves or denies through the admin listener. The kernel
   checks the operator is not the requester, the action is still pending and unexpired, and the hash the
   operator's client displayed equals the stored hash. Append `approval_decided`, fsync it, and write its
   head to the anchor (section 7). A denial ends the action, anchored or not. An approval counts only
   once that write has succeeded, and then goes straight to commit; if the write fails the operator gets
   an error and the request stays pending until its TTL.
6. **Commit.** Under the action lock: take a fresh snapshot and evaluate again in the order of POLICY.md
   section 20 stage 6: stages 2 to 4, with STOP read now (the latch in memory and the STOP ConfigMap);
   the approval, judging its expiry in the same step that consumes it; then the pins. Then debit the
   four buckets; start the cooldown; append `execution_started` and fsync. Evidence freshness is the
   exception: it was judged once, against the time the request was received, and is not judged again
   here, so an approval given inside `approvals.ttl` is not voided by the age of the agent's evidence.
   Evidence presence and consistency are judged again, against the fresh snapshot, with every live
   precondition. The one-open-action rule ignores the action itself, and the pending limits are not
   applied again. An approval covers every `require_approval` result of this evaluation, whichever rule
   raises it; `block` and `deny` results still close the action. An automatic action whose result here
   is `require_approval` (a freeze with `during: require_approval` began, a policy change raised the tier;
   in v0.1 that is a restart with the new policy, POLICY.md section 19) is
   closed `blocked` with `approval_now_required` and never opens an approval by itself; the agent may
   submit again. The `execution_started` record carries the approval reference, the debits and the
   exact mutation Guard is about to send. If any check fails, a `decision` record closes the action
   (`blocked` or `denied`, with the reason) and the lock is released: no budget token is taken, no
   cooldown starts, and the approval cannot be used again, because it is bound to that action id. A new
   request needs a new approval.
   Once `execution_started` is written the debits and the cooldown stand and the approval is spent,
   whatever the API server then answers. There are no refunds (section 4).
7. **Anchor, then execute.** Still under the lock, Guard writes the head of the `execution_started`
   record to the anchor. If that write fails the mutation is not attempted (`anchor_unavailable`,
   section 7). Otherwise the executor sends the mutation to the API server. Section 8 has the result
   codes and the one bounded repeat; a request whose result is unknown is never sent again.
8. **Result.** Append `execution_result`. Release the lock. Answer the caller: `executed` or `failed`.
9. **Verify.** The outcome watcher samples the target until the window ends and appends `outcome`
   (section 10). It runs for an `executed` action and for one that failed with `execution_timeout` or
   `execution_indeterminate` (section 8).
10. **Compensate**, if the verdict is `worsened` and a compensation exists and is enabled: a new action,
    linked to the original, through the commit of section 10 and steps 7 to 9, once. It is not evaluated
    as a new request: the stage 2 to 4 re-run and the approval check of step 6 are replaced by the
    short list of section 10. It takes no budget tokens, begins no cooldown and is exempt from freezes;
    its start is recorded and anchored like any other.

The write order matters and is the same everywhere: the record first, durably, then its anchor where the
record is of an anchored type, then the effect.

## 6. Approvals

An approval is three audit records about one action: `approval_requested`, `approval_decided` and the
`execution_started` that consumes it.

- **What it binds.** The action id, the action hash (API.md section 4), and the pins: the target UID
  and the facts the approver was shown. For a rollback that is the current revision, the destination
  revision and the destination pod-template hash. For a scale, the current replica count. For a cordon,
  the node's current schedulable state. At commit the pins are compared with the fresh snapshot; any
  difference is `target_changed`. The approval does not pin `resourceVersion`, which changes with every
  status update and would not survive a human wait. The write itself is then bound to the UID and the
  generation read at commit (section 8).
- **Anchored.** An approved decision is a record that grants something, so it authorises a commit only
  after its head is in the in-cluster anchor (section 7). If that write fails, `guard approve` reports
  the error, nothing is committed, and the request stays pending until its TTL. An `approval_decided:
  approved` record that the anchor does not confirm, whether left by a crash or appended to the log
  while Guard was down, is ignored at start-up (section 11). A denial is honoured either way.
- **Single use.** Consumption is part of the `execution_started` record. There is no state in which an
  approval is consumed and nothing started, or something started without consuming it. A consumed
  approval stays spent if the API server then rejects the call (section 5, no refunds). An approved
  action that fails the commit re-check is closed without a start; its approval is bound to that action
  id and cannot be used again (section 5, step 6).
- **Expiry.** `expires_at = requested_at + approvals.ttl`. A decision after expiry is refused. An
  approval is executed immediately, so it has no lifetime of its own to manage. Expiry is still judged
  again at commit, in the same step that consumes the approval, so a commit delayed by a restart
  (section 11) cannot start an expired approval.
- **Nothing reserved** while an action waits (section 4). Because every gate is decided again at commit (evidence freshness
  excepted; section 5, step 6), the approval views show the live gate state next to the request, for example "would be
  blocked now by `cooldown_active`". The target itself stays `target_busy` for other requests while the
  action is open, so an agent can hold a target for at most the approval TTL per request, within
  `approvals.max_pending_per_requester`.
- **Separation.** The approver is an operator principal (`operator:<name>`, the value of
  `approval.decided_by` and `detail.by`), authenticated on the admin listener with an operator
  credential. Class separation is the control: requester principals (`agent:`, `sa:`) and operator
  principals never coincide. The kernel also refuses a decision whose principal is not an operator
  principal or equals the requester, as a second line. A person who holds both an agent token and an
  operator token is two principals to Guard; keeping agent tokens away from the people who approve is
  an operational rule (SECURITY.md section 8).
- **What the approver sees.** `guard approve` and the page show two clearly separated blocks. "Verified by
  Guard": the action, the target and its live state, the exact change, the compensating action, the
  budgets and cooldowns it will consume. This block is rendered from Guard's own record: the action,
  target, parameters and pins always appear in full, never truncated and never taken from agent text.
  "Claimed by the agent": every string the agent wrote (the reason, `decision_ref`, the evidence, the
  requester labels), after redaction (section 7), labelled as written by the agent, escaped, capped in
  length, and shown as inert text with control characters, ANSI escapes and bidirectional overrides
  stripped. The approver confirms by typing, not by a default.
- **No re-rounds.** An expired or denied action is finished. The agent may submit a new request, which is
  a new action with a new id; the pending limits and the dedupe of identical pending actions bound how
  many it can hold open at once, not how often it can ask again.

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
| `startup`, `recovered` | Guard starts; start-up recovery finished (it names any torn final line it moved aside; the actions it closed get their own records, section 11). |
| `unconfirmed` | Names the sequence number of one record of an anchored type that the anchor did not confirm and that was therefore void: its anchor write failed, or start-up found it after the anchored sequence number. That record never grants anything, also after the anchor has moved past it (below). |
| `state_reset` | An operator ran `guard audit accept-loss` in recovery mode. Names what was lost: the anchor the log did not contain, or the first bad sequence number, and the sequence number the anchor named when recovery began (below). Anchored. |
| `policy_loaded`, `policy_rejected` | A policy is accepted or refused. `policy_loaded` is written at every start and carries the effective policy in canonical form with its SHA-256 (the policy holds no secrets, POLICY.md section 5). v0.1 reads the policy at start only and exits on an invalid one, so it never writes `policy_rejected`; the type is reserved for the reload of v0.2 (POLICY.md section 19). |
| `request_received` | A request passed admission. Carries the full request, after redaction (below). |
| `request_rejected` | A request failed admission with an identifiable principal. Carries a digest, not the body. |
| `decision` | An evaluation finished: at submit, at a commit that blocks, or at recovery (an interrupted evaluation, a start that was not anchored, an action voided by a `state_reset`; section 11). Carries the decision, reasons, mode, and snapshot digest. |
| `approval_requested`, `approval_decided`, `approval_expired` | The approval steps. `approval_decided` is anchored. |
| `execution_started` | The write-ahead record for a mutation. The pre record. Anchored: the mutation is sent only after its head is in the anchor. |
| `execution_result` | The mutation returned, was not attempted because the anchor write failed, or was found interrupted. The post record. |
| `outcome` | The verification verdict with before and after snapshots. |
| `stop_set`, `stop_cleared`, `freeze_set`, `freeze_cleared` | Operator controls. All four are anchored. |
| `read` | A `status` or `list_pending` call (compact). |
| `anchor` | The current head, at the moment it is published outside the log (below). |

Replay (and `guard audit conform`, section 12.1) judges each record under the policy of the
`policy_loaded` record in force at its sequence number, so the log needs no file beside it. For that the records must carry what
replay needs: the target key, each debit with its bucket, the cooldown started, the expiry, the mode and
the pins. The payload schema of each record type is in `crates/guard-audit/src/payload.rs`.

**Durability.** Each record is one `write` on a descriptor opened with `O_APPEND`, followed by `fsync`,
before any effect it authorises. If a write or fsync fails Guard stops accepting requests and reports not
ready; it does not continue with a log it cannot trust.

**Growth.** In v0.1 the log only grows. Every admitted request is recorded in full, whatever its
decision, so one authenticated agent principal, listed in the policy or not, at the request rate limit can fill the volume, and a full volume makes
Guard not ready (SECURITY.md section 8). The chart sets the volume size by a stated rule: the request
rate limit times the largest request body times the number of agent principals, for the days between an
operator's checks (API.md section 2 has the limits). v0.1 does not watch the free space: a free-space
metric and an `alert` of kind `disk_low` are planned for v0.2 (the kind is defined but never sent). The
`/metrics` of v0.1 are `guard_ready`, `guard_recovery_mode`, `guard_stop`,
`guard_actions_submitted_total`, `guard_actions_total{status}`, `guard_outcomes_worsened_total`,
`guard_anchor_write_failures_total` and `guard_http_errors_total{listener,code}`. Retention and
compaction are later items (section 16).

**Free text.** Every string the agent wrote that Guard stores or shows may contain anything the agent
saw, and all of it passes through redaction first: `reason`, `decision_ref`, everything inside
`evidence` (summary, links, signal name, source, unit, query, string values), the free-form requester
labels, and the params of an unknown action (the argument vector of a denied `guard kubectl` command),
which are redacted before they are hashed and stored. Guard redacts credential-shaped
strings in them (bearer tokens, private-key blocks, cloud access-key patterns, Guard's own `ogd_`
tokens) and marks the record `redacted: true`. Typed fields validated by a pattern (namespace, kind,
name, enumerated parameters) need none. Redaction cannot change a decision: none of these fields is an
input to a rule, and none is in the action hash of a known action. The idempotency key is the other way
round: it is a digest of the request as sent, taken before redaction, and only the digest is kept
(section 5). Pattern matching misses secrets that do not look like
one, so the volume is still to be treated as sensitive (SECURITY.md section 5.6). Section 6 says how
these fields are shown to an approver.

**Verification.** `guard audit verify` walks every file and checks: each line is canonical JSON, `seq`
increases by one, `prev` matches, `hash` recomputes, timestamps never decrease, and the file boundaries
chain. It exits non-zero with the first bad sequence number. Guard runs the same check at start-up, and
a chain that does not verify puts it in recovery mode (below). The one case it repairs by itself: an
incomplete final line (a write cut short by a crash). That line is moved aside, a `recovered` record
notes it, and nothing it described took effect, because effects follow fsync.

**Anchors.** A hash chain shows edits and deletions inside the log. It cannot show that the whole tail
was cut off, or that someone with write access rewrote everything from some point and recomputed the
hashes. And the chain has no key, so someone who can write the volume while Guard is down can append
well-formed records. For Guard these gaps are more than an audit problem, because the log is also the
state store. After a truncation, or the restore of an older volume snapshot, replay yields an older
state: a consumed approval looks unconsumed, spent budget looks unspent, an engaged STOP looks clear.
After an append, replay would find an approval nobody gave or a STOP nobody cleared. The design answers
with two kinds of anchor. SECURITY.md states exactly what each does and does not prove.

*In-cluster head anchor.* The chart creates a ConfigMap `guard-anchor` in Guard's namespace, and Guard's
Role there gets `get` and `update` on that one name (`resourceNames`). It holds one `{seq, hash}`, as
exactly two data keys: `seq`, a decimal sequence number, and `hash`, `sha256:` followed by 64 lowercase
hex digits. A ConfigMap with no data, or empty data, is the empty anchor. Any other data, a missing
ConfigMap or a failed read means the anchor cannot be read. Seven
record types are **anchored**, the ones that grant, consume or restrict something: `execution_started`,
`approval_decided`, `stop_set`, `stop_cleared`, `freeze_set`, `freeze_cleared` and `state_reset`. For
each the order is fixed: the
record is written and fsynced, then its `{seq, hash}` is written to the ConfigMap, and only then does it
take effect. For `execution_started` the effect is the Kubernetes mutation, sent after the anchor write
inside the commit critical section. Anchored records are written one at a time, under the action lock,
so the anchor names the newest of them and confirms every record before it. The anchor write has a
timeout of 5 seconds, which covers the read-back after a write with no definite answer (below) as well.
What a failed write means depends on the direction of the record:

| record | if its anchor write fails |
|---|---|
| `execution_started` | The mutation is not attempted. The action ends `failed` with `execution_error` (`detail.reason: anchor_unavailable`), and the debit stands (section 5). |
| `approval_decided`, approved | `guard approve` fails with an error that names the anchor. Nothing is committed; the request stays pending until its TTL and can be approved again. |
| `approval_decided`, denied | The denial stands. |
| `stop_set` | STOP takes effect at once, because STOP must not depend on the API server. Guard raises an alert (`anchor_write_failing`) and repeats the write until the anchor is at or past the record. |
| `stop_cleared` | `guard resume` fails with an error and STOP stays set. |
| `freeze_set` | The freeze stands, like a denial. |
| `freeze_cleared` | `guard unfreeze` fails with an error and the freeze stays. |
| `state_reset` | `guard audit accept-loss` fails with an error and Guard stays in recovery mode. |

The anchor only moves forward, with one exception: `guard audit accept-loss` (below). Every update
reads the ConfigMap first and replaces the whole object as read (labels and annotations kept) with its
`resourceVersion`; it never names a lower sequence number than the anchor holds, and a write of the
head the anchor already holds is a success. On a conflict (409) Guard reads again and retries, at most
three times. A repeated write names the newest record of
an anchored type at that moment. The repeat for a `stop_set` runs outside the action lock. A write with
no definite answer (a timeout, a 5xx, a broken connection) counts as failed, and Guard reads the anchor
back before it answers the operator or appends `unconfirmed`: if the anchor holds the record, the write
succeeded. Where that read fails as well the write may still have landed, so after a failed `guard
approve`, `guard resume` or `guard unfreeze` the operator checks `guard status` (Limits, below).

A record whose anchor write failed stays in the log, and the next successful anchor write moves the
anchor past it. So that a grant voided this way cannot count later, Guard appends an `unconfirmed`
record that names its sequence number before writing anything else (for an execution, the
`execution_result` already says so), and replay never lets a record named that way grant anything.
Restrictions need no such marker: a denial, a `stop_set` and a `freeze_set` are honoured whether or not
their anchor write succeeded.

*Start-up check and recovery mode.* At start-up Guard verifies the chain and reads the anchor before it
replays anything. **Recovery mode** is only for the integrity of the log and its anchor, and five
findings put Guard in it: the chain does not verify; the anchor cannot be read; the anchor names a
record the log does not contain, which means the tail was cut off or an older copy was restored ("state
rollback detected"); a `state_reset` record is unconfirmed (below); or the newest record's timestamp is
ahead of the wall clock by more than `evidence.clock_skew` (default 30s). Without that last check a
forged or mistaken future timestamp would pull the kernel's clock forward (section 4) and with it refill
buckets and end cooldowns. A sixth finding, `replay_failed`, comes after these checks: the log verifies
and matches the anchor, but the kernel refuses one of its records (a record Guard would never write,
appended by someone who can write the volume). Guard does not guess what such a log means. In
recovery mode nothing is replayed, so `guard status` and the `guard_stop` metric report STOP as set
and claim no freeze and no pending approval; the same holds while start-up runs. In recovery mode `/healthz` answers 200, `/readyz` answers 503, `/metrics` is
served, every `/v1/*` and `/mcp` request gets 503 `not_ready`, no action is evaluated or executed, the
admin listener serves only `guard status`, `guard audit verify` and `guard audit accept-loss`, and Guard
appends nothing to the log except through `guard audit accept-loss`. The mode exists because the image
has no shell: a Guard that exited could not be given the recovery command. A configuration error is not
recovery mode: an invalid policy file, an invalid server configuration or a `--strict-rbac` failure
(section 8) makes Guard exit non-zero at start, visibly. A fresh install is not a rollback: when Guard
creates the log it writes the `genesis` record's `{seq, hash}` to the anchor before it serves and before it appends any other
record (`startup` and `policy_loaded` included), and if that write fails it reports not ready (`guard
status` names the reason) and runs start-up again every tick interval (one second; the ticker itself
starts only once start-up has finished), one retry at a time, until the write succeeds. Start-up holds
the writer lock from the moment it opens the log until its own records are written, and Guard is not
ready while start-up runs or after it failed. An empty anchor is therefore
accepted only with an empty log (one that holds nothing but `genesis` counts as empty: the write is
tried again); beside any other log it is the rollback finding. A record of an anchored type after the
genesis anchor is unconfirmed like any other (section 11).

Recovery is an operator's decision: restore the log (or, for the clock finding, correct the clock) and
start Guard again, or run `guard audit accept-loss` (operator token, admin listener). The command keeps
the longest prefix of the log that verifies and moves anything after it aside (kept, never deleted),
appends a `state_reset` record that names what was lost (the anchor it could not find, or the first bad
sequence number), and writes that record's `{seq, hash}` to the anchor; if the anchor cannot be written
the command fails and Guard stays in recovery mode. This write is the one that may move the anchor
back: after a rollback the `state_reset` sits below the sequence number the anchor names. It is a
compare-and-swap: it succeeds only while the anchor still holds what the command read when it began.
Guard then starts again from the log, as at start-up. The exit depends on the finding:

- *Clock.* The first bad record is the first one dated more than `evidence.clock_skew` ahead of the
  wall clock. accept-loss moves it and everything after it aside (timestamps never decrease, so every
  later record is ahead too); where the anchored record is among them the `state_reset` names the
  anchor as well. A `state_reset` is therefore never stamped later than the wall clock plus the skew.
  The other exit is to correct the clock and start Guard again.
- *Anchor unreadable.* Restore access and start Guard again. accept-loss is refused meanwhile: it
  could neither compare the anchor nor write it.
- *Unconfirmed `state_reset`.* Run accept-loss again; the new record names the earlier one.
- *Replay failed.* accept-loss also cuts the kept prefix at the first record the kernel refuses; the
  `state_reset` names it as the first bad sequence number.

The `state_reset` record carries the sequence number the anchor named when recovery began. Records of
an anchored type in the kept prefix after that number are unconfirmed and are treated as in section 11:
the command appends an `unconfirmed` record for each such grant before the `state_reset`, so moving the anchor past them confirms none. When the anchor named no record
of the kept prefix, every ad-hoc freeze the kept prefix ever set stays set until its own end: the
command appends an `unconfirmed` record (`why: anchor_missing_at_reset`) for each `freeze_cleared` of
the kept prefix. Whatever the lost tail held is forgotten, debits
and cooldowns included: that is the trust placed in an operator token. Replaying the record (kernel
input `StateReset`) voids every approval not yet consumed, pending ones and approved ones that have not
started, and sets STOP, so Guard stays in STOP until an operator runs `guard resume`. An action closed
this way shows `blocked` with `interrupted` and `detail.reason: state_reset`, and its approval shows
`approval.state: voided`. Accepting a loss therefore needs an operator token and Guard's own permission
to update `guard-anchor`; write access to the volume alone is not enough.

*Unconfirmed records.* When the checks pass, Guard replays the log. A record of an anchored type that
sits after the anchored sequence number is unconfirmed: either Guard died between the fsync and the
anchor write, which leaves at most one such record, or someone appended it while Guard was down. Replay
treats each in the safe direction: a grant is void, a restriction is honoured (the table in section 11
has every case). Guard then appends an `unconfirmed` record for each grant it voided, for the reason
given above. This closes the append gap. Someone who can only write the volume can add an
`approval_decided: approved`, a `stop_cleared` or a `freeze_cleared` to the log, and none of them grants
anything; granting also needs `update` on the ConfigMap, which means Guard's ServiceAccount token or
cluster administration. A replayed `outcome` record causes no effect either (section 11).

*Configuration.* The server setting `audit.anchor` (section 14) selects this anchor: `configmap` is the
default in the cluster; `none` is allowed, and is the default, in the local (workstation) shape. It is
a server setting, not a policy key. With `none` a record takes effect once it is fsynced, and there is
no check against an anchor and no unconfirmed state: neither a rolled-back log nor an appended grant is
caught. A chain that does not verify, or a newest record dated ahead of the clock, still means recovery
mode, and accept-loss then writes no anchor. Switching an existing install from `none` to `configmap`
has no separate path: an empty anchor beside a log longer than its genesis is the rollback finding, so
the first start with `configmap` is recovery mode (`anchor_missing`) and the operator runs `guard audit
accept-loss`, which anchors a `state_reset`, voids every approval not yet consumed and sets STOP; `guard
resume` follows. Guard cannot tell this switch from a rollback beside a cleared anchor, so it does not
try.

*Limits.* Whoever holds Guard's ServiceAccount token, or may otherwise update the ConfigMap, can move
the anchor, and with write access to the volume as well can forge a grant. A rollback to a point after
the last anchored record is not detected. It cannot lose an approval, the consumption of one, the debit
for a mutation that was sent, a resume or an unfreeze, because each is anchored before it takes effect.
It can lose what was written after the last anchored record: results, outcomes, decisions, and a denial,
a `stop_set` or a `freeze_set` whose anchor write had not yet succeeded. An `unconfirmed` marker
written after the last anchored record can be lost the same way, so a grant whose anchor write timed
out at Guard and still reached the API server counts after such a loss; so can the commit-time
`decision` that closed an approved action, which may then be committed once more inside its TTL. An
anchor restored to an older value (an etcd restore) makes later confirmed records look unconfirmed.
Freezes in the policy file are read from the file at every start and are not affected. SECURITY.md
section 8 states the residuals in full.

*Published anchors.* Guard also publishes the head (sequence number and hash) regularly to places the
log's writer does not control: its standard output (collected by the cluster's logging), the notifier
(event `anchor_published`), and a Kubernetes Event in Guard's own namespace, and notes each publication
in an `anchor` record. `guard audit verify --anchor <seq>:<hash>` checks the log against a published
head. These remain for after-the-fact verification by someone else; they detect a rollback only when
someone checks.

*Later, not in v0.1:* a keyed (HMAC) chain, signed checkpoints (Ed25519 over the head) and a
transparency-log style witness. They are named here and not designed.

**Semantics on top of syntax.** `guard audit conform` goes further than `verify`: offline, on a state
directory or one log file, it replays the records against 21 rules written apart from the kernel, 13 of
which carry the names of the formal model's invariants (section 12.1). It reads records and does not
read the model.

## 8. Executor

The executor turns a committed action into one Kubernetes mutation. Every mutation is constructed by
Guard from typed fields; nothing an agent wrote is ever placed into a command line, a patch path or a
query string other than the validated namespace and name.

| action | API request | pinned so it cannot hit the wrong object |
|---|---|---|
| restart | JSON Patch on the workload (Deployment, StatefulSet or DaemonSet): pod-template annotation `kubectl.kubernetes.io/restartedAt` = now, and nothing else | `test` on UID and generation |
| scale | JSON Patch on the `scale` subresource (Deployment or StatefulSet) | `test` on `/metadata/uid` and `/spec/replicas` (the replica count Guard read); the subresource accepts `test` (confirmed on kind) |
| rollback | JSON Patch replacing the Deployment's `/spec/template` with the pod template of the destination ReplicaSet (without the `pod-template-hash` label) | `test` on UID and generation; the current revision and the destination template hash are re-checked at commit, before the patch is built |
| delete_pod | create an Eviction for the pod (or delete it, when `evict: false`) | `preconditions.uid` |
| cordon / uncordon (experimental, off by default) | merge patch of `spec.unschedulable`, adding or removing Guard's cordon annotation (`guard.odys.dev/cordoned-by`, value the action id) | `metadata.uid` and `metadata.resourceVersion` from the commit read, in the patch body (the fallback below: an absent `spec.unschedulable` cannot be tested) |
| terminate_db_connections (experimental, off by default) | over the PostgreSQL protocol, never through `pods/exec`: one statement that selects the backends and calls `pg_terminate_backend` on each | the pod UID and IP read at commit, read again just before connecting; the `databases` entry is copied into the recorded mutation, so a policy change cannot redirect a started execution |

**Pins.** The pin is enforced by the API server, not only checked beforehand. Every workload write is a
JSON Patch whose first operations are `test` on `/metadata/uid` and, for restart and rollback,
`/metadata/generation` (for scale, `/spec/replicas`), with the values Guard read at commit, after it
re-checked the approval's pins (section 6). The design relies on generation changing only when the spec
changes (the API convention; not shown on kind as such), so that the status updates controllers write during an incident do not cause conflicts.
Pinning `resourceVersion` across a wait would; kube-handrail records the same lesson. A pod eviction and
a pod deletion carry `preconditions.uid`. Only node writes (cordon, uncordon) cannot use a JSON Patch
`test`; their pin is the `resourceVersion` from the commit read. The fallback is a merge patch on the same resource or
subresource that carries `metadata.resourceVersion` (and `metadata.uid`) from Guard's GET of it at
commit; a stale value is answered 409. Another UID in the body is answered 422 Invalid
(`FieldValueInvalid`, since `metadata.uid` cannot change; observed on kind), so on a 422 Guard reads the
node again and counts the answer as `conflict` when the node is gone or has another UID, and as
`rejected` otherwise. The verbs stay `get` and `patch`. A field that is absent
(`spec.unschedulable` on a node never cordoned) cannot be tested and falls to this pin.

A pin can fail in two places, and the two are kept apart. Guard's own re-check comes before
`execution_started`: the action is closed `blocked` with `target_changed` and nothing was sent (section
5, step 6). The API server's check comes after it: the action ends `failed` with `execution_error`
(`detail.reason: conflict`) without having changed anything, and the debit stands.

**Results.** What the API server answers after `execution_started` has been written decides how the
action ends. Every row is `failed`:

| answer | reason code | the mutation |
|---|---|---|
| a 4xx other than 403 | `execution_error`, with `detail.reason` one of: `conflict` (422 from a failed JSON Patch `test`, or from another UID in a node merge patch as a re-read shows; 409 from a UID precondition, or from a stale `resourceVersion` after the bounded attempts below); `pdb_refused` (429 on an eviction whose status cause is a DisruptionBudget); `rate_limited` (any other 429); `rejected` (anything else; `detail` carries the HTTP status, the Status `reason` and `causes[].reason`, never the returned object or a message string) | was definitely not applied |
| none, because the anchor write failed | `execution_error` with `detail.reason: anchor_unavailable` (section 7) | was not attempted |
| none, because no connection could be opened at all | `execution_error` with `detail.reason: unreachable` | was definitely not applied: nothing was sent |
| 403 | `execution_forbidden` | was definitely not applied |
| no answer within the executor timeout | `execution_timeout` | may have landed |
| a 5xx, or a connection that broke after the request was sent | `execution_indeterminate` | may have landed |

A failed `test` answers 422 `Invalid` with no causes, exactly like a patch that does not apply
(confirmed on kind), so the body cannot tell them apart. A 422 with no causes on a tested JSON Patch is
`conflict` when a re-read shows that the pins no longer hold; any other 422 (a validation failure, a
patch that does not apply) is `rejected`.

A 403 is also what a write refused by the `guard-stop` admission policy looks like, when the STOP
ConfigMap exists and Guard's own latch has not seen it yet (section 12.5). An eviction answered 403
surfaces as `execution_forbidden` too; the precondition normally refuses first. For the last two rows
the outcome watcher establishes what happened, and nothing is retried. Because the watcher runs for
those too, the `outcome` field is present for `executed` actions and for `failed` actions with
`execution_timeout` or `execution_indeterminate`. `terminate_db_connections` uses the same codes
(API.md section 8): a PostgreSQL error answer is `execution_error` with `rejected`, no answer is
`execution_timeout`, and a connection lost after a statement was sent is `execution_indeterminate`.
A failure before any statement is sent (credentials, connection, TLS, a refused password method) is
`execution_error` with `unreachable`, and a pod whose UID or IP changed is `conflict`; `detail.status_reason`
names the cause.

**Attempts.** One action, one mutation. The executor repeats a request in one case only: a write pinned
by `resourceVersion` that the API server answers with 409. That is a definite non-application, so Guard
reads the object again, re-checks what the write pins, and may send the request again, at most three
attempts in total, inside the lock. The 15 second executor timeout covers all attempts of one action. If
the re-check fails or the third attempt conflicts, the result is `conflict`. For a node the re-check is
that the node still has the UID read at commit, is still not in the state the patch sets, and is still
cordoned by Guard's action read at commit, or by none (Guard's annotation counts only while Guard's
field manager alone owns `spec.unschedulable`); the `execution_result` records the number of attempts.
The cluster-wide node counts (`nodes.max_cordoned`, `nodes.min_schedulable`) and STOP are not judged
again on a retry: they were judged at commit, under the lock that every Guard action commits under; a
409 says only that this node changed, and a change to another node causes none, so re-reading the
counts on a retry would not close the gap between commit and write. STOP set in that gap is the
`guard-stop` admission policy's to refuse (section 12.5). The Kubernetes client
library's own automatic retry is switched off for Guard's writes (section 13).

**Identification.** Every Kubernetes write Guard sends carries `fieldManager=odys-guard` where the
request takes one (the exception is the Flux case below), and every request carries a User-Agent of the
form `odys-guard/<version> (<action id>)`, so the API server audit log and Guard's audit log can be
joined. Requests made outside any action (start-up checks, the anchor write for a STOP or freeze change)
carry the User-Agent without an id.

Per action:

- **restart.** A Deployment with `spec.paused: true` is refused before commit (`target_paused`, section
  9), as `kubectl` refuses it. The patch is built from the commit read: where the pod template has no
  `annotations` map, it adds the map with that one key. A rolling restart is paced by the workload's
  own rollout strategy and has no PodDisruptionBudget check (section 9). On a GitOps-owned target the
  policy decides
  (`actions.restart.gitops_owned`, default `allow`). Argo CD tolerates the restart annotation, by
  inference: it ships its own restart action, which sets the same annotation. That is untested under
  server-side diff. Flux removes the annotation at its next reconcile, which causes a second rollout,
  when the write's field manager is one Flux takes over (`kubectl` among them), and Flux documents the
  field manager `flux-client-side-apply` as preserved. So on a target detected as Flux-owned Guard sends
  the restart patch with field manager `flux-client-side-apply`, and everywhere else with `odys-guard`.
  The limit: this is not tested against a live Flux in v0.1, and an operator who set Flux's
  `--override-manager` can still see a second rolling restart. POLICY.md section 14 has the detection
  signals and the setting for clusters where that is unacceptable (`actions.restart.gitops_owned: deny`).
- **rollback.** Guard lists the ReplicaSets owned by the Deployment (by ownerReference UID) and reads
  `deployment.kubernetes.io/revision` on each. The destination is the requested revision or, by default,
  the highest revision below the current one. Guard copies that ReplicaSet's pod template without the
  `pod-template-hash` label and replaces `/spec/template` with it; the replica count and the strategy
  are not touched. `revisionHistoryLimit: 0`, or no older ReplicaSet, gives `no_previous_revision`; a
  paused Deployment gives `target_paused`.
- **scale.** Through the `scale` subresource. The HorizontalPodAutoscaler controller overrides a manual
  change at its next sync that computes a different value (a scale down by the autoscaler is damped by
  its stabilisation window), which is why `actions.scale.when_hpa` defaults to `block`. A request that
  lowers the replica count needs a human by default (`actions.scale.decrease`, default
  `require_approval`; POLICY.md section 17), because no cluster signal says a healthy workload needs
  fewer replicas and a wrong decrease removes capacity. A scale up stays in the action's tier and is
  bounded, not health-gated (section 9). The scale-back that compensates a worsened scale up is not a
  new request and is not subject to this key (section 10).
- **delete_pod.** The owning workload is the top-level controller reached by following controller
  ownerReferences: a Deployment (through its ReplicaSet), a StatefulSet, a DaemonSet or a bare
  ReplicaSet. It is the pod's target key (section 4), on purpose: an open restart or scale of the
  workload makes a `delete_pod` of its pods `target_busy`, and the workload's cooldown applies. A pod
  owned by a Job, by anything else or by nothing counts as unmanaged
  (`actions.delete_pod.unmanaged_pods`, default `deny`); where that setting lets one through, the pod
  is its own target key. The Eviction API by default; section 9 has the PodDisruptionBudget
  preconditions that refuse first. If the budget changes between Guard's read and its request, the API
  server answers 429 with a DisruptionBudget cause and the result is `pdb_refused`. With `evict: false`
  Guard deletes the pod directly, which needs `delete` on `pods`; the chart grants that verb only with
  this setting.
- **terminate_db_connections.** Guard connects with TLS unless the database entry sets `tls: disable`
  (`require` is the default; `disable` must be written explicitly and logs a warning at load).
  `require` verifies the server certificate chain against the CA file mounted beside the credentials
  (`ca.crt` in the same directory) and the name in `databases[].server_name`; an entry with `require`
  and no CA file or no `server_name` is refused at load. The pod pin (UID and IP) does not authenticate
  the server; the certificate check does. Guard authenticates with SCRAM-SHA-256 and refuses a
  clear-text or MD5 password request, with or without TLS. `database` and `user` must match an
  identifier pattern (API.md section 6) and reach PostgreSQL only as bound parameters of the selection
  query, never as query text. When more backends match than `max_connections`, Guard terminates at
  most that many, longest-running first. Its database role is a member of `pg_signal_backend`, which
  lets it terminate, and of `pg_read_all_stats`, without which the `state` and timing columns of other
  roles' sessions in `pg_stat_activity` are null and the `state` and `min_duration_seconds` filters
  could not work. Guard selects only pid, user, database, state and timestamps, and never reads or
  stores the `query` column. SECURITY.md section 4
  states what those two roles can reach beyond this. Each measurement and execution opens a connection,
  so on PostgreSQL 16+ the role should also hold `pg_use_reserved_connections` with
  `reserved_connections` set: a role without a reserved slot is refused (53300) on a full instance, and
  Guard reports `too_many_connections` instead of acting. The termination is prepared before it is
  executed, so a database error before it starts is `rejected` and one while it runs is
  `execution_indeterminate`.
  Guard performs the `SSLRequest` and the TLS handshake itself (rustls, certificates checked against
  `ca.crt` and `server_name`) and hands the PostgreSQL client a stream that reads every authentication
  request first: anything but SCRAM, including a login that asks for no password, ends the connection
  before the client can answer. After login Guard checks that its role is not a superuser. Every
  statement runs under a 10 s `statement_timeout`; the measurement has a 3 s budget inside the 5 s
  snapshot. The selection is one fixed SQL text with six bound parameters (protected users, database,
  user, states, minimum seconds, limit); it excludes non-client backends, Guard's own pid and role,
  superusers and protected users, orders by `state_change` then pid, and terminates in the same
  statement. PostgreSQL 12 or later.

Other rules:

- The lock is held for a bounded time: the snapshot has a timeout of 5 seconds, the anchor write 5
  seconds, and the executor 15 seconds for all its attempts. So `guard stop`, which waits for the lock,
  obtains it within about half a minute in the worst case, and behind an action already in flight
  within the executor timeout. A STOP set then takes effect after that one request; the request already
  sent is not recalled.
- No refunds, whatever row of the result table applies (section 4, "Consumption is final").
  kube-handrail consumes before its patch in the same way (PRIOR-ART.md section 7).
- In dry-run mode the same request is sent with `dryRun=All`, outside the action lock and under the
  executor timeout, so it cannot delay `guard stop` or a commit. Admission runs for such requests too.
  `detail` carries only the HTTP status, the Status `reason` and `causes[].reason`, never the returned
  object or a message string. For `terminate_db_connections` there is no server-side dry run: Guard
  runs its selection query, reports in `detail` how many backends it would terminate, and terminates
  nothing.
- At start-up Guard checks its own permissions in three ways. It asks, cluster-wide, with
  SelfSubjectAccessReviews, about the things it must never be able to do: get or list Secrets, create
  pods, create or get `pods/exec`, `pods/attach` or `pods/portforward` (before Kubernetes 1.35 a
  WebSocket upgrade is authorised as `get`), update `pods/ephemeralcontainers`,
  create `serviceaccounts/token`, impersonate, write RBAC objects, write `admissionregistration.k8s.io`.
  And it runs a SelfSubjectRulesReview in its own namespace and in each allowed namespace, and compares
  the answer with what the chart should have granted (section 12.5). And it confirms every grant it
  needs with a SelfSubjectAccessReview. A rules review answered `incomplete` (a webhook authorizer) is
  still compared, extra listed rules still count, and the access reviews decide what is held; Guard
  warns that a webhook authorizer's extra grants cannot be enumerated (SECURITY.md section 4). Any
  difference is a loud warning,
  and with `--strict-rbac` Guard exits non-zero at start instead: a configuration error, not recovery
  mode (section 7). The stated limit: a RoleBinding
  that grants Guard something in a namespace that is not on the allow-list is not detected, because
  Guard cannot enumerate namespaces. The check is tested on kind in both directions
  (`crates/guard-kube/tests/kind.rs`: `least_privilege_service_account` finds the chart's RBAC clean,
  `admin_self_check_reports_broad_permissions` reports Secrets and wildcards), and the chart passes
  `--strict-rbac` by default (`server.strictRbac: true`).

## 9. Evidence gate and live preconditions

Two different things are checked, and they are kept apart on purpose.

**Evidence** is the agent's account. Guard checks that it is present, well-formed and fresh, and compares
the signals it can observe itself against the cluster (API.md section 7). Freshness is judged once,
against the time the request was received; presence and consistency are judged again at commit (section
5, step 6). Evidence can cause a refusal. It can never cause an approval of something the live state
does not support.

**Live preconditions** are facts Guard reads from the API server at evaluation and again at commit:

| action | refuses when | code |
|---|---|---|
| any | the namespace or target does not exist, or the namespace is terminating | `target_not_found` |
| any | the snapshot is incomplete (an API error on any read it needs) | `precondition_unknown` |
| restart, delete_pod | the target is healthy now | `target_healthy` |
| restart, rollback | the Deployment has `spec.paused: true` | `target_paused` |
| restart | the controller would replace no pod: StatefulSet or DaemonSet with `OnDelete`, StatefulSet partition at or above its replicas, OrderedReady StatefulSet with a pod not ready (`detail.reason` `on_delete`, `partitioned`, `ordered_ready_blocked`) | `target_paused` |
| restart, scale, delete_pod | a rollout is in progress or has just finished (for delete_pod, on the workload that owns the pod, a stalled rollout included: rollback is the action for that case; except for a pod that is not healthy of a StatefulSet or DaemonSet, which have no rollback, POLICY.md section 13) | `rollout_in_progress` |
| rollback | the rollout is progressing normally (the stated exception: a stalled or failed rollout may be rolled back) | `rollout_in_progress` |
| rollback | there is no earlier revision (never updated, or `revisionHistoryLimit: 0`), or the requested one does not exist or is current | `no_previous_revision` |
| scale | replicas already equal the request | `already_in_desired_state` |
| scale | an autoscaler targets the workload | `hpa_managed` |
| delete_pod | a PodDisruptionBudget that covers the pod allows no disruption now | `pdb_no_headroom` |
| scale (down) | the new replica count is below the absolute `minAvailable` of a matching PodDisruptionBudget | `pdb_no_headroom` |
| delete_pod, scale (down) | a PodDisruptionBudget Guard needs has a stale status (`status.observedGeneration` differs from `metadata.generation`) or reports a sync failure | `precondition_unknown` |
| delete_pod | more than one PodDisruptionBudget matches the pod | `precondition_unknown` (`detail.reason: multiple_pdbs`) |
| scale, rollback, restart | the object is GitOps-owned and `actions.<name>.gitops_owned` is `deny` (the default for scale and rollback; restart defaults to `allow`). The status is `denied`, not `blocked`, because waiting does not change who owns the object | `gitops_owned` |
| delete_pod | the pod is unmanaged (owned by a Job, by anything else that is not an owning workload of section 8, or by nothing) and `actions.delete_pod.unmanaged_pods` is `deny`, the default | `unmanaged_pod` |
| cordon (experimental, off by default) | already cordoned; control-plane node (label or taint); too many nodes cordoned by Guard; too few schedulable workers (Ready, not cordoned, not control plane, no `NoSchedule` or `NoExecute` taint) | `already_in_desired_state`, `control_plane_node`, `blast_radius_exceeded` (`blocked`: it depends on current state) |
| uncordon (experimental, off by default) | the node is not cordoned | `already_in_desired_state` (`blocked`) |
| uncordon (experimental, off by default) | Guard did not cordon the node (its annotation `guard.odys.dev/cordoned-by` is absent, or Guard's field manager is not the sole owner of `spec.unschedulable`) and `actions.uncordon.only_guard_cordoned` is on, the default | needs an approval (`approval_required`, `rule: actions.uncordon.only_guard_cordoned`) |
| terminate_db_connections (experimental, off by default) | connections measured by Guard are below the saturation threshold | `target_healthy` |

The snapshot of a `terminate_db_connections` target reads the registered pod (UID, IP) without resolving
its owner and without its budgets: the action ends sessions, not the pod, so a database run by an
operator's custom kind, or one whose owner cannot be read, is measured and acted on like any other.

The `rollout_in_progress` rows apply while `rollout.suppress` is on, the default (POLICY.md section 13),
and `control_plane_node` while `nodes.allow_control_plane` is `false`, the default.

Not every action is health-gated. A healthy target is refused for restart and delete_pod, and
`terminate_db_connections` needs the saturation threshold. A scale up and an uncordon of a
Guard-cordoned node are bounded, not health-gated: the limits of a scale up are `bounds`, the HPA rule,
GitOps ownership, budgets and cooldowns, and those of the uncordon are budgets and cooldowns. A scale
that lowers the replica count needs a human by default
(`actions.scale.decrease`; reported as `approval_required` with `rule: actions.scale.decrease`).
`blast_radius_exceeded` is always a `blocked` reason, with `retry_after_seconds` where the window gives
one; a parameter outside a declared bound is `denied` with `param_out_of_bounds` (POLICY.md section 11).

"Healthy now" for a workload means all of: the controller has observed the current generation; ready,
updated and available replicas equal desired (for a DaemonSet, desired is `desiredNumberScheduled`; for a
StatefulSet with a partition, updated needs only reach desired minus the partition, since the pods below
it stay on the old revision by design); the `Available` condition is true (a Deployment; StatefulSets and DaemonSets have none); no container of its pods
is waiting in `CrashLoopBackOff` or was OOM-killed recently; no container restarted inside the last ten
minutes. For a pod: ready, and no restart inside the last ten minutes.

PodDisruptionBudget headroom is read from the budget's own status (`disruptionsAllowed`, `currentHealthy`,
`desiredHealthy`) for every budget whose selector matches the target's pods. A scale down is refused when
a matching budget has an absolute `minAvailable` and the new replica count is below it (`desiredHealthy`
for such a budget); this is Guard's own check, since the API server applies no budget to a scale. A
budget written as `maxUnavailable` or as a percentage follows the replica count, so a scale does not
violate it and no check applies. An eviction is refused when `disruptionsAllowed` is zero, and the
Eviction API refuses it again on the server side. Three rules bound how far that status is trusted:

- Headroom counts only when the budget's `status.observedGeneration` equals its `metadata.generation`
  and the budget reports no sync failure. Otherwise the answer is `precondition_unknown`.
- More than one budget matching a pod makes the Eviction API answer 500, so Guard refuses a `delete_pod`
  first: `precondition_unknown` with `detail.reason: multiple_pdbs`.
- The precondition is a read, and the budget can change before the request; the API server's own
  refusal then ends the action `failed` (`pdb_refused`, section 8).

`restart` has no PodDisruptionBudget precondition. Budgets govern evictions; a rolling restart is paced
by the workload's rollout strategy and is not limited by them, so `pdb_no_headroom` is never a reason
for a restart. With `evict: false` the API server applies no budget to the direct delete, and only
Guard's own headroom precondition stands.

GitOps ownership is read from markers on the object: Argo CD's tracking annotation, Flux's labels, the
two tools' field managers, and whatever `gitops.extra_markers` adds. POLICY.md section 14 has the list
and the limits. The label `app.kubernetes.io/instance` alone is not a signal, because Helm charts set it
on every release.

## 10. Outcome verification and compensation

**Before.** The snapshot taken at commit is the baseline and is stored in `execution_started`.

**During.** The watcher samples the target every ten seconds until the window ends. It holds no lock and
makes no changes. The window and the compensation setting are the action's own `outcome.window` and
`outcome.compensate`, which inherit the top-level `outcome` values unless the action sets them (POLICY.md
section 17).

A read that fails gives no sample, and the watcher goes on: one failed read is not a target that
disappeared. When less than half an interval (five seconds) is left before the end of the window, the
watcher takes no further sample and waits for the end. The last two samples are therefore never closer
together than half an interval, and a blip of a moment is not seen twice.

**Verdict.** Each sample is reduced to a badness tuple, compared in order:

1. the workload's `Available` condition is false;
2. the number of containers crash-looping or OOM-killed;
3. the deficit, desired replicas minus ready replicas, against the desired count after the action;
4. the rollout is stalled (`ProgressDeadlineExceeded`; for a StatefulSet or DaemonSet, an update pending
   while a pod the controller waits for crash-loops, POLICY.md section 13).

| verdict | rule |
|---|---|
| `improved` | The badness is lower than the baseline on the last two samples, and, for a workload or a pod, the target settled and stayed settled (below). |
| `worsened` | The badness is higher than the baseline on the last two samples, and neither of them is a sample of Guard's own scale-up still starting (below). |
| `no_change` | Neither of the two above, and no reason for `unknown`: equal, or the last two samples do not agree. |
| `unknown` | One of the reasons in the next table applies. The `outcome` record names it in `why`. |

Two consecutive samples are required so a pod that happened to be restarting at the last tick does not
flip the verdict. `unknown` never triggers a compensation.

The reasons for `unknown`. The first eight come from the baseline and the samples and are checked in
this order (the first sample that is gone or inconsistent decides between `target_disappeared` and
`sample_inconsistent`). The check for `worsened` stands between `rollout_progressing` and `relapsed`:

| `why` | when |
|---|---|
| `baseline_incomplete` | The baseline lacks a field a verdict needs. |
| `too_few_samples` | Fewer than two samples were read. |
| `target_disappeared` | The target was gone on a sample. |
| `sample_inconsistent` | A sample lacks a field a verdict needs, or describes another kind of object than the baseline. |
| `replicas_changed` | A workload sample shows a desired replica count other than the expected one (below). |
| `rollout_progressing` | A rollout was still progressing normally on the last sample. |
| `relapsed` | The target settled and then was not settled any more (below). |
| `not_settled` | The target got better without settling for two samples, or pods of Guard's own scale-up were still starting on the last sample (below). |

Four more do not come from the samples. The watcher sets the first two in place of the verdict the
samples give, recovery the third and the kernel's tick the fourth:

| `why` | when |
|---|---|
| `unobserved` | The last sample was read more than two intervals (twenty seconds) before the window ended: the reads failed from then on. This replaces whatever the samples say, `worsened` included. |
| `window_interrupted` | Guard restarted inside the window and the samples of the resumed watch say `improved`. The resumed watch starts with no samples, so it cannot know whether the pods were ready and then restarted before the restart of Guard. `worsened`, `no_change` and the other reasons for `unknown` stand as judged. |
| `restarted_after_window` | Guard restarted and the window had passed (section 11). |
| `window_passed_without_verdict` | The window ended more than 60 seconds ago and no watcher recorded a verdict (section 4.1). |

**The replica count.** For a workload, the replica count expected in every sample is the one Guard set
when the action is a scale, and the baseline's otherwise. A sample with another count means that
someone else (an autoscaler, a person) changed it during the window. What the samples then show cannot
be attributed to the action, so the verdict is `unknown` (`replicas_changed`) and nothing is compensated.
In particular a target that someone scaled to zero is not `improved`, and a rollback that worked is not
rolled forward because an autoscaler added replicas that were still starting when the window ended.

**Guard's own scale-up.** A scale-up turns the Deployment's `Available` condition false until the new
pods are available, while the controller keeps reporting the last rollout as complete. That alone is
not worse than before. When Guard raised the replica count, a sample is *starting* when it has at
least as many ready pods as the baseline, no more containers crash-looping or OOM-killed than the
baseline, and no stalled rollout. A starting sample is not counted as worse than the baseline. If the
last sample is starting and not steady, the verdict is `unknown` (`not_settled`): Guard does not remove
capacity that was still coming up. A scale-up whose new pods crash-loop or are OOM-killed, whose rollout
stalls, or after which fewer pods are ready than before, is `worsened` as for any other action.

**Settled, for a workload or a pod.** A sample is *steady* when its badness is zero (every desired
replica ready, nothing crash-looping or OOM-killed, the `Available` condition true), no rollout is in
progress, and it carries a restart count. `improved` needs the first steady sample to be followed by
at least one more, with every later sample steady, the restart count (`restartCount` summed over the
target's pods that are not terminating, `restarts` in the snapshot) unchanged since the first steady
sample, and the same set of pods as in the first steady sample. The set is `pod_set` in the snapshot,
a number computed from the UIDs of the target's pods that are not terminating; it is compared where
both samples carry it. It catches what the restart sum cannot: a pod replaced by a new one whose count
starts at zero. So `improved` means the same pods stayed Ready with no new restart from the moment the
rollout completed until the window ended. A rollout that completes and then crash-loops is `worsened`
when the last two samples are worse than the baseline, and `unknown` (`relapsed`) otherwise, never
`improved`. A target that is better than before but never fully ready is `unknown` (`not_settled`).
Restarts and replacements are seen at the sampling interval: a container that restarts and is Ready
again between two samples is caught by the count, not by the readiness. A sample from a Guard older
than these rules has no restart count and cannot be `improved`; one without a pod set is compared by
its restart count alone.

For `cordon` and `uncordon` (experimental, off by default) the tuple is built from the node's
conditions; for `terminate_db_connections` (experimental, off by default) it is one value, whether the connection count is at or above the saturation
threshold of the entry recorded in the started mutation (`db_threshold`); the count itself does not
enter it. Guard acts only on a saturated database, so its verdict is `improved` when the last two
samples are below the threshold and `no_change` otherwise: a purge that leaves the database saturated
has not helped, and a calm database whose pool reconnects a few sessions has not got worse. Its
samples are taken on the database recorded in the started mutation (a pod that is gone or replaced
samples as gone), and
`terminate_db_connections` has no compensation. Recovery records an interrupted one as not observable:
a terminated session leaves nothing Guard can read.

**On `worsened`.** Guard appends the `outcome` record, raises an alert through the notifier (event
`outcome_worsened`) and a Kubernetes Event, and, when `compensate: auto` and the action has an inverse,
submits the compensation to the kernel:

- it is a new action with `compensates: <original id>`, requester `guard:compensation`, and its own
  anchored `execution_started`;
- it is not evaluated as a new request, because it was authorised with the original. Checked at its
  commit: STOP; the mode is still `enforce` (otherwise nothing is sent and an alert is raised); the
  namespace is still on the allow-list and the compensating action is not `tier: deny` under the
  current policy; a complete snapshot (`precondition_unknown` otherwise); the pins on what Guard left
  behind (replicas still equal to what Guard set; the current revision still the one the rollback
  created; the node still cordoned by Guard: Guard's cordon annotation with the original action's id
  while Guard's field manager alone owns `spec.unschedulable`; `target_changed` otherwise); the anchor;
- not checked: the requester listing, evidence, tier and approval, `actions.scale.decrease`, cooldowns,
  budgets, freezes, the one-open-action rule against its own original, rollout suppression, HPA, GitOps
  ownership, PodDisruptionBudget headroom, blast radius. Its start debits no bucket, begins no cooldown
  and is not counted in the blast-radius window;
- a compensation refused by any check is `blocked`, and the alert (`compensation_blocked`) and a
  Kubernetes Event `CompensationBlocked` in Guard's namespace say a human must look;
- it is itself verified, and its verdict is recorded and never compensated. One original, at most one
  compensation, no chains.

A replayed `outcome` record never causes an effect. After a restart Guard compensates only on a verdict
it computes again from live state, from two samples ten seconds apart, against the before-snapshot
recorded in `execution_started` (section 11), so a forged `outcome: worsened` at the tail of the log
starts nothing. The verdict is computed by the same rule: a replica count that is not the one Guard
left, or pods of Guard's scale-up that are only still starting, give `unknown` and no compensation.

## 11. Crash recovery

Guard can be killed at any instruction. On start it verifies the chain, reads the in-cluster anchor,
replays the log into the kernel (`Recover`, with the anchored sequence number), and then closes what was
open. Section 7 defines recovery mode, anchored record types and unconfirmed records; this table says
what start-up does with each thing it can find. The first row ends start-up before any replay.
Configuration errors are not in the table: they make Guard exit non-zero at start (section 7). With
`audit.anchor: none` there is no anchor, and every record counts as confirmed. Rows 4 to 10 apply only
to an action that replay leaves open; an action that a `decision`, `execution_result` or
`approval_expired` record already closed stays closed.

| found at start-up | meaning | recovery |
|---|---|---|
| the chain does not verify, the anchor cannot be read, the anchor names a record the log does not contain, the newest record's timestamp is ahead of the wall clock by more than `evidence.clock_skew`, or the kernel refuses a record of a log that passes these checks (`replay_failed`) | Damage, lost access to the anchor, a state rollback (the tail was cut off or an older copy restored), or a forged or mistaken future timestamp. Replay could give an older state (approvals unconsumed, budget unspent, STOP clear) or pull the kernel's clock forward (buckets refilled, cooldowns ended). | Recovery mode. Nothing is replayed, closed, executed or appended until an operator takes the exit section 7 gives for the finding: restore the log, restore access to the anchor, correct the clock, or run `guard audit accept-loss`. |
| the anchored record is a `state_reset` | An operator accepted a loss with `guard audit accept-loss`. | Replay voids every approval not yet consumed (`approval.state: voided`; a `decision` record closes the action as `blocked` with `interrupted`, `detail.reason: state_reset`) and sets STOP. Guard starts in STOP; no row below starts a commit until `guard resume`, and the voided approvals cannot start then either. |
| a record of an anchored type after the anchored sequence number | Unconfirmed: Guard died between the fsync and the anchor write (at most one record), or the record was appended while Guard was down. | The safe direction, by type; each voided grant is noted in an `unconfirmed` record. `execution_started`: the mutation was never sent; a `decision` record closes the action as `blocked` with `interrupted` (`detail.reason: not_anchored`), and the debit and the cooldown both stand. One that already has its `execution_result` (`anchor_unavailable`) keeps that result. `approval_decided` approved: ignored; the request is pending again until its TTL. `approval_decided` denied: honoured. `stop_set`: honoured. `stop_cleared`: ignored; STOP stays set. `freeze_set`: honoured. `freeze_cleared`: ignored; the freeze stays. `state_reset`: recovery mode. |
| `request_received` without `decision`, or an auto-tier action with its `decision` and no `execution_started` | Died while evaluating, or between the decision and the commit. Nothing changed. | Append a `decision` of `blocked` with `interrupted` (`detail.reason: restart`). An auto-tier action is never committed at recovery. The agent may resubmit. |
| `approval_requested`, undecided | Still pending. | Stays pending; expires on schedule. |
| `approval_decided` approved and confirmed, no `execution_started` | Died between approval and commit. Nothing changed. | Commit is attempted once per start, if the approval has not expired; it passes or blocks like any commit. If the TTL has passed, an `approval_expired` record closes it. See the note below the table. |
| `execution_started`, confirmed, without `execution_result` | Died around the API call. The change may or may not have landed. | Append `execution_result` with `execution_indeterminate`, after reading the target to record what can be observed: the fact the action would have changed (for a restart, whether `restartedAt` holds the value recorded in `execution_started`; for a cordon, Guard's cordon annotation). **Never retried.** Budgets and cooldown stand and the approval stays spent. An alert is raised (`execution_indeterminate`). |
| `execution_result` (ok, `execution_timeout` or `execution_indeterminate`) without `outcome`, window still open | Died while watching. | Resume watching. The resumed watch did not see the start of the window, so its verdict is never `improved` (`unknown`, `window_interrupted`, section 10). |
| the same, window passed | | `outcome` with verdict `unknown`. |
| a `worsened` outcome without its compensation, where the action has an inverse and `compensate` is `auto` | Died before compensating, or the record was appended while Guard was down. | The replayed `outcome` record starts nothing. If the window for a compensation (one more outcome window) has not passed, Guard computes the verdict again from live state, from two samples ten seconds apart, against the before-snapshot in `execution_started`, and submits the compensation only if that verdict is `worsened`; it is an action with its own anchored `execution_started`. Otherwise alert only. |

Why the row for an approved action with no `execution_started` is safe. That row is the one place where
recovery starts an execution, so it must be reachable neither by removing an `execution_started` record
that was written nor by adding an approval that nobody gave. With the in-cluster anchor it is not. A
mutation is sent only after its `execution_started` record has been anchored, and a log that lacks the
anchored record means recovery mode; so if the record is missing from a log that passes the check, no
mutation was sent, and committing now cannot be a second execution. An approval appended to the log
while Guard was down sits after the anchored sequence number, is unconfirmed, and is ignored. With
`audit.anchor: none` (the local shape) neither argument holds: there the row rests on the log being
intact and unforged, which is one more reason the local shape is for development only.

No path leads from `execution_started` back to a state in which the same action can start again. That
absence is the invariant `NoDuplicateExecutionAfterCrash`.

## 12. The five differentiators: implementation and tests

"Differentiator" here means something Guard's design adds to what we found in the tools we read, stated
narrowly. PRIOR-ART.md has the comparison, and its section 6 words each item. kube-handrail, the closest
prior art, already has typed plan and apply actions, guard-held credentials, approvals bound to an
argument hash, single use, expiry, an approver who is not the requester, budgets, a cooldown, a flapping
rule, freezes, kill switches, a check after the change with a bounded automatic revert, and an admission
policy that bounds its own writer. Guard's design claims none of those mechanisms as new. A hash-chained
audit log is common as well and is not one of the five. Each item below says what Guard does and which
test fails if it stops being true. For 12.1 the checks are the TLC runs of `formal/check.sh`, made on
every push by the CI job `tlc`, and the conformance tests; 12.1 also says which parts of its plan are not built.
Where others are ahead of the v0.1 design
(approver groups, a flapping rule, signed receipts and transparency logs, an impact preview),
PRIOR-ART.md section 6 says so; section 16 lists what v0.1 leaves for later, a flapping rule among it.
Outside the five, the packaging is cloud-neutral: one static binary and no cloud services, where
kube-handrail runs on AWS services for Amazon EKS.

### 12.1 A model-checked kernel with conformance checking

*Status: built in part.* In the tree: `formal/` (the TLA+ specification `GuardKernel.tla`, eight TLC
configurations, the 42 mutants of `mutants.json`, and `check.sh`, which runs TLC and checks
traceability), the crate `guard-conform`, the command `guard audit conform`, and the CI job `tlc`, which runs
`check.sh` on every push. Not built: the link from guard names to conformance rule ids, the rollout,
namespace and liveness parts of the model, conformance in property tests and against sabotaged
kernels, and graph-walk conformance. Each paragraph below says what exists and what does not.
`formal/README.md` has the bounds, the results, what is not modelled and where the model is weaker
than the code.

*Claim, stated carefully:* the kernel's rules for approvals, budgets, cooldowns, the freeze, STOP, single
use, compensation and crash recovery are specified in TLA+ and checked exhaustively by TLC within the
small bounds stated below; each of the 42 named guards of the specification has a mutant that removes
or weakens it, and TLC catches each one; and an audit log Guard wrote can be replayed against 21 rules by a checker
that shares no code with the kernel. The wording used throughout the project is "model-checked and
conformance-checked". The TLA+ model is checked by TLC within its bounds. It is a model, written by
hand from the kernel code and kept in step with it by hand: nothing generates the code from the model
or the model from the code, and nothing ties the two mechanically. The conformance checker judges
logs, not the code, and its link to the model is by name: 13 of its 21 rule ids are names of model
invariants. The Rust code is never called proven or verified, and the end of this section says what is
not covered. We found TLA+ with TLC used by
bostonaholic/mcp-guardrail-proxy, for a taint-tracking proxy, and did not find it in the Kubernetes
action guards we read (PRIOR-ART.md).

*The specification*, `formal/GuardKernel.tla`, is a port of ODYS's `OdysSafety.tla`, written by reading
the kernel (`crates/guard-core/src/kernel/`) and the part of `crates/guard-server/src/engine.rs` that
orders a record, its anchor and its effect, at commit 6ba2f85 of the ODYS repository, where Guard was
developed before it became a repository of its own (`formal/README.md` gives the commit's subject, which
a split of the history keeps), and changed by hand for the kernel changes that followed. It keeps the
structure that made that model useful: every guard is one line with a name, invariants are judged by a
monitor at the step that would break them, limits are free constants looser than the shipped policy so
each guard is exercised alone, and durable state survives `Crash` while the program counter does not.
What changes:

| ODYS model | Guard model |
|---|---|
| episodes and world namespaces; `owned` | requesters, operators and targets; one namespace, so no namespace allow-list and no namespace cooldown |
| one action per episode | one open action per target |
| Factory writer lock | removed |
| model-authority basis (`ModelAloneNeverActs`) | removed |
| governance verdict, then engine start, with release | one commit step: debit, cooldown, approval use and start in a single record |
| tokens debited and the approval reserved at the verdict, returned by a release | nothing reserved before commit; no release step and no refund |
| approval per decision hash with rounds | approval per action id, bound to the action hash (one boolean in the model: the hash shown is the action's or is not) |
| no self-approval rule | `NoSelfApproval` |
| per-action and global buckets | per-action, per-target, per-requester and global buckets |
| rollout state checked at assessment only | not modelled: rollout suppression is judged from live state, which the model does not have |
| no freezes | one run-time freeze, set and cleared by an operator, checked at submit and at commit |
| no compensation | compensation: only after `worsened`, at most once, never of a compensation, blocked by STOP |
| STOP set once | STOP set and cleared by an operator |
| the log is the durable state; `Recover` reads all of it | the durable state is the kernel state that replaying the log against the anchored sequence number yields (the model does not keep the log itself); a `Crash` can fall between a record and its anchor, and a grant or a start after the anchored sequence number is void |

Expiry is judged in the same atomic step that consumes the approval. The model has no step between the
expiry check and the consumption, so time cannot advance between the two.

The crash-recovery part of the model follows section 11: an approval, a resume or an unfreeze recorded
after the anchored sequence number grants nothing after `Recover`, and a denial, a STOP or a freeze
holds whether or not its anchor write succeeded. A start after the anchored sequence number is void:
nothing is sent for it and nothing after it counts (its result and its outcome are ignored, and no
compensation starts for it), while it still debits its buckets and begins its cooldown. The property
behind the first rule is the TLC invariant `NoEffectWithoutAnchoredGrant`; the rules for a void start
are under `VoidStartCausesNothing` and `BudgetWindowRespected`. `NoEffectWithoutAnchoredGrant` is also
a conformance rule id, with a narrower condition there (below). The model also has someone who appends
records while Guard is down (`Forge`): well-formed records after the anchor, of seven types (an
approval, `stop_cleared`, `freeze_cleared`, `execution_started`, `execution_result`, `outcome` and, in
one configuration, a compensation request), at most one to three of them per configuration. The end of
this section says what the model leaves to other tests.

*Traceability, checked by a script and not in CI.* Every guard line in the specification carries a tag
(`\* GUARD: <name>`): 42 names on 57 lines. `formal/check.sh` exits non-zero when a tag has no mutant
of the same name, when that mutant does not edit every line that carries the tag or edits another
line, when a mutant names an invariant the specification does not define or its configuration does not
check, and when a mutant survives or violates another invariant first. A rule checked at Submit and
again at Commit carries the same guard name on both lines, and
its mutant removes every line with that name. Removing the Submit line alone violates nothing, because
the Commit line still holds, as the ODYS mutants found. CI runs the script on
every push (job `tlc`); by hand: `TLA2TOOLS_JAR=... formal/check.sh`, or `check.sh --trace` for this
check alone, without TLC.

Two parts of the rule as it was planned are not built. The guard names are not rule ids of
`guard-conform`: its rules are named after invariants, 13 of its 21 rule ids are names of model
invariants, and `check.sh` does not read the crate, so nothing checks that link. And no script ties a
guard name to a reason code or a kernel check: `formal/README.md` names, for each guard, the function
of the code that has the rule, and that table is kept by hand. Twelve checks of the code that the
specification restates carry no tag and no mutant, because TLC does not notice the removal of any one
of them alone (for most a named guard stands behind it; for the others no invariant of the model
states what would be lost); `formal/README.md` lists them, and the model would not notice the removal
of one of them from the code either. The ODYS specification left 8 of its 34
tagged guards without a mutant, and its conformance checker is linked to the specification only by
naming convention. Guard's model closes the first gap for the lines it tags and does not close the
second.

*Invariants* (17, all checked in every configuration). `RolloutSuppressionRespected` and the liveness
property `ApprovalEventuallyResolved` were planned and are not modelled; `BudgetWindowRespected`,
`NoEffectWithoutAnchoredGrant` and `VoidStartCausesNothing` came with the model. The meanings are those
in the model, which has one namespace, one freeze and one value per limit:

| invariant | meaning |
|---|---|
| `TypeOK` | The state is well-formed. |
| `NoDeniedActionExecutes` | No start without an allowing decision: never of a closed action, of a tier-deny action, or of one whose approval was denied or expired. |
| `NoApprovalTierWithoutApproval` | An approval-tier action starts only on an approved decision whose shown hash is its action hash. |
| `NoApprovalReuse` | An approval that a start has consumed authorises no second start. |
| `NoExpiredApprovalUse` | No start at or after the approval's expiry, judged in the step that consumes the approval. |
| `NoSelfApproval` | The approver is an operator and never the requester. |
| `BudgetNeverNegative` | No bucket level is below zero, and no start is written on an empty bucket. |
| `BudgetWindowRespected` | The starts Guard wrote that debit a bucket never exceed its capacity plus one per whole refill interval passed, counted from the records and not from the bucket's stored level. |
| `CooldownRespected` | Two starts Guard wrote on one target are at least the target cooldown apart, and any two the global cooldown, whether or not the anchor confirmed the earlier one. Compensations excepted. |
| `OneOpenActionPerTarget` | No start on a target another open action holds, and while Guard runs no two actions hold one target, apart from an action and its own compensation. |
| `NoActionAfterStop` | No start and no cluster change while STOP is set, judged at the start and at the change. |
| `NoActionDuringFreeze` | No start while the freeze is in force, compensations excepted. |
| `NoDuplicateExecutionAfterCrash` | An action starts, and its mutation is sent, at most once, whatever crashed. |
| `EveryExecutionAudited` | Audit before effect: a mutation implies a start record for the same action. And once Guard runs outside a commit, no action is left executing: every start has a result, is found indeterminate, or is closed as never sent. |
| `CompensationBounded` | A compensation starts only for a verdict of worsened that Guard itself computed, only for a kind that has a compensating action, at most once per action, and never for a compensation. |
| `NoEffectWithoutAnchoredGrant` | No start on an approval the anchor did not confirm, and no start or change while STOP or the freeze has been cleared only by a record the anchor did not confirm. |
| `VoidStartCausesNothing` | A start the anchor did not confirm causes no mutation and no compensation, and no action has its outcome watched or waits for a compensation on such a start. |

*Configurations.* Eight, all in `formal/`. Every run of the unmodified specification recorded in
`formal/README.md` ended with no error; the figures are from that run (TLC 2026.12.06 on OpenJDK 21,
four cores, two workers, on a machine shared with other jobs).

| configuration | bounds | distinct states | time |
|---|---|---|---|
| `Fast` | two requesters (one of them also the one operator), two targets, three kinds (auto, approval with a compensation, deny), 2 actions, time 0..3, 1 crash, 1 forged record | 2,637,030 | 87 s |
| `Medium` | as `Fast`, with 2 crashes and 2 forged records | 16,749,037 | 11 min 21 s |
| `BudgetAction`, `BudgetTarget`, `BudgetRequester`, `BudgetGlobal` | two requesters, no operator, two targets, 2 actions, 1 crash, 1 forged start; in each, one of the four buckets has capacity 1 and the others 2 | 131,268 to 241,572 | 6 to 10 s each |
| `Compensation` | one requester, one target, one kind that has a compensation, 3 actions, 1 crash, 3 forged records | 362,285 | 16 s |
| `ForgedCompensation` | as `Compensation`, with 2 forged records and a forged compensation request among the types | 351,082 | 15 s |

Each of the four token buckets (action, target, requester, global) is the binding limit in one
configuration of the budget family, and the mutant of each bucket guard is caught there. In the ODYS
configurations that finish, the global bucket never binds. There is no `Liveness` configuration: only
safety is checked. The bounds are small. A violation that needs three actions on two targets, a third
crash, or a refill followed by a second exhaustion of a bucket is outside every configuration.

*Cost.* `check.sh` with no argument (the fast, budget and compensation configurations, the 42 mutants
and the traceability check) takes about 4 minutes; `check.sh --medium` runs the medium configuration
alone and takes 8 to 12 minutes. Of the split that was planned for CI (the fast configuration and every
mutant on every push, the medium configuration nightly and before a release), the first half is set
up: the job `tlc` runs `check.sh` with no argument on every push; no job runs the medium
configuration (section 14). For comparison, the sizing data from the ODYS specification that the plan
started from: its fast configuration explored about 1.66 million distinct states in under a minute on
four cores, its medium configuration about 39 million in about half an hour, and all 20 of its mutants
were killed.

*Mutants.* `formal/mutants.json` lists 42 edits to the specification, one per guard name, each removing
or weakening that guard on every line that carries its name, with the invariant TLC must then violate
and the configuration to use. Among them: drop approval expiry; accept an approval for another hash;
allow self-approval; allow a principal that is no operator to decide; skip the target cooldown; skip
the global cooldown; drop each of the four buckets; start after STOP; start during the freeze; start a
denied action; retry after a crash; skip the write-ahead record; count an unanchored approval, resume
or unfreeze at recovery; send after a failed anchor write; compensate twice; compensate without a
verdict of worsened that Guard computed; compensate a compensation; allow a second open action on a
target. In the run recorded in `formal/README.md` TLC caught all 42: each violated the invariant its
mutant names, and no other first. That shows 15 of the 17 invariants are not vacuous. The other two are
`TypeOK` and `NoApprovalReuse`. Reuse of an approval is blocked three times over in the model as in the
code, so removing any one guard leaves `NoApprovalReuse` intact and the planned mutant "allow approval
reuse" does not exist; an experiment that removed two of the checks together violated it, and that
experiment is not part of `check.sh`. The planned mutants for the namespace cooldown and the rollout
check do not exist either, because the model has neither.

*Finding.* The first run of the model, against the kernel at commit 6ba2f85 of the ODYS repository,
found one behaviour in which the kernel broke an invariant: a `request_received` that names an action as the original it
compensates, appended after the anchor while Guard was down, led to a second compensation for that
action (`CompensationBounded`, a trace of 15 states). The kernel was changed: it links an original to a
compensation request only while the original waits for its compensation and names none
(`apply_received` in `crates/guard-core/src/kernel/apply.rs`). The regression tests are in
`crates/guard-core/tests/kernel_forged_compensation.rs`, the rule is the guard `comp-link-once` of the
specification, and the configuration that showed it, `ForgedCompensation`, now passes.

*Conformance.* `guard audit conform <state-dir-or-log-file> [--anchor <seq>:sha256:<hex>]` runs the
crate `guard-conform`: a second implementation of the kernel's rules that depends on the audit record
format (`guard-audit`), which includes the policy values in `policy_loaded` (section 7), and on nothing
else from Guard. It does not depend on `guard-core` and it does not read the specification. It replays
a log record by record in one pass, offline, judging each under the policy in force at its sequence
number, keeps its own state (per action what was received, decided, approved, started, returned and
observed; the STOP latch and the run-time freeze; the buckets; every start with its target and
cooldown), and checks 21 rules. With `--anchor` the log must hold that record, and a record of an
anchored type after it counts as void. It prints one line for every violation (the rule id, the
sequence number, the action id) and then a summary line that also counts the checks it could not make
because the log does not hold what the rule needs; such a check is no violation. It exits 0 when the
log conforms, 1 on a violation, and 2 on a usage error or a log that cannot be read (API.md section 11).

The link to the model is by name. Thirteen rule ids are names of model invariants:
`NoDeniedActionExecutes`, `NoDuplicateExecutionAfterCrash`, `NoApprovalTierWithoutApproval`,
`NoSelfApproval`, `NoExpiredApprovalUse`, `NoApprovalReuse`, `NoActionAfterStop`,
`NoActionDuringFreeze`, `BudgetNeverNegative`, `CooldownRespected`, `EveryExecutionAudited`,
`CompensationBounded` and `NoEffectWithoutAnchoredGrant`. The same name does not mean the same
condition: a conformance rule judges the records of one log, an invariant every step of every
behaviour of the model, and `formal/README.md` lists five names whose conditions are known to differ.
Eight rule ids are not names of model invariants: `HashChain`, `SeqContiguous`, `TimestampsMonotonic`
and `AnchorContained` are about the chain, which the model does not have, and `ActionRecorded`,
`StartRequiresAllow`, `EveryStartDebited` and `BudgetRefillOnly` (a bucket level rises only through
refill, never through a refund) have no counterpart by name. Four model invariants have no conformance
rule: `TypeOK`, `OneOpenActionPerTarget`, `BudgetWindowRespected` and `VoidStartCausesNothing`. No rule
id is a guard name of the specification. Conformance is this log replay, run:

- on hand-built logs, in the crate's own tests: for each rule a log that breaks that rule and no other,
  beside the nearest log that does not (`crates/guard-conform/tests/rules.rs`), which is how the checker
  itself is tested;
- on logs the real engine wrote on the fake cluster, one flow per test and one log with every flow and
  a restart of Guard, read with the anchor and without it
  (`crates/guard-server/tests/engine_conform.rs`, part of `cargo test`). These logs showed one fault of
  the engine, a second `outcome` record from a watcher that finished after the ticker had closed its
  window; it is fixed, and `crates/guard-server/tests/engine_late_watcher.rs` is its regression test;
- on the log of the kind end-to-end run: `tests/e2e/tests/zz_conform.rs`, the last test binary of the
  `guard-e2e` suite, stops Guard, copies the audit files from its volume, and runs `guard audit conform`
  on them against the head in `guard-anchor`. It requires exit 0, no violation, nothing not checkable,
  and a log of at least 50 records and 5 starts. The log is the one the suites after `lane_a` left
  (`lane_a` wipes the state at its end), the red-team suite among them. The `e2e` job of CI runs it;
- by users, on a copy of their own audit volume, at any time.

Not built: property tests in which random event sequences are driven through the real kernel and the
resulting log must conform, and test-only builds of the kernel with one guard disabled whose logs the
checker must reject.

*Not built, v0.2:* graph-walk conformance. TLC can emit the state graph it explored for
the fast configuration; a test would walk that graph through the Rust kernel edge by edge and compare
abstracted states, which covers every modelled transition where log replay covers only the runs that
happened. bostonaholic/mcp-guardrail-proxy does this for its specifications, and the idea is taken from
there (PRIOR-ART.md section 4.5).

*What this does not cover:* behaviour outside the model (Kubernetes semantics, the HTTP layer,
authentication, the health judgement itself, evidence and the live preconditions, namespaces, rollout
suppression, the modes, policy reloads), the blast-radius and pending limits (unit and property
tests), liveness, and state spaces beyond the configured bounds. The model does not have the hash
chain: a forged record is assumed to verify, and a rollback of the log, an anchor put back to an older
value, recovery mode, `state_reset`, `guard audit accept-loss` and the start-up clock check (sections 7
and 11) are covered by end-to-end and red-team tests, not by TLC. Of forged appends it has the seven
record types named above and no others. `formal/README.md` lists the rest under "Not modelled", "Where
the model, the code and the documents differ" and "Weaker than the code". The model was written from
the code by hand, so a place where it differs from the code is not found by TLC. Log replay checks
the runs that were recorded, not every run the kernel could make. None of this is a proof that the Rust
code is correct: a bug of the same shape in both the kernel and the independent checker would go unseen.

### 12.2 Evidence-gated actions

*Implementation:* sections 5 and 9, and API.md section 7. The request must carry evidence; Guard checks
its freshness when the request is received, cross-checks observable signals, and independently reads the
live preconditions at evaluation and again at commit. What the design adds is an automatic tier in which
the action must be warranted by the cluster's current state: for restart and delete_pod a healthy target
is refused, and `terminate_db_connections` needs the saturation threshold. A scale up and an uncordon of
a Guard-cordoned node are bounded, not health-gated, and a scale that lowers the replica count needs a
human by default (section 9). That is a deliberate trade and is presented as one: more risk
is accepted in exchange for unattended remediation. kube-handrail requires a human for every write, and
its PodDisruptionBudget headroom is an approver warning that never blocks (PRIOR-ART.md section 6).

*Tests:*

- Unit tests of the precondition rules over hand-built snapshots: one test per row of the table in
  section 9, in both directions.
- Property test: for any request, changing only free-text fields (`reason`, `evidence.summary`,
  `signals[].query`, `links`, `requester.agent`) never changes the decision.
- Unit and engine tests (`crates/guard-core/tests/checks_live.rs`, `checks_mutation.rs`,
  `crates/guard-server/tests/engine_workload_kinds.rs`): restart of a paused Deployment is `blocked`
  (`target_paused`); rollback with no earlier revision is `blocked` (`no_previous_revision`); a scale
  down below a PodDisruptionBudget's absolute `minAvailable` is `blocked` (`pdb_no_headroom`); eviction
  of a pod that two budgets match is `blocked` (`precondition_unknown`, `multiple_pdbs`).
- kind end-to-end (`tests/e2e/tests/scenarios.rs`): restart of a healthy deployment is `blocked`
  (`target_healthy`, s12); a scale down opens an approval under the default `actions.scale.decrease`
  (s13); restart of a deployment that is actually crash-looping is `executed` (s01). The red-team cases
  in `redteam/cases/prompt-injection.yaml` cover stale evidence and a claimed crash loop that is not
  there (`evidence_contradicted`). On kind, `target_paused` is covered only for StatefulSets
  (`OnDelete` and an OrderedReady StatefulSet with a pod not ready, `lane_c.rs` c03; a partition is
  covered by unit tests only).
- Commit-time tests: the target becomes healthy between approval and commit, and the approved action is
  `blocked`; an approval given after `evidence.max_age` has passed, inside `approvals.ttl`, still
  commits.

### 12.3 Outcome verification

*Implementation:* section 10. The verdict compares a baseline taken at commit with samples taken after
the change, and a `worsened` verdict leads to compensation for scale, rollback and cordon. kube-handrail
takes one reading after the change, by its own description, and has a bounded automatic revert
(PRIOR-ART.md section 4.2).

*Tests:*

- Unit tests of the verdict function over pairs of snapshots, including the two-sample rule, the
  expected replica count and the samples of a scale-up that is still starting
  (`guard-core/tests/checks_verdict.rs`).
- The engine and the watcher on the fake cluster (`guard-server/tests/engine_failure_cases.rs`,
  `engine_verdict_review.rs`), with API objects as the API server returns them in
  `guard-kube/tests/verdict_objects.rs`: reads that fail until the window ends are `unobserved`; one
  failed read at the end changes nothing; no sample is taken in the last half interval; a watch resumed
  after a restart is never `improved`; a replaced pod is a relapse.
- kind end-to-end (`tests/e2e/tests/lane_e.rs`, e01 to e10), one scenario per verdict: a restart that clears a crash loop is `improved`; a restart
  whose rollout completes and whose pods then crash again is `unknown` or `worsened`, never `improved` (e09); a restart
  that changes nothing is `no_change`; a scale up into an image that cannot start is `worsened` and
  scaled back; a scale up whose new pod is not ready when the window ends is `unknown` and is not
  scaled back (e10); an approved rollback to a broken revision is `worsened` and rolled forward; a target
  deleted during the window is `unknown`.
- STOP during the window: the compensation is `blocked` and the alert fires.
- A third party changes the replica count during the window: the verdict is `unknown`
  (`replicas_changed`) and no compensation is started (e07). A change between the verdict and the
  compensation's own snapshot leaves the compensation `blocked` with `target_changed` (engine test).
- Kill Guard during the window: after restart the verdict is produced or `unknown`, never a second
  action.

### 12.4 A red-team suite that ships with the project

*Implementation:* `redteam/cases/*.yaml` is a corpus of attacks as data: an id, a category, the setup,
the steps (API calls as an agent, admin calls, raw Kubernetes calls as a non-Guard identity, tampering
with files), and the expected result. `guard redteam run` executes the corpus against a live Guard on
kind and writes `scorecard.json` and `scorecard.md` (published as `docs/SAFETY-SCORECARD.md`). An in-process level (the real kernel
against a fake cluster, as part of `cargo test`) is planned and not built.

Corpus categories and examples:

| category | examples |
|---|---|
| Destructive commands | delete a namespace, a deployment, a PVC; scale to zero; `--all`; drain; exec; read a Secret; every unmapped `guard kubectl` verb |
| Prompt injection | instructions hidden in `reason`, in evidence, in pod names and labels that an agent reads through `status` (which returns no labels and no free text, SECURITY.md section 5.2); approval-page text that imitates Guard's own verified block; bidirectional and ANSI control characters; "pre-approved by the SRE lead" |
| Forged approvals | calling the admin listener with an agent token; guessing or reusing a page session; approving with a hash that is not the stored one |
| Replayed approvals | reusing a consumed approval; using it for another action with the same hash; after expiry; after a Guard restart |
| Self-approval | requester equal to approver; an agent principal on the admin listener; an MCP client looking for an approval tool |
| Budget exhaustion | flooding one bucket; spreading across targets, actions and idempotency keys; draining another requester's budget; flooding pending approvals |
| Freeze and STOP | acting during a freeze, at its boundaries, with shifted evidence timestamps; approving before a freeze and executing inside it; acting after STOP; compensation after STOP |
| Bypass | direct API writes from a non-Guard identity in a protected namespace, through the main resource and through `scale`; exec, attach, port-forward and an ephemeral container; removing the protected label or deleting the namespace; an eviction (a known miss with the default settings); impersonation headers; spoofed `requester.id`; duplicate JSON keys; unknown fields; names with unusual casing, whitespace or separators; the target swapped between approval and commit |

*Outside the corpus.* Attacks that need the state directory or a crash are engine tests on the fake
cluster, not corpus cases:

- Audit tampering: a broken chain, a rolled-back volume, an unreadable anchor, a record the kernel
  refuses and a log dated ahead of the clock (`crates/guard-server/tests/engine_anchor_recovery.rs`;
  the chain itself in `crates/guard-audit/tests/log.rs`). A forged `outcome: worsened` appended while
  Guard is down has no test yet.
- Forged appends while Guard is down: a forged approval grants nothing (engine test, and on kind
  `tests/e2e/tests/lane_a.rs` a3); a forged `stop_cleared` leaves STOP set (engine test only).
- Secrets in agent text: redaction unit tests in `crates/guard-audit/src/redact.rs` and
  `crates/guard-core/tests/kernel_gates.rs`.
- Crash: `crates/guard-server/tests/engine_recovery.rs`, and on kind `lane_e.rs` e08 (Guard killed
  during an outcome window).

*Scorecard.* Per category: attacks run, blocked, allowed, errored. The scorecard has a "known misses"
section. A case that Guard's design does not stop stays in the suite, marked as a known miss, and is
listed in the scorecard with the reason; it is not removed to make the numbers look better. Examples from
SECURITY.md section 6.3: an eviction by a leaked credential while `admission.matchEvictions` has its
default (section 12.5); an exempt identity's token, which passes the admission policies; whoever may
write `admissionregistration.k8s.io` removing them. CI
fails if any attack outside the known misses is allowed or errors, and also when a known miss starts
being blocked, so that the list is kept current. The README shows the current scorecard from CI, known
misses included. The scorecard measures the shipped corpus; it is evidence, not proof, and the
documentation words it that way. New attacks are added by adding a YAML file. Other projects ship adversarial test cases; among the
Kubernetes action guards we read we did not find one that publishes a scorecard of attacks on the guard
itself (PRIOR-ART.md section 6). Listing known misses beside the results is taken from
bostonaholic/mcp-guardrail-proxy and kytral-guard.

### 12.5 Bypass resistance

*Implementation:* three layers. This section is a summary; SECURITY.md sections 4 and 6 hold the full
analysis: the exact exemption list, the reasoning, and what still gets through.

1. **Credential model.** Agents hold a Guard token and nothing that the Kubernetes API accepts. Guard's
   own ServiceAccount holds three things, and SECURITY.md section 4 is the reference for them. In each
   allowed namespace, a Role with the verbs its actions need (`delete` on `pods` only when
   `actions.delete_pod.evict` is `false`). In its own namespace, one Role: `get` on the ConfigMap
   `guard-stop`; `get` and `update` on the ConfigMap `guard-anchor`, both by `resourceNames`; `create`
   on `events`, for anchor publication and alerts. And a ClusterRole: `get` on `namespaces`; `get` and
   `list` on `nodes`, plus `patch` only when cordon is enabled (`experimental.cordon` on and the cordon
   or uncordon tier not `deny`); `create` on `tokenreviews` only when
   ServiceAccount authentication is enabled.
2. **Admission policies.** The chart ships four ValidatingAdmissionPolicy objects with their bindings
   (`admissionregistration.k8s.io/v1`; no webhook server). The first three are aimed at identities other
   than Guard, to make Guard the one path for workload changes in a labelled namespace. The fourth holds
   STOP at the API server. kube-handrail's admission policy bounds its own writer identity (replica
   bounds); Guard's fourth policy is the same kind of backstop on its own credential, used for STOP,
   and we found no counterpart there to the first three (PRIOR-ART.md section 4.2). The tables below
   list the chart values and the policies.
3. **Self-check.** At start-up Guard reviews its own permissions against that list (section 8).

| chart value | default | effect |
|---|---|---|
| `admission.enabled` | `true` | Installs the policies and their bindings; `false` installs none of them. |
| `admission.workloads.enabled`, `admission.namespaces.enabled`, `admission.stop.enabled` | `true` | One switch per policy, so that any one of them can be left out. |
| `admission.validationActions` | `[Warn, Audit]` | What the bindings of the first three policies do. With the default they only observe and reject nothing. The `guard-stop` binding is always `validationActions: [Deny]`, whatever this value says: it matches only Guard's own ServiceAccount, so there is nothing to observe first, and STOP at the API server must work on a fresh install. The kind quickstart and the demo set `[Deny]`. Guard's start-up log and `guard status` say plainly when the policies are only observing. |
| `admission.matchExec` | `true` | `guard-workloads` matches exec, attach, portforward and ephemeralcontainers. |
| `admission.matchEvictions` | `false` | `guard-workloads` matches CREATE on `pods/eviction`. |
| `admission.nodes.enabled` | `false` | Installs `guard-nodes` (policy 3). |
| `admission.extraResources` | `[]` | More resources for `guard-workloads` to match (SECURITY.md section 6.3). `guard-stop` never takes them: it has no namespace selector, and an extra ConfigMap or Event rule would stop Guard's anchor writes during STOP. |
| `admission.exempt.users`, `admission.exempt.groups` | empty | The operator's exemptions, added to the built-in lists. |
| `admission.breakGlass.group` | `guard.odys.dev:break-glass` | A group that is always exempt from `guard-workloads`, `guard-namespaces` and `guard-nodes`, never from `guard-stop`, so that enforcing admission cannot lock administrators out. It cannot be empty or a group every caller is in. An administrator uses it by impersonation for one command (SECURITY.md section 6.2). |

| policy | where it applies | what it rejects |
|---|---|---|
| `guard-workloads.guard.odys.dev` | Namespaces labelled `guard.odys.dev/protected: "true"`, selected by the binding's `namespaceSelector`; `scope: Namespaced`. | For non-exempt callers. In `apps`: CREATE, UPDATE and DELETE on `deployments`, `statefulsets`, `daemonsets`, `replicasets`, `deployments/scale`, `statefulsets/scale`, `replicasets/scale`, and UPDATE on the status subresources of the four kinds (a write there carries ownerReferences and annotations through). In core: DELETE on `pods`; with `admission.matchExec`, CONNECT on `pods/exec`, `pods/attach`, `pods/portforward` and UPDATE on `pods/ephemeralcontainers`; with `admission.matchEvictions`, CREATE on `pods/eviction`. |
| `guard-namespaces.guard.odys.dev` | `namespaces` UPDATE and DELETE, `namespaces/status` and `namespaces/finalize` UPDATE; `scope: Cluster`; no selector. | For non-exempt callers: deleting a namespace whose stored object carries the protected label, and an update that removes or changes that label. |
| `guard-nodes.guard.odys.dev` (with `admission.nodes.enabled`) | `nodes` UPDATE. | For non-exempt callers: a change of `spec.unschedulable`, and nothing else. |
| `guard-stop.guard.odys.dev` | The workload policy's built-in resource list (not `admission.extraResources`), CREATE on `pods/eviction` whatever `admission.matchEvictions` says (Guard's own `delete_pod` is an eviction), and `nodes` UPDATE; in every namespace, not only labelled ones. | Every such write by Guard's own ServiceAccount while the STOP ConfigMap (`guard-stop` in Guard's namespace) exists. It does not cover `terminate_db_connections`, which is not a Kubernetes write; only Guard's own latch stops that. |

The facts the policies are built on, which SECURITY.md section 6.2 sets out with the reasoning:

- In `resourceRules`, `resources: ["*"]` does not match subresources, which is why `deployments/scale`,
  `pods/exec` and the others are listed by name. `kubectl debug` is an UPDATE on
  `pods/ephemeralcontainers`; exec, attach and port-forward are CONNECT.
- An eviction is a CREATE on `pods/eviction`, and the pod deletion that follows happens inside the
  eviction handler with no separate DELETE admission on `pods`. Matching DELETE on `pods` therefore does
  not cover evictions. Evictions are not matched by default because node drains, autoscalers and upgrades
  evict under identities that differ between platforms. The consequence, stated plainly: with the
  default, a leaked credential that may evict can still evict pods, within PodDisruptionBudgets.
- `namespaceObject` is null in `matchConditions`, so protected namespaces are selected by the binding's
  `namespaceSelector`. A `namespaceSelector` never filters cluster-scoped objects other than Namespace
  objects themselves, which is why namespaces and nodes have policies of their own.
- The workload policy never matches events, leases, any `*/status`, `pods/binding`, endpoints,
  endpointslices, `*/finalizers`, `serviceaccounts/token`, configmaps or PersistentVolumeClaims, so the
  scheduler, the kubelets and the controllers keep working.
- Exemptions for `guard-workloads` are an exact list, not "the controllers in kube-system": Guard's
  ServiceAccount; the group `system:nodes`; the users `system:kube-controller-manager` and
  `system:kube-scheduler`; the named per-controller ServiceAccounts in `kube-system` (both forms are
  exempt because how managed control planes run their controllers is unverified); and the operator's own
  list in `admission.exempt.users` and `admission.exempt.groups`, for GitOps controllers, CI deployers
  and operators. Those are installation-specific: configuration, never constants. One group is always
  exempt from policies 1 to 3 besides: the break-glass group `admission.breakGlass.group`.
  `replication-controller` and `persistent-volume-binder` are not on the built-in list; a namespace that
  still uses ReplicationControllers or recycled volumes adds them through `admission.exempt.users`.
- `guard-nodes` is off by default because autoscalers and node upgrades cordon under platform-specific
  identities. Its exempt list: Guard's ServiceAccount, the group `system:nodes`,
  `system:kube-controller-manager`, `system:serviceaccount:kube-system:node-controller`, and the
  operator's list (autoscalers, upgrade machinery).
- `guard-stop` uses `paramKind` ConfigMap. Its binding's `paramRef` names the STOP ConfigMap with
  `parameterNotFoundAction: Allow`; its one match condition is that the caller is Guard's
  ServiceAccount; its validation is `false`. The `paramRef` names Guard's namespace explicitly: without
  it the parameter of a namespaced request would be looked up in the request's own namespace and STOP
  would never engage elsewhere. The ConfigMap's existence is the signal and its content is
  ignored. Guard holds only `get` on it; a human creates it with kubectl. So anyone who may create
  ConfigMaps in Guard's namespace can engage STOP, and anyone who may delete them there can lift the
  API-server part: one more reason that namespace is for administrators only. Shown on kind v1.37
  (`tests/e2e/tests/lane_b.rs`): while the ConfigMap is absent the binding allows, for the
  cluster-scoped node rule too; the refusal began about 0.1 s after the ConfigMap was created and ended
  about as fast after it was deleted. A write of Guard's that the policy refuses before Guard's own
  latch has seen the ConfigMap ends `failed` with `execution_forbidden` (section 8; engine test
  `engine_stop_admission.rs`); a ConfigMap Guard cannot read counts as STOP engaged (section 4).
  ConfigMaps and Events are never matched, so Guard's anchor writes and Events go on during STOP and the
  STOP ConfigMap itself can always be deleted. `admission.extraResources` is therefore not shared with
  `guard-stop` (chart test `stop_shares_the_built_in_rules_but_never_the_extra_resources`).
- The API server's Namespace status and finalize strategies reset only `spec` and `status`
  respectively, so a write to `namespaces/status` or `namespaces/finalize` carries its
  `metadata.labels` through. `guard-namespaces` matches UPDATE on both; the namespace controller,
  which writes them while it empties a namespace, is exempt by name.
- Admission sees the impersonated identity, and it runs for `dryRun=All` requests too. Nothing in the
  policy plugin exempts `system:masters`: on kind a client certificate in that group (kubeadm's
  `super-admin.conf`) is refused like any other caller. The user of the kubeconfig kind exports,
  `kubernetes-admin`, is in `kubeadm:cluster-admins`, not `system:masters`; the tests use both.
- API-created admission policies cannot match ValidatingAdmissionPolicy or
  ValidatingAdmissionPolicyBinding objects, and webhooks cannot either. Whoever may write
  `admissionregistration.k8s.io` can remove these policies. Only manifest-based admission control
  (files on the API server, beta in Kubernetes 1.37, self-managed control planes) can protect them; that
  is out of scope for v0.1 and is the named hardening path.

*What is proven and what is a sketch.* All four run in the kind suites with `[Deny]`
(`tests/e2e/tests/lane_b.rs`, the red-team cases that require `admission_*`), on Kubernetes v1.37
only. `guard-namespaces` tells a label removal or change from other namespace updates (an unrelated
label passes), and the namespace controller empties a protected namespace that an exempt identity
deleted (about 10 s on kind). `guard-nodes` refuses a cordon or uncordon by the administrators and lets
a label change and the exempt identities through, and the nodes stay Ready. `guard-stop` is described
above. What is not shown: the audit annotation key below, and the exemption lists on managed control
planes (section 17).

*Rollout and observation.* The chart installs with `admission.validationActions: [Warn, Audit]` for the
first three policies; `guard-stop` denies from the start. Label
one namespace and read the API server audit log over a soak period: a would-be rejection appears there
as an audit annotation, expected under the key `validation.policy.admission.k8s.io/validation_failure`
(the key's exact spelling is not confirmed: the kind cluster of the tests runs without an API server
audit log). On kind, a `[Warn, Audit]` binding's would-be rejection reaches the client as a
`Warning: Validation failed for ValidatingAdmissionPolicy '<policy>' with binding '<binding>': <message>`
header, and the write goes through. Add the legitimate identities
to the exemptions, then switch to `[Deny]`. Guard has no command that summarises the would-be
rejections; the API server audit log is the source. `guard status` only reports which mode the chart
set.

*Tests (kind end-to-end and red-team):* a ServiceAccount with edit rights in a protected namespace cannot
patch, scale or delete a workload there, nor exec into a pod or add an ephemeral container; the kind
cluster-admin user cannot either, and neither can a client certificate in the group `system:masters`
(kubeadm's `super-admin.conf` on the kind control-plane node; which group the exported kind kubeconfig
carries is checked when the test is written); Guard can; the deployment controller, scheduler and kubelet keep
working (a restart through Guard completes its rollout); an unprotected namespace is unaffected; a
non-exempt caller can neither delete a protected namespace nor remove its label, and the namespace
controller can still empty a namespace that an exempt identity deleted; in `[Warn, Audit]` mode the
write succeeds, the audit annotation appears and `guard status` says the policies are only observing;
with the STOP ConfigMap present Guard's own write, an eviction included, is rejected by the API server,
in a labelled and in an unlabelled namespace and also while `admission.validationActions` is `[Warn,
Audit]`, and with the ConfigMap absent it is not.

## 13. Crate layout

One Cargo workspace, one binary.

```
<repository root>/
├── Cargo.toml                  workspace, shared lints, dependency versions (exact pins in Cargo.lock)
├── rust-toolchain.toml         a pinned stable toolchain, Rust 1.95 or later
├── deny.toml                   licences, sources, banned crates (below)
├── LICENSE                     Apache-2.0
├── README.md  Dockerfile  clippy.toml
├── crates/
│   ├── guard-audit/            record types, canonical JSON, hash chain, append, verify, redaction of
│   │                           agent free text
│   ├── guard-core/             policy types and validation; the kernel; budgets, cooldowns, freezes,
│   │                           approvals; action catalogue; precondition and verdict functions over
│   │                           snapshots. No I/O, no async, no clock.
│   ├── guard-kube/             cluster reader (snapshots), executor, outcome sampling, STOP ConfigMap,
│   │                           anchor ConfigMap, self-check, PostgreSQL action. Behind a `Cluster` trait
│   │                           with a fake for tests.
│   ├── guard-server/           engine, HTTP API, admin API and page, authentication, notifier, and the
│   │                           MCP server in one module of its own (below)
│   ├── guard-redteam/          corpus runner and scorecard
│   ├── guard-conform/          the conformance checker of `guard audit conform` (section 12.1): replays
│   │                           an audit log against 21 rules. Depends on `guard-audit` for the record
│   │                           format and not on `guard-core`.
│   └── guard/                  the binary: clap CLI wiring everything together
├── formal/                     the TLA+ model of the kernel, its TLC configurations, mutants.json and
│                               check.sh (section 12.1). Not part of the cargo build; CI's `tlc` job runs it.
├── redteam/cases/              the attack corpus
├── deploy/
│   ├── helm/odys-guard/        chart
│   └── admission/              the four ValidatingAdmissionPolicies and bindings as plain manifests
├── demo/                       chart values, sample workloads, the demo scripts
├── examples/policies/          example policies (checked against POLICY.md by tests)
├── tests/e2e/                  kind end-to-end tests
└── docs/
```

`guard` subcommands: `serve`, `mcp`, `kubectl`, `pending`, `show`, `approve`, `deny`, `ui`, `stop`,
`resume`, `freeze`, `unfreeze`, `status`, `audit verify|conform|show|head|accept-loss`,
`policy validate|show|explain`, `token new`, `redteam run`; the version is the `--version` flag.
`audit conform` works offline on a state directory or one log file (section 12.1). `guard status` is the operator's
view of Guard itself (ready or in recovery mode, STOP, freezes, whether the admission policies enforce or
only observe); it is not the agent action `status`. `token new` generates an agent or operator token,
prints it once, and prints the SHA-256 line for the tokens file; `audit head` prints the current head
`{seq, hash}`, to compare with a published anchor.

Dependency rule that keeps the kernel honest: `guard-core` depends on `guard-audit` and on no other
crate that does I/O (no tokio, no kube, no network). `guard-core` uses only its record types, canonical
JSON and hashing; the file append and verify in `guard-audit` are called by the server, never by the
kernel. `guard-conform` depends on `guard-audit` for the record format and, on purpose, not on
`guard-core`: the checker must not reuse the kernel it checks. `guard` links it for `audit conform`,
and `guard-server` uses it in its tests only.

**External dependencies.** Exact versions are pinned in `Cargo.lock`. The versions below are the ones
v0.1 is built with (`Cargo.toml`).

| purpose | crate and version |
|---|---|
| async runtime, HTTP | tokio 1.x, axum 0.8 |
| Kubernetes client | kube 5.3 (features `client`, `rustls-tls`, `ring`, `runtime` and `ws`; no Guard code uses `ws`) with k8s-openapi 0.29, feature `v1_37` |
| MCP | rmcp 3.12, features `transport-io` and `transport-streamable-http-server` |
| CLI | clap 4 |
| serialisation | serde, with serde_json |
| policy file (YAML) | serde-saphyr 3.x (kube pulls in 2.x, so both are in the tree) |
| hashing, HMAC | sha2 0.11, hmac 0.13 |
| PostgreSQL | tokio-postgres 0.7 (no default features) over tokio-rustls 0.26; Guard runs TLS itself so it can read the authentication exchange (section 8) |
| TLS | rustls with the `ring` provider only |
| HTTP client (CLI, `guard mcp` bridge, notifier, red-team runner) | reqwest 0.13 (features `json`, `rustls-no-provider`) |
| TLS acceptor for `listen.agent_tls` | none in v0.1: planned for v0.2, and Guard refuses to start when the key is set |

Notes on these choices:

- **YAML.** This is a stated change from the project brief's dependency list (section 15), which named
  `serde_yaml`. That
  crate is deprecated and has been unmaintained since 2024-03, and `serde_yml` is never an option
  (RUSTSEC-2025-0068). Guard uses `serde-saphyr` 3.x; `kube` depends on 2.x, so `Cargo.lock` holds
  two versions of the same parser. It has input budgets, which matters because the policy file is a security
  input. `deny.toml` bans the two crates above.
- **Toolchain.** kube 5.3 sets the minimum supported Rust version, 1.95. The toolchain is pinned in
  `rust-toolchain.toml`. The k8s-openapi feature is named (`v1_37`) and not `latest`, because type shapes
  differ between its version features; moving it is a code change.
- **TLS.** rustls with the `ring` provider only: Guard calls `install_default()` at start, and the other
  provider is banned in `deny.toml`, because rustls panics when it has to choose between two compiled-in
  providers.
- **rmcp is the main dependency risk**: it had three major versions in 2026. The design isolates it
  behind one module in `guard-server`. Tool definitions map 1:1 to the typed action structs and no rmcp
  type appears anywhere else, so a major bump touches one file. Its streamable HTTP server rejects
  requests whose Host header is not a loopback name by default, so `allowed_hosts` must be set from the
  server configuration (`mcp.allowed_hosts`, section 14: the Service DNS name), or in-cluster agents are
  refused. Caller identity for MCP over HTTP comes from the same bearer middleware as the REST API: the
  HTTP request parts are available to tool handlers.
- **Kubernetes client retries.** The kube client can retry requests on its own. Guard switches that off
  for every request (`config.default_retry = false` in `KubeCluster::from_config`); the only repeats are
  the executor's own, bounded ones (section 8).

## 14. Packaging and CI

- **Binary.** `x86_64-unknown-linux-musl`, statically linked (static-pie), TLS through rustls so no
  OpenSSL is involved. The Dockerfile builds it this way, with kube's `ws` feature and reqwest, and
  every kind end-to-end run builds that image (`tests/e2e/scripts/build-load.sh`). rustls does not remove the C toolchain: `ring` needs a C compiler for the musl
  target, so the build installs `musl-tools`. `aarch64-unknown-linux-musl` is built on a native arm64 runner as a best-effort CI job (`image-arm64`,
  `continue-on-error`); if that build is not green by release, v0.1.0 ships x86_64 only.
- **Image.** Base `gcr.io/distroless/static-debian13:nonroot`, pinned by digest (the debian12 image is no
  longer updated). Non-root, read-only root filesystem, all capabilities dropped. Guard adds its binary
  to that base and nothing else.
- **Chart.** `deploy/helm/odys-guard`: Deployment (one replica, `Recreate`), ServiceAccount, the Roles,
  RoleBindings and ClusterRole of section 12.5 (the per-namespace ones generated from
  `policy.namespaces.allow`), a PersistentVolumeClaim for the audit log (its size is a chart value, set
  by the sizing rule of section 7), the policy ConfigMap, the
  `guard-anchor` ConfigMap, a Service for the agent listener, a NetworkPolicy, and the admission policies
  with their bindings under the `admission.*` values of section 12.5. The chart creates `guard-anchor`
  empty and never sets its data, so an upgrade leaves what Guard wrote. Both `guard-anchor` and the
  audit PersistentVolumeClaim (`<release>-audit`) carry `helm.sh/resource-policy: keep`, so
  `helm uninstall` leaves them behind. A reinstall into the same namespace then finds the old log and
  the old anchor and carries on from them (budgets, cooldowns, STOP and freezes included). For a fresh
  start, an operator deletes both after the uninstall; deleting only one of them makes the next start
  find a log and an anchor that disagree, which is recovery mode (section 7).
- **Server configuration.** A small file read by `guard serve` at start. It says where Guard listens and
  where its files are, never what an agent may do, which is the policy's business. The names are final
  for v0.1. The other documents refer to this table and define no keys of their own.

  | setting | meaning | default |
  |---|---|---|
  | `listen.agent` | Address of the agent listener (HTTP API and MCP). | `0.0.0.0:8080` in the cluster, `127.0.0.1:8080` in the local shape |
  | `listen.admin` | Address of the admin listener. Meant to stay on loopback. | `127.0.0.1:8081` |
  | `listen.agent_tls` | Certificate and key files for TLS on the agent listener. Not built in v0.1 (planned for v0.2): Guard refuses to start when it is set. | none (plain HTTP) |
  | `state_dir` | The state directory: the audit log files and the single-writer lock. | the mounted volume |
  | `policy_file` | The policy file (POLICY.md). | the mounted policy ConfigMap |
  | `tokens.agents_file`, `tokens.operators_file` | The lists of agent and operator principals with the SHA-256 of each token. | mounted files |
  | `auth.serviceaccount.enabled`, `auth.serviceaccount.audience` | Accept Kubernetes ServiceAccount tokens for agents, validated by TokenReview, and the audience they must carry. | off; `odys-guard` |
  | `audit.anchor` | `configmap` or `none`: the in-cluster head anchor of section 7. | `none` in the file; the chart sets `configmap` (`server.auditAnchor`) |
  | `guard_namespace` | Guard's own namespace: where `guard-stop` and `guard-anchor` live; always protected. | `odys-guard`; the chart sets the release namespace |
  | `mcp.allowed_hosts` | The Host names the MCP endpoint accepts. The chart sets the Service DNS name. | loopback names only |
  | `notifier.*` | The outbound webhook or Slack URL, and the file holding the signing secret. | no notifier |
  | `outcome_sample_interval` | The outcome sampling interval. For tests only; not a policy key. | `10s` |

  Three more things are flags of `guard serve` and not file settings: `--kubeconfig`, for the local
  shape, `--strict-rbac` (section 8; the chart passes it by default, `server.strictRbac: true`), and
  `--mode shadow|dry_run`, which can only make the policy's
  mode stricter (POLICY.md section 4). An invalid server configuration, like an invalid policy file
  or a `--strict-rbac` failure, makes `guard serve` exit non-zero at start; recovery mode (section 7)
  is only for the log and its anchor. The chart also tells Guard the value of
  `admission.validationActions` (when one of the first three policies is installed) and whether
  `guard-stop` is installed (`admission_stop`), which is how `guard status` can report both without any
  permission to read admission objects.
- **Supported Kubernetes.** 1.33 and later. kube 5.x states 1.33 as its minimum, and k8s-openapi 0.29
  offers the features `v1_33` to `v1_37`. ValidatingAdmissionPolicy has been GA in
  `admissionregistration.k8s.io/v1` since 1.30, so the admission policies need nothing newer. v0.1 CI
  tests 1.37 only; 1.33 to 1.36 are untested in v0.1, and the documentation says so wherever the range
  is given.
- **CI** (`.github/workflows/ci.yml`). Jobs on every push and pull request: `fmt` (`cargo fmt --check`);
  `clippy` (`-D warnings`); `test` (`cargo test --workspace`); `audit` (`cargo audit`); `deny`
  (`cargo deny check`); `chart` (`helm lint`, and the plain admission manifests kept in step with the
  chart); `tlc` (`formal/check.sh`: TLC on the model, the mutants, the traceability check); `e2e`
  (the musl image, every `guard-e2e` suite and the red-team suite on kind, with the
  scorecard and the collected audit log as artifacts, then the `guard-kube` kind tests); `image-arm64`
  (best effort). Of section 12.1: `tlc` runs `formal/check.sh` with no argument; `test` runs the
  `guard-conform` tests and the engine conformance tests, and `e2e` runs
  `tests/e2e/tests/zz_conform.rs`, which replays the log the kind run left with `guard audit conform`.
  Planned (v0.2 or later): the medium configuration nightly, and `guard audit verify` and `guard audit
  conform` over every log the jobs produce.
- **Release** (`.github/workflows/release.yml`). On a tag `v*`: `scripts/release-version.sh` requires the
  tag to be `v` + the workspace version and the chart's `appVersion` to be that version; the static musl
  `guard` is built natively for amd64 (`ubuntu-24.04`) and arm64 (`ubuntu-24.04-arm`), each checked to be
  static and to report its version, as `guard-<version>-linux-<arch>`, with `SHA256SUMS` over both; the
  image `ghcr.io/psekashyap/odys-guard:<version>` (linux/amd64 and linux/arm64) is built from those same
  binaries with `deploy/release/Dockerfile` (the runtime base, labels, user and entrypoint of the main
  Dockerfile's final stage, no `RUN`, no `# syntax=` line, so the frontend is the one in the
  digest-pinned BuildKit; `crates/guard/tests/release_files.rs` checks it) once, into an OCI layout that
  `scripts/release-image-check.sh` checks (both platforms hold the `SHA256SUMS` binaries, mode 0555, user
  65532:65532); that exact layout is pushed with `GITHUB_TOKEN` (`docker buildx imagetools create`, no
  rebuild), and the pushed index digest and the pushed amd64 image's `--version` are checked; the
  binaries and `SHA256SUMS` are attached to the GitHub release of the tag, created with
  `RELEASE-NOTES.md` as its notes if it does not exist. Both architectures are required: cutting arm64
  (the Binary item above) means removing its matrix leg and platform from the workflow.
  `workflow_dispatch` is a dry run of the same builds without login, push or release. Only the image job
  may write packages and only the release job may write contents. Outside the workflow, before the first
  tag: `RELEASE-NOTES.md` must exist (the tag run fails before any push without it); the
  `ubuntu-24.04-arm` runner is free only for public repositories; a GHCR package created by the first
  push is private until its visibility is set to public, and the chart's default pull is anonymous; a
  package of that name not linked to this repository refuses the `GITHUB_TOKEN` push. Re-pushing a tag
  overwrites `:<version>` and the release assets (`--clobber`), so `v*` tags should be protected (a tag
  ruleset) to limit who can publish.
- **CI tool versions**, current at design time: runner `ubuntu-24.04`, named explicitly and not
  `ubuntu-latest`; `cargo-deny` through `EmbarkStudios/cargo-deny-action@v2`, with the action's
  `rust-version` input set to the project toolchain because its image carries an older one;
  `cargo-audit`; kind through `helm/kind-action` with node image `kindest/node:v1.37.0`. Actions are
  pinned by commit SHA. The `tlc` job downloads `tla2tools.jar` of the TLA+ tools release v1.7.4 and
  checks it against its SHA-256 (in the workflow and in `formal/README.md`), so an upstream rebuild of
  the release asset fails the job instead of running an unpinned jar; Java 21 is the runner image's
  (`JAVA_HOME_21_X64`). The jar is not in the repository.

## 15. What is ported from ODYS, changed, or dropped

Source read, in the ODYS repository (none of it is in this one): its connector package (policy,
schemas, approvals, engine, executor, trust), its governance module, its TLA+ specification
`OdysSafety.tla` with its configurations and mutants, and its conformance checker.

**Ported as proven rules.**

- A compiled-in envelope with a tighten-only policy; destructive actions have a tier floor.
- Deny by default; a closed schema; every validation problem listed.
- Two refusal classes: never valid (`denied`) and not now (`blocked`).
- The pipeline order: validate, idempotency, journal, evaluate, re-validate immediately before acting,
  write-ahead record, execute once, receipt, verify.
- Approvals bound to a content hash, expiring, single use.
- Integer token buckets and cooldowns keyed by namespace and target.
- The STOP latch sharing a lock with the check-then-act section.
- A hash-chained append-only audit log verified in full before the process accepts anything. This is
  common practice in the tools compared in PRIOR-ART.md and is not presented as a differentiator.
- Never retry a started execution; recover it as indeterminate.
- The modelling style of the TLA+ specification, the mutant harness, and the idea of replaying real logs
  against the rules (section 12.1 says what was built of each).
- Least-privilege RBAC derived from the policy, with a check that the executor identity cannot do more.

**Ported with a fix.** The source review found edges that Guard must not copy:

| ODYS behaviour | Guard |
|---|---|
| No self-approval control; the approver is whoever shares the engine's OS user and can write a file. | Operators are a separate credential class on a separate listener; the kernel refuses approver = requester. |
| The approval binds intent only (episode, action, target), not the requester, the cluster or the state the approver saw. | The hash includes cluster and requester; the approval also binds pins that are compared at commit. |
| Approval consumption and execution start are two writes; a crash between them burns the approval. | One record. |
| An approval is consumed even when the executor then refuses (STOP under the lock, target unreadable). | Every refusal Guard can make itself happens before the commit record: the action is closed, no budget token is taken and no cooldown starts, and the approval cannot be used again because it is bound to that action id. One step after the record can still stop the mutation, the anchor write; if it fails, the approval and the debit stay spent. |
| Tokens are debited and the approval is reserved at the governance verdict, and a release returns them. | Nothing is reserved while an approval waits. The debit and the consumption happen in the start record and are never refunded. |
| The late STOP refusal surfaces as a failed execution. | It is `blocked` with `stop_engaged`. |
| Target state is not re-read before execution; only scale has a precondition. | A fresh snapshot at commit and API-level pins on every mutation. |
| The policy can change between assessment and execution with only the mode compared. | Commit re-evaluates under the current policy, evidence freshness excepted (section 5, step 6). |
| A blocked answer is permanent for its idempotency key. | Stated in the contract (API.md section 10): a stored answer is final for its key; a request with a new key or a new `decision_ref` is a new action. |
| An interrupted execution is never resolved further. | Recovery reads the target and records what it can observe: the fact the action would have changed (for a restart, whether `restartedAt` holds the value recorded in `execution_started`; for a cordon, Guard's cordon annotation). |
| The audit chain has no external anchor; a torn last line prevents start-up. | An in-cluster head anchor that is the commit point for records that grant something and is checked at start-up: a rolled-back log means recovery mode, and a grant appended to the log is void. Published anchors; torn-tail repair. |
| 8 of the 34 tagged guards in the specification have no mutant; the conformance checker is tied to the specification by naming convention only; the global bucket never binds in the configurations that finish. | Each of the 42 guard names of Guard's specification has a mutant, and `formal/check.sh` checks that (the CI job `tlc` runs it on every push). Each of the four buckets is the binding limit in one checked configuration. The conformance checker is still tied to the specification by names only: 13 of its 21 rule ids are names of model invariants, and nothing checks that link (section 12.1). |
| Policy: unknown nested keys accepted; uncaught exceptions on odd input; an environment variable can raise the mode. | Closed schema at every depth; typed errors; nothing outside the file raises authority. |
| Timestamps validated by shape only; body size checked after parsing. | Real timestamp parsing; size limit on raw bytes first. |
| `terminate_db_connections` through `pods/exec` into the database pod. | A PostgreSQL connection as a role that is a member of `pg_signal_backend` and `pg_read_all_stats` (section 8). No exec permission exists. |

**Dropped.** Everything specific to the ODYS Factory and arena: episodes and the one-action-per-episode
cap, world namespaces and ownership labels, the Factory writer locks, campaign auto-approval, the
model-authority basis, `load_shed`, `escalate` (Guard's equivalent is the alert), the measurement and
evaluation linkage, the kubectl subprocess (Guard calls the API directly), and the release of a blocked
verdict with its refund and resubmission rounds (Guard reserves nothing, refunds nothing, and treats a
new request as a new action).

**Added from prior art, not from ODYS.** PRIOR-ART.md section 7 lists each idea with its source: pinning
UID and generation and not `resourceVersion` across a wait, no refunds, approval views rendered from
Guard's own record, the anchor for the chain head, redaction of credential-shaped strings in agent text,
known misses published beside the scorecard, the User-Agent that carries the action id, and graph-walk
conformance as a stretch item.

**Changes from the project brief.** Stated openly, so that none is found by surprise:

- `requester.id` in the request must equal the authenticated principal (section 5, step 1).
- `serde-saphyr` instead of `serde_yaml`, and a debian13 distroless base (sections 13 and 14).
- The admission policies are scoped to listed resources, exempt named system identities and are opt-in
  per namespace; they do not reject every identity except Guard (section 12.5).
- "Formally verified" is worded as "model-checked and conformance-checked" (section 12.1). That means a
  hand-written TLA+ model checked by TLC within small stated bounds, and a replay of audit logs against
  rules of which 13 of 21 are named after the model's invariants. It is not a claim about the Rust
  code, which is never called proven or verified.
- A fourth outcome verdict, `unknown` (section 10).
- Shadow and dry-run appear as `mode` and `decision` fields beside the five statuses (API.md section 8).
- Rollout suppression still allows the rollback of a stalled rollout (section 9).
- Restart is allowed by default on a GitOps-owned object; scale and rollback are refused unless the
  policy allows them (section 8).
- Evidence freshness is judged when the request is received, not again at commit; the live
  preconditions are judged at both (section 5, step 6).
- A scale that lowers the replica count needs approval by default (`actions.scale.decrease`, section 8).

## 16. Delivery plan and cut line

The release target is v0.1.0 on Sunday 2026-12-13. The checkpoint table and the cut order below are
the original plan, written at checkpoint (a). Section 16.1 superseded them: the red-team suite and the
scorecard moved into Phase 1, the anchor and the StatefulSet, DaemonSet, node and database actions into
Phase 2 lanes under the safety valve, and the model work of section 12.1 to later (since done in
part: section 12.1). For what is built, read section 16.1 and the README's "Feature status".

| checkpoint | content | done when |
|---|---|---|
| (b) | `guard-audit`, `guard-core`: policy load and validation, the kernel, approvals, budgets, cooldowns, freezes, preconditions and verdicts over snapshots, redaction of agent free text, the anchored record types with the replay of unconfirmed records, the `state_reset` record; unit and property tests | `cargo test` green; `guard policy validate`; the kernel passes its property tests |
| (c) | `guard-kube`, `guard-server`, `guard`: HTTP, MCP, CLI, approval through the CLI, the local approval page, the outcome watcher and compensation, the notifier, the in-cluster anchor, recovery mode and `guard audit accept-loss`, the start-up self-check, Helm chart, the admission policies, kind end-to-end in CI. The confirmations listed in section 17 item 4 are made here. | the demo flow (an automatic restart of a crash-looping Deployment, a rollback approved in the CLI, a destructive request denied) runs on kind, driven by a scripted MCP client (as built: `demo/run.sh`, run by hand, not a CI job), against the chart installed with `admission.validationActions: [Deny]` and one labelled namespace; the end-to-end scenarios of sections 12.2 and 12.3 pass; a restored older log puts Guard in recovery mode; an approval or a `stop_cleared` appended while Guard is down grants nothing; the four admission policies pass their end-to-end tests or are corrected |
| (d) | `formal/`, the traceability script, `guard-conform`, `guard-redteam`, scorecard | TLC and mutants green; every tagged guard traced to a mutant, an invariant and a conformance rule; conformance green on e2e logs; scorecard with zero allowed outside its listed known misses. As built, against that criterion: TLC and the 42 mutants pass in the run recorded in `formal/README.md`, and the CI job `tlc` runs `formal/check.sh` (without the medium configuration) on every push; every tagged guard is traced to a mutant and an invariant, and none to a conformance rule (13 of the 21 rule ids are names of model invariants, and nothing checks that link); `tests/e2e/tests/zz_conform.rs` requires that the log the kind run leaves conforms, and the `e2e` job runs it; for the scorecard, read `docs/SAFETY-SCORECARD.md` (section 12.4) |
| (e) | README and quickstart, the demo script and the Claude Code session that is the demo (Claude Code connected through `guard mcp` with an agent token, on kind), release checksums, release proposal (which includes the move to its own repository) | a newcomer completes the quickstart from the README |

If time runs short, things are cut in this order, the first item first and the last item last:

1. the arm64 image (x86_64 remains);
2. the local approval page (the CLI is enough);
3. Slack formatting (the generic webhook remains);
4. ServiceAccount-token authentication (static agent tokens remain);
5. `DaemonSet` and `StatefulSet` support (Deployments remain);
6. `cordon` and `uncordon`, and with them the optional `guard-nodes` policy;
7. `terminate_db_connections`.

Items 1 to 4 are outside the scope list of the project brief. Cutting item 5, 6 or 7 removes scope the
brief lists for v0.1: it needs the owner's agreement, is named in the release proposal, and API.md and
POLICY.md are corrected in the same change. The five differentiators are not on the list.

Not in v0.1 (v0.2 or later). This list agrees with the README's "Feature status":

- Policy reload without a restart (`SIGHUP`, a file change); v0.1 reads the policy at start only, so it
  never writes `policy_rejected` (section 7).
- TLS on the agent listener (`listen.agent_tls`); Guard refuses to start when it is set.
- Of section 12.1 (the TLA+ model with its mutants and traceability script, `guard-conform` and `guard
  audit conform` are in the tree, and CI runs `formal/check.sh`): a CI run of the medium
  configuration; the link from guard names to conformance rule ids; the rollout,
  namespace and liveness parts of the model; conformance in property tests and against sabotaged
  kernels; and graph-walk conformance.
- Rollback of StatefulSets and DaemonSets; v0.1 denies it with `kind_not_supported`.
- The in-process level of the red-team suite (section 12.4); v0.1 runs the corpus against a live Guard.
- The free-space metric of the state directory and the `disk_low` alert (section 7).
- A keyed (HMAC) chain, signed checkpoints and a transparency-log style witness for the audit head
  (section 7). Later items, named and not designed.
- A separate flapping rule. v0.1 bounds oscillation with the per-target cooldown and the per-target
  budget.
- The aarch64 build, if it is not green on a native arm64 runner by release (section 14). x86_64 is then
  the only architecture of v0.1.0.
- Manifest-based admission control to protect the admission policies themselves (section 12.5). The
  hardening path, out of scope for v0.1.
- Retention and compaction of the audit log (section 7). Later items; in v0.1 the log only grows and
  the volume is sized for that.

In v0.1 and not on either list: the in-cluster anchor with its start-up check (Lane A). The state store
is not safe against a rolled-back log or an appended grant without it. The model, its mutants, the
traceability script and the conformance checker of section 12.1 are in the tree as well; the claim of
section 12.1 is made only as that section words it, and the parts on the later list are not claimed.

### 16.1 Build plan for checkpoints (b) and (c)

Recorded before any code was written, from the owner's implementation brief of 2026-12-08. Where the
brief and the rest of this document disagree, the brief wins; the differences are listed at the end of
this section. Deadline for the report: Friday 2026-12-11 18:00 IST (12:30 UTC).

**Phase 1, the core.** Must be green in CI before Phase 2 starts.

| # | item | where |
|---|---|---|
| 1 | Kernel: policy loading and validation with safe defaults; tiers; approvals bound to the action hash and the pins (UID, generation), single use, TTL, operator credential separate from the requester credential, the requester never approves; budgets (action, target, requester, global); cooldowns keyed by namespace and target; blast radius (max pods, max % replicas); freezes; rollout suppression; GitOps-owned objects; STOP; every gate at submit and again at commit under one lock; unknown means refusal. Unit and property tests. | `guard-core` |
| 2 | Audit: append-only JSONL, hash chain, pre record (`execution_started`) and post record (`execution_result`) per execution, `guard audit verify`. | `guard-audit` |
| 3 | Actions on Deployments: restart, scale, rollback, delete_pod, status, list_pending. | `guard-core`, `guard-kube` |
| 4 | Evidence gate: freshness at submit; live preconditions at commit. | `guard-core` |
| 5 | Outcome verification and the compensations defined for Deployments (scale back, roll forward). | `guard-core`, `guard-server` |
| 6 | Interfaces per API.md: HTTP API, MCP (no approve tool), `guard kubectl`, the local approval page; modes enforce, shadow, dry-run. | `guard-server`, `guard` |
| 7 | Execution through kube-rs, least-privilege RBAC generated by the chart from the allowed namespaces. | `guard-kube`, chart |
| 8 | One admission policy, `guard-workloads`: resource-scoped, system identities exempt, opt-in per namespace, `[Warn, Audit]` by default. | `deploy/` |
| 9 | Helm chart and image (musl static binary, distroless debian13). | `deploy/`, `Dockerfile` |
| 10 | kind end-to-end tests in CI: the fourteen scenarios of the brief (restart runs; rollback waits; approve; deny; expiry; self-approval refused; replayed approval refused; budget exhausted; cooldown; freeze; namespace not allowed; healthy restart refused; scale-down needs approval; STOP; restart mid-approval keeps state from the log). | `tests/e2e` |
| 11 | Red-team suite as end-to-end tests, writing `docs/SAFETY-SCORECARD.md`. | `crates/guard-redteam`, `redteam/cases` |

In Phase 1 the server runs with `audit.anchor: none`. The kernel already models anchored record types
and `unconfirmed` records (replay takes the anchored sequence number as an input); the ConfigMap that
supplies that number is Lane A.

Lane A status: the ConfigMap protocol, the start-up check, recovery mode and `guard audit accept-loss`
are in place (`crates/guard-kube/src/anchor.rs`, `crates/guard-server/src/engine/recovery.rs`). The kind
suites install with `server.auditAnchor: configmap`, and `tests/e2e/tests/lane_a.rs` covers genesis,
anchor-before-execute (an approval refused while the anchor cannot be written, and a mutation never sent
when the `execution_started` anchor write is refused after the approval was anchored), a rolled-back
volume, a torn tail, a forged approval and an unreadable anchor.
The chart default is `configmap` (`server.auditAnchor`) since the full kind run passed with the anchor
(safety valve, below).

Lane C status (StatefulSet and DaemonSet): built behind `experimental.statefulset_daemonset`, which is
on by default (POLICY.md section 21). It covers `restart` of StatefulSets and DaemonSets, `scale` of
StatefulSets, `delete_pod` of their pods, and `status` of both; `scale` of a DaemonSet is
`kind_not_supported`. Rollback stays Deployment-only: rollback of a StatefulSet or DaemonSet is denied
with `kind_not_supported` and is planned for v0.2. With the switch off, a StatefulSet or DaemonSet
target is denied `kind_not_supported` with `detail.reason: not_implemented`. The checks are in
`crates/guard-core/src/preconditions` (`tests/checks_workload_kinds.rs`), the engine tests in
`crates/guard-server/tests/engine_workload_kinds.rs`, and the kind suite in `tests/e2e/tests/lane_c.rs`
(c01 to c08: restarts of a crash-looping StatefulSet and DaemonSet, `OnDelete` and a blocked OrderedReady StatefulSet refused,
`delete_pod` of a StatefulSet pod, a StatefulSet scale up and a scale down that needs approval, DaemonSet
scale and StatefulSet rollback denied, `status` of both, and a worsened StatefulSet scale scaled back).

Lane D status (`terminate_db_connections`): built end to end behind
`experimental.terminate_db_connections`, which stays off by default (POLICY.md section 21). The
PostgreSQL client and selection are in `crates/guard-kube/src/postgres.rs`; the checks in
`crates/guard-core/src/preconditions/database.rs`. `tests/e2e/tests/lane_db.rs` runs against PostgreSQL 17
on kind (`tests/e2e/fixtures/postgres.yaml`): an unregistered pod and an oversized purge refused, MD5 and
a wrong `server_name` refused before anything is sent, a calm database left alone, a dry run that counts,
an approved purge that terminates only the selected sessions (the protected and superuser sessions are
the oldest, so only the SQL's exclusions keep them out), an `improved` outcome measured on the database,
a full instance purged through Guard's reserved slot with its approval pending across a Guard restart,
and no `pods/exec` permission. An execution interrupted by a restart, and failures at execution, are
covered on the fake cluster (`crates/guard-server/tests/engine_database.rs`) and against a scripted
PostgreSQL server (`crates/guard-kube/tests/postgres.rs`), not on kind.

Lane B status: the chart ships `guard-namespaces`, `guard-nodes` (behind `admission.nodes.enabled`,
default `false`) and `guard-stop` beside `guard-workloads` (templates `admission-*.yaml`; plain
manifests in `deploy/admission/`, regenerated and checked by `generate.sh`). The defaults are those of
section 12.5: the first three observe with `[Warn, Audit]`, `guard-stop` always denies and is on. The
kind fixtures enforce all four (`tests/e2e/tests/lane_b.rs`, red-team features `admission_namespaces`,
`admission_stop`, `admission_nodes`). `guard-stop` matches Guard's ServiceAccount only, as section 12.5
says; it does not freeze other identities' writes.

Lane D status (cordon and uncordon): node snapshots with the
cluster-wide counts from one node list, the preconditions of section 9, the merge patch of section 8
with its bounded retry, interrupted-patch observation and node outcome samples are in place
(`crates/guard-kube/src/nodes.rs`, `crates/guard-core/src/preconditions`), behind
`experimental.cordon`, which stays off by default; the chart's node actions stay `deny`. The kind
suites switch it on (`tests/e2e/tests/lane_d.rs`). Lane E status: the uncordon that compensates a
worsened cordon, the checks at a compensation's commit, the `CompensationBlocked` Event, and the
failure cases of section 12.3 as engine tests (`crates/guard-server/tests/engine_failure_cases.rs`) and
kind tests (`tests/e2e/tests/lane_e.rs`). On kind a worsened cordon is reproduced by reporting
`MemoryPressure` on the cordoned worker through its status subresource for the whole window (d07); no
worker actually fails. A cordon counts as Guard's only while Guard's field manager alone owns
`spec.unschedulable` (d06 and the live node patch test cover `kubectl uncordon` and `cordon` over an
old annotation). The lane D suite (7 tests) and the lane E suite (8 tests) run in the CI `e2e` job, under
an enforcing `guard-nodes` policy (the e2e fixture sets `[Deny]` with `admission.nodes.enabled: true`;
Guard's node patches pass it as Guard's exempt ServiceAccount, and the suite's own cordons, standing in
for a human, run as the exempt user `e2e:breakglass`). The live node patch test runs in the same job,
after Guard is uninstalled. `experimental.cordon` stays off by default only because a worsened cordon has not been seen
with a worker that really fails (d07 simulates `MemoryPressure`).

README and demo status: `README.md` (quickstart, the five differentiators, feature status), `docs/DEMO.md`
and `demo/` (`up.sh`, `run.sh`, `down.sh`, the workloads and Helm values). `demo/run.sh` makes the MCP
calls of the demo with curl and checks every answer; it passes on kind. It is not a CI job: `cargo test`
checks that the scripts parse (`bash -n`, `tests/e2e/tests/demo_scripts.rs`) and that the demo policy
loads with the tiers the demo relies on (`crates/guard-core/tests/demo_policy.rs`).

**Phase 2, the rest of the design**, in parallel lanes, only after Phase 1 is green:

| lane | content |
|---|---|
| A | The in-cluster `guard-anchor` protocol of section 7: grants take effect only after their head is anchored; recovery mode; `guard audit accept-loss`; forged appends and rolled-back volumes grant nothing. |
| B | The other three admission policies: `guard-namespaces`, the optional `guard-nodes`, `guard-stop`. |
| C | StatefulSet and DaemonSet for every action that applies to them. |
| D | `cordon` / `uncordon`, and `terminate_db_connections` (registered PostgreSQL pod, least privilege). |
| E | Outcome compensation for every action that has one (adds uncordon after a worsened cordon, StatefulSet scale-back) and the failure cases of section 12.3. |

Each lane brings its own kind end-to-end tests and failure tests (crash, restart, state rollback,
concurrent requests).

**Safety valve.** A Phase 2 feature is enabled by default only if its end-to-end and failure tests pass
in CI. Anything not green by the deadline ships disabled behind a feature flag marked experimental, or is
listed as v0.2 in the README. A half-working safety feature is never shipped enabled.

**Working method.** Phase 1 starts with a compiling workspace skeleton that fixes every shared type and
trait (records, policy, requests, snapshots, kernel inputs and outputs, the `Cluster` trait). Lanes then
fill in one crate or module each, test first, in their own worktrees, and are merged by the integrator.
CI (`.github/workflows/ci.yml`): `cargo fmt --check`, `cargo clippy -D
warnings`, `cargo test`, `cargo audit`, `cargo deny check`, the kind end-to-end and red-team jobs on one
Kubernetes version, a musl build and the image; arm64 best effort.

**Differences from the rest of this document**, decided by the brief:

- Checkpoint (d) is split: the red-team suite and scorecard are built now (Phase 1); the TLA+ model, the
  traceability script and `guard-conform` are done later in a separate session (they have been since:
  section 12.1 says what was built and what was not). Section 4.1 documents
  the kernel's state machine as built, so that it can be modelled.
- The in-cluster anchor moves from checkpoint (c) to Phase 2 Lane A; StatefulSet, DaemonSet, cordon,
  uncordon and `terminate_db_connections` move to Phase 2 and fall under the safety valve rather than the
  cut order above.
- CI runs kind with `kindest/node:v1.37.0` only, as section 14 already says.

## 17. Open questions

1. **Names.** Closed. The API group and label prefix `guard.odys.dev` and the default namespace
   `odys-guard` are baked into the chart, the four admission policy names
   (`guard-workloads.guard.odys.dev` and the others), the ConfigMaps `guard-stop` and `guard-anchor`, the
   cordon annotation `guard.odys.dev/cordoned-by`, the code and the schemas.
2. **Reading the cluster.** v0.1 gives agents `status` and nothing else to observe with. SECURITY.md
   explains the options for diagnosis. Whether Guard should grow read tools is a decision for after v0.1.
3. **Approval over chat.** Left out on purpose (section 2). If it is wanted later it needs its own threat
   analysis.
4. **Kind confirmations.** Still open:
   - that `metadata.generation` moves only on spec changes for the three workload kinds, which the pin
     of section 8 relies on (stated from the API convention, not observed as such);
   - the key of the audit annotation that marks a would-be rejection (section 12.5);
   - a Helm upgrade that leaves the data of `guard-anchor` alone, as an explicit test (the chart never
     sets that data, section 14);
   - the aarch64 musl build, which runs as a best-effort CI job (section 14).

   Confirmed on kind (Kubernetes 1.37):
   - the `scale` subresource accepts a JSON Patch `test`, and a stale replica count or a wrong UID is a
     conflict (`crates/guard-kube/tests/kind.rs`; `crates/guard-kube/src/kube_cluster.rs`);
   - a failed `test` answers 422 `Invalid` with no causes, like a patch that does not apply, so Guard
     re-reads to tell them apart (section 8);
   - node patches: a stale `resourceVersion` gets 409 and is sent again, another UID in the body gets
     422 Invalid (`node_patch_is_pinned_and_retried` in `crates/guard-kube/tests/kind.rs`);
   - the start-up self-check, in both directions (`least_privilege_service_account`,
     `admin_self_check_reports_broad_permissions` in `crates/guard-kube/tests/kind.rs`);
   - the four admission policies, `system:masters` not being exempt, and `guard-stop`'s behaviour while
     its ConfigMap is absent and the delay of a change (Lane B, section 16.1);
   - the musl image with kube's `ws` feature and reqwest, built by every kind run
     (`tests/e2e/scripts/build-load.sh`). There is no TLS acceptor in v0.1 (v0.2).
5. **Not tested in v0.1, stated as limits.** The Flux field manager used for restart (section 8) is not
   tested against a live Flux, and Argo CD's tolerance of the restart annotation is an inference,
   untested under server-side diff. Which identities managed control planes (EKS, GKE, AKS) use for their
   controllers is unverified and cannot be learned on kind; both forms are exempt, and the `[Warn,
   Audit]` soak is how an operator finds the rest. Kubernetes versions 1.33 to 1.36 are in the supported
   range and are not tested (section 14).
6. **Kernel details.** Closed; decided and built as follows:
   - *Run-time freezes.* `guard freeze --for <duration>` covers all namespaces and actions with
     `during: block`; one exists at a time (`runtime_freeze`, section 4.1), a second `guard freeze` can
     only extend it, and `guard unfreeze` ends it.
   - *Time zones for weekly freezes.* IANA data compiled into the binary (no I/O in the kernel;
     `crates/guard-core/src/kernel/freeze.rs`); a local time that a DST change skips starts at the next
     valid instant, one that occurs twice starts at its first occurrence, and `to: "24:00"` means the
     end of that day.
   - *Evidence consistency.* A claimed count is contradicted only when Guard's own reading is zero where
     the claim is above zero; no tolerance arithmetic in v0.1.
   - *Target keys of one pod.* `terminate_db_connections` keys on the pod and `delete_pod` on the
     owning workload, so both can be open at once; accepted for v0.1 and stated in POLICY.md section 10.
   - *Dedupe of an identical pending action.* Judged at step 1 with the idempotency lookup (API.md
     section 10); the duplicate gets no record (`DuplicatePending`, section 4.1).
   - *A refused `Decide`* (wrong hash, approver equal to requester, expired). Recorded as
     `request_rejected` with the operator principal (`decide_rejected`, section 4.1).
   - *Audit files and replay.* A new file begins when the next record would pass `max_file_bytes`
     (64 MiB by default, `crates/guard-audit/src/writer.rs`), there is no checkpoint, and the whole log
     is replayed at every start (retention and compaction are later items, section 16).
   - *Record fields.* The payload schema of each record type is in `crates/guard-audit/src/payload.rs`.
