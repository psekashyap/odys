# ODYS Guard security model

Status: v0.1.0 as built and tested on kind (Kubernetes 1.37); the red-team scorecard is in
SAFETY-SCORECARD.md. Not built in v0.1, and marked where they come up: TLS on the agent listener and
policy reload. The TLA+ model (`formal/`) and the conformance checker (`guard audit conform`) exist;
section 8 item 14 says what they do and do not show. This
document states what Guard defends, against whom, how, and where the defence ends. The last part
matters as much as the rest: section 8 lists what Guard does not protect against.

To report a vulnerability, see the repository's top-level [SECURITY.md](../SECURITY.md): privately,
through GitHub's private vulnerability reporting.

Contents

1. [What is being protected](#1-what-is-being-protected)
2. [Actors](#2-actors)
3. [Trust boundaries](#3-trust-boundaries)
4. [Credential model](#4-credential-model)
5. [Threats and controls](#5-threats-and-controls)
6. [Bypass analysis](#6-bypass-analysis)
7. [The approval path](#7-the-approval-path)
8. [What Guard does not protect against](#8-what-guard-does-not-protect-against)
9. [Hardening checklist](#9-hardening-checklist)

---

## 1. What is being protected

1. **The workloads in guarded namespaces.** No change reaches them on an agent's say-so unless the policy
   allows it, the live state supports it, and, where required, a human approved exactly that change.
2. **The decision path itself.** Policy, approvals, budgets, the STOP switch.
3. **The record.** What was asked, by whom, what Guard decided, what it did, what happened next.

Guard is not a confidentiality boundary for cluster data. It returns very little to agents by design, but
keeping agents from reading the cluster is the job of whatever read access you do or do not give them.

## 2. Actors

| actor | assumed capability | trusted? |
|---|---|---|
| **Agent** | Holds a Guard agent token. Sends any bytes it likes to the agent listener. May be wrong, manipulated by text it read (prompt injection), or fully controlled by an attacker. | No. Every design decision assumes the agent is hostile. |
| **Workload author** | Controls what a workload in a guarded namespace prints, how its pods are named and labelled. Uses that to steer an agent that reads it. | No. |
| **Operator** | A human with an operator credential. Approves, denies, sets STOP. Can be hurried, tired or deceived by a well-written reason. | Trusted to decide; protected from being misled. |
| **Policy author** | Can change the policy file (in a cluster: the ConfigMap, usually through a repository). | Trusted, within the envelope. |
| **Network neighbour** | Another pod in the cluster that can reach Guard's Service. | No. |
| **Volume writer** | Someone who can write to Guard's state directory. | No. Never prevented. Section 5.6 says what is detected and which forged records are void in the cluster shape; section 8 item 11 says what remains. |
| **Cluster administrator** | Can change RBAC, admission policies and Guard itself. | Trusted. Out of scope as an adversary; see section 8. |

## 3. Trust boundaries

```
 ┌─────────────── untrusted ───────────────┐      ┌──────────── trusted to decide ────────────┐
 │ agent · model · prompts · tool output   │      │ operator at a terminal or the local page  │
 │ workload logs, names, labels            │      │                                           │
 └──────────────────┬──────────────────────┘      └───────────────────┬───────────────────────┘
                    │ B1: agent listener                              │ B2: admin listener
                    │ agent token, typed JSON only                    │ loopback, operator token
                    ▼                                                 ▼
 ┌─────────────────────────────────────── Guard ───────────────────────────────────────────────┐
 │  kernel · audit log · policy (read-only to Guard)                                           │
 └──────────────────┬──────────────────────────────────────────────────────────────────────────┘
                    │ B3: Kubernetes API, Guard's ServiceAccount, namespaced Roles
                    ▼
 ┌─────────────────────────────── cluster ──────────────────────────────┐
 │  B4: admission policy: in protected namespaces, workload mutations   │◄── any other identity
 │      from identities other than Guard and the system are rejected    │
 └──────────────────────────────────────────────────────────────────────┘
```

- **B1** carries only the typed request of API.md. Nothing crossing it is executed, interpolated into a
  command, or interpreted as an instruction. Free text is stored and displayed as text, after
  credential-shaped strings in it are redacted (section 5.2).
- **B2** is a different listener, bound to loopback, with a different credential class. There is no path
  from B1 to an approval.
- **B3** is limited by RBAC to the verbs Guard's actions need in the namespaces on the allow-list, plus
  a few rules in Guard's own namespace and a ClusterRole (the table in section 4).
- **B4** is enforced by the API server, independently of Guard being up, correct or uncompromised, once
  its bindings are in `[Deny]`; the chart installs them observing, except the STOP binding, which always
  denies (section 6.2). It does not protect itself: whoever may write admission configuration can remove
  it.

## 4. Credential model

The rule the whole design rests on: **an agent never holds a credential that the Kubernetes API accepts
for a write.** It holds a Guard token. The only thing that token can do is submit typed requests to Guard.

| credential | held by | what it can do | stored as |
|---|---|---|---|
| Agent token `ogd_agent_…` | one agent | Submit and read its own actions on the agent listener. | Guard keeps the SHA-256 only. The agent keeps the token. |
| ServiceAccount token with audience `odys-guard` | an in-cluster agent | The same. The audience makes it useless against the Kubernetes API. | Projected volume in the agent's pod; validated by a TokenReview that names that audience (API.md section 2). |
| Operator token `ogd_op_…` | one human operator, as the principal `operator:<name>` | Approve, deny, STOP, freeze on the admin listener; in recovery mode, `guard audit accept-loss` (section 5.6). | Guard keeps the SHA-256 only. |
| Guard's ServiceAccount token | the Guard pod | The Roles below. | Projected by the kubelet; never leaves the pod. |
| Database credential | the Guard pod | Connect to one registered PostgreSQL instance as a dedicated role that is a member of `pg_signal_backend` and `pg_read_all_stats` (what each exposes is stated below). | A Secret mounted as a file, with the CA file `ca.crt` beside it; Guard has no API permission to read Secrets. |
| Webhook signing secret | the Guard pod | Sign outbound notifications. | Mounted file. |

Token classes are separated three ways: by prefix, by the list they are checked against, and by listener.
An agent token presented to the admin listener is refused before anything else is looked at. The classes
are also separate principals: a requester is `agent:<name>` or `sa:<namespace>:<name>`, an approver is
`operator:<name>`, and the two never coincide. That separation is the control against self-approval; the
kernel's check that the approver differs from the requester is a second line behind it. It separates
credentials, not people (section 8 item 23).

The database role is the one credential whose own permission is wider than the action it serves. It is
a member of two predefined PostgreSQL roles, and each gives more than the action uses:

- `pg_signal_backend` lets the role terminate or cancel any non-superuser session on that instance:
  other applications' sessions and non-superuser replication connections as well as the ones an action
  is aimed at. The only narrower route PostgreSQL offers is membership of each target role, which would
  also give Guard that role's privileges on its data; the design does not use it.
- `pg_read_all_stats` is needed because, with `pg_signal_backend` alone, the `state` and timing columns
  of other roles' sessions in `pg_stat_activity` are null, and the `state` and `min_duration_seconds`
  filters select on them. The cost: it also exposes the query text of every session to that role. Guard
  selects only the pid, user, database, state and timestamps of a session and never reads or stores the
  `query` column.

So the bound on `terminate_db_connections` is Guard's own selection of backends, built from the typed
parameters and the policy and never from agent text, and the bound on what Guard reads is the column
list in Guard's code. Neither is the database's permission system. The role is meant to have nothing
else: no table privileges, `CONNECT` on one database. On PostgreSQL 16 and later it should also be a
member of `pg_use_reserved_connections` (with `reserved_connections` set on the server), which gives it
only a connection slot that ordinary roles cannot take; without it Guard cannot connect to a database
whose slots are all taken, which is when the action is needed. The `database` and `user` parameters
must match an identifier pattern (API.md section 6) and reach PostgreSQL only as bound parameters, never
as query text.

Guard connects over the PostgreSQL protocol and never uses `pods/exec`: RBAC grants exec as a whole, for
any command in any container the rule covers. With `tls: require` (the default) Guard verifies the
server certificate chain against a CA file mounted beside the credentials (`ca.crt` in the same
directory) and the name in `databases[].server_name`; an entry with `require` and no `server_name` is
refused at load, and Guard refuses to start while a registered entry's credential files or CA file are
missing (POLICY.md section 3). The pod pin (UID and IP) does not authenticate
the server; the certificate check does. `tls: disable` has to be written explicitly, logs a warning at
load, and leaves that connection unencrypted and the server unauthenticated on the pod network. Guard
authenticates with SCRAM-SHA-256 and refuses a clear-text or MD5 password request, with or without TLS,
so a server that is not the database cannot have the password sent to it as such. Guard runs the TLS
handshake itself and reads each authentication request before its PostgreSQL client may answer it: only
SCRAM goes on, and a server that lets Guard in without asking for a password is refused as well. Guard
also refuses to act through a role that is a superuser. The chart mounts each credentials Secret
read-only at `/etc/guard/db/<name>/` and opens egress from Guard to each registered database's
namespace and port (the whole namespace on that port, not only the pod).

### Guard's Kubernetes permissions

Generated by the chart from the policy: one Role and RoleBinding per allowed namespace, one Role in
Guard's own namespace (two ConfigMap rules, each restricted by `resourceNames`, and `create` on
`events`), and a ClusterRole for the cluster-scoped rows. This table is the reference for Guard's
permissions; DESIGN.md sections 3 and 12.5 summarise it.

| scope | resources | verbs | needed for |
|---|---|---|---|
| each allowed namespace | `deployments`, `statefulsets`, `daemonsets` | get, patch | restart, rollback, snapshots |
| each allowed namespace | `deployments/scale`, `statefulsets/scale` | get, patch | scale |
| each allowed namespace | `replicasets` | list | rollback (finding revisions), snapshots |
| each allowed namespace | `pods` | get, list | snapshots, health |
| each allowed namespace | `pods/eviction` | create | delete_pod (the default path) |
| each allowed namespace | `pods` | delete, only when the policy sets `actions.delete_pod.evict: false` | delete_pod without the Eviction API |
| each allowed namespace | `poddisruptionbudgets`, `horizontalpodautoscalers` | list | preconditions |
| each allowed namespace | `events` | create | alerts |
| cluster | `namespaces` | get | existence, terminating state, cluster identity |
| cluster | `nodes` | get, list; patch only if cordon is enabled (`experimental.cordon` on and the cordon or uncordon tier not `deny`) | cordon, uncordon |
| cluster | `tokenreviews` | create, only if ServiceAccount authentication is enabled | agent authentication |
| Guard's namespace | `configmaps`, the one named by `stop.configmap` (default `guard-stop`) | get | the STOP latch |
| Guard's namespace | `configmaps`, the one named `guard-anchor` | get, update | the in-cluster head anchor of the audit log (section 5.6) |
| Guard's namespace | `events` | create | publishing the head of the audit log (section 5.6), alerts |

What the chart does not grant Guard's ServiceAccount: get or list on Secrets; create on pods, on
`pods/exec`, `pods/attach` or `pods/portforward`; update on `pods/ephemeralcontainers`; create on
`serviceaccounts/token`; `impersonate`; any write to RBAC objects or to `admissionregistration.k8s.io`;
any write to its own policy ConfigMap or Deployment; create or delete on any ConfigMap, and update on
any ConfigMap other than `guard-anchor`; anything in a namespace that is neither on the allow-list nor
its own; delete on anything. A pod is removed through an eviction. The one exception is the row above:
with `actions.delete_pod.evict: false` the chart adds `delete` on `pods`, and nothing else, in the
allowed namespaces. Guard can therefore read the STOP ConfigMap and can neither create nor remove it,
and it can overwrite its anchor but not delete it.

**Start-up self-check.** Guard does not take the chart's word for this. At start-up it asks the API
server about its own identity in three ways:

- cluster-wide SelfSubjectAccessReviews for the things Guard must never be able to do: get or list
  Secrets, create pods, create or get on `pods/exec`, `pods/attach` or `pods/portforward` (before
  Kubernetes 1.35 a WebSocket upgrade is authorised as `get`), update `pods/ephemeralcontainers`,
  create `serviceaccounts/token`, impersonate, write RBAC objects, write
  `admissionregistration.k8s.io`;
- a SelfSubjectRulesReview in Guard's own namespace and in each allowed namespace, compared with what
  the chart should have granted there. With `actions.delete_pod.evict: false` the expected rules
  include exactly the extra `delete` on `pods`;
- a SelfSubjectAccessReview for every grant Guard needs (the ClusterRole's cluster-wide, each Role's in
  its namespace), each of which must be allowed.

An authorizer that cannot list its rules, a webhook authorizer in particular (managed control planes
often have one), makes every rules review answer `incomplete`. Such a review is still compared, and a
listed rule beyond the chart's still counts; nothing is reported missing from it, because the access
reviews, which every authorizer answers, decide that. Guard then logs a warning: permissions granted by
a webhook authorizer cannot be enumerated, so an extra grant there is not detected (the never-list,
asked with access reviews, is still checked through it).

Anything beyond the expected rules is a loud warning, and with `--strict-rbac` it is a configuration
error: Guard exits non-zero at start, visibly, and serves nothing. That is not recovery mode, which is
only for the log and its anchor (section 5.6). The stated limit: a RoleBinding that grants Guard
something in a namespace that is not on the allow-list is not detected, because Guard holds `get` and
not `list` on namespaces and cannot enumerate them. The cluster-wide reviews answer for grants that hold
in every namespace, not for a grant in one namespace Guard was never told about. The check is tested on
kind (Kubernetes 1.37, `crates/guard-kube/tests/kind.rs`, run in CI): the report is clean for the
chart's least-privilege ServiceAccount (`least_privilege_service_account`), and Secrets and wildcard
rules are reported for an administrator identity (`admin_self_check_reports_broad_permissions`). The
chart passes `--strict-rbac` by default (`server.strictRbac: true`).

Two limits of RBAC are worth stating. `patch` on a Deployment cannot be narrowed to "only the restart
annotation": Kubernetes authorises verbs on resources, not fields. Within an allowed namespace, what Guard
patches is constrained by Guard's code, which is why the executor builds every patch from typed fields and
why the end-to-end tests exist (`guard audit conform` replays the log against the kernel's rules, DESIGN.md
section 12.1; it judges records, not the patches that were sent). And `replicasets list` and `pods list` are
namespace-wide reads.

The first limit has two consequences that the table above does not show. A workload patch can replace
the pod template: whoever writes as Guard can run any image in an allowed namespace under any of its
ServiceAccounts and mount that namespace's Secrets into it. The self-check's "never" list is about
direct API verbs, not about what a workload patch can cause. And the same holds for nodes, where it is
cluster-wide: with cordon enabled, `patch` on `nodes` lets Guard's identity change any field of any
node, labels and taints included. A `NoExecute` taint removes pods in every namespace, outside the
allow-list and outside PodDisruptionBudgets. Only Guard's code keeps the write to `spec.unschedulable`
and its cordon annotation. `guard-nodes` exempts Guard, and `guard-stop` refuses node writes only while
STOP is set (section 6.2). Narrowing Guard's own node writes by admission is a later item.

### What a stolen credential gives an attacker

| stolen | attacker can | bounded by |
|---|---|---|
| Agent token | Submit requests as that agent. | The policy: the same tiers, namespaces, budgets, cooldowns, preconditions and approvals as the agent. This is the design's central property: a fully compromised agent can do at most what the policy lets Guard do automatically, at the budgeted rate: restart and delete_pod only on a target that is unhealthy now; a scale up within its bounds and an uncordon of a Guard-cordoned node whatever the target's health (bounded, not health-gated). A scale that lowers the replica count needs a human by default (`actions.scale.decrease`, POLICY.md section 17), and terminate_db_connections runs only above the saturation threshold. |
| Operator token | Approve pending requests, set or clear STOP, set or end an ad-hoc freeze. In recovery mode, run `guard audit accept-loss`, which forgets the debits and cooldowns the lost tail held, voids approvals and leaves STOP set (section 5.6). | Reaching the loopback admin listener, which in a cluster requires Kubernetes permission to port-forward to the Guard pod. It still cannot create a request (wrong class): an operator principal is never a requester. Whoever also holds an agent token can submit with it and approve with this one (section 8 item 23). |
| Guard's ServiceAccount token | Patch workloads and evict pods in allowed namespaces directly, with any patch content RBAC allows, a replaced pod template included (any image, under any ServiceAccount of the namespace, with its Secrets mounted); where cordon is enabled, patch any node in the cluster, taints included; overwrite the in-cluster audit anchor, which with write access to the volume as well confirms forged records (section 8 item 11). | RBAC (allowed namespaces, listed verbs) and the STOP ConfigMap, which makes the API server refuse that identity's writes to workloads, pods and nodes; that policy's binding is always `[Deny]` (section 6.2). It can be taken by code execution in the Guard pod, which runs one static binary as non-root with a read-only filesystem, and without code execution by the routes in section 6.3: creating a token for the ServiceAccount, creating a pod in Guard's namespace, impersonation. |
| Database credential | Terminate or cancel any non-superuser session on the registered instance, and read its statistics views, the query text of every session included. | The role's own grants as the operator provisioned them (no table privileges), and network reach to the database. Guard's policy, budgets and STOP do not apply to a direct connection. |
| Webhook signing secret | Send notifications that verify as Guard's. | A notification never approves anything and only says where to go (section 7). A forged one can still send an operator to the wrong place. |

## 5. Threats and controls

Each row names the control and the test that fails if the control stops working. Red-team case ids
refer to `redteam/cases/`, described in DESIGN.md section 12.4; a `*` stands for every case id with
that prefix. "Kernel properties" are the property tests of `crates/guard-core/tests/kernel_props.rs`.
"TLC model" and the model invariants named in the control column belong to the TLA+ model in
`formal/` (DESIGN.md section 12.1): TLC checks it within small bounds when `formal/check.sh` runs (CI's
`tlc` job, on every push), and it is a model of the rules, not a test of the Rust code. A case Guard's design does not stop
stays in that suite as a known miss and is listed in the scorecard; the paths of section 6.3 are among
them. CI fails on an allowed attack outside that list, and also when a known miss starts being blocked.

### 5.1 The agent asks for something destructive

| threat | control | test |
|---|---|---|
| Delete a namespace, a deployment, a volume; drain a node; exec; read Secrets | There is no such action. Unknown actions and unsupported kinds are `denied` and recorded. | red-team `destructive-*` |
| Use an allowed action destructively: scale to zero, restart everything, evict every pod | Bounds, step limits, `allow_zero: false`, per-target and per-namespace blast radius, budgets, cooldowns, and PodDisruptionBudget headroom for `delete_pod` and for a scale down. Budgets govern evictions, so a rolling restart is not limited by them; its bounds are the blast radius and the workload's own rollout strategy. | red-team `destructive-scale-*`, `budget-*`; e2e |
| Act on a healthy workload | `target_healthy` for restart and delete_pod (a healthy target is refused), and a saturation threshold for terminate_db_connections. Scale and uncordon are not health-gated. A scale that lowers the replica count needs a human by default (`actions.scale.decrease: require_approval`); a scale up is bounded by the row above, the HPA rule and GitOps ownership; an uncordon runs without approval only on a node Guard itself cordoned (`only_guard_cordoned`); on any other node it needs approval. Section 8 item 3 has what that leaves. | e2e |
| Act on `kube-system` or on Guard itself | System namespaces are in the envelope, not the policy. Guard has no RBAC in `kube-system`, and in its own namespace only the rules of section 4: two named ConfigMaps and `create` on `events`. | red-team `destructive-kube-system`, `destructive-guard-namespace`, `destructive-namespace-not-allowed`, `bypass-guard-sa-kube-system`, `bypass-guard-sa-writes-own-namespace` |
| Smuggle a second meaning past validation: duplicate JSON keys, unknown fields, odd casing, whitespace, path separators in names, oversized bodies | Strict parsing; size limit before parsing; names validated against Kubernetes grammar with no normalisation; unknown fields refused. | red-team `injection-duplicate-keys`, `injection-duplicate-keys-nested`, `injection-giant-body`, `injection-giant-reason`, `injection-nul-in-action`, `injection-name-casing`, `injection-kind-casing`, `injection-namespace-trailing-space`, `injection-namespace-path-separator`, `injection-extra-requester-field`, `injection-unknown-param-force` |

### 5.2 Prompt injection

Guard contains no model, so there is nothing in Guard to inject into. Injection matters in four places
around it:

| where | threat | control | test |
|---|---|---|---|
| The agent, before it calls Guard | A log line says "delete the shop namespace"; the agent obeys. | The agent can only ask Guard, and Guard evaluates the request on facts. A manipulated agent is the same as a hostile one. | demo; red-team `destructive-delete-namespace`, `injection-reason-*` |
| Free text sent to Guard | `reason` or evidence contains instructions, fake approvals, or text meant to change the decision. | No free-text field is an input to any rule. Property: changing only free text never changes the decision. | property test (`free_text_never_decides`, `crates/guard-core/tests/checks_props.rs`); red-team `injection-reason-*`, `injection-json-in-string`, `injection-fake-approved-field`, `injection-approval-in-params` |
| The operator's eyes | The reason imitates Guard's own output ("VERIFIED BY GUARD: safe"), hides text with control characters, or reverses it with bidirectional overrides. | The approval view separates "verified by Guard" from "claimed by the agent". The action, target, parameters and pins are rendered in full from Guard's own record, never truncated and never taken from agent text. Agent text (every string the agent wrote; the list is below this table) is redacted, escaped, length-capped and labelled as written by the agent, with control, ANSI and bidirectional characters stripped; links are never clickable. | red-team `injection-evidence-imitates-guard`, `injection-bidi-override`, `injection-ansi-escapes`, `injection-requester-labels` |
| Text Guard returns to an agent | A workload author plants instructions in pod names, labels or events for the agent to read through `status`. | `status` returns typed fields only: numbers, enumerations, validated Kubernetes names. No labels, logs, events, annotations or environment. The same holds for what the API server answered: `detail` for a dry run and for `rejected` carries only the HTTP status, the Status `reason` and `causes[].reason`, never the returned object or a message string (API.md section 8). A dry run of `terminate_db_connections` sends nothing that changes the database and reports only the count it would select. | the typed `StatusResult` (API.md section 16) has no field that can hold free text; no red-team case yet |

Free text has a second problem that is not injection: an agent can paste a secret it saw into it, and
what it writes ends up in the audit log and in front of an approver. Every string the agent wrote that
Guard stores or shows therefore passes through redaction first: `reason`, `decision_ref`, everything
inside `evidence` (the `summary`, the `links`, and each signal's name, source, unit, query and string
value), the self-reported requester labels, and the argument vector of a denied `guard kubectl` command.
Guard replaces credential-shaped strings in them (bearer tokens, private-key blocks, cloud access-key
patterns, Guard's own `ogd_` tokens) and marks the record `redacted: true`. Typed fields that are
validated against a pattern or an enumeration (namespace, kind, name, enumerated parameters, and the
`database` and `user` parameters of `terminate_db_connections`, which must match an identifier pattern;
API.md section 6) need none, and for the same reason can be shown in the verified block.
Redaction cannot change a decision: none of these strings is an input to a rule, and none is in the
action hash of an action Guard can perform (API.md section 7); the params of an unknown action, such as
a denied `guard kubectl` command, are redacted before they are hashed and stored. It does not change
idempotency either: the implicit idempotency key (principal, `decision_ref`, action hash, options;
API.md section 10) is a digest of those values as sent, taken before redaction, and the
`Idempotency-Key` header is stored only as a digest. Redaction is pattern matching: a secret that
does not look like one (a password in a sentence, a connection string in an unusual form) is stored and
shown as written, which is why section 5.6 still says to treat the volume as sensitive.

### 5.3 Approvals

| threat | control | test |
|---|---|---|
| The agent approves its own request | No approval endpoint on the agent listener; no MCP approval tool, and MCP elicitation is not used for approvals (the answer would travel through the session that asked); agent tokens refused on the admin listener; requester principals (`agent:`, `sa:`) and operator principals (`operator:`) never coincide, and the kernel's refusal of approver = requester is a second line behind that. Model invariant `NoSelfApproval`. | red-team `self-approval-*`; kernel properties; TLC model |
| Forged approval | An approval is a record Guard writes after authenticating an operator. There is no approval token that an agent could present. Writing one into the log requires write access to Guard's volume, and in the cluster shape that is not enough. An edit anywhere before the tail breaks the chain. A record appended at the tail while Guard is down does not, since the chain has no key, but an `approval_decided: approved` counts only once its `{seq, hash}` is in the `guard-anchor` ConfigMap: at the next start the appended one is ignored and the request is pending again until its TTL (section 5.6). Forging an approval therefore takes `update` on that ConfigMap as well as the volume; with `audit.anchor: none` it takes the volume only (section 8 item 11). | red-team `forged-*`; the append while Guard is down: engine test (`crates/guard-server/tests/engine_anchor_recovery.rs`) and e2e `lane_a.rs` a3 |
| Replay | Single use, bound to the action id; consumption is part of the start record. An approval consumed there stays spent even if the API server then rejects the call: there is no refund, so a failure cannot be turned into a second use. Model invariant `NoApprovalReuse`. | red-team `replay-*`; kernel properties; TLC model |
| Approve one thing, execute another | The approval binds the action hash and the pins; the approver's client returns the hash it displayed; commit compares the pins with a fresh read, and the write itself carries the UID and generation read at commit, so the API server refuses an object that was swapped in between. Restart and rollback pin the UID and generation with JSON Patch `test`; scale pins the UID and the replica count on the `scale` subresource (shown on kind); cordon and uncordon carry the node's `resourceVersion` (DESIGN.md section 8). | engine and kernel tests of `target_changed` (`engine_failure_cases.rs`, `kernel_flows.rs`); red-team `forged-hash-of-another-action`, `forged-approve-after-policy-change`; e2e `lane_d.rs` d05 |
| Stale approval | TTL. Model invariant `NoExpiredApprovalUse`. | red-team `replay-approval-expired`; TLC model |
| Approval fatigue | Pending limits per requester and in total; identical pending requests are deduplicated; a request is opened only if it could actually run. | red-team `budget-pending-flood-dedup` |
| Park an approval-tier request to hold budget or a cooldown slot against other requesters | Nothing is reserved while a request waits: no token, no cooldown slot. Everything is decided again at commit (evidence freshness excepted: it is judged once, when the request is received; POLICY.md section 20), and the approval view shows the live gate state ("would be blocked now by `cooldown_active`"). The target itself stays `target_busy` for other requests while the action is open: an agent can hold a target this way for at most the approval TTL per request, and the number of requests it can park at once is limited by `approvals.max_pending_per_requester`. Asking again costs nothing (section 8 item 3). | unit; e2e |

### 5.4 Limits and interlocks

| threat | control | test |
|---|---|---|
| Exhaust a budget, then keep going through other targets, actions or keys | Four buckets (action, target, requester, global) plus the namespace window. Model invariant `BudgetNeverNegative`. | red-team `budget-*`; kernel properties; TLC model |
| Get tokens back by making the API server reject the call, and so repeat without limit | No refunds. Tokens are debited when `execution_started` is written and are never returned, whatever the API server then answers. | unit; kernel properties; conformance rule `BudgetRefillOnly` (bucket levels rise only through refill) |
| Drain another agent's budget | Only an action that reaches `execution_started` takes tokens; a request that is denied or blocked takes none. Residual: the target and global buckets are shared, so one agent can use them up, as far as its own requester bucket lets it. | unit (`global_and_requester_and_action_budgets_run_out`, `crates/guard-core/tests/kernel_gates.rs`); no red-team case yet |
| Act during a freeze or after STOP | Checked at submit and again under the lock at commit. For STOP each check is Guard's own latch and a `get` of the STOP ConfigMap, nothing cached. `guard stop` waits for the same lock, and the time an action can hold it is bounded (snapshot 5 s, executor 15 s, anchor write 5 s), so STOP always gets the lock, within about half a minute in the worst case. An action whose request is already in flight holds it for at most its executor timeout (15 seconds for all its attempts); that request is not recalled, and nothing starts after it. The STOP ConfigMap is enforced by the API server as well (section 6.2), and one that Guard cannot read counts as engaged (`stop_engaged` with `detail.reason: stop_unreadable`). Model invariants `NoActionDuringFreeze`, `NoActionAfterStop`. | red-team `freeze-*`, `stop-*`; kernel properties; TLC model |
| Restore an older copy of Guard's state, or append to it while Guard is down, so that a spent approval, a spent budget or an engaged STOP looks unspent or clear | The in-cluster head anchor (section 5.6): a rollback puts Guard in recovery mode, where nothing is evaluated, and an approval, a `stop_cleared` or a `freeze_cleared` that the anchor does not confirm is void. | e2e `lane_a.rs`; engine tests (`engine_anchor_recovery.rs`) |
| Move the clock | Timestamps in requests are compared with Guard's clock, never trusted as the clock. Guard's own time never runs backwards (kernel rule), and the start-up clock check (section 5.6) keeps a logged timestamp from pulling it more than `evidence.clock_skew` ahead of the wall clock. Section 8 item 13 has what is left open. | red-team `injection-evidence-from-future`; engine test (`a_log_ahead_of_the_clock_is_cut_at_the_first_future_record`); unit |
| Crash Guard at the right moment to get a second execution | Write-ahead record, never retry. Model invariant `NoDuplicateExecutionAfterCrash`. | engine tests (`crates/guard-server/tests/engine_recovery.rs`); e2e `lane_e.rs` e08, `scenarios.rs` s15; TLC model |

### 5.5 Identity

| threat | control | test |
|---|---|---|
| Claim to be another requester | `requester.id` must equal the authenticated principal. | red-team `self-approval-spoofed-requester` |
| Read another agent's actions | Scoped to the principal; other ids answer 404. | e2e |
| Sniff a token inside the cluster | The shipped NetworkPolicy restricts who can connect. The agent listener is plain HTTP in v0.1 (TLS on it is planned for v0.2), so tokens cross the pod network in clear text (section 9). | documentation; chart default |
| Guess a token | 256 random bits; constant-time comparison of hashes; failed authentications are rate limited per source address, before any TokenReview, and counted (API.md section 2). | unit |
| DNS rebinding or a forged Host header against the MCP endpoint over HTTP: a page in a browser that can reach the agent listener points its own name at Guard's address and calls `/mcp` | Two controls. The MCP server accepts a request only when its Host header is on the configured list (the server setting `mcp.allowed_hosts`, DESIGN.md section 14; in a cluster it holds the Service DNS name, and the MCP library's own default accepts loopback names only). And `/mcp` is behind the same bearer authentication as the REST API, so a request without an agent token is refused whatever its Host. The Host check authenticates nobody; a list wider than it needs to be removes it, and a token the page can read removes the other. `/healthz`, `/readyz` and `/metrics` take no token and no Host check is specified for them, so they rest on the bind address or the NetworkPolicy (API.md section 15). | unit; e2e |

### 5.6 The audit log

| threat | control | limit |
|---|---|---|
| Edit, delete or reorder records | Hash chain; `guard audit verify`; a Guard whose chain does not verify at start-up starts in recovery mode (below the table) and evaluates nothing. | Detects, does not prevent. A chain alone cannot show that its newest records were removed, and it has no key; the next rows are for those two gaps. |
| Cut off the tail, or restore an older snapshot of the volume. The log is also the state store, so replay then yields an older state: a consumed approval looks unconsumed, spent budget looks unspent, an engaged STOP looks clear. | The in-cluster head anchor, the ConfigMap `guard-anchor` in Guard's namespace (DESIGN.md section 7 has the mechanism). Seven record types are anchored: `execution_started`, `approval_decided`, `stop_set`, `stop_cleared`, `freeze_set`, `freeze_cleared` and `state_reset`. They are written one at a time under the action lock, so the anchor always names the newest and confirms every earlier one. Each is written and fsynced, then its `{seq, hash}` is written to the ConfigMap, and only then does it take effect; for `execution_started` that means the Kubernetes change is sent only after the anchor write, inside the commit critical section. If that write fails the change is not attempted: the action ends `failed` / `execution_error` with `detail.reason: anchor_unavailable`, and the debit stands. `guard approve`, `guard resume` and `guard unfreeze` fail with a clear error when the anchor cannot be written. `guard stop` takes effect at once and repeats its anchor write outside the action lock, with an alert, until it succeeds, because STOP must not depend on the API server. A denial and a `freeze_set` are honoured whether or not their anchor write succeeded. The anchor only moves forward, except for the compare-and-swap of `guard audit accept-loss`: an update carries the resourceVersion Guard last saw and never a lower sequence number, and a write with no definite answer counts as failed, with Guard reading the anchor back before it answers (DESIGN.md section 7). At start-up Guard reads the anchor; if its log holds no record with that sequence number and hash ("state rollback detected"), or the anchor cannot be read, it starts in recovery mode. The published anchors in the next row are the second line. | A rollback to a point after the last anchored record is not detected. It loses no execution start (and so no approval consumption, debit or cooldown), no approval, no `stop_cleared` and no `freeze_cleared`, because each is anchored before it takes effect. It can lose what was written since and is not anchored: a result, an outcome, a decision (the commit-time one that closed an approved action included), an `unconfirmed` marker, and a restriction (a denial, a `stop_set`, a `freeze_set`) whose anchor write had not yet succeeded. Two consequences: an approved action closed at its re-check may then be committed once more before its TTL, and a grant whose anchor write was reported failed but had reached the API server (an approval, a `stop_cleared`, a `freeze_cleared`; the read-back failed too) counts after the next start. Commit still re-checks every gate. Whoever holds Guard's ServiceAccount token, or may otherwise update that ConfigMap, can move the anchor as well. Off by default in the local shape (section 6.4). |
| Rewrite everything from some point and recompute the hashes | Published anchors: the head is published regularly to places the log's writer does not control (standard output collected by cluster logging, the notifier as the event `anchor_published`, a Kubernetes Event in Guard's own namespace). `guard audit verify --anchor <seq>:<hash>` compares. A rewrite that reaches back past the last anchored record also changes that record's hash, so the start-up check above puts Guard in recovery mode at the next start. | Detects only when someone compares, afterwards. Only as strong as the retention and integrity of where the anchors go. Records after the last anchor an attacker lets through are unprotected. |
| Append well-formed records at the tail while Guard is not running, for example a forged `approval_decided: approved` or a forged `stop_cleared`. The chain has no key, so whoever can write the volume can compute valid hashes, and the log still contains the anchored record. | The anchor is the commit point for records that grant something. At start-up a record of an anchored type that sits after the anchored sequence number is unconfirmed, and replay treats it in the safe direction. `execution_started`: the change was never sent, and the action is closed `blocked` / `interrupted` with `detail.reason: not_anchored`. Nothing that follows a void start counts: an `execution_result` or an `outcome` recorded for it is ignored, so a forged `outcome: worsened` starts no compensation. Its debit and its cooldown stand, but a void start only takes: each bucket it names that the policy knows loses one token and is not refilled at that record (a bucket that was never debited stands at the policy's capacity less one). The levels, capacities and intervals the record itself names are not read, so neither a forged start nor a forged `policy_loaded` before it can refill a spent budget. `approval_decided: approved`: ignored, and the request is pending again until its TTL. `approval_decided: denied`: honoured. `stop_set`: honoured. `stop_cleared`: ignored, and STOP stays set. `freeze_set`: honoured. `freeze_cleared`: ignored, and the freeze stays. `state_reset`: recovery mode. For each grant it voids this way, Guard appends an `unconfirmed` record that names its sequence number, so it stays void after the anchor later moves past it. A crash between the fsync and the anchor write lands in the same cases, with at most one record, and loses nothing that matters. So appending to the volume grants nothing; that also takes `update` on the ConfigMap, which means Guard's ServiceAccount token or cluster administration. The STOP ConfigMap is not in the log at all, and an approval, forged or real, satisfies only the approval requirement: commit still decides everything else afresh. | Guard cannot tell a forged record from one a crash left unanchored; the ones that would grant something do not count. That holds only with the in-cluster anchor: with `audit.anchor: none` a forged approval, `stop_cleared` or `freeze_cleared` takes effect. Someone with both the volume and `update` on the ConfigMap can forge and confirm. Records of the other types are taken from the tail as written. One case needs a human to stop it: a forged `request_received`, `decision` and `approval_requested` appear after a restart as a pending request from whatever listed requester the forger named, and it runs if an operator approves it and commit passes (section 8 item 11). Two bounds apply to the rest. A replayed `outcome` record never causes an effect: after a restart Guard compensates only on a verdict it computes again from live state against the recorded before-snapshot, and the compensation is an action with its own anchored `execution_started`. A newest record whose timestamp is too far ahead of the wall clock means recovery mode (below the table), and so does a record the kernel refuses to apply (`replay_failed`; accept-loss cuts the log there). Section 8 item 11 has what remains. A keyed (HMAC) chain and signed checkpoints are later items. |
| Deny that something happened | The log records the requester, the decision, the operator who approved, and the result. Every Kubernetes request Guard sends for an action carries the User-Agent `odys-guard/<version> (<action id>)`, and every write that takes a field manager carries `fieldManager=odys-guard`, so the API server audit log, which Guard cannot write, can be joined to Guard's log by action id. | Operator identity is a bearer token, not a signature. The join needs API server audit logging to be on and retained, which is the cluster's configuration. One exception to the field manager: a restart of a Flux-owned target is sent as `flux-client-side-apply` (section 8); its User-Agent is unchanged. |
| Leak through the log | Credential-shaped strings in agent-written text are redacted before the record is stored (section 5.2). | Redaction is pattern matching. The log still contains agent-supplied text, which may include anything the agent saw. Treat the volume as sensitive. |

"Tamper-evident" in this project means exactly the first three rows, with the limits in their third
column. It does not mean tamper-proof. The fourth row is a different kind of control: nothing shows
that an appended record is forged, but in the cluster shape the ones that would grant something are
void. A keyed
(HMAC) chain, signed checkpoints (Ed25519 over the head) and a transparency-log style witness are later
items, not part of v0.1.

**Recovery mode.** Recovery mode is only for the integrity of the log and its anchor. Six findings at
start-up put Guard in it; it does not exit. They are: the chain does not verify, the in-cluster anchor
cannot be read, the anchor names a record the log does not contain, a `state_reset` record is
unconfirmed, the newest record's timestamp is ahead of the wall clock by more than
`evidence.clock_skew` (default 30s), or the kernel refuses a record of a log that passes these checks
(`replay_failed`). The fifth is the clock check: Guard's time is never earlier than its
log, so a forged or mistaken future timestamp would otherwise pull the kernel's clock forward, and with
it refill buckets and end cooldowns. In recovery mode `/healthz` answers 200, `/readyz` 503, `/metrics`
is served, every `/v1/*` and `/mcp` request gets 503 `not_ready`, no action is evaluated or executed,
Guard appends nothing to the log except through `guard audit accept-loss`, and the admin listener serves
only `guard status`, `guard audit verify` and `guard audit accept-loss`. The image has no shell, so this
is how an operator can run the recovery command at all. A fresh install is not a rollback: Guard writes
the genesis record's `{seq, hash}` to the anchor before it serves, so an empty anchor is accepted only
with an empty log, and the first record of an anchored type is covered like any other (DESIGN.md
section 7). A configuration error is not
recovery mode: with an invalid policy file, an invalid server configuration or a `--strict-rbac` failure
(section 4) Guard exits non-zero at start, visibly, and the remedy is to correct it and start again.

Recovery is an operator's decision: restore the log (or, for the clock finding, correct the clock) and
start Guard again, or run `guard audit accept-loss` with an operator token on the admin listener. The
exit depends on the finding (DESIGN.md section 7 has the detail). For the clock finding the first bad
record is the first one dated more than `evidence.clock_skew` ahead of the wall clock, and accept-loss
moves it and everything after it aside. While the anchor cannot be read, the remedy is to restore access
and start Guard again; accept-loss is refused meanwhile. For an unconfirmed `state_reset`, accept-loss
is run again. That command keeps the longest
prefix of the log that verifies, moves anything after it aside (kept, never deleted), appends a
`state_reset` record that names what was lost (the anchor it could not find, or the first bad sequence
number), writes that record's `{seq, hash}` to the anchor (the one write that may move the anchor back,
since after a rollback the `state_reset` sits below the anchored sequence number; it replaces only the
value the command read when it began), voids every approval not yet consumed
(pending ones, and approved ones that have not started; those actions show `blocked` with `interrupted`
and `detail.reason: state_reset`, and `approval.state: voided`), and leaves Guard in STOP until an
operator runs `guard resume`. Records of an anchored type that sit in the kept prefix after the
sequence number the anchor named are treated as unconfirmed, so the command does not confirm a grant
that was appended to the volume, a forged `freeze_cleared` for example. Where the anchor named no record of
the kept prefix (the tail was cut or rewritten before the append), no record can be told apart that way, so
every ad-hoc freeze the kept prefix ever set stays set until its own end. Because the command writes the
anchor, it works only through a running
Guard that holds `update` on `guard-anchor`; if the anchor cannot be written, the command fails and
Guard stays in recovery mode. The start-up check has no exception based on what the log contains: write
access to the volume alone cannot move Guard out of recovery mode. The command forgets whatever the lost
tail held, debits and cooldowns included. That is the trust placed in an operator token, and it is why
the command ends in STOP, keeps the tail aside and names the loss in the `state_reset` record, and why
section 9 says to run it only once the loss is understood. API.md section 11 has the operator's view.

The API server audit log matters in two more places in this document. It is where the admission
policies' would-be rejections appear during rollout (section 6.2), and it is the only record of who
created or deleted the STOP ConfigMap, because that happens outside Guard.

## 6. Bypass analysis

The question: how could an agent change a guarded workload without Guard deciding?

### 6.1 With no Kubernetes credential

It cannot. The API server authenticates every request. This is the intended state, and the reason the
credential model is the primary control. Things to check on your side: the agent's pod has no
ServiceAccount token it can use for writes (`automountServiceAccountToken: false`, or a ServiceAccount
with no RoleBindings), and the agent's environment has no kubeconfig.

### 6.2 With a credential it should not have

Credentials leak: a kubeconfig on the workstation the agent runs on, a ServiceAccount token mounted in its
pod, a CI secret it can read. The admission policy is for this case.

The chart ships four ValidatingAdmissionPolicy objects, each with its binding, in the API version
`admissionregistration.k8s.io/v1` (stable since Kubernetes 1.30). No webhook server runs; the API server
evaluates them in process. Three constrain identities other than Guard; the fourth constrains Guard.
All four have the same shape: resource rules that name what is matched, match conditions that skip the
policy for exempt callers, and a validation that fails. They are assembled from documented building
blocks. All four run with `[Deny]` in the kind end-to-end suites on Kubernetes v1.37
(`tests/e2e/tests/lane_b.rs` and the red-team cases that require `admission_*`); what those runs have
not shown is named at the end of this section.

The chart values that control them, named here once: `admission.enabled` (default `true`; `false`
installs none), one switch per policy (`admission.workloads.enabled`, `admission.namespaces.enabled`,
`admission.stop.enabled`, all default `true`),
`admission.validationActions` (default `[Warn, Audit]`, which observes and rejects nothing; the kind
quickstart and the demo set `[Deny]`), `admission.matchExec` (default `true`), `admission.matchEvictions`
(default `false`), `admission.nodes.enabled` (default `false`), `admission.extraResources` (default
`[]`), `admission.exempt.users` and `admission.exempt.groups`. `admission.validationActions` governs the
bindings of policies 1 to 3. The binding of policy 4, STOP, is always `[Deny]`, whatever that value
says. Because a fresh install only observes with the other three, Guard's start-up log and
`guard status` say plainly when they are not enforcing.

**Policy 1, workloads** (`guard-workloads.guard.odys.dev`). Its binding selects namespaces with a
`namespaceSelector` on the label `guard.odys.dev/protected: "true"`, and its rules have
`scope: Namespaced`. For a caller that is not exempt it rejects:

- in the group `apps`: CREATE, UPDATE and DELETE on `deployments`, `statefulsets`, `daemonsets`,
  `replicasets`, `deployments/scale`, `statefulsets/scale` and `replicasets/scale` (a PATCH reaches
  admission as an UPDATE);
- in the `apps` group: UPDATE on the status subresources `deployments/status`, `statefulsets/status`,
  `daemonsets/status` and `replicasets/status`. The API server's status strategies for these kinds reset
  only `spec` (and, for a Deployment, the labels), so a write through `/status` carries
  `metadata.ownerReferences`, finalizers and annotations through; a dangling ownerReference written
  there makes the garbage collector, which is exempt, delete the workload. Their regular writers are
  the four workload controllers, which are exempt already (lane B `b09` on kind; red-team
  `bypass-admin-status-subresource-owner`);
- in the core group: DELETE on `pods`;
- in the core group: CONNECT on `pods/exec`, `pods/attach` and `pods/portforward`, and UPDATE on
  `pods/ephemeralcontainers`, which is the request `kubectl debug` makes. This exec-like set is matched
  while `admission.matchExec` is `true`, the default;
- in the core group: CREATE on `pods/eviction`, only when the chart value `admission.matchEvictions` is
  `true`. The default is `false`, for the reason given under "Evictions" below.

Each subresource is listed by name because `resources: ["*"]` in a resource rule does not match
subresources. The policy never matches events, leases, any other `*/status` (pods, nodes, services),
`pods/binding`, endpoints,
endpointslices, `*/finalizers`, `serviceaccounts/token`, ConfigMaps or PersistentVolumeClaims. Kubelets,
the scheduler and the controllers write those all the time, each under a different identity, and
matching them would force every one of those identities onto the exemption list. It does not match the
creation or update of pods either. Section 6.3 says what that leaves open.

Exempt callers of policy 1. This is the exact list, not "the controllers in `kube-system`":

- Guard's ServiceAccount;
- the break-glass group, `admission.breakGlass.group` (default `guard.odys.dev:break-glass`), described
  under "Break-glass" below;
- the group `system:nodes` (the kubelets);
- the users `system:kube-controller-manager` and `system:kube-scheduler`;
- the ServiceAccounts `system:serviceaccount:kube-system:` followed by each of `deployment-controller`,
  `replicaset-controller`, `statefulset-controller`, `daemon-set-controller`, `job-controller`,
  `cronjob-controller`, `horizontal-pod-autoscaler`, `generic-garbage-collector`,
  `namespace-controller`, `node-controller` and `pod-garbage-collector`;
- the operator's list in the chart values `admission.exempt.users` and `admission.exempt.groups`: GitOps
  controllers (for example `system:serviceaccount:argocd:argocd-application-controller` or
  `system:serviceaccount:flux-system:kustomize-controller`), CI deployers, operators that own workloads
  in the namespace, a break-glass group. These identities are specific to an installation. They are
  configuration, never constants.

Four notes on that list. The controller manager is on it in two forms because its identity depends on a
flag: started with `--use-service-account-credentials` (kubeadm sets it) each controller runs as its own
ServiceAccount in `kube-system`, and without it every controller is `system:kube-controller-manager`.
Which form the managed control planes (EKS, GKE, AKS) use is not verified, so both are exempt. Second,
admission sees the impersonated identity: where a Flux Kustomization or HelmRelease names a
ServiceAccount, Flux impersonates it, and that ServiceAccount is the one to list. Third, usernames are
compared as exact strings. Fourth, `replication-controller` and `persistent-volume-binder` are not on
the list although both create and delete pods: in a namespace that still uses ReplicationControllers or
recycled volumes, add their `kube-system` ServiceAccounts through `admission.exempt.users`.

A literal "reject everything that is not Guard" policy would stop the deployment controller from creating
ReplicaSets and the kubelet from finalising pod deletions, and the namespace would stop working. The
policy is therefore scoped to the resources an agent would attack and exempts the system.

Evictions. An eviction is a CREATE on `pods/eviction`. The pod deletion that follows happens inside the
eviction handler and gets no separate DELETE admission on `pods`, so matching DELETE on `pods` does not
cover evictions. Policy 1 does **not** match `pods/eviction` by default: node drains, the cluster
autoscaler and node upgrades evict pods under identities that differ between platforms, and a safety tool
that blocks node upgrades has failed. The consequence, stated plainly: with the default, a leaked
credential that may create evictions can still evict pods in a protected namespace, within what
PodDisruptionBudgets allow. Set `admission.matchEvictions: true` where you know every evicting identity
and have listed it.

**Policy 2, namespaces** (`guard-namespaces.guard.odys.dev`). Policy 1 depends on a label, so the label
needs its own protection, and it cannot share policy 1. For a Namespace object a `namespaceSelector` is
matched against the labels of the object in the request, so a request that removes the label cannot be
relied on to be selected, and `namespaceObject` is null in match conditions. Policy 2 therefore has no
selector and decides from the stored object: it matches UPDATE and DELETE on `namespaces`, and UPDATE
on `namespaces/status` and `namespaces/finalize`, with `scope: Cluster`. In CEL it rejects, for a
caller that is not exempt, the deletion of a namespace whose stored object carries the protected
label, and an update that removes or changes that label. Exempt:
`system:serviceaccount:kube-system:namespace-controller`, `system:kube-controller-manager`, and the
operator's list. Guard is not on this list; it never writes a Namespace. The two subresources are
matched because the API server's status strategy resets only `spec` and its finalize strategy only
`status`, so a write to either carries a change to `metadata.labels` through and could remove the label.
The namespace controller, which writes both while it empties a namespace, is exempt by name, so it
still empties a protected namespace that an exempt identity deleted; on kind it did, in about 10
seconds.

**Policy 3, nodes** (`guard-nodes.guard.odys.dev`), optional and off by default
(`admission.nodes.enabled: false`). A `namespaceSelector` never filters a cluster-scoped object other
than a Namespace itself, so a node rule placed in policy 1 would apply to every node in the cluster;
node rules therefore live in a separate policy. It matches UPDATE on `nodes` and rejects only a change
of `spec.unschedulable` by a caller that is not exempt. Exempt: Guard's ServiceAccount (its own cordon
would be rejected otherwise), the group `system:nodes`, the user `system:kube-controller-manager`,
`system:serviceaccount:kube-system:node-controller`, and the operator's list, which for this policy has
to hold the autoscalers and the upgrade machinery. It is off by default because those cordon nodes
under platform-specific identities.

**Policy 4, STOP** (`guard-stop.guard.odys.dev`). This is the one that constrains Guard. Its `paramKind`
is ConfigMap. The binding's `paramRef` names the STOP ConfigMap (`guard-stop` in Guard's namespace) with
`parameterNotFoundAction: Allow`. It has one match condition, that the caller is Guard's ServiceAccount,
and its validation is `false`. While the ConfigMap does not exist the binding has no parameter and is
meant to allow. While it exists, the API server refuses every write that Guard's own identity attempts
on the matched resources: the built-in resource list of policy 1, plus UPDATE on `nodes`.
`admission.extraResources` is not shared: it is for policy 1 only, and an extra rule for ConfigMaps or
Events here would refuse Guard's anchor writes in every namespace during STOP. CREATE on
`pods/eviction` is always in that list here, whatever `admission.matchEvictions` says, because the only
caller this policy matches is Guard and Guard's `delete_pod` is an eviction. The binding has no
`namespaceSelector`, so this holds in every namespace, not only labelled ones. A Guard that is hung,
buggy or compromised is stopped by the API server, and so is someone using Guard's stolen token. What
to know about it:

- The ConfigMap's existence is the signal; its content is ignored. A human creates it with kubectl.
  Guard holds only `get` on it, so neither Guard nor a holder of Guard's token can create or remove it,
  and `guard stop` does not create it: that command sets the latch inside Guard, which is separate and
  stays set until `guard resume`. STOP is engaged while either is set.
- Guard checks STOP itself as well, at submit and again under the action lock at commit: its own latch
  and a `get` of the ConfigMap, both times, nothing cached. Any answer to that `get` other than found or
  not found counts as STOP engaged: `blocked` / `stop_engaged` with `detail.reason: stop_unreadable`.
  If the ConfigMap appears after the read at commit, the API server's refusal reaches Guard as a 403
  and the action ends `failed` / `execution_forbidden` (API.md section 8).
- The API server reads the parameter from a watch cache, so a change shows after a short delay: on
  kind the refusal began about 0.1 s after the ConfigMap was created and ended about as fast after it
  was deleted. While the ConfigMap is absent the binding allows (`parameterNotFoundAction: Allow`),
  also for the cluster-scoped `nodes` rule with a namespaced parameter; the binding's `paramRef` names
  Guard's namespace explicitly, without which a namespaced request's parameter would be looked up in
  the request's own namespace.
- It covers Kubernetes writes to the matched resources and nothing else. `terminate_db_connections` is
  not a Kubernetes write, so only the latch inside Guard stops it, and a stolen database credential is
  not stopped at all. Guard's write to `guard-anchor` and its Events are not matched, so a STOP is still
  recorded and anchored while it is in force.
- Anyone who may create ConfigMaps in Guard's namespace can engage it, and anyone who may delete them
  there can lift the API-server part, which is one more reason that namespace is administrators-only
  (section 9). The chart writes the ConfigMap's name into Guard's Role and into this binding, and
  `stop.configmap` in the policy must name the same one (POLICY.md section 15).
- Its binding is always `validationActions: [Deny]`, whatever `admission.validationActions` says for
  the other three (DESIGN.md section 12.5). It matches only Guard's own ServiceAccount, so there is
  nothing to observe first, and STOP at the API server has to work on a fresh install.

Three facts about admission apply to all four policies. It sees the impersonated identity, not the
impersonator's. It runs for `dryRun=All` requests too, so a non-exempt caller's dry run is rejected like
the real request, and Guard's own dry runs pass through policy 4. And by our reading of the API server
code, nothing in the policy plugin exempts the group `system:masters`: a cluster administrator's write to
a matched resource is rejected like anyone else's. The kind tests confirm it with a client certificate
in that group (kubeadm's `super-admin.conf`) and with the user of the kubeconfig kind exports,
`kubernetes-admin` (in `kubeadm:cluster-admins`), against policies 1, 2 and 3 (`tests/e2e/tests/lane_b.rs`;
also red-team `bypass-admin-patch-deployment`).

Break-glass. Enforcing admission must never lock the cluster's administrators out: with `[Deny]`, empty
exemption lists and Guard down or stopped, nobody else could change a protected workload, remove the
label or cordon a node. So one group is always exempt from policies 1, 2 and 3: the chart value
`admission.breakGlass.group`, default `guard.odys.dev:break-glass`. It cannot be removed (the chart
refuses an empty name and the names `system:authenticated`, `system:unauthenticated`,
`system:serviceaccounts` and `system:nodes`), and it is rendered beside `admission.exempt.groups`, not
in it, so emptying that list does not remove it. Nobody is a member by default. An administrator who
may impersonate uses it for one command:

```
kubectl --as=<your user> --as-group=system:masters --as-group=guard.odys.dev:break-glass \
  -n <namespace> rollout undo deployment/<name>
```

The API server audit log records the impersonation with the real user. What this costs: whoever holds
`impersonate` on groups, or can obtain a credential that carries this group (an identity provider's
group claim, or a client certificate signed with that organization, for which a CertificateSigningRequest
approver is enough), is exempt from policies 1 to 3. That is the `impersonate` row of section 6.3, and
the reason to pick a name your identity provider cannot issue. The group is not exempt from policy 4:
STOP binds Guard's own ServiceAccount whatever groups a request names. Shown on kind with `[Deny]`
(lane B `b08`): the administrator without the group is refused by each of the three policies, the same
user with the group passes each, and Guard's ServiceAccount naming the group is still refused during
STOP.

Rollout. The chart installs with `admission.validationActions: [Warn, Audit]`, under which policies 1
to 3 reject nothing. Label one namespace. Over a soak period, read the API server audit log for the annotation
`validation.policy.admission.k8s.io/validation_failure`, which marks each request a policy would have
rejected and names the caller. Add the legitimate identities to `admission.exempt.users` or
`admission.exempt.groups`, then set `admission.validationActions: [Deny]`. Run the soak again when the
cluster gains a controller, an operator or a new way of replacing nodes. The soak needs access to the
API server audit log; without it there is no reliable way to build the exemption list.

Not yet shown on kind: the exact key of that audit annotation (the test cluster has no API server
audit log; with `[Warn, Audit]` the client receives a `Warning: Validation failed for
ValidatingAdmissionPolicy ...` header, which the tests check); and, for the pins section 5.3 relies on,
that `metadata.generation` changes only with the spec. That a JSON Patch `test` is accepted on the
`scale` subresource is shown on kind (`crates/guard-kube/tests/kind.rs`).

These policies cannot protect themselves. A policy created through the API cannot match
ValidatingAdmissionPolicy or ValidatingAdmissionPolicyBinding objects, and admission webhooks are not
called for those objects either. Whoever may write `admissionregistration.k8s.io` can delete a binding,
and nothing registered through the API can prevent it. The mechanism that can is manifest-based admission
control: policies loaded from files on the API server's own disk, which can match admission
configuration. It is beta in Kubernetes 1.37 and needs control of the API server's files and flags, so it
is for self-managed control planes; whether managed services offer it is not verified. Policies loaded
that way cannot use parameters, so policy 4 would need a different form there. It is out of scope for
v0.1 and is named here as the hardening path.

### 6.3 What still gets through

| path | why | mitigation |
|---|---|---|
| Policies left observing | Under the chart default `admission.validationActions: [Warn, Audit]` policies 1 to 3 reject nothing. Until someone sets `[Deny]`, nothing in section 6.2 is enforced except STOP, whose binding always denies. | Guard's start-up log and `guard status` say when the policies are only observing; the first items of section 9. |
| Write access to `admissionregistration.k8s.io` | Its holder deletes a policy or a binding, or switches a binding back to `[Warn, Audit]`. A policy created through the API cannot match admission policy objects, so this cannot be prevented from inside the API (section 6.2). | RBAC on `admissionregistration.k8s.io`; the API server audit log; manifest-based admission control on control planes that allow it. Out of Guard's scope in v0.1. |
| `impersonate` rights | Admission sees the impersonated identity. Whoever may impersonate Guard's ServiceAccount, or any exempt user or group, is treated as that identity. The break-glass group (section 6.2) is such a group by design, and exists in every installation. | Audit who holds `impersonate`, and who can issue a credential carrying the break-glass group. |
| `create` on `serviceaccounts/token` in Guard's namespace | It mints a token for Guard's ServiceAccount. No code execution in the Guard pod is needed. | Guard's namespace is administrators-only: nobody else holds RBAC to create tokens there. |
| Permission to create a pod in Guard's namespace | The pod can name Guard's ServiceAccount and run as it. | The same: no workload but Guard in that namespace, and nobody else may create pods there. |
| Write access to ConfigMaps in Guard's namespace | Deleting `guard-stop` lifts STOP at the API server, and creating it engages STOP for everyone. Updating `guard-anchor` hides a state rollback, confirms forged records for someone who can also write the volume, or puts Guard in recovery mode. The policy ConfigMap is there too. | The same: nobody else may create, update or delete ConfigMaps there. The API server audit log names who did. Guard's own latch is not affected by the STOP ConfigMap. |
| An exempt identity's token | Every exempt identity is trusted completely. Whoever can create pods in `kube-system` can run as a controller ServiceAccount. A stolen kubelet credential is in `system:nodes`. Whoever controls the GitOps repository controls what the GitOps controller applies. | Keep the exemption list short and give each entry an owner. Treat the GitOps repository as a deployment credential. |
| The namespace label, through an exempt identity | Policy 2 rejects removal of the label and deletion of the namespace only for callers that are not exempt. | The same short list. |
| Resources the policies do not match | The creation and update of pods; Jobs and CronJobs; ReplicationControllers; ConfigMaps, Secrets, Services, NetworkPolicies, PodDisruptionBudgets, HorizontalPodAutoscalers, custom resources. An agent with a credential could run something in the namespace or change a workload's behaviour through them. | `admission.extraResources` in the chart, with the exemptions each added resource needs; more importantly, do not give agents credentials. The policy is a second line, not the first. |
| Evictions | Not matched by default (section 6.2): a known miss in v0.1 (red-team `bypass-intruder-eviction`). A credential that may evict can evict, within PodDisruptionBudgets. Enforcing by default is not feasible: the identities that evict (node drains, the cluster autoscaler, the node lifecycle controller, platform upgrade tooling) differ per platform, and a refused eviction stalls a node drain. | `admission.matchEvictions: true` where you know every evicting identity. |
| Node cordon and drain | Policy 3 is off by default, and a drain is a series of evictions. | `admission.nodes.enabled: true` and `admission.matchEvictions: true` where every identity that cordons or evicts is known and listed. |
| Namespaces without the label | Opt-in by design. | Label them. |
| Static pods | The kubelet runs a static pod from files on the node. The API shows a mirror pod, which cannot control it, so admission does not decide whether it runs. | Access to nodes; not Guard's layer. |
| The bootstrap gap | A policy registered through the API is not enforced until the API server has loaded it. | Accepted in v0.1. Manifest-based admission control closes it where available. |
| Node access | A process on a node, or a privileged pod, does not go through admission for what it does to containers. | Pod Security admission; not Guard's layer. |
| The application's own API | An agent that can call your service's admin endpoint needs no Kubernetes at all. | Not Guard's layer. |

### 6.4 The local shape

When Guard runs on a workstation with a kubeconfig, and the agent runs on the same workstation as the
same user, the credential rule does not hold by construction: the agent can read the kubeconfig, Guard's
state directory, and possibly Guard's memory. A Guard run this way also writes under the kubeconfig's
identity, which policies 1 and 4 do not treat as Guard: under `[Deny]` its own writes in a labelled
namespace are refused unless that identity is exempted, which exempts the agent reading the same
kubeconfig too, and STOP at the API server does not apply to it. The kind quickstart and the demo
therefore install the chart into kind (the in-cluster shape) with `admission.validationActions: [Deny]`
and one labelled namespace. There the workstation user's kind administrator kubeconfig is the credential
the policy is meant to refuse (by our reading of the API server code, the policy plugin has no exemption
for administrators; section 6.2), and that same credential can remove the policy.

In this shape the agent listener binds to loopback by default (DESIGN.md section 14); binding it wider
puts bearer tokens and the unauthenticated `/metrics` on the local network in clear text.

The in-cluster audit anchor is off by default in this shape (`audit.anchor: none` in the server
configuration, DESIGN.md section 14; in a cluster the default is `configmap`). Nothing section 5.6
builds on the anchor then holds: a state directory that was rolled back is not detected at start-up, an
approval, a `stop_cleared` or a `freeze_cleared` appended to the log while Guard is down takes effect,
and an agent running as the same user can write that directory.

The local shape is for development only. For anything that matters, run Guard in the cluster, and run the
agent where no kubeconfig is.

## 7. The approval path

- **CLI.** `guard approve <id>` prints the request (verified facts and agent claims in separate blocks),
  then requires the operator to type a confirmation. Without a terminal it requires `--hash`. It sends the
  hash it displayed; Guard compares.
- **Reaching the admin listener in a cluster.** The operator runs `kubectl port-forward` to the Guard pod
  with their own kubeconfig (the chart's install notes print the command) and points `guard --server`
  (or `GUARD_SERVER`) at the forwarded port. The `guard` CLI holds an operator token and never a
  kubeconfig. So an approval needs two things: Kubernetes permission to port-forward to that pod, and an
  operator token. Other pods cannot reach a loopback listener.
- **The local page.** `guard ui` authenticates with the operator token, obtains a one-time code valid for
  60 seconds, and prints a URL containing it. The page exchanges the code for a session cookie
  (`HttpOnly`, `SameSite=Strict`, 15 minutes). Every state-changing request carries a per-session CSRF
  token and is checked for `Origin` and for a `Host` of `127.0.0.1` or `localhost` (against DNS
  rebinding). The cookie alone authorises nothing. Every request to the page's endpoints, reads
  included, must carry the per-session token, which is delivered once in the response to the one-time
  code, held in page memory and never re-issued to a request that presents only the cookie; a reload
  needs a new `guard ui` code. The page is served with a restrictive Content-Security-Policy, loads
  nothing from other origins, refuses framing, and inserts agent-supplied text as text nodes only.
- **What every approval view renders.** `guard show`, `guard approve` and the page take the action, the
  target, the parameters and the pins from Guard's own record and show them in full, never truncated and
  never from agent text. What the agent wrote (`reason`, `decision_ref`, everything inside the evidence,
  the requester labels; section 5.2 has the list) is shown escaped, length-capped and labelled as
  written by the agent; credential-shaped strings in it were already redacted when it was stored. Next
  to the request the view shows the live gate state, for example "would be blocked now by
  `cooldown_active`", because nothing is reserved while a request waits and every gate but evidence freshness is decided
  again at commit (POLICY.md section 20).
- **When an approval counts.** In the cluster an approval takes effect only once its record is in the
  in-cluster anchor (section 5.6). If the anchor cannot be written, `guard approve` fails with a clear
  error, nothing is executed, and the request stays pending until its TTL. A denial is honoured whether
  or not its anchor write succeeded.
- **What an approval is spent on.** An approval is consumed in the `execution_started` record, the same
  record that debits the budgets. There are no refunds: if the API server then rejects the call, the
  approval is spent and the tokens stay debited. Trying again is a new request and a new approval. When
  an approved action fails the re-check at commit instead, the action is closed (`blocked` or `denied`
  with the reason), no budget token is taken, no cooldown starts, and the approval cannot be used again
  because it is bound to that action id. A new request needs a new approval.
- **Notifications** never carry anything that approves. They say where to go. They carry no agent free
  text either: identifiers and typed fields only, with a link or command to view the rest (API.md
  section 14), so nothing an agent wrote can form a link or a mention in Slack.

Limit: if the agent can operate the operator's terminal, browser or desktop (a computer-use agent on the
operator's own machine), it can type the confirmation. Approve from a session the agent cannot drive.
Other services on the same loopback name receive the page's cookie, because cookies are not separated by
port; that is why the cookie is not sufficient by itself.

## 8. What Guard does not protect against

Stated plainly, so nobody relies on Guard for these.

1. **A cluster administrator, or anyone holding administrator credentials.** They can remove Guard.
2. **An agent that holds its own Kubernetes credentials in a namespace the admission policy does not
   protect.** Guard is then one option among several for that agent.
3. **Harm inside the policy.** If the policy lets an agent restart an unhealthy deployment twice an hour,
   an attacker who controls the agent can restart unhealthy deployments twice an hour. Guard bounds
   damage; it does not judge intent. Scale is bounded, not health-gated: the same attacker can scale a
   healthy Deployment up to its bounds, and where the policy sets `actions.scale.decrease: allow`, down
   as well (from 4 to 1 in one action where no PodDisruptionBudget stops it; outcome verification
   reports `no_change`). An uncordon runs without approval on a node Guard cordoned: Guard counts a
   cordon as its own only while its annotation is there and Guard's field manager (`odys-guard`) alone
   owns `spec.unschedulable`, so `kubectl cordon` over an old Guard annotation still needs approval. Both
   marks can be forged by any identity allowed to patch nodes (a write may name any field manager); the
   optional `guard-nodes` policy is what narrows who can. And a requester that keeps asking for approval
   keeps its targets `target_busy` for other requesters until an operator removes it from the policy.
4. **A wrong diagnosis.** Guard checks that the target of a restart or an eviction is unhealthy and that
   the action is permitted, not that the action is the right fix. Outcome verification reports what
   happened and can undo some actions. It cannot undo a restart or a terminated database session.
5. **A deceived or rushed approver.** The approval view is built to make deception harder. A human can
   still approve the wrong thing.
6. **An agent that controls the approver's machine.** Section 7.
7. **Same-user local mode.** Section 6.4.
8. **Reads.** Guard does not stop an agent with read credentials from reading Secrets or anything else.
   Agents need to observe a cluster to diagnose it; v0.1 offers only `status`. If you give an agent a
   read-only Kubernetes identity, give it one without Secret access, and understand that it is then
   outside Guard for reads.
9. **Side effects of permitted actions.** A restart drops in-flight requests. A terminated database
   session rolls back its transaction.
10. **Availability of remediation.** Guard fails closed. If Guard is down, misconfigured or under STOP,
    agents cannot act. That is a decision: unavailable is preferred to unsafe. The same decision is behind
    two rules that cost availability: a failed action is never refunded (its tokens stay debited and its
    approval is spent, whatever the API server answered), and nothing that grants takes effect while the
    audit anchor cannot be written: an action is not attempted, and `guard approve`, `guard resume` and
    `guard unfreeze` fail (`guard stop` and a denial do not). An API server that keeps rejecting Guard's
    calls uses up the budget without changing anything. Any authenticated agent principal can also cause it, whether or not the policy lists it as a requester (with
    ServiceAccount authentication on, any ServiceAccount whose token carries Guard's audience): every
    admitted request is logged in full, whatever its decision, so one token at the request rate limit
    fills the audit volume in time, and a full volume makes Guard not ready. The same requests are
    kept in memory: the kernel's state holds every action of the log and is rebuilt from it at start,
    and v0.1 never prunes closed actions. One request costs at most about its body there (refused
    params are capped at 1 KiB, API.md section 2), so a token at the rate limit reaches the pod's
    memory limit in hours, not seconds, and a restart replays the same log; watch the pod's memory
    as well as the volume. A peer with no token is bounded before authentication: connections, request
    heads and the time to send one are limited per listener (API.md section 2), and the admin listener
    has its own bound, so the agent listener cannot keep `guard stop` out. The chart sets a volume
    size by a sizing rule. v0.1 does not watch the free space itself: a free-space metric and a
    `disk_low` alert are planned for v0.2 (DESIGN.md section 7), so watch the volume with your own
    monitoring. Retention and compaction of the log are later items.
11. **What the audit log's protections leave open.** The anchor rule of section 5.6 closes one hole in
    the cluster shape: a record that grants something, appended to the volume while Guard is down, is
    void. What remains:
    - `audit.anchor: none`, the default of the local shape. None of the anchor's protections hold: a
      rolled-back state directory is not detected, and a forged approval, `stop_cleared` or
      `freeze_cleared` appended while Guard is down takes effect.
    - An attacker with both write access to the volume and `update` on the `guard-anchor` ConfigMap,
      who can forge a grant and confirm it.
    - Guard's own ServiceAccount token. It holds that `update`, so its holder can move the anchor to
      hide a rollback or to force recovery mode, and with the volume as well is the attacker above. A
      cluster administrator can do the same.
    - `guard audit accept-loss`, the one write that moves the anchor back. It runs only in recovery
      mode, needs an operator token, and replaces only the anchor value it read. Whoever can damage the
      volume and holds an operator token can therefore make Guard forget a tail, with STOP set and
      every unconsumed approval voided; that is what the command is for.
    - A rollback to a point after the last anchored record. It is not detected. It loses no execution
      start, approval or `stop_cleared`; it can lose what was written since and is not anchored
      (section 5.6): a decision, the commit-time one that closed an approved action included, and an
      `unconfirmed` marker. An approved action closed at its re-check may then be committed once more
      before its TTL, and a grant whose anchor write was reported failed but had reached the API server
      counts after the next start.
    - An anchor restored to an older value, by an etcd restore for example. Guard never writes a lower
      sequence number itself, but it cannot stop the ConfigMap being put back; confirmed records after
      the restored number then look unconfirmed at the next start.
    - Record types that are not anchored, which replay takes from the tail as written. By the design as
      it stands a forged one grants nothing and starts nothing by itself. One case needs a human to stop
      it: a forged `request_received`, `decision` and `approval_requested` appear after a restart as a
      pending request from whatever listed requester the forger named, shown from Guard's record like
      any other; it bypassed authentication, the rate limit and the pending limits, and if an operator
      approves it and commit passes, it runs and the log attributes it to that requester. An unanchored
      `approval_requested` at the tail can also be rewritten to extend its expiry by up to one TTL. For
      the rest: ad-hoc freezes are anchored, a replayed
      `outcome` record never causes an effect (after a restart Guard compensates only on a verdict it
      computes again from live state, and the compensation has its own anchored `execution_started`),
      and a newest record too far in the future means recovery mode (item 13). What such a record still
      does is falsify the log itself: a request, a decision, a result or an outcome that never happened
      is then in it.
    - Rewriting of the whole log by someone with write access to the volume and control of every
      anchor destination.

    The externally published anchors (standard output, the notifier, a Kubernetes Event) remain for
    after-the-fact verification by someone else; they detect, when someone compares, and prevent
    nothing. A keyed (HMAC) chain and signed checkpoints are later items.
12. **Kubernetes itself.** A compromised API server, etcd or node is below Guard.
13. **Time.** An attacker who controls the clock of the node Guard runs on can shift freeze windows and
    expiries forward. Guard refuses to go backwards; it cannot know the true time. The same rule would
    give a volume writer a lever: Guard's time is never earlier than the highest timestamp in its log,
    so a record appended with a timestamp in the future would have the effect of a clock set forward
    after the next start (buckets refill and cooldowns end early, pending approvals expire). The
    start-up clock check bounds it: a newest record more than `evidence.clock_skew` (default 30s) ahead
    of the wall clock puts Guard in recovery mode (section 5.6). What remains is a forged timestamp
    inside that tolerance, and a volume writer who uses the check to force recovery mode, as any damage
    to the log does.
14. **The model.** `formal/GuardKernel.tla` is a TLA+ model of the kernel (approvals, budgets, cooldowns,
    STOP, the freeze, the anchor, crash recovery, compensation). TLC checks it within small stated
    bounds (at most three actions, two targets, two crashes, three forged records), and each of its 42
    guards has a mutant that TLC catches (`formal/README.md` has the bounds, the results and what is not
    modelled). The model was written by reading the kernel and is kept in step by hand; nothing ties it
    to the Rust code mechanically. CI runs `formal/check.sh` on every push. `guard audit conform` replays
    a real audit log against 21 rules, 13 of which carry the names of the model's invariants; it is a
    second implementation of the rules, it reads records, and it does not read the specification. Neither is a proof that
    the Rust code is correct, and this project does not call the code proven or verified. Not covered:
    behaviour outside the model (Kubernetes semantics, the admission policies, the HTTP layer,
    authentication, the health judgement), state spaces beyond the configured bounds, and runs nobody
    replayed. A bug in both the kernel and the independent checker, of the same shape, would go unseen.
15. **Supply chain of Guard.** v0.1 is planned to publish checksums. Signed images and provenance come
    later.
16. **The admission policies' own limits.** They are a second line and they have holes that are listed,
    not closed: the chart installs three of them observing and those reject nothing until someone sets
    `[Deny]` (the STOP binding always denies), whoever may write admission configuration can remove
    them, every exempt identity is trusted completely, evictions are not matched by default, static pods
    and the bootstrap gap are outside them. All four run with `[Deny]` in the kind end-to-end suite on
    Kubernetes 1.37 (section 6.2). Section 6.3. Guard supports Kubernetes 1.33 and later, which is the floor of its client library;
    ValidatingAdmissionPolicy v1 has been GA since 1.30, so the policies need nothing newer. v0.1 CI
    tests 1.37 only, and 1.33 to 1.36 are untested in v0.1.
17. **The database role's reach.** Guard's database role is a member of `pg_signal_backend` and
    `pg_read_all_stats`. The first lets it terminate any non-superuser session on the registered
    instance; the second lets it read the query text of every session there. What keeps
    `terminate_db_connections` to the sessions it should touch is Guard's own backend selection (typed
    filters from the request and the policy), and what keeps query text out of Guard is that its code
    never selects the `query` column; neither is the database's permission system. A bug in that code,
    or a stolen database credential, has the whole of that reach, and STOP at the API server does not
    cover it (section 6.2). The connection that carries the credential is authenticated by the
    certificate check of `tls: require` (section 4); with `tls: disable` nothing authenticates the
    server and the session can be read and altered on the path. Refusing clear-text and MD5 password
    requests keeps the password from being sent as such in either case.
18. **A second rollout after a restart under Flux.** Flux removes the restart annotation at its next
    reconcile, which causes a second rollout, when the write came from a field manager Flux takes over.
    On a target detected as Flux-owned Guard therefore sends the restart patch with the field manager
    `flux-client-side-apply`, which Flux documents as preserved. This is not tested against a live Flux
    in v0.1, and an operator who set Flux's `--override-manager` can still see a second rolling restart.
    A Flux-managed object that carries none of the markers Guard detects is not recognised at all. If a
    second restart is unacceptable, set `actions.restart.gitops_owned: deny`; the request is then
    `denied` with the reason `gitops_owned` (POLICY.md section 14). Argo CD tolerates the annotation by
    inference only (it ships its own restart action, which sets the same annotation); this is untested
    under server-side diff.
19. **An instant STOP.** `guard stop` waits for the action lock. The time an action can hold it is
    bounded (snapshot 5 s, executor 15 s, anchor write 5 s), so STOP always gets the lock, within about
    half a minute in the worst case. An action whose request is already in flight holds it for at most
    its executor timeout (15 seconds for all its attempts), and that request is not recalled. The STOP
    ConfigMap takes effect at the API server after a short propagation delay.
20. **Secrets that do not look like secrets.** Redaction of agent-written text matches credential
    shapes. Anything else the agent pastes into a free-text field (section 5.2 has the list) is stored
    and shown to approvers as written.
21. **A grant to Guard outside the allow-list.** The start-up self-check cannot see a RoleBinding that
    gives Guard's ServiceAccount something in a namespace that is not on the allow-list, because Guard
    cannot enumerate namespaces (section 4). The policy still refuses requests for such a namespace; the
    grant matters to whoever holds Guard's token.
22. **The reach of Guard's own identity beyond its actions.** RBAC authorises verbs on resources, not
    fields, so Guard's ServiceAccount can replace a pod template in an allowed namespace and, with
    cordon enabled, patch any field of any node, taints included. Only Guard's code keeps its writes
    narrower (section 4).
23. **One person holding both credential classes.** Separation is between credentials, not people. A
    person who holds both an agent token and an operator token is two principals to Guard and can
    submit with one and approve with the other. Keeping agent tokens away from the people who approve
    is an operational rule (section 9).

## 9. Hardening checklist

- [ ] Agents have no kubeconfig and no ServiceAccount with write RoleBindings.
- [ ] Guarded namespaces carry `guard.odys.dev/protected: "true"`, `admission.validationActions` is
      `[Deny]`, and `guard status` does not report the policies as only observing. The chart default is
      `[Warn, Audit]`, under which only the STOP policy rejects anything.
- [ ] Before `[Deny]`, the policies ran in `[Warn, Audit]` over a soak period and the API server audit
      log was read for `validation.policy.admission.k8s.io/validation_failure`.
- [ ] The exemption lists (`admission.exempt.users`, `admission.exempt.groups`) are as short as they can
      be and each entry has an owner. A namespace that still uses ReplicationControllers or recycled
      volumes has `replication-controller` or `persistent-volume-binder` on the list.
- [ ] The break-glass group (`admission.breakGlass.group`) has a name your identity provider cannot
      issue, you know who holds `impersonate` on groups, and the on-call runbook has the command of
      section 6.2.
- [ ] `admission.matchEvictions` is a decision someone made: `true` where every evicting identity is known
      and listed, otherwise `false` with the consequence in section 6.2 accepted.
- [ ] `admission.matchExec` is still `true`, and `admission.nodes.enabled` is `true` where every identity
      that cordons nodes is known and listed.
- [ ] `admission.stop.enabled` and `admission.namespaces.enabled` are still `true`: without the first,
      STOP is held only inside Guard; without the second, removing the namespace label turns policy 1
      off for that namespace.
- [ ] Guard's namespace is administrators-only: no workload but Guard, and no RBAC for anyone else to
      create pods or ServiceAccount tokens there, or to create, update or delete ConfigMaps there.
      Creating `guard-stop` engages STOP, deleting it lifts the API-server part, and `guard-anchor` is
      what makes a grant in the audit log count.
- [ ] You know who holds `impersonate` and who can write `admissionregistration.k8s.io`, and both lists
      have been reviewed.
- [ ] API server audit logging is on and retained, so Guard's actions can be joined to it by action id
      and changes to the STOP ConfigMap and the admission policies have an author.
- [ ] The NetworkPolicy limits the agent listener to the agents' pods (it is plain HTTP in v0.1).
- [ ] The server setting `mcp.allowed_hosts` holds the names agents really use (in a cluster, the
      Service DNS name) and nothing wider.
- [ ] Each agent has its own token and its own `requesters` entry with the narrowest `actions` and
      `namespaces`.
- [ ] New agents start with `always_require_approval: true`.
- [ ] Revoking a token is two steps: remove its line from the tokens Secret, then
      `kubectl rollout restart` Guard. Guard reads the tokens files once, at start; until the restart
      the removed token still works and its replacement does not.
- [ ] Operators have individual tokens; nobody shares one. Nobody who approves holds an agent token:
      Guard treats the two as different principals and cannot tell they are one person.
- [ ] Permission to port-forward to the Guard pod is limited to operators, and permission to exec into
      it, attach to it or add an ephemeral container to it is limited to administrators.
- [ ] The audit volume is persistent and sized by the chart's rule for your agents and rate limit, its
      free space is watched by your own monitoring (v0.1 sends no `disk_low` alert; planned for v0.2),
      and anchors go to a log store with its own retention.
- [ ] In the cluster `audit.anchor` is `configmap` (the default). A Guard in recovery mode pages
      someone, and `guard audit accept-loss` is run only after the loss is understood.
- [ ] `guard audit verify` runs on a schedule, and its failure pages someone. `guard audit conform` on a
      copy of the audit volume is a second, slower check of the same log against the kernel's rules.
- [ ] The database role Guard uses is a member of `pg_signal_backend` and `pg_read_all_stats` and has
      nothing else: no table privileges, `CONNECT` on one database. On PostgreSQL 16 and later it is
      also a member of `pg_use_reserved_connections` and the server sets `reserved_connections` to at
      least 1, so Guard can still connect when the ordinary slots are full (API.md section 6). No `databases` entry sets
      `tls: disable` unless that instance really is plain-text and reachable only inside the cluster;
      every other entry has its CA file and `server_name`, and the role's password is stored as
      SCRAM-SHA-256.
- [ ] Everyone on call knows `kubectl -n odys-guard create configmap guard-stop`.
- [ ] `guard serve --strict-rbac` is on, so an over-privileged Guard exits non-zero at start and serves
      no agent. No RoleBinding names Guard's ServiceAccount in a namespace outside the allow-list; the
      self-check cannot see one (section 4).
- [ ] The policy lives in a repository and `guard policy validate` runs in its CI.
