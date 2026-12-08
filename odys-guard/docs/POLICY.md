# ODYS Guard policy

Status: design, checkpoint (a). This document defines the policy file: every key, its default, its
allowed range, and what Guard does with it.

The policy is one YAML file. Guard validates it when it loads and refuses to run with a policy it does not
fully understand. With no policy file at all Guard runs the built-in defaults shown here, which allow
nothing to be changed until you list at least one namespace.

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

---

## 1. Principles

- **Deny by default.** An action, namespace or requester the policy does not name is refused.
- **Safe with no configuration.** The defaults below are the shipped policy. They are chosen so that a
  first install can do no harm: no namespace is allowed, destructive actions need a human, every mutating
  action needs evidence.
- **Closed schema.** An unknown key at any depth is an error, and so is a duplicate key. A typo must never
  turn a limit off silently.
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

With it, `agent:claude-code` can restart, scale (within bounds) and evict a pod in `shop` without
approval when the target is actually unhealthy; a rollback or a database connection purge waits for an
operator; everything else is denied.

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
  clock_skew: 30s               # how far in the future a timestamp may be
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
  global: 0s                    # between any two executed actions in the cluster
  namespace: 1m                 # between any two executed actions in one namespace
  # per-target cooldowns are under actions.<name>.cooldown

blast_radius:                   # section 11
  window: 1h
  max_targets_per_namespace: 3  # distinct workloads acted on in one namespace inside the window
  max_pods_per_namespace: 30    # pods affected in one namespace inside the window

rollout:                        # section 13
  suppress: true
  settle: 2m                    # also wait this long after a rollout completes

gitops:                         # section 14
  detect: [argocd, flux]        # which ownership markers to look for; [] disables detection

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
  configmap: guard-stop         # a ConfigMap of this name in Guard's namespace engages STOP

outcome:                        # section 16
  window: 3m                    # how long Guard watches the target after executing
  compensate: auto              # auto | off

nodes:
  max_cordoned: 1               # nodes cordoned by Guard at the same time
  min_schedulable: 2            # a cordon must leave at least this many schedulable worker nodes
  allow_control_plane: false

databases: []                   # PostgreSQL instances terminate_db_connections may act on
# - name: orders
#   namespace: shop
#   pod: orders-postgres-0
#   port: 5432
#   credentials: orders         # a credential mounted into Guard at /etc/guard/db/orders/{username,password}
#   tls: require                # require | prefer | disable
#   saturation_percent: 80      # act only when connections >= this share of max_connections
#   max_terminate: 20
#   protected_users: []         # roles whose backends are never terminated

actions:                        # section 17
  restart:
    tier: auto                  # auto | approval | deny
    kinds: [Deployment, StatefulSet, DaemonSet]
    when_healthy: block         # block | require_approval
    gitops_owned: allow         # allow | require_approval | block
    max_pods: 20                # refuse to restart a workload with more replicas than this
    cooldown: 10m               # per target
    budget: { capacity: 3, refill_every: 10m }
    outcome: { window: 3m }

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
    gitops_owned: block
    cooldown: 5m
    budget: { capacity: 3, refill_every: 10m }
    outcome: { window: 3m, compensate: auto }

  rollback:
    tier: approval              # floor: cannot be auto
    kinds: [Deployment]
    gitops_owned: block
    max_pods: 50
    cooldown: 30m
    budget: { capacity: 1, refill_every: 30m }
    outcome: { window: 5m, compensate: auto }

  delete_pod:
    tier: auto
    when_healthy: block
    unmanaged_pods: deny        # deny | require_approval
    evict: true                 # use the Eviction API so PodDisruptionBudgets are enforced by the API server
    max_percent_of_owner: 34    # pods of one workload disrupted inside blast_radius.window, rounded up
    cooldown: 2m                # per owning workload
    budget: { capacity: 5, refill_every: 5m }
    outcome: { window: 3m }

  cordon:
    tier: approval
    cooldown: 0s
    budget: { capacity: 2, refill_every: 30m }
    outcome: { window: 2m, compensate: auto }

  uncordon:
    tier: auto
    only_guard_cordoned: true   # a node cordoned by someone else needs approval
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
policies without persisting anything.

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
may ask for; they can never widen what the policy allows. `always_require_approval: true` is the setting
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
`when_hpa: require_approval`, `evidence.on_contradiction: require_approval`, a freeze with
`during: require_approval`, or `only_guard_cordoned`. Nothing lowers a tier for one request.

