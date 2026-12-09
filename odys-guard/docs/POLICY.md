# ODYS Guard policy

Status: v0.1 as built. Items marked v0.2 are not built. This document defines the policy file: every key, its default, its allowed range, and
what Guard does with it.

The policy is one YAML file. Guard validates it when it loads and refuses to run with a policy it does not
fully understand. With no policy file at all Guard runs the built-in defaults shown here, which allow
nothing to be changed: no requester is listed and no namespace is allowed.

Contents

1. [Principles](#1-principles)
2. [Minimal policy](#2-minimal-policy)
3. [Full schema with defaults](#3-full-schema-with-defaults)
4. [Modes](#4-modes)
5. [Namespaces and requesters](#5-namespaces-and-requesters)
6. [Tiers](#6-tiers)
7. [Evidence](#7-evidence)
8. [Approvals](#8-approvals)
9. [Budgets](#9-budgets)
10. [Cooldowns and one open action per target](#10-cooldowns-and-one-open-action-per-target)
11. [Blast radius](#11-blast-radius)
12. [Change freezes](#12-change-freezes)
13. [Rollout suppression](#13-rollout-suppression)
14. [GitOps-owned objects](#14-gitops-owned-objects)
15. [STOP](#15-stop)
16. [Outcome verification and compensation](#16-outcome-verification-and-compensation)
17. [Per-action settings](#17-per-action-settings)
18. [The envelope: limits a policy cannot loosen](#18-the-envelope-limits-a-policy-cannot-loosen)
19. [Loading, validation, reload](#19-loading-validation-reload)
20. [Evaluation order](#20-evaluation-order)
21. [Experimental features](#21-experimental-features)

---

## 1. Principles

- **Deny by default.** An action, namespace or requester the policy does not name is refused.
- **Safe with no configuration.** The defaults below are the built-in policy. They are chosen so that a
  first install can do no harm: no requester is listed, no namespace is allowed, destructive actions need
  a human, every mutating action needs evidence. The Helm chart's default policy differs in one way: it
  sets `actions.cordon.tier` and `actions.uncordon.tier` to `deny` (section 21).
- **Closed schema.** An unknown key at any depth is an error, and so is a duplicate key. A typo must never
  turn a limit off silently.
- **Plain YAML only.** The file is one YAML document of at most 1 MiB, nested at most 32 deep. Anchors,
  aliases, merge keys (`<<`) and application tags (`!foo`) are refused, and so are non-finite numbers.
  Only `true` and `false` are booleans: `yes`, `no`, `on` and `off` are strings and are refused where a
  boolean is expected. A `null` value for a key that has a default is refused: leave the key out to use
  its default.
- **An envelope the policy cannot leave.** A small set of limits is compiled into Guard (section 18). A
  policy can tighten them and cannot loosen them. Whoever can edit the policy still cannot make a
  rollback automatic or point Guard at `kube-system`.
- **No authority from the environment.** No environment variable or command-line flag raises what the
  policy allows. Flags and per-request options can only make Guard stricter (for example `--mode shadow`,
  or `options.dry_run` on a request).
- **Integers and durations only.** There are no floating-point values in the policy. Durations are an
  integer and a unit: `30s`, `10m`, `2h`, `1d`.

## 2. Minimal policy

This is enough for a first cluster. Everything not written takes its default.

```yaml
apiVersion: guard.odys.dev/v1alpha1
kind: Policy
namespaces:
  allow: [shop]
requesters:
  - id: "agent:claude-code"
```

With it, `agent:claude-code` can restart a workload or evict a pod in `shop` without approval when the
target is actually unhealthy, and scale up within bounds. A scale that lowers the replica count or a
rollback waits for an operator. `cordon`, `uncordon` and `terminate_db_connections` are refused as not
available (`detail.reason: not_implemented`, section 21) until `experimental.cordon` or
`experimental.terminate_db_connections` is set. With the switch on, a node cordon waits for an
operator and an uncordon of a node Guard itself cordoned does not; a database connection purge needs an
instance registered under `databases` and then waits for an operator too. Everything else is denied.

## 3. Full schema with defaults

```yaml
apiVersion: guard.odys.dev/v1alpha1
kind: Policy
metadata:
  name: default                 # label only; appears in the audit log

mode: enforce                   # enforce | shadow | dry_run            (section 4)

namespaces:
  allow: []                     # exact namespace names; empty allows no namespaced action
                                # always denied, whatever is listed: kube-system, kube-public,
                                # kube-node-lease, and Guard's own namespace

requesters: []                  # principals that may submit actions     (section 5)
# - id: "agent:claude-code"     # required; "agent:<name>" or "sa:<namespace>:<name>"
#   actions: ["*"]              # default: every action the policy enables
#   namespaces: ["*"]           # default: every allowed namespace
#   always_require_approval: false   # true: every mutating action from this requester needs approval
#   budget: { capacity: 5, refill_every: 10m }   # overrides budgets.per_requester for this requester

evidence:                       # section 7
  required: true                # mutating actions must carry evidence with at least one signal
  max_age: 5m                   # oldest acceptable observed_at
  clock_skew: 30s               # how far in the future a timestamp may be; also the start-up clock check
  on_contradiction: block       # block | require_approval, when a checkable signal disagrees with the cluster

approvals:                      # section 8
  ttl: 15m                      # an undecided request expires after this
  max_pending_per_requester: 3
  max_pending_total: 20

budgets:                        # token buckets, section 9
  global:        { capacity: 10, refill_every: 6m }
  per_requester: { capacity: 5,  refill_every: 10m }
  per_target:    { capacity: 2,  refill_every: 30m }
  # per-action buckets are under actions.<name>.budget

cooldowns:                      # section 10
  global: 0s                    # between any two started actions in the cluster
  namespace: 1m                 # between any two started actions in one namespace
  # per-target cooldowns are under actions.<name>.cooldown

blast_radius:                   # section 11
  window: 1h
  max_targets_per_namespace: 3  # distinct workloads acted on in one namespace inside the window
  max_pods_per_namespace: 30    # pods affected in one namespace inside the window

rollout:                        # section 13
  suppress: true
  settle: 2m                    # also wait this long after a rollout completes

gitops:                         # section 14
  detect: [argocd, flux]        # which built-in ownership signals to look for
  extra_markers: []             # more markers, for example for Argo CD label tracking; with
                                # detect: [] and no extra markers, detection is off
  # - label: app.kubernetes.io/instance
  # - annotation: example.com/managed-by

freezes: []                     # section 12
# - name: weekend
#   weekly: { days: [sat, sun], from: "00:00", to: "24:00", timezone: "Europe/Paris" }
#   namespaces: ["*"]
#   actions: ["*"]
#   during: block               # block | require_approval
# - name: peak-sale
#   from: "2026-11-27T00:00:00Z"
#   to:   "2026-11-30T00:00:00Z"

stop:                           # section 15
  configmap: guard-stop         # a ConfigMap of this name in Guard's namespace engages STOP by existing;
                                # a human creates it, Guard only reads it

outcome:                        # section 16
  window: 3m                    # how long Guard watches the target after executing
  compensate: auto              # auto | off
  # actions.<name>.outcome overrides either value for one action; an action that sets none inherits

nodes:
  max_cordoned: 1               # nodes cordoned by Guard at the same time
  min_schedulable: 2            # a cordon must leave at least this many schedulable worker nodes
  allow_control_plane: false

databases: []                   # PostgreSQL instances terminate_db_connections may act on
# - name: orders
#   namespace: shop
#   pod: orders-postgres-0
#   port: 5432
#   credentials: orders         # mounted into Guard at /etc/guard/db/orders/{username,password} and an
#                               # optional dbname (default postgres) by the chart's databaseCredentials;
#                               # Guard refuses to start when a registered entry's files are missing. The
#                               # role is a member of pg_signal_backend and pg_read_all_stats and is not a
#                               # superuser (SECURITY.md section 4); on PostgreSQL 16+ also of
#                               # pg_use_reserved_connections, with reserved_connections >= 1 on the
#                               # server, or Guard cannot connect to a full instance (API.md section 6)
#   tls: require                # require (default) | disable. require verifies the server certificate chain
#                               # against the CA file mounted beside the credentials
#                               # (/etc/guard/db/orders/ca.crt) and the name in server_name; an entry with
#                               # require and no server_name is refused at load, and Guard refuses to start
#                               # when the CA file is missing. disable must
#                               # be written explicitly and logs a warning at load (for a plain-text
#                               # in-cluster instance)
#   server_name: orders-postgres.shop.svc   # the name the server certificate must carry; required with
#                               # tls: require
#   saturation_percent: 80      # act only when connections >= ceil(max_connections * this / 100), with
#                               # connections the client backends other than Guard's own, measured by Guard
#   max_terminate: 20
#   protected_users: []         # roles whose backends are never terminated (nor superusers', nor Guard's)

actions:                        # section 17
  restart:
    tier: auto                  # auto | approval | deny
    kinds: [Deployment, StatefulSet, DaemonSet]
    when_healthy: block         # block | require_approval
    gitops_owned: allow         # allow | require_approval | deny       (section 14)
    max_pods: 20                # refuse to restart a workload with more replicas than this
    cooldown: 10m               # per target
    budget: { capacity: 3, refill_every: 10m }
    # outcome: not set, so the top-level outcome.window applies

  scale:
    tier: auto
    kinds: [Deployment, StatefulSet]
    bounds:
      min_replicas: 1
      max_replicas: 20
      max_step: 5               # largest change in replicas in one action
      max_step_percent: 100     # and at most this share of the current replicas (rounded up)
      allow_zero: false
    when_hpa: block             # block | require_approval
    decrease: require_approval  # allow | require_approval | deny; a scale that lowers the replica count
    gitops_owned: deny
    cooldown: 5m
    budget: { capacity: 3, refill_every: 10m }
    # outcome: not set, so the top-level outcome.window and outcome.compensate apply

  rollback:
    tier: approval              # floor: cannot be auto
    kinds: [Deployment]
    gitops_owned: deny
    max_pods: 30
    cooldown: 30m
    budget: { capacity: 1, refill_every: 30m }
    outcome: { window: 5m }     # compensate not set: inherits outcome.compensate

  delete_pod:
    tier: auto
    when_healthy: block
    unmanaged_pods: deny        # deny | require_approval
    evict: true                 # use the Eviction API so PodDisruptionBudgets are enforced by the API server;
                                # false deletes directly and needs the delete verb on pods (section 17)
    max_percent_of_owner: 34    # pods of one workload disrupted inside blast_radius.window, rounded up
    cooldown: 2m                # per owning workload, as are the per-target budget and the
                                # one-open-action rule for this action (section 10)
    budget: { capacity: 5, refill_every: 5m }
    # outcome: not set, so the top-level outcome.window applies

  cordon:
    tier: approval
    cooldown: 0s
    budget: { capacity: 2, refill_every: 30m }
    outcome: { window: 2m }     # compensate not set: inherits outcome.compensate

  uncordon:
    tier: auto
    only_guard_cordoned: true   # a node cordoned by someone else needs approval (Guard's annotation
                                # counts only while Guard's field manager owns spec.unschedulable)
    cooldown: 0s
    budget: { capacity: 2, refill_every: 30m }

  terminate_db_connections:
    tier: approval              # floor: cannot be auto
    cooldown: 15m
    budget: { capacity: 1, refill_every: 30m }
    outcome: { window: 2m }

  status:
    tier: auto                  # read-only; auto | deny
  list_pending:
    tier: auto                  # read-only; auto | deny

experimental:                   # section 21
  statefulset_daemonset: true
  cordon: false
  terminate_db_connections: false
```

## 4. Modes

| mode | evaluates policy and live preconditions | asks for approval | changes the cluster | consumes budgets and cooldowns |
|---|---|---|---|---|
| `enforce` | yes | yes | yes | yes |
| `shadow` | yes | no | no | no |
| `dry_run` | yes, and sends the change to the API server with `dryRun=All` | no | no | no |

`shadow` is for adoption: run Guard beside your existing tooling, read what it would have decided, tune
the policy. Every shadow decision is in the audit log with `decision` set to what enforce mode would have
done.

`dry_run` adds a server-side dry run, which also exercises Guard's RBAC and the cluster's admission
policies without persisting anything. `terminate_db_connections` is not an API server request: its dry
run sends nothing that changes the database and reports only the count of backends it would select
(API.md section 8).

The mode can be made stricter at run time with `guard serve --mode shadow` or per request with
`options.dry_run`. Strictness order: `enforce` < `dry_run` < `shadow`. Nothing outside the policy file can
move the mode towards `enforce`.

## 5. Namespaces and requesters

**Namespaces.** `namespaces.allow` is a list of exact names. There are no patterns and no label
selectors in v0.1, for one reason: Guard's Kubernetes permissions are RoleBindings created per namespace
by the Helm chart from the same list, so the allow-list is enforced twice, once by Guard and once by RBAC.
A namespace missing from the list is `denied` with `namespace_not_allowed`. The four system namespaces are
`denied` with `namespace_protected` even if listed, and listing one is a validation error.

Guard also reads the namespace before acting: one that does not exist or is being deleted blocks the
action.

**Requesters.** A principal must be listed to submit anything. `actions` and `namespaces` narrow what it
may ask for; they can never widen what the policy allows. A Node is cluster-scoped, so `cordon` and
`uncordon` are in a requester's scope only when its `namespaces` is `["*"]` (the default); a requester
limited to some namespaces is `denied` with `requester_not_permitted` for any node action, whatever its
`actions` list says. `always_require_approval: true` is the setting
for an agent you do not trust yet: everything it asks for waits for a human.

Credentials are not in the policy. Which token or ServiceAccount maps to which principal is server
configuration (see SECURITY.md), so the policy file contains no secrets and can be reviewed in the open.

## 6. Tiers

| tier | meaning |
|---|---|
| `auto` | Guard executes when every gate passes. |
| `approval` | Guard executes only after an operator approves this exact action. |
| `deny` | Guard never executes it. |

A tier can be raised for one request by other rules: `always_require_approval` on the requester,
`when_healthy: require_approval`, `gitops_owned: require_approval`, `unmanaged_pods: require_approval`,
`when_hpa: require_approval`, `actions.scale.decrease: require_approval`,
`evidence.on_contradiction: require_approval`, a freeze with `during: require_approval`, or
`only_guard_cordoned`. Nothing lowers a tier for one request.

## 7. Evidence

`evidence.required: true` means a mutating request without evidence, or with an empty `signals` list, is
`denied` with `evidence_missing`. Freshness and consistency checks are described in API.md section 7;
section 20 says when each is judged.

Setting `required: false` is allowed. The key covers every action; there is no per-action evidence key.
Guard then accepts a request with no evidence; it still runs every live precondition, because those never
depended on the agent's claims.

`on_contradiction` decides what happens when a signal Guard can check does not match the cluster:
`block` (default; the request is `blocked` with `evidence_contradicted`), or `require_approval` to let a
human judge.

`clock_skew` is how far in the future a timestamp in the evidence may be. The clock check at start-up uses
the same value: if the newest audit record's timestamp is ahead of the wall clock by more than
`clock_skew`, Guard enters recovery mode (DESIGN.md section 7).

## 8. Approvals

- `ttl`: an undecided request becomes `blocked` with `approval_expired`.
- `max_pending_per_requester`, `max_pending_total`: a request that would exceed either is `blocked` with
  `pending_limit_reached`. This bounds approval fatigue: an agent cannot bury an operator in requests.
  The limits apply only to a request that would open an approval (stage 5 in section 20).
- An identical action already pending (same principal, same action hash) returns the existing request,
  whatever idempotency key the new request carries.
- A request is opened for approval only when every other gate passes at that moment. An operator is not
  asked to approve something that a cooldown, budget, freeze or precondition already blocks.
- Nothing is reserved while a request waits: no budget token and no cooldown slot. Another action can use
  the budget in the meantime. Every gate is decided again at execution (stage 6 in section 20; evidence
  freshness is the exception stated there), and the approval views show the live gate state next to the
  request, for example "would be blocked now by `cooldown_active`". (The target itself stays
  `target_busy` for other requests, section 10, for at most `ttl` per request; the requester can ask
  again.)
- An approval authorises one execution. It is consumed in the audit record that starts the execution, the
  same record that debits the budgets, and it is spent even if the API server then rejects the call.
- An approved action that fails the re-check at execution is closed (`blocked` or `denied` with the
  reason), no budget token is taken, no cooldown starts, and the approval cannot be used again because it
  is bound to that action id. A new request needs a new approval.

There is no auto-approval setting. `tier: auto` is how an action is made automatic; an action whose floor
is `approval` cannot be made automatic by any key in this file.

## 9. Budgets

A budget is a token bucket with integer arithmetic:

- it holds at most `capacity` tokens and starts full;
- it gains one token every `refill_every`;
- an action whose execution starts takes one token from each of four buckets: its action bucket
  (`actions.<name>.budget`), the target's bucket (`budgets.per_target`, keyed by namespace, kind and
  name; for `delete_pod` the key is the workload that owns the pod, section 10), the requester's bucket
  (`budgets.per_requester`) and `budgets.global`;
- if any of the four is empty the action is `blocked` with `budget_exhausted`, `detail.scope` says which,
  and `retry_after_seconds` says when a token arrives.

The refill rule is exact, so that every implementation computes the same level. A bucket stores a level
and the time of its last refill step. At time `now`: `n = floor((now - last) / refill_every)`,
`level = min(capacity, level + n)`, and `last = last + n × refill_every`, or `now` when the bucket is then
full. A bucket that has never been debited is full. On a reload the level is clamped to the new `capacity`
and never raised, and the new `refill_every` applies from the last refill step.

Tokens are taken at the moment execution starts, in the same audit record that starts it. Requests that
are denied or blocked take none, so an agent cannot spend another agent's budget by sending requests that
fail. A request waiting for approval holds none either (section 8). (A separate request rate limit
protects Guard itself; see API.md.)

There are no refunds. Once that record is written the tokens are never returned, whatever the API server
then answers: an action that ends `failed` keeps its debit, and its cooldown stands (section 10). A bucket
level rises only through refill. (The one exception is an operator's `guard audit accept-loss`, which
forgets whatever the lost tail of the log held, debits and cooldowns included; DESIGN.md section 7.) The
reason: after a timeout or a 5xx answer Guard cannot know that
nothing changed, and a refund would let requests that keep failing at the API server repeat without limit.

A compensating action (section 16) takes no tokens: it was authorised together with the action it undoes.

Read actions do not use budgets.

## 10. Cooldowns and one open action per target

- `actions.<name>.cooldown`: minimum time between two started actions on the same target (namespace,
  kind, name), whatever the two actions are; the cooldown of the earlier action applies (compensations
  excepted, section 16).
- `cooldowns.namespace`: minimum time between any two started actions in one namespace. A `Node` action
  has no namespace cooldown.
- `cooldowns.global`: minimum time between any two started actions.

A request inside a cooldown is `blocked` with `cooldown_active`. The duration is the one in the policy in
force when the later request is judged.

A cooldown starts when execution starts, in the same audit record as the budget debit, and like the debit
it stands if the action then ends `failed`. A request waiting for approval starts none.

Independently of cooldowns, a target has at most one open action. While an action on a target is awaiting
approval, executing, being verified or being compensated, another mutating request for the same target is
`blocked` with `target_busy`. This keeps the outcome verdict attributable to one action and keeps a
compensation from colliding with a new change.

For `delete_pod` the target key is the workload that owns the pod, not the pod, whose name changes with
every replacement. The owning workload is the top-level controller reached by following controller
ownerReferences: a Deployment (through its ReplicaSet), a StatefulSet, a DaemonSet, or a bare ReplicaSet.
The per-target cooldown, the per-target budget (section 9) and the one-open-action rule all use that key,
so evictions of different pods of one workload count against the same limits. Sharing the key with the
workload is intended: an open restart or scale of the workload makes a `delete_pod` of its pods
`target_busy`, and the workload's cooldown applies. An unmanaged pod (section 17), where
`unmanaged_pods: require_approval` lets the request through, is its own key.
`terminate_db_connections` keys on the registered database pod itself, so it and a `delete_pod` of that pod,
which keys on the owning workload, can be open at the same time; this is accepted for v0.1 (DESIGN.md
section 17).

Guard v0.1 has no separate flapping rule. Oscillation on one target (scale up, then down, then up again;
cordon, then uncordon) is bounded by the per-target cooldown and the per-target budget
(`budgets.per_target`: by default 2 tokens, one refilled every 30 minutes). Both count every action on the
target whatever its direction. Where the per-target cooldown is `0s`, as it is for `cordon` and `uncordon`
by default, the per-target budget alone is the bound. A rule that looks at direction reversal is a later
item.

## 11. Blast radius

Per action:

- `max_pods` (restart, rollback): the workload's current replica count must not exceed it.
- `bounds` (scale): absolute limits and the largest step, as a count and as a share of current replicas.
- `max_percent_of_owner` (delete_pod): pods of one workload disrupted inside the window.
- `nodes.*` (cordon): how many nodes may be cordoned by Guard and how many must stay schedulable. A
  schedulable worker is a node that is Ready, not cordoned, not a control-plane node (by the
  `node-role.kubernetes.io/control-plane` or `master` label or taint) and carries no `NoSchedule` or
  `NoExecute` taint, since general workloads cannot land on a tainted node. Tolerations are not
  considered: a node tainted for one team does not count, even for that team's pods.
- `databases[].max_terminate`: the largest `max_connections` a request may carry. When more backends match
  than `max_connections`, Guard terminates at most that many, longest-running first.

Per namespace, over `blast_radius.window`: the number of distinct workloads acted on and the number of
pods affected. This is the limit that stops an agent from walking through a namespace one deployment at a
time while staying inside every per-target rule. Pods affected are the current replicas for a restart or a
rollback, the absolute change in replicas for a scale, and one for a `delete_pod`. Every start counts,
failed ones included; compensations do not count.

A parameter outside a declared bound is `denied` with `param_out_of_bounds` (API.md section 8): a
`replicas` value outside `bounds`, and a `max_connections` above `databases[].max_terminate`. Exceeding
any of the other limits is `blocked` with `blast_radius_exceeded` and `rule` naming the key, with
`retry_after_seconds` where the window gives one. It is `blocked` and not `denied` because each of them
depends on the window or on current state.

The per-action and the per-namespace limits both apply to every action, and the smaller one decides. The
default `max_pods` values (restart 20, rollback 30) are within the default `max_pods_per_namespace` (30);
a `max_pods` set above `max_pods_per_namespace` is never reached.

A restart or a rollback replaces pods at the pace of the workload's own rollout strategy.
PodDisruptionBudgets do not limit a rolling update (they govern evictions), and Guard makes no budget
check for either action; `max_pods` and the per-namespace limits are the bounds.

PodDisruptionBudget headroom is checked for `delete_pod` (section 17) and for a scale down. A scale down
that would take ready pods below what a matching budget requires is `blocked` with `pdb_no_headroom`. The
check applies to a budget with an absolute `minAvailable`; a budget written as `maxUnavailable` or as a
percentage follows the replica count, so a scale does not violate it (DESIGN.md section 9). This is
Guard's own check: the API server applies no budget to a scale. As for `delete_pod`, a budget whose
status is stale or reports a sync failure gives `precondition_unknown`, and no policy key relaxes the
check.

## 12. Change freezes

A freeze is a time window in which matching mutating actions do not run.

- `weekly`: days, local `from` and `to` times, and an IANA `timezone`.
- `from` / `to`: absolute RFC 3339 instants.
- `namespaces`, `actions`: what the freeze covers; `["*"]` by default.
- `during`: `block` (default) or `require_approval`.

Rules checked at load:

- A freeze has either `weekly` or `from` and `to`, never both and never neither. With `from`/`to`, both
  are required and `to` must be later than `from`.
- `weekly.days` must not be empty or repeat a day. Times are `"HH:MM"`; `24:00` is accepted for `to`
  only. `to` must be later than `from` on the same day, so a window that crosses midnight is written as
  two freezes. The `timezone` must be in the time zone data compiled into Guard.
- `actions` must not name the read actions `status` or `list_pending`: a freeze applies to mutating
  actions only.
- Freeze `name`s are unique.
An operator can also start a freeze at run time with `guard freeze --for 2h -m "reason"` and end it with
`guard unfreeze`. Run-time freezes are recorded in the audit log and survive restarts.

A freeze is checked when a request arrives and again at the moment of execution, so an action approved
just before a `block` freeze begins does not run inside it (a freeze with `during: require_approval` is
met by the approval the action already has, section 20). Compensating actions are exempt: undoing a
change that made things worse restores the state the freeze is meant to protect.

## 13. Rollout suppression

With `rollout.suppress: true` Guard reads the rollout state of the target and:

- blocks `restart`, `scale` and `delete_pod` while a rollout is in progress, and for `settle` after it
  completes (`rollout_in_progress`). For `delete_pod` the rollout is that of the workload that owns the
  pod, so a pod of a Deployment whose rollout is stalled cannot be deleted through Guard; `rollback` is the
  action for that case. A StatefulSet or DaemonSet has no rollback in Guard and its controller waits for
  a pod that is not healthy without limit, so a stalled rollout of one of those does not hold the
  `delete_pod` of a pod that is not healthy (a healthy pod stays held);
- blocks `rollback` while a rollout is progressing normally, and allows it when the rollout is stalled or
  failed, or when the workload is stable but unhealthy. Rolling back is what a stalled rollout calls for.

A StatefulSet or DaemonSet has no `Progressing` condition and no progress deadline, so Guard derives its
rollout state from the counts its controller publishes. The rollout is complete when the controller has
observed the current generation and every pod it would update carries the current template
(`updatedReplicas` covers the replicas above the partition, and no surplus pod is left; for a DaemonSet
`updatedNumberScheduled` equals `desiredNumberScheduled`), whether or not the pods are ready: pods that
crash after the update are an unhealthy workload, not a rollout in progress. An update still pending is
in progress, or stalled when a pod the controller waits for is crash-looping: a pod on the update
revision (StatefulSet pods carry it in the label `controller-revision-hash`, compared with
`status.updateRevision`; DaemonSet pods in `pod-template-generation`, compared with the annotation
`deprecated.daemonset.template.generation`), or with OrderedReady any pod, since that controller acts on
no pod while one is not ready. Both controllers wait for such a pod without limit. A crash-looping pod
still on an older revision of a Parallel StatefulSet or a DaemonSet is one the controller replaces, so the
rollout stays in progress; a pod whose revision Guard cannot read counts as not updated. Update strategy
`OnDelete` never rolls by itself and counts as complete. Neither kind records when a rollout completed;
for `settle` Guard takes the creation time of the workload's newest pod (the last thing a rollout does is
replace a pod). A workload that wants no pod and has none has nothing to settle; one that wants pods and
has none has an unknown completion time (`precondition_unknown` while `settle` is above zero).

A paused Deployment is a separate case with no policy key. When the target has `spec.paused: true`,
`restart` and `rollback` are `blocked` with `target_paused`, whatever `rollout.suppress` says: a template
change does not roll out while the Deployment is paused, so the action would do nothing until someone
resumed it. `kubectl` refuses both on a paused Deployment as well. For the same reason a `restart` of a
StatefulSet or DaemonSet that its controller would not roll out now (`OnDelete`, a partition at or above
the replicas, an OrderedReady StatefulSet with a pod not ready) is `blocked` with `target_paused` and a
`detail.reason` (API.md section 6).

## 14. GitOps-owned objects

Guard recognises objects managed by Argo CD or Flux from their tracking labels and annotations and from
their field managers. `actions.<name>.gitops_owned` then decides: `allow`, `require_approval` or `deny`.
With `deny` the request is `denied` with the reason `gitops_owned`. The value is named `deny` because
waiting does not change who owns the object; `block` is the value of the settings whose refusal is a
`blocked` status (`when_healthy`, `when_hpa`, `evidence.on_contradiction`, freezes).

**Detection.** `gitops.detect` selects the built-in signals. An object counts as GitOps-owned when it
carries any signal of a listed tool:

| `detect` entry | signals |
|---|---|
| `argocd` | the annotation `argocd.argoproj.io/tracking-id`, when the id names the object it sits on (annotation tracking is the default since Argo CD 3.0; a copied object carrying another object's id does not count); the field manager `argocd-controller`, which is present only when Argo CD syncs with server-side apply |
| `flux` | the label `kustomize.toolkit.fluxcd.io/name` or `helm.toolkit.fluxcd.io/name`; the field manager `kustomize-controller` |

The label `app.kubernetes.io/instance` alone is not a signal. Helm charts set it on every release, so it
does not show that a GitOps controller manages the object. Argo CD's older label tracking (its default
before 3.0) writes only that label, or the key set with `application.instanceLabelKey`, so a cluster that
still uses it needs `gitops.extra_markers`:

```yaml
gitops:
  extra_markers:
    - label: app.kubernetes.io/instance
```

`extra_markers` is a list, empty by default. Each entry is one `label` key or one `annotation` key; an
object that carries the key, with any value, counts as GitOps-owned. The key must be a valid Kubernetes
label or annotation key. With the entry above every object whose Helm chart sets that label counts as
owned, whether or not Argo CD manages it, which errs on the strict side. An extra marker does not say
which tool owns the object, so the Flux rule for restart below applies only to objects that carry Flux's
own signals.

Detection reads markers on the object and nothing else. An object managed by a tool or a tracking method
that leaves none of these markers is not recognised, and Guard treats it as not GitOps-owned.

**Defaults for scale and rollback.** Both are `deny` on GitOps-owned objects, because the controller
reverts a change to a field the repository defines, and the cluster disagrees with the repository in the
meantime. Argo CD with self-heal reverts it in about 5 seconds; without self-heal the change stays until
the next sync. A Flux Kustomization reverts it at its next reconcile interval, which is minutes; a Flux
HelmRelease reverts it only with drift detection enabled, and otherwise at the next Helm upgrade.

**Default for restart.** `restart` is allowed, with a caveat. Among the shipped defaults this one acts on
a GitOps-owned object without the operator allowing it, while scale and rollback are refused unless the
policy allows them; DESIGN.md lists it among the changes from the project brief. A restart sets one
pod-template annotation, `kubectl.kubernetes.io/restartedAt`, which the repository does not define. The
two tools treat it differently:

- Argo CD tolerates the annotation, by inference: it ships its own restart action, which sets the same
  annotation. This is untested under server-side diff.
- Flux removes the annotation at its next reconcile, which causes a second rollout, when the write came
  from a field manager Flux takes over (`kubectl` is one of them). Flux documents the field manager
  `flux-client-side-apply` as preserved.

So on a target detected as Flux-owned (which needs `flux` in `gitops.detect`) Guard will send the restart
patch with the field manager `flux-client-side-apply`. Every other Kubernetes write Guard makes uses the
field manager `odys-guard`.

The limit of this default: it is not tested against a live Flux in v0.1, and an operator who set Flux's
`--override-manager` flag can still see a second rolling restart. If that is unacceptable, set
`actions.restart.gitops_owned: deny`.

## 15. STOP

STOP is a latch. While it is set, no mutating action starts: new requests are `blocked` with
`stop_engaged`, pending approvals cannot execute, and compensations do not run (an alert is raised
instead).

It can be set two ways, either of which is enough:

- `guard stop -m "reason"`, which sets the latch inside Guard;
- creating the ConfigMap named by `stop.configmap` in Guard's namespace
  (`kubectl -n odys-guard create configmap guard-stop`), which works even if Guard is unreachable.

The ConfigMap's existence is the signal; its content is ignored. A human creates it. Guard's
ServiceAccount holds only `get` on that one name, so Guard can read the signal and can neither create nor
remove it, and `guard stop` does not create it.

Guard reads STOP twice for every action: when the request is submitted (stage 3 in section 20) and again
under its action lock immediately before the change (stage 6). Both times it reads its own latch and sends
a `get` for the ConfigMap; nothing is cached.

An unreadable ConfigMap counts as STOP engaged. Any answer to that read other than found or not found (an
API error, a timeout, a 403 because `stop.configmap` and the chart's Role name different ConfigMaps) is
`blocked` with `stop_engaged` and `detail.reason: stop_unreadable`.

`guard stop` waits for the same action lock as an execution. The time an action can hold that lock is
bounded (snapshot 5 seconds, anchor write 5 seconds, executor 15 seconds; DESIGN.md section 8), so
`guard stop` obtains it within about half a minute in the worst case. An action whose request is already
in flight holds it for at most its executor timeout, 15 seconds for all its attempts. A STOP set then
takes effect after that one request; the request already sent is not recalled.

The same ConfigMap also holds STOP at the API server. It is the parameter of an admission policy shipped
with Guard (`guard-stop.guard.odys.dev`, policy 4 in SECURITY.md section 6.2). While the ConfigMap exists,
the API server refuses every write that Guard's own ServiceAccount attempts on the resources that policy
matches: the workload resources Guard acts on, pod evictions, and node updates. This holds in every
namespace Guard can write to, not only in namespaces labelled as protected, so a Guard that is hung,
faulty or compromised is stopped too. What to know about it:

- Evictions are always covered. Policy 4 matches CREATE on `pods/eviction` whatever the chart value
  `admission.matchEvictions` says, because Guard's own `delete_pod` is an eviction.
- Its binding is always `validationActions: [Deny]`, whatever the chart value
  `admission.validationActions` says for the other three policies. Policy 4 matches only Guard's own
  ServiceAccount, so there is nothing to observe first, and STOP at the API server must work on a fresh
  install.
- The refusal covers Kubernetes writes. `terminate_db_connections` is not one; only Guard's own latch
  stops it.
- A change of the ConfigMap shows at the API server after a short delay (it reads the parameter from a
  watch cache): on kind about 0.1 s both ways. While the ConfigMap is absent the binding allows
  (`parameterNotFoundAction: Allow`), node updates included.
- The chart value `admission.stop.enabled` (default `true`) installs the policy; with it `false`, or
  `admission.enabled` `false`, STOP is held only by Guard's own check.
- If the ConfigMap appears after Guard's read and before its write, the API server refuses the write and
  the action ends `failed` with `execution_forbidden` (API.md section 8).
- Anyone who may create ConfigMaps in Guard's namespace can engage STOP, and anyone who may delete them
  there can lift the API-server part. This is one more reason Guard's namespace is for administrators
  only (SECURITY.md section 9).
- The Helm chart writes the ConfigMap's name into Guard's Role and into the binding of that policy.
  `stop.configmap` must name the same ConfigMap as the chart.

Only an operator clears STOP: `guard resume` for the latch, and deleting the ConfigMap if it was created.
STOP stays engaged while either is set. Setting and clearing the latch are audit records, and in a cluster
both are anchored (DESIGN.md section 7): `guard stop` takes effect at once and retries its anchor write
until it succeeds, while `guard resume` fails with an error and leaves STOP set if the anchor cannot be
written. The ConfigMap is created and deleted outside Guard, so who did that is in the API server audit
log, not in Guard's. `guard audit accept-loss` also leaves Guard in STOP until an operator runs
`guard resume` (DESIGN.md section 7).

## 16. Outcome verification and compensation

After an action executes, Guard watches the target for `outcome.window` (per action where set) and records
one verdict: `improved`, `no_change`, `worsened`, or `unknown` when it could not observe the target for
the whole window or cannot attribute what it saw to the action (the reasons are listed in DESIGN.md
section 10).

On `worsened` Guard raises an alert and, with `compensate: auto`, runs the compensating action where one
exists:

| action | compensating action |
|---|---|
| scale | scale back to the previous replica count |
| rollback | roll forward to the revision it left |
| cordon | uncordon |
| restart, delete_pod, uncordon, terminate_db_connections | none; alert only |

A compensation is authorised together with its original action: the approval page and `guard show` state
it before anyone approves. It is not evaluated as a new request. Checked at its commit:

- STOP;
- the mode is still `enforce` (otherwise nothing is sent and an alert is raised);
- the namespace is still on the allow-list and the compensating action is not `tier: deny` under the
  current policy;
- the snapshot is complete (`precondition_unknown` otherwise);
- the object is as Guard left it (`target_changed` otherwise);
- the anchor (DESIGN.md section 7).

Not checked: the requester list, evidence, tier and approval, `actions.scale.decrease`, cooldowns,
budgets, freezes, the one-open-action rule against its own original, rollout suppression, `when_hpa`,
`gitops_owned`, PodDisruptionBudget headroom and blast radius. Its start debits no bucket, begins no
cooldown and is not counted in the blast-radius window. A compensation refused by any check is `blocked`
and the alert says a human must look. It is written to the audit log as its own action linked to the
original, and it happens at most once. The outcome of a compensation is recorded and never compensated
again. DESIGN.md section 10 has the mechanism.

`compensate: off` keeps the verdict and the alert and never acts.

## 17. Per-action settings

| key | actions | values | default |
|---|---|---|---|
| `tier` | all | `auto`, `approval`, `deny` (read actions: `auto`, `deny`) | see section 3 |
| `kinds` | restart, scale, rollback | subset of the kinds the action supports | all supported |
| `when_healthy` | restart, delete_pod | `block`, `require_approval` | `block` |
| `gitops_owned` | restart, scale, rollback | `allow`, `require_approval`, `deny` | restart `allow`; scale, rollback `deny` |
| `when_hpa` | scale | `block`, `require_approval` | `block` |
| `decrease` | scale | `allow`, `require_approval`, `deny` | `require_approval` |
| `bounds.*` | scale | integers | see section 3 |
| `max_pods` | restart, rollback | integer ≥ 1 | restart 20, rollback 30 |
| `unmanaged_pods` | delete_pod | `deny`, `require_approval` | `deny` |
| `evict` | delete_pod | boolean | `true` |
| `max_percent_of_owner` | delete_pod | 1 to 100 | 34 |
| `only_guard_cordoned` | uncordon | boolean | `true` |
| `cooldown` | mutating actions | duration | per action |
| `budget` | mutating actions | `{capacity, refill_every}` | per action |
| `outcome.window` | mutating actions | duration | `outcome.window`; rollback 5m, cordon 2m, terminate_db_connections 2m |
| `outcome.compensate` | scale, rollback, cordon | `auto`, `off` | `outcome.compensate` |

An action left out of `actions` keeps its defaults. To switch an action off, set `tier: deny`. A limit
set to zero is a validation error where zero would silently disable the action (for example
`max_pods: 0`); use `tier: deny` to say what you mean.

**`when_hpa` (scale).** The HorizontalPodAutoscaler controller re-syncs about every 15 seconds by default
and overrides a manual change to the replica count of its target at its next sync that computes a
different value (a scale down by the autoscaler is damped by its stabilisation window). A scale through
Guard on a target an autoscaler owns may therefore not last, so the default is `block` (`hpa_managed`).
With `require_approval` an operator can approve the scale, and the autoscaler can still override it at a
following sync.

**`decrease` (scale).** A scale whose `replicas` is below the current replica count needs a human by
default: no cluster signal says a healthy workload needs fewer replicas, and a wrong decrease removes
capacity. With `require_approval` the answer carries `approval_required` with
`rule: actions.scale.decrease`; `allow` leaves a decrease in the action's tier; `deny` refuses it. A scale
up stays in the action's tier (`auto` by default). It is not gated on the target's health: `bounds`,
`when_hpa`, `gitops_owned`, budgets and cooldowns are its limits. The automatic scale-back that
compensates a worsened scale up is not a new request and is not subject to this key (section 16). The key
has no entry in the envelope (section 18): it is a default an operator may set to `allow`.

**`unmanaged_pods` (delete_pod).** A pod is managed when it has an owning workload as section 10 defines
it. A pod owned by a Job, by anything else, or by nothing counts as unmanaged. With `deny`, the default,
the request is `denied` with `unmanaged_pod`; with `require_approval` an operator decides.

**`evict` (delete_pod).** With `evict: true`, the default, Guard uses the Eviction API, and the API server
enforces PodDisruptionBudgets. Guard checks first, and no policy key relaxes the check:

- a budget that covers the pod and has no headroom is `blocked` with `pdb_no_headroom`;
- Guard trusts a budget's headroom only when its `status.observedGeneration` equals its
  `metadata.generation` and it reports no sync failure; otherwise the answer is `precondition_unknown`;
- more than one budget matching the pod makes the Eviction API answer 500, so Guard refuses first:
  `precondition_unknown` with `detail.reason: multiple_pdbs`.

If the API server still answers 429 to the eviction, because the budget changed between Guard's read and
its request, nothing was changed and the action ends `failed` with `execution_error` and
`detail.reason: pdb_refused`; its budget tokens stay debited (section 9).

With `evict: false` Guard deletes the pod directly. The API server applies no PodDisruptionBudget to a
direct delete, so only Guard's own headroom check stands. Guard then needs the `delete` verb on `pods` in
the allowed namespaces, which the Helm chart grants only with this setting; with the default Guard cannot
delete a pod other than through an eviction.

## 18. The envelope: limits a policy cannot loosen

| setting | allowed | why |
|---|---|---|
| `actions.rollback.tier` | `approval` or `deny` | Changes what code is running. |
| `actions.terminate_db_connections.tier` | `approval` or `deny` | Kills client sessions. |
| `actions.status.tier`, `actions.list_pending.tier` | `auto` or `deny` | Reads have nothing to approve. |
| `namespaces.allow` | must not contain `kube-system`, `kube-public`, `kube-node-lease` or Guard's namespace | Guard must not operate on the control plane or on itself. |
| `nodes.allow_control_plane` | `true` additionally requires `actions.cordon.tier: approval` or `deny` (not `auto`) | |
| `approvals.ttl` | 1m to 24h | An approval must not stay usable indefinitely. |
| `approvals.max_pending_*` | 1 to 1000 | |
| `evidence.max_age` | 30s to 1h | |
| `evidence.clock_skew` | 0s to 2m | Also the tolerance of the start-up clock check (section 7). |
| `budgets.*.capacity`, `actions.*.budget.capacity` | 1 to 1000 | A bucket cannot be removed, only sized. |
| `*.refill_every` | 10s or more | |
| `outcome.window`, `actions.*.outcome.window` | 30s to 30m | Every action is verified. |
| `actions.scale.bounds.max_replicas` | 1 to 10000; `min_replicas` ≤ `max_replicas` | |
| `actions.scale.bounds.max_step_percent` | 1 to 1000 | |
| `actions.delete_pod` | `grace_period_seconds: 0` is not expressible | No force delete. |
| `mode` | flags and requests can only make it stricter | |

The envelope is deliberately small. It holds the rules that, if loosened, would make Guard's name untrue;
everything else is yours to set, within the validation rules of section 19.

## 19. Loading, validation, reload

- `guard policy validate <file> [--guard-namespace <ns>]` checks a policy and prints every problem with
  its path, for example `actions.scale.bounds.max_replica: unknown key (did you mean max_replicas?)`. It
  exits non-zero on any problem. Run it in CI for the repository that holds your policy. The
  protected-namespace check needs Guard's own namespace, which defaults to `odys-guard`: when Guard is
  installed elsewhere, pass the release namespace, or a policy that lists it passes validation and is
  then refused when Guard starts.
- `guard policy show --effective` prints the policy as JSON with every default filled in, except that the
  `experimental` block is left out when every switch has its default.
- `guard policy explain --action scale --namespace shop --requester agent:x` prints the effective limits
  for one case and which key each comes from. An action whose `experimental` switch is off shows as
  `tier: deny  (experimental.<switch> is off)`, and for `restart`, `scale` and `delete_pod` it says
  whether StatefulSet and DaemonSet targets are on (section 21).
- At start-up an invalid policy file is a configuration error: Guard exits non-zero, visibly. It does not
  enter recovery mode, which is only for the integrity of the audit log and its anchor (DESIGN.md
  section 7).
- v0.1 reads the policy file at start only. Reloading it in a running Guard (on a file change or
  `SIGHUP`, validating first and keeping the old policy when the new one is invalid) is planned for v0.2
  and not built. In the chart a policy change is a `helm upgrade`: the policy ConfigMap's checksum is on
  the pod template, so the upgrade starts a new Guard pod with the new policy. A new pod with an invalid
  policy exits at start (above), so run `guard policy validate` before the upgrade. "Reload" elsewhere in
  this document means such a start with a changed policy.
- A `policy_loaded` record is written at every start. It carries the effective policy in canonical form
  with its SHA-256 (the policy holds no secrets, section 5), so replay (and `guard audit
  conform`) judges each record under the policy in force at its sequence number (DESIGN.md section 7).
- Every decision record carries the SHA-256 of the policy it was made under. An action approved under one
  policy and executed after a policy change is evaluated again under the new one (stage 6 in section 20).
- Guard has no permission to write its own policy. In a cluster the policy is a ConfigMap that Guard's
  ServiceAccount can read through its volume mount and cannot modify.

Validation rules outside the envelope. Load also refuses:

- `metadata.name` and freeze names that are not 1 to 253 letters, digits, `.`, `-` and `_`;
  `stop.configmap` that is not a valid ConfigMap name.
- Requesters: an `id` listed twice; a requester `namespaces` entry that is not in `namespaces.allow`.
- Every selector (`namespaces`, `actions` and the like): an empty list, `"*"` together with other
  entries, an unknown name, or a name listed twice.
- `blast_radius.window` shorter than `1m`; `blast_radius.max_targets_per_namespace`,
  `blast_radius.max_pods_per_namespace` and `nodes.max_cordoned` below 1; a negative
  `nodes.min_schedulable`.
- `databases[]`: `port` outside 1 to 65535; `saturation_percent` outside 1 to 100; `max_terminate`
  below 1; a `namespace` that is not in `namespaces.allow`; a `name` or `credentials` that is not a DNS
  label; a `name` or a namespace and pod listed twice; `server_name` missing with `tls: require` or set
  with `tls: disable`; `protected_users` entries that are not 1 to 63 characters or repeat.

## 20. Evaluation order

Guard evaluates in a fixed order and reports every reason it finds at the first stage that refuses.

1. Request shape, size, authentication, `requester.id` (HTTP errors).
2. Static policy: known action, tier `deny`, kind, namespace, requester scope, parameters and the bounds
   that need no cluster state, evidence presence. Refusals here are `denied`.
3. STOP (Guard's own latch and a `get` of the STOP ConfigMap, section 15), then time and state Guard holds
   itself: freezes, evidence freshness, one open action per target, cooldowns, budgets. Refusals here are
   `blocked`.
4. Live cluster state: the namespace, the target, its health, rollout and paused state,
   PodDisruptionBudgets, autoscalers, GitOps ownership, the scale step limits and the scale direction
   (both need the current replica count), blast radius, evidence consistency. Refusals are `blocked` or
   `denied` as listed in API.md section 8. If Guard cannot read what it needs, it refuses
   (`precondition_unknown`).
5. Tier: `auto` continues; `approval`, or a rule that raised the request to approval (section 6), opens a
   request and waits. The pending limits are judged here, only for a request that would open an approval
   (`pending_limit_reached`, section 8).
6. At execution, immediately before the change and under Guard's single action lock: stages 2 to 4 again
   against the current policy and the current cluster (evidence freshness excepted, below), with the STOP
   latch and the STOP ConfigMap read again (section 15), the approval (present, unexpired, unused, bound
   to this action), then budgets are debited and the start is written to the audit log. In a cluster that
   record is anchored before the change is sent (DESIGN.md section 7). Nothing was held for the action
   before this point, and nothing is refunded after it (sections 8 and 9). A refusal here closes the
   action as `blocked` or `denied` with the reason, takes no token and starts no cooldown (section 8).

Stage 6 is the one that matters for safety. Stages 2 to 5 exist to answer early and to avoid asking a
human about something that cannot run.

The snapshot is read before the stages are judged; the stages order the decision and what is reported.
When one stage finds both kinds of reason the status is `denied`.

Evidence at stage 6. Evidence freshness (`max_age`, `clock_skew`) is judged once, at stage 3, against the
time the request was received. It is not judged again at stage 6, so an approval given inside
`approvals.ttl` is not voided by the age of the agent's evidence. Evidence presence and consistency with
live state are judged again at stage 6 against the fresh snapshot, with every live precondition. For an
automatic action submit and commit are seconds apart, so freshness is in effect judged at execution time;
for an approved action the human's decision replaces it.

Also at stage 6: the one-open-action rule ignores the action itself, and the pending
limits are not applied again. An approval covers every `require_approval` result, whichever rule raises
it; `block` and `deny` results still close the action. An automatic action whose stage 6 result is
`require_approval` (a freeze with `during: require_approval` began, a reload raised the tier) is closed
`blocked` with `approval_now_required` and never opens an approval by itself; the agent may submit again.

A compensation does not pass through these stages as a new request; section 16 lists what is checked at
its commit.

## 21. Experimental features

Actions added after the core each have a switch. A switch defaults to on only once the feature's
end-to-end and failure tests pass in CI on a real cluster; `cordon` stays off even so, because a worsened
cordon is only simulated on kind, never shown with a worker that really fails (DESIGN.md section 16.1). While a switch is off, Guard
refuses the action as if this build did not have it (`action_not_permitted` or `kind_not_supported`,
`detail.reason: not_implemented`), at submit and again at commit.

| switch | default | turns on |
|---|---|---|
| `statefulset_daemonset` | on | `restart` of StatefulSets and DaemonSets, `scale` of StatefulSets, and `delete_pod` of a pod either kind owns (`rollback` stays Deployment-only, API.md section 6; `status` of both kinds needs no switch) |
| `cordon` | off | `cordon` and `uncordon` |
| `terminate_db_connections` | off | `terminate_db_connections` |

A switch only opens the gate: the tier, the policy's `kinds` lists and every other check still
apply. A compensation is never refused because a switch was turned off after its original action
ran. Guard's permissions do follow the switch, though: in the chart, turning `cordon` off removes `patch`
on nodes, so an uncordon compensation still open at that moment is sent and refused by the API server
(`failed`, `execution_forbidden`), and the node stays cordoned until someone uncordons it. Turn `cordon`
off only after the audit log holds the outcome of every cordon Guard executed. The switches are part of the policy. `policy_loaded` records the `experimental` block only when a
switch differs from its default; a record without it means the defaults of the Guard that replays it.
Which features are still experimental in this release is listed in the README.

In a Helm install, three more things apply:

- The chart's default policy sets `actions.cordon.tier: deny` and `actions.uncordon.tier: deny`, and
  Helm merges your `policy:` values into it. Turning cordon on therefore takes
  `policy.experimental.cordon: true` and a tier other than `deny` for `cordon`, `uncordon` or both (for
  example `approval` and `auto`, the built-in tiers). The chart adds `patch` on nodes to Guard's
  ClusterRole only under the same condition.
- Node actions are in scope only for a requester whose `namespaces` is `["*"]` (section 5).
- `terminate_db_connections` also needs a `databases` entry and, for its `credentials` name, an entry in
  the chart's `databaseCredentials`; without it the chart fails to render.