## 7. Evidence

`evidence.required: true` means a mutating request without evidence, or with an empty `signals` list, is
`denied` with `evidence_missing`. Freshness and consistency checks are described in API.md section 7.

Setting `required: false` is allowed. Guard then accepts a request with no evidence; it still runs every
live precondition, because those never depended on the agent's claims.

`on_contradiction` decides what happens when a signal Guard can check does not match the cluster:
`block` (default), or `require_approval` to let a human judge.

## 8. Approvals

- `ttl`: an undecided request becomes `blocked` with `approval_expired`.
- `max_pending_per_requester`, `max_pending_total`: a request that would exceed either is `blocked` with
  `pending_limit_reached`. This bounds approval fatigue: an agent cannot bury an operator in requests.
- An identical action already pending (same action hash) returns the existing request.
- A request is opened for approval only when every other gate already passes. An operator is never asked
  to approve something that a cooldown, budget, freeze or precondition would then block.

There is no auto-approval setting. `tier: auto` is how an action is made automatic; an action whose floor
is `approval` cannot be made automatic by any key in this file.

## 9. Budgets

A budget is a token bucket with integer arithmetic:

- it holds at most `capacity` tokens and starts full;
- it gains one token every `refill_every`;
- an executed action takes one token from each of four buckets: its action bucket
  (`actions.<name>.budget`), the target's bucket (`budgets.per_target`, keyed by namespace, kind and
  name), the requester's bucket (`budgets.per_requester`) and `budgets.global`;
- if any of the four is empty the action is `blocked` with `budget_exhausted`, `detail.scope` says which,
  and `retry_after_seconds` says when a token arrives.

Tokens are taken at the moment execution starts, in the same audit record that starts it. Requests that
are denied or blocked take none, so an agent cannot spend another agent's budget by sending requests that
fail. (A separate request rate limit protects Guard itself; see API.md.)

A compensating action (section 16) takes no tokens: it was authorised together with the action it undoes.

Read actions do not use budgets.

## 10. Cooldowns and one open action per target

- `actions.<name>.cooldown`: minimum time between two executed actions on the same target (namespace,
  kind, name), whatever the two actions are; the cooldown of the earlier action applies.
- `cooldowns.namespace`: minimum time between any two executed actions in one namespace.
- `cooldowns.global`: minimum time between any two executed actions.

A request inside a cooldown is `blocked` with `cooldown_active`.

Independently of cooldowns, a target has at most one open action. While an action on a target is awaiting
approval, executing, being verified or being compensated, another mutating request for the same target is
`blocked` with `target_busy`. This keeps the outcome verdict attributable to one action and keeps a
compensation from colliding with a new change.

## 11. Blast radius

Per action:

- `max_pods` (restart, rollback): the workload's current replica count must not exceed it.
- `bounds` (scale): absolute limits and the largest step, as a count and as a share of current replicas.
- `max_percent_of_owner` (delete_pod): pods of one workload disrupted inside the window.
- `nodes.*` (cordon): how many nodes may be cordoned and how many must stay schedulable.
- `databases[].max_terminate`: backends terminated by one action.

Per namespace, over `blast_radius.window`: the number of distinct workloads acted on and the number of
pods affected. This is the limit that stops an agent from walking through a namespace one deployment at a
time while staying inside every per-target rule.

Exceeding any of them is `denied` with `blast_radius_exceeded` and `rule` naming the key.

## 12. Change freezes

A freeze is a time window in which matching mutating actions do not run.

- `weekly`: days, local `from` and `to` times, and an IANA `timezone`.
- `from` / `to`: absolute RFC 3339 instants.
- `namespaces`, `actions`: what the freeze covers; `["*"]` by default.
- `during`: `block` (default) or `require_approval`.

An operator can also start a freeze at run time with `guard freeze --for 2h -m "reason"` and end it with
`guard unfreeze`. Run-time freezes are recorded in the audit log and survive restarts.

A freeze is checked when a request arrives and again at the moment of execution, so an action approved
just before a freeze begins does not run inside it. Compensating actions are exempt: undoing a change that
made things worse restores the state the freeze is meant to protect.

## 13. Rollout suppression

With `rollout.suppress: true` Guard reads the rollout state of the target and:

- blocks `restart` and `scale` while a rollout is in progress, and for `settle` after it completes
  (`rollout_in_progress`);
- blocks `rollback` while a rollout is progressing normally, and allows it when the rollout is stalled or
  failed, or when the workload is stable but unhealthy. Rolling back is what a stalled rollout calls for.

## 14. GitOps-owned objects

Guard recognises objects managed by Argo CD or Flux from their tracking labels and annotations and from
their field managers. `actions.<name>.gitops_owned` then decides: `allow`, `require_approval` or `block`
(`gitops_owned`).

Defaults: `scale` and `rollback` are blocked on GitOps-owned objects, because the controller will revert
them and the cluster will disagree with the repository in the meantime. `restart` is allowed: it changes
only a pod-template annotation that is not in the repository.

## 15. STOP

STOP is a latch. While it is set, no mutating action starts: new requests are `blocked` with
`stop_engaged`, pending approvals cannot execute, and compensations do not run (an alert is raised
instead).

It can be set three ways, any of which is enough:

- `guard stop -m "reason"`;
- creating the ConfigMap named by `stop.configmap` in Guard's namespace
  (`kubectl -n odys-guard create configmap guard-stop`), which works even if Guard is unreachable;
- the same ConfigMap also switches the admission policy shipped with Guard to refuse mutations from
  Guard's own ServiceAccount in protected namespaces, so STOP holds at the API server too.

Only an operator clears it (`guard resume`, and deleting the ConfigMap if it was created). Setting and
clearing are audit records.

## 16. Outcome verification and compensation

After an action executes, Guard watches the target for `outcome.window` (per action where set) and records
one verdict: `improved`, `no_change`, `worsened`, or `unknown` when it could not observe the target for
the whole window.

On `worsened` Guard raises an alert and, with `compensate: auto`, runs the compensating action where one
exists:

| action | compensating action |
|---|---|
| scale | scale back to the previous replica count |
| rollback | roll forward to the revision it left |
| cordon | uncordon |
| restart, delete_pod, uncordon, terminate_db_connections | none; alert only |

A compensation is authorised together with its original action: the approval page and `guard show` state
it before anyone approves. It still passes through the same kernel: it is blocked by STOP, it must still
find the object it expects, it is written to the audit log as its own action linked to the original, and
it happens at most once. The outcome of a compensation is recorded and never compensated again.

`compensate: off` keeps the verdict and the alert and never acts.

## 17. Per-action settings

| key | actions | values | default |
|---|---|---|---|
| `tier` | all | `auto`, `approval`, `deny` | see section 3 |
| `kinds` | restart, scale, rollback | subset of the kinds the action supports | all supported |
| `when_healthy` | restart, delete_pod | `block`, `require_approval` | `block` |
| `gitops_owned` | restart, scale, rollback | `allow`, `require_approval`, `block` | per action |
| `when_hpa` | scale | `block`, `require_approval` | `block` |
| `bounds.*` | scale | integers | see section 3 |
| `max_pods` | restart, rollback | integer ≥ 1 | 20, 50 |
| `unmanaged_pods` | delete_pod | `deny`, `require_approval` | `deny` |
| `evict` | delete_pod | boolean | `true` |
| `max_percent_of_owner` | delete_pod | 1 to 100 | 34 |
| `only_guard_cordoned` | uncordon | boolean | `true` |
| `cooldown` | mutating actions | duration | per action |
| `budget` | mutating actions | `{capacity, refill_every}` | per action |
| `outcome.window` | mutating actions | duration | `outcome.window` |
| `outcome.compensate` | scale, rollback, cordon | `auto`, `off` | `outcome.compensate` |

An action left out of `actions` keeps its defaults. To switch an action off, set `tier: deny`. A limit
set to zero is a validation error where zero would silently disable the action (for example
`max_pods: 0`); use `tier: deny` to say what you mean.

## 18. The envelope: limits a policy cannot loosen

| setting | allowed | why |
|---|---|---|
| `actions.rollback.tier` | `approval` or `deny` | Changes what code is running. |
| `actions.terminate_db_connections.tier` | `approval` or `deny` | Kills client sessions. |
| `actions.status.tier`, `actions.list_pending.tier` | `auto` or `deny` | Reads have nothing to approve. |
| `namespaces.allow` | must not contain `kube-system`, `kube-public`, `kube-node-lease` or Guard's namespace | Guard must not operate on the control plane or on itself. |
| `nodes.allow_control_plane` | `true` additionally requires `actions.cordon.tier: approval` | |
| `approvals.ttl` | 1m to 24h | An approval must not stay usable indefinitely. |
| `approvals.max_pending_*` | 1 to 1000 | |
| `evidence.max_age` | 30s to 1h | |
| `evidence.clock_skew` | 0s to 2m | |
| `budgets.*.capacity`, `actions.*.budget.capacity` | 1 to 1000 | A bucket cannot be removed, only sized. |
| `*.refill_every` | 10s or more | |
| `outcome.window`, `actions.*.outcome.window` | 30s to 30m | Every action is verified. |
| `actions.scale.bounds.max_replicas` | 1 to 10000; `min_replicas` ≤ `max_replicas` | |
| `actions.scale.bounds.max_step_percent` | 1 to 1000 | |
| `actions.delete_pod` | `grace_period_seconds: 0` is not expressible | No force delete. |
| `mode` | flags and requests can only make it stricter | |

The envelope is deliberately small. It holds the rules that, if loosened, would make Guard's name untrue;
everything else is yours to set.

## 19. Loading, validation, reload

- `guard policy validate <file>` checks a policy and prints every problem with its path, for example
  `actions.scale.bounds.max_replica: unknown key (did you mean max_replicas?)`. It exits non-zero on any
  problem. Run it in CI for the repository that holds your policy.
- `guard policy show --effective` prints the policy with every default filled in.
- `guard policy explain --action scale --namespace shop --requester agent:x` prints the effective limits
  for one case and which key each comes from.
- At start-up an invalid policy stops Guard: it exits non-zero and `/readyz` never turns ready.
- On reload (file change or `SIGHUP`) Guard validates the new file first. If it is valid it replaces the
  old policy atomically and writes a `policy_loaded` audit record with the SHA-256 of the file's bytes. If
  it is invalid Guard keeps the policy it has, raises an alert, and records the refusal.
- Every decision record carries the SHA-256 of the policy it was made under. An action approved under one
  policy and executed after a reload is evaluated again, in full, under the new one.
- Guard has no permission to write its own policy. In a cluster the policy is a ConfigMap that Guard's
  ServiceAccount can read through its volume mount and cannot modify.

## 20. Evaluation order

Guard evaluates in a fixed order and reports every reason it finds at the first stage that refuses.

1. Request shape, size, authentication, `requester.id` (HTTP errors).
2. Static policy: known action, tier `deny`, kind, namespace, requester scope, parameters and bounds,
   evidence presence. Refusals here are `denied`.
3. Time and state Guard holds itself: STOP, freezes, evidence freshness, pending limits, one open action
   per target, cooldowns, budgets. Refusals here are `blocked`.
4. Live cluster state: the namespace, the target, its health, rollout state, PodDisruptionBudgets,
   autoscalers, GitOps ownership, blast radius, evidence consistency. Refusals are `blocked` or `denied`
   as listed in API.md section 8. If Guard cannot read what it needs, it refuses
   (`precondition_unknown`).
5. Tier: `auto` continues; `approval` opens a request and waits.
6. At execution, immediately before the change and under Guard's single action lock: stages 2 to 4 again
   against the current policy and the current cluster, the approval (present, unexpired, unused, bound to
   this action), then budgets are debited and the start is written to the audit log.

Stage 6 is the one that matters for safety. Stages 2 to 5 exist to answer early and to avoid asking a
human about something that cannot run.
