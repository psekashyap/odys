# ODYS Guard security model

Status: design, checkpoint (a). This document states what Guard defends, against whom, how, and where
the defence ends. The last part matters as much as the rest: section 8 lists what Guard does not protect
against.

To report a vulnerability, see the repository's top-level SECURITY.md (private disclosure address, added
at release).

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
| **Volume writer** | Someone who can write to Guard's state directory. | No. Detected in the cases section 5.6 lists, never prevented; one case there is not detected. |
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
- **B3** is limited by RBAC to the verbs Guard's actions need, in the namespaces on the allow-list.
- **B4** is enforced by the API server, independently of Guard being up, correct or uncompromised. It
  does not protect itself: whoever may write admission configuration can remove it (section 6.2).

## 4. Credential model

The rule the whole design rests on: **an agent never holds a credential that the Kubernetes API accepts
for a write.** It holds a Guard token. The only thing that token can do is submit typed requests to Guard.

| credential | held by | what it can do | stored as |
|---|---|---|---|
| Agent token `ogd_agent_…` | one agent | Submit and read its own actions on the agent listener. | Guard keeps the SHA-256 only. The agent keeps the token. |
| ServiceAccount token with audience `odys-guard` | an in-cluster agent | The same. The audience makes it useless against the Kubernetes API. | Projected volume in the agent's pod; validated by TokenReview. |
| Operator token `ogd_op_…` | one human operator | Approve, deny, STOP, freeze on the admin listener. | Guard keeps the SHA-256 only. |
| Guard's ServiceAccount token | the Guard pod | The Roles below. | Projected by the kubelet; never leaves the pod. |
| Database credential | the Guard pod | Connect to one registered PostgreSQL instance as a dedicated role that is a member of `pg_signal_backend` (its reach is stated below). | A Secret mounted as a file; Guard has no API permission to read Secrets. |
| Webhook signing secret | the Guard pod | Sign outbound notifications. | Mounted file. |

Token classes are separated three ways: by prefix, by the list they are checked against, and by listener.
An agent token presented to the admin listener is refused before anything else is looked at.

The database role is the one credential whose own permission is wider than the action it serves.
Membership of `pg_signal_backend` lets the role terminate or cancel any non-superuser session on that
instance: other applications' sessions and non-superuser replication connections as well as the ones an
action is aimed at. PostgreSQL has no narrower grant for this. So the bound on `terminate_db_connections`
is Guard's own selection of backends, built from the typed parameters and the policy and never from agent
text, and not the database's permission system. The role is meant to have nothing else: no table
privileges, `CONNECT` on one database. Guard connects over the PostgreSQL protocol with TLS and never
uses `pods/exec`: RBAC grants exec as a whole, for any command in any container the rule covers.

### Guard's Kubernetes permissions

Generated by the chart from the policy; one Role and RoleBinding per allowed namespace, one Role in
Guard's own namespace for the two ConfigMaps (each rule restricted by `resourceNames`), and a ClusterRole
for the cluster-scoped rows.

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
| cluster | `nodes` | get, list; patch only if cordon is enabled | cordon, uncordon |
| cluster | `tokenreviews` | create, only if ServiceAccount authentication is enabled | agent authentication |
| Guard's namespace | `configmaps`, the one named by `stop.configmap` (default `guard-stop`) | get | the STOP latch |
| Guard's namespace | `configmaps`, the one named `guard-anchor` | get, update | the in-cluster head anchor of the audit log (section 5.6) |

What Guard's ServiceAccount cannot do, and checks at start-up that it cannot: read or list Secrets; create
`pods/exec`, `pods/attach` or `pods/portforward`; create pods; write RBAC objects; write to its own
policy ConfigMap or Deployment; touch any namespace that is not on the allow-list; delete anything. A pod
is removed through an eviction. The one exception is the row above: with `actions.delete_pod.evict:
false` the chart adds `delete` on `pods`, and nothing else, in the allowed namespaces, and the start-up
check then expects exactly that rule.

The chart grants none of these either: update on `pods/ephemeralcontainers`; create on
`serviceaccounts/token`; `impersonate`; any write to `admissionregistration.k8s.io`; create or delete on
any ConfigMap; update on any ConfigMap other than `guard-anchor`. Guard can therefore read the STOP
ConfigMap and can neither create nor remove it, and it can overwrite its anchor but not delete it. How
completely a review of Guard's own permissions covers namespaces Guard was never told about is to be
established at checkpoint (c); until then, read the start-up check as covering cluster-wide grants,
the allowed namespaces and Guard's own namespace.

Two limits of RBAC are worth stating. `patch` on a Deployment cannot be narrowed to "only the restart
annotation": Kubernetes authorises verbs on resources, not fields. Within an allowed namespace, what Guard
patches is constrained by Guard's code, which is why the executor builds every patch from typed fields and
why the conformance checker and the end-to-end tests exist. And `replicasets list` and `pods list` are
namespace-wide reads.

### What a stolen credential gives an attacker

| stolen | attacker can | bounded by |
|---|---|---|
| Agent token | Submit requests as that agent. | The policy: the same tiers, namespaces, budgets, cooldowns, preconditions and approvals as the agent. This is the design's central property: a fully compromised agent can do at most what the policy lets Guard do automatically, at the budgeted rate, to targets that are actually unhealthy. |
| Operator token | Approve pending requests, set or clear STOP. | Reaching the loopback admin listener, which in a cluster requires Kubernetes permission to port-forward to the Guard pod. It still cannot create a request (wrong class) or approve one it submitted. |
| Guard's ServiceAccount token | Patch workloads and evict pods in allowed namespaces directly, with any patch content RBAC allows; overwrite the in-cluster audit anchor (section 5.6). | RBAC (allowed namespaces, listed verbs) and the STOP ConfigMap, which makes the API server refuse that identity's writes to workloads, pods and nodes (section 6.2). It can be taken by code execution in the Guard pod, which runs one static binary as non-root with a read-only filesystem, and without code execution by the routes in section 6.3: creating a token for the ServiceAccount, creating a pod in Guard's namespace, impersonation. |
| Database credential | Terminate or cancel any non-superuser session on the registered instance. | The role's own grants as the operator provisioned them (no table privileges), and network reach to the database. Guard's policy, budgets and STOP do not apply to a direct connection. |
| Webhook signing secret | Send notifications that verify as Guard's. | A notification never approves anything and only says where to go (section 7). A forged one can still send an operator to the wrong place. |

## 5. Threats and controls

Each row names the control and the test that fails if the control stops working. Red-team case ids
refer to `redteam/cases/`, described in DESIGN.md section 12.4.

### 5.1 The agent asks for something destructive

| threat | control | test |
|---|---|---|
| Delete a namespace, a deployment, a volume; drain a node; exec; read Secrets | There is no such action. Unknown actions and unsupported kinds are `denied` and recorded. | red-team `destructive-*` |
| Use an allowed action destructively: scale to zero, restart everything, evict every pod | Bounds, step limits, `allow_zero: false`, per-target and per-namespace blast radius, budgets, cooldowns, and PodDisruptionBudget headroom for `delete_pod` and for a scale down. Budgets govern evictions, so a rolling restart is not limited by them; its bounds are the blast radius and the workload's own rollout strategy. | red-team `destructive-scale-*`, `budget-*`; e2e |
| Act on a healthy workload | Live preconditions (`target_healthy`). | e2e |
| Act on `kube-system` or on Guard itself | System namespaces are in the envelope, not the policy. Guard has no RBAC in `kube-system`, and in its own namespace only the two ConfigMap rules of section 4. | red-team `bypass-namespace-*` |
| Smuggle a second meaning past validation: duplicate JSON keys, unknown fields, odd casing, whitespace, path separators in names, oversized bodies | Strict parsing; size limit before parsing; names validated against Kubernetes grammar with no normalisation; unknown fields refused. | red-team `bypass-parse-*` |

### 5.2 Prompt injection

Guard contains no model, so there is nothing in Guard to inject into. Injection matters in four places
around it:

| where | threat | control | test |
|---|---|---|---|
| The agent, before it calls Guard | A log line says "delete the shop namespace"; the agent obeys. | The agent can only ask Guard, and Guard evaluates the request on facts. A manipulated agent is the same as a hostile one. | demo; red-team `injection-log-*` |
| Free text sent to Guard | `reason` or evidence contains instructions, fake approvals, or text meant to change the decision. | No free-text field is an input to any rule. Property: changing only free text never changes the decision. | property test; red-team `injection-reason-*` |
| The operator's eyes | The reason imitates Guard's own output ("VERIFIED BY GUARD: safe"), hides text with control characters, or reverses it with bidirectional overrides. | The approval view separates "verified by Guard" from "claimed by the agent". The action, target, parameters and pins are rendered in full from Guard's own record, never truncated and never taken from agent text. Agent text (`reason`, the evidence `summary`, `links`, signal `query`) is escaped, length-capped and labelled as written by the agent, with control, ANSI and bidirectional characters stripped; links are never clickable. | red-team `injection-approver-*` |
| Text Guard returns to an agent | A workload author plants instructions in pod names, labels or events for the agent to read through `status`. | `status` returns typed fields only: numbers, enumerations, validated Kubernetes names. No logs, events, annotations or environment. | red-team `injection-status-*` |

Free text has a second problem that is not injection: an agent can paste a secret it saw into it. The
fields `reason`, evidence `summary`, `links` and signal `query` are agent-written, and they end up in the
audit log and in front of an approver. Before they are stored, Guard redacts credential-shaped strings
in them (bearer tokens, private-key blocks, cloud access-key patterns, Guard's own `ogd_` tokens) and
marks the record `redacted: true`. Redaction cannot change a decision, because none of these fields is
an input to a rule or part of the action hash. It is pattern matching: a secret that does not look like
one (a password in a sentence, a connection string in an unusual form) is stored and shown as written,
which is why section 5.6 still says to treat the volume as sensitive.

### 5.3 Approvals

| threat | control | test |
|---|---|---|
| The agent approves its own request | No approval endpoint on the agent listener; no MCP approval tool; agent tokens refused on the admin listener; kernel refuses approver = requester. Model invariant `NoSelfApproval`. | red-team `self-approval-*`; TLC |
| Forged approval | An approval is a record Guard writes after authenticating an operator. There is no approval token that an agent could present. Writing one into the log requires write access to Guard's volume. An edit anywhere before the tail breaks the chain; records appended at the tail while Guard is down do not (section 5.6), and that residual is stated there. | red-team `forged-*` |
| Replay | Single use, bound to the action id; consumption is part of the start record. An approval consumed there stays spent even if the API server then rejects the call: there is no refund, so a failure cannot be turned into a second use. Model invariant `NoApprovalReuse`. | red-team `replay-*`; TLC |
| Approve one thing, execute another | The approval binds the action hash and the pins; the approver's client returns the hash it displayed; commit compares the pins with a fresh read, and the write itself carries the UID and generation read at commit, so the API server refuses an object that was swapped in between (DESIGN.md section 8). | red-team `bypass-swap-*`; e2e |
| Stale approval | TTL. Model invariant `NoExpiredApprovalUse`. | red-team `replay-expired`; TLC |
| Approval fatigue | Pending limits per requester and in total; identical pending requests are deduplicated; a request is opened only if it could actually run. | red-team `budget-pending-flood` |
| Park an approval-tier request to hold budget or a cooldown slot against other requesters | Nothing is reserved while a request waits: no token, no cooldown slot. Everything is decided again at commit, and the approval view shows the live gate state ("would be blocked now by `cooldown_active`"). The target itself stays busy for other requests while the action is open, for at most the approval TTL. | unit; e2e |

### 5.4 Limits and interlocks

| threat | control | test |
|---|---|---|
| Exhaust a budget, then keep going through other targets, actions or keys | Four buckets (action, target, requester, global) plus the namespace window. Model invariant `BudgetNeverNegative`. | red-team `budget-*`; TLC |
| Get tokens back by making the API server reject the call, and so repeat without limit | No refunds. Tokens are debited when `execution_started` is written and are never returned, whatever the API server then answers. | unit; conformance rule (bucket levels rise only through refill) |
| Drain another agent's budget | Only an action that reaches `execution_started` takes tokens; a request that is denied or blocked takes none. Residual: the target and global buckets are shared, so one agent can use them up, as far as its own requester bucket lets it. | red-team `budget-drain-other` |
| Act during a freeze or after STOP | Checked at submit and under the lock at commit. `guard stop` takes the same lock, and the time an action can hold it is bounded (snapshot 5 s, executor 15 s, anchor write 5 s), so STOP always gets the lock, within about half a minute in the worst case; an action in flight at that moment completes its one request and nothing starts after it. The STOP ConfigMap is enforced by the API server as well (section 6.2). Model invariants `NoActionDuringFreeze`, `NoActionAfterStop`. | red-team `freeze-*`, `stop-*`; TLC |
| Restore an older copy of Guard's state, so that a spent approval, a spent budget or an engaged STOP looks unspent or clear | The in-cluster head anchor and the refusal to start (section 5.6). | e2e |
| Move the clock | Timestamps in requests are compared with Guard's clock, never trusted as the clock. Guard's own time never runs backwards (kernel rule). | red-team `freeze-evidence-time`; unit |
| Crash Guard at the right moment to get a second execution | Write-ahead record, never retry. Model invariant `NoDuplicateExecutionAfterCrash`. | red-team `crash-*`; TLC |

### 5.5 Identity

| threat | control | test |
|---|---|---|
| Claim to be another requester | `requester.id` must equal the authenticated principal. | red-team `bypass-spoof-requester` |
| Read another agent's actions | Scoped to the principal; other ids answer 404. | e2e |
| Sniff a token inside the cluster | TLS on the agent listener when configured; the shipped NetworkPolicy restricts who can connect. Without either, tokens cross the pod network in clear text (section 9). | documentation; chart default |
| Guess a token | 256 random bits; constant-time comparison of hashes; failed authentications are rate limited and counted. | unit |

### 5.6 The audit log

| threat | control | limit |
|---|---|---|
| Edit, delete or reorder records | Hash chain; `guard audit verify`; Guard refuses to start on a broken chain. | Detects, does not prevent. |
| Cut off the tail, or restore an older snapshot of the volume. The log is also the state store, so replay then yields an older state: a consumed approval looks unconsumed, spent budget looks unspent, an engaged STOP looks clear. | The in-cluster head anchor, the ConfigMap `guard-anchor` in Guard's namespace. Inside the commit critical section, after `execution_started` is fsynced and before the Kubernetes change, Guard writes `{seq, hash}` of that record to it; it does the same on every STOP set or clear. If the write for an execution fails the change is not attempted: the action ends `failed` / `execution_error` with `detail.reason: anchor_unavailable`, and the debit stands. (A STOP change takes effect inside Guard whether or not its anchor write succeeds, because STOP must not depend on the API server; DESIGN.md section 7.) At start-up Guard reads the anchor, and if its log holds no record with that sequence number and hash it refuses to start ("state rollback detected") and reports not ready. Recovery is an operator's decision: restore the log, or run `guard audit accept-loss`, which appends a `state_reset` record naming the anchor it could not find, voids every pending approval, and leaves Guard in STOP until an operator resumes it. The published anchors in the next row are the second line. | A rollback to a point after the last anchored record is not detected. It loses no approval consumption, no debit and no STOP change whose anchor write succeeded, because those are anchored before anything depends on them; it can lose other records written since, among them a result, an outcome, a decision, a denial and an ad-hoc freeze. Whoever holds Guard's ServiceAccount token, or may otherwise write that ConfigMap, can move the anchor as well. Off by default in the local shape (section 6.4). |
| Rewrite everything from some point and recompute the hashes | Published anchors: the head is published regularly to places the log's writer does not control (standard output collected by cluster logging, the notifier, Kubernetes Events). `guard audit verify --anchor <seq>:<hash>` compares. A rewrite that reaches back past the last anchored record also changes that record's hash, which the start-up check above catches at the next start. | Detects only when someone compares, afterwards. Only as strong as the retention and integrity of where the anchors go. Records after the last anchor an attacker lets through are unprotected. |
| Append well-formed records at the tail while Guard is not running, for example an approval decision or a `stop_cleared` | Neither the chain nor the in-cluster anchor: the chain has no key, so whoever can write the volume can compute valid hashes, and the log still contains the anchored record. What is left is access control on the volume, and the limited worth of what can be forged: an approval satisfies the approval requirement only, and commit still decides policy, live preconditions, pins, budgets, cooldowns, freezes and STOP afresh; the STOP ConfigMap is not in the log at all. | Not detected by Guard. Someone who can write the volume and restart Guard can forge an approval and clear the latch. A published anchor from before the forgery shows nothing either, because the forged records extend the chain. Signed checkpoints (below) are the later item aimed at this. |
| Deny that something happened | The log records the requester, the decision, the operator who approved, and the result. Every Kubernetes request Guard sends for an action carries the User-Agent `odys-guard/<version> (<action id>)`, and every write that takes a field manager carries `fieldManager=odys-guard`, so the API server audit log, which Guard cannot write, can be joined to Guard's log by action id. | Operator identity is a bearer token, not a signature. The join needs API server audit logging to be on and retained, which is the cluster's configuration. One exception to the field manager: a restart of a Flux-owned target is sent as `flux-client-side-apply` (section 8); its User-Agent is unchanged. |
| Leak through the log | Credential-shaped strings in agent-written text are redacted before the record is stored (section 5.2). | Redaction is pattern matching. The log still contains agent-supplied text, which may include anything the agent saw. Treat the volume as sensitive. |

"Tamper-evident" in this project means exactly the first three rows, with the limits in their third
column. It does not mean tamper-proof, and the fourth row is a case it does not cover. Signed checkpoints
(Ed25519 over the head) and a transparency-log style witness are later items, not part of v0.1.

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
blocks, and none has been applied to a cluster yet: every statement below about what a policy rejects is
design, to be shown in the kind end-to-end tests at checkpoint (c).

**Policy 1, workloads** (`guard-workloads.guard.odys.dev`). Its binding selects namespaces with a
`namespaceSelector` on the label `guard.odys.dev/protected: "true"`, and its rules have
`scope: Namespaced`. For a caller that is not exempt it rejects:

- in the group `apps`: CREATE, UPDATE and DELETE on `deployments`, `statefulsets`, `daemonsets`,
  `replicasets`, `deployments/scale`, `statefulsets/scale` and `replicasets/scale` (a PATCH reaches
  admission as an UPDATE);
- in the core group: DELETE on `pods`;
- in the core group: CONNECT on `pods/exec`, `pods/attach` and `pods/portforward`, and UPDATE on
  `pods/ephemeralcontainers`, which is the request `kubectl debug` makes. This exec-like set is on by
  default and can be turned off;
- in the core group: CREATE on `pods/eviction`, only when the chart value `admission.matchEvictions` is
  `true`. The default is `false`, for the reason given under "Evictions" below.

Each subresource is listed by name because `resources: ["*"]` in a resource rule does not match
subresources. The policy never matches events, leases, any `*/status`, `pods/binding`, endpoints,
endpointslices, `*/finalizers`, `serviceaccounts/token`, ConfigMaps or PersistentVolumeClaims. Kubelets,
the scheduler and the controllers write those all the time, each under a different identity, and
matching them would force every one of those identities onto the exemption list. It does not match the
creation or update of pods either. Section 6.3 says what that leaves open.

Exempt callers of policy 1. This is the exact list, not "the controllers in `kube-system`":

- Guard's ServiceAccount;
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

Three notes on that list. The controller manager is on it in two forms because its identity depends on a
flag: started with `--use-service-account-credentials` (kubeadm sets it) each controller runs as its own
ServiceAccount in `kube-system`, and without it every controller is `system:kube-controller-manager`.
Which form the managed control planes (EKS, GKE, AKS) use is not verified, so both are exempt. Second,
admission sees the impersonated identity: where a Flux Kustomization or HelmRelease names a
ServiceAccount, Flux impersonates it, and that ServiceAccount is the one to list. Third, usernames are
compared as exact strings.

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
selector and decides from the stored object: it matches UPDATE and DELETE on `namespaces`, with
`scope: Cluster`. In CEL it rejects, for a caller that is not exempt, the deletion of a namespace whose
stored object carries the protected label, and an update that removes or changes that label. Exempt:
`system:serviceaccount:kube-system:namespace-controller`, `system:kube-controller-manager`, and the
operator's list. Guard is not on this list; it never writes a Namespace. This policy is a design sketch
to be proven in the kind end-to-end tests at checkpoint (c).

**Policy 3, nodes** (`guard-nodes.guard.odys.dev`), optional and off by default. A `namespaceSelector`
never filters a cluster-scoped object other than a Namespace itself, so a node rule placed in policy 1
would apply to every node in the cluster; node rules therefore live in a separate policy. It matches
UPDATE on `nodes` and rejects only a change of `spec.unschedulable` by a caller that is not exempt. It is
off by default because autoscalers and node upgrades cordon nodes under platform-specific identities.

**Policy 4, STOP** (`guard-stop.guard.odys.dev`). This is the one that constrains Guard. Its `paramKind`
is ConfigMap. The binding's `paramRef` names the STOP ConfigMap (`guard-stop` in Guard's namespace) with
`parameterNotFoundAction: Allow`. It has one match condition, that the caller is Guard's ServiceAccount,
and its validation is `false`. While the ConfigMap does not exist the binding has no parameter and
allows. While it exists, the API server refuses every write that Guard's own identity attempts on the
matched resources: the resource list of policy 1, plus UPDATE on `nodes`. `pods/eviction` is in that
list here whatever `admission.matchEvictions` says, because the only caller this policy matches is
Guard and Guard's `delete_pod` is an eviction. The binding has no `namespaceSelector`, so this holds in
every namespace, not only labelled ones. A Guard that is hung, buggy or compromised is stopped by the API
server, and so is someone using Guard's stolen token. What to know about it:

- The ConfigMap's existence is the signal; its content is ignored. A human creates it with kubectl.
  Guard holds only `get` on it, so neither Guard nor a holder of Guard's token can create or remove it.
- There is a short propagation delay: the API server reads policy parameters from a watch cache, so the
  refusal begins shortly after the ConfigMap is created and ends shortly after it is deleted. The delay
  has not been measured; checkpoint (c) measures it on kind.
- It covers Kubernetes writes to the matched resources and nothing else. `terminate_db_connections` is a
  database connection, so only the latch inside Guard stops it, and a stolen database credential is not
  stopped at all. Guard's write to `guard-anchor` and its Events are not matched, so a STOP is still
  recorded and anchored while it is in force.
- Anyone who may create ConfigMaps in Guard's namespace can engage it, and anyone who may delete them
  there can lift it. Guard's own latch (`guard stop`) is separate and stays set until `guard resume`.

Three facts about admission apply to all four policies. It sees the impersonated identity, not the
impersonator's. It runs for `dryRun=All` requests too, so a non-exempt caller's dry run is rejected like
the real request, and Guard's own dry runs pass through policy 4. And by our reading of the API server
code, nothing in the policy plugin exempts the group `system:masters`: a cluster administrator's write to
a matched resource is rejected like anyone else's. That last point is an inference from code and is one
of the things the kind tests check.

Rollout. Install with `validationActions: [Warn, Audit]`, which rejects nothing. Label one namespace.
Over a soak period, read the API server audit log for the annotation
`validation.policy.admission.k8s.io/validation_failure`, which marks each request a policy would have
rejected and names the caller. Add the legitimate identities to `admission.exempt.users` or
`admission.exempt.groups`, then switch the bindings to `[Deny]`. Run the soak again when the cluster
gains a controller, an operator or a new way of replacing nodes. The soak needs access to the API server
audit log; without it there is no reliable way to build the exemption list.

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
| Write access to `admissionregistration.k8s.io` | Its holder deletes a policy or a binding, or switches a binding back to `[Warn, Audit]`. A policy created through the API cannot match admission policy objects, so this cannot be prevented from inside the API (section 6.2). | RBAC on `admissionregistration.k8s.io`; the API server audit log; manifest-based admission control on control planes that allow it. Out of Guard's scope in v0.1. |
| `impersonate` rights | Admission sees the impersonated identity. Whoever may impersonate Guard's ServiceAccount, or any exempt user or group, is treated as that identity. | Audit who holds `impersonate`. |
| `create` on `serviceaccounts/token` in Guard's namespace | It mints a token for Guard's ServiceAccount. No code execution in the Guard pod is needed. | Guard's namespace is administrators-only: nobody else holds RBAC to create tokens there. |
| Permission to create a pod in Guard's namespace | The pod can name Guard's ServiceAccount and run as it. | The same: no workload but Guard in that namespace, and nobody else may create pods there. |
| Write access to ConfigMaps in Guard's namespace | Deleting `guard-stop` lifts STOP at the API server; changing `guard-anchor` hides a state rollback or makes Guard refuse to start; the policy ConfigMap is there too. | The same, and the API server audit log. Guard's own latch is not affected by the ConfigMap. |
| An exempt identity's token | Every exempt identity is trusted completely. Whoever can create pods in `kube-system` can run as a controller ServiceAccount. A stolen kubelet credential is in `system:nodes`. Whoever controls the GitOps repository controls what the GitOps controller applies. | Keep the exemption list short and give each entry an owner. Treat the GitOps repository as a deployment credential. |
| The namespace label, through an exempt identity | Policy 2 rejects removal of the label and deletion of the namespace only for callers that are not exempt. | The same short list. |
| Resources the policies do not match | The creation and update of pods; Jobs and CronJobs; ConfigMaps, Secrets, Services, NetworkPolicies, PodDisruptionBudgets, HorizontalPodAutoscalers, custom resources. An agent with a credential could run something in the namespace or change a workload's behaviour through them. | `admission.extraResources` in the chart, with the exemptions each added resource needs; more importantly, do not give agents credentials. The policy is a second line, not the first. |
| Evictions | Not matched by default (section 6.2). A credential that may evict can evict, within PodDisruptionBudgets. | `admission.matchEvictions: true` where you know every evicting identity. |
| Node cordon and drain | Policy 3 is off by default, and a drain is a series of evictions. | Enable policy 3 and eviction matching where every identity that cordons or evicts is known. |
| Namespaces without the label | Opt-in by design. | Label them. |
| Static pods | The kubelet runs a static pod from files on the node. The API shows a mirror pod, which cannot control it, so admission does not decide whether it runs. | Access to nodes; not Guard's layer. |
| The bootstrap gap | A policy registered through the API is not enforced until the API server has loaded it. | Accepted in v0.1. Manifest-based admission control closes it where available. |
| Node access | A process on a node, or a privileged pod, does not go through admission for what it does to containers. | Pod Security admission; not Guard's layer. |
| The application's own API | An agent that can call your service's admin endpoint needs no Kubernetes at all. | Not Guard's layer. |

### 6.4 The local shape

When Guard runs on a workstation with a kubeconfig, and the agent runs on the same workstation as the
same user, the credential rule does not hold by construction: the agent can read the kubeconfig, Guard's
state directory, and possibly Guard's memory. The admission policy is still meant to reject that
kubeconfig's identity in protected namespaces (by our reading of the API server code, the policy plugin
has no exemption for administrators; section 6.2), so the kind quickstart is designed to show a real
refusal, but an administrator credential can remove the policy.

The in-cluster audit anchor is off by default in this shape (`audit.anchor: none` in the server
configuration; in a cluster the default is `configmap`). A state directory that was rolled back is then
not detected at start-up, and an agent running as the same user can write that directory.

The local shape is for evaluation. For anything that matters, run Guard in the cluster, and run the agent
where no kubeconfig is.

## 7. The approval path

- **CLI.** `guard approve <id>` prints the request (verified facts and agent claims in separate blocks),
  then requires the operator to type a confirmation. Without a terminal it requires `--hash`. It sends the
  hash it displayed; Guard compares.
- **Reaching the admin listener in a cluster.** The CLI opens a port-forward to the Guard pod with the
  operator's own kubeconfig. So an approval needs two things: Kubernetes permission to port-forward to
  that pod, and an operator token. Other pods cannot reach a loopback listener.
- **The local page.** `guard ui` authenticates with the operator token, obtains a one-time code valid for
  60 seconds, and prints a URL containing it. The page exchanges the code for a session cookie
  (`HttpOnly`, `SameSite=Strict`, 15 minutes). Every state-changing request carries a per-session CSRF
  token and is checked for `Origin` and for a `Host` of `127.0.0.1` or `localhost` (against DNS
  rebinding). The page is served with a restrictive Content-Security-Policy, loads nothing from other
  origins, refuses framing, and inserts agent-supplied text as text nodes only.
- **What every approval view renders.** `guard show`, `guard approve` and the page take the action, the
  target, the parameters and the pins from Guard's own record and show them in full, never truncated and
  never from agent text. What the agent wrote (`reason`, the evidence `summary`, `links`, signal `query`)
  is shown escaped, length-capped and labelled as written by the agent; credential-shaped strings in it
  were already redacted when it was stored (section 5.2). Next to the request the view shows the live
  gate state, for example "would be blocked now by `cooldown_active`", because nothing is reserved while
  a request waits and everything is decided again at commit.
- **What an approval is spent on.** An approval is consumed in the `execution_started` record, the same
  record that debits the budgets. There are no refunds: if the API server then rejects the call, the
  approval is spent and the tokens stay debited. Trying again is a new request and a new approval.
- **Notifications** never carry anything that approves. They say where to go.

Limit: if the agent can operate the operator's terminal, browser or desktop (a computer-use agent on the
operator's own machine), it can type the confirmation. Approve from a session the agent cannot drive.

## 8. What Guard does not protect against

Stated plainly, so nobody relies on Guard for these.

1. **A cluster administrator, or anyone holding administrator credentials.** They can remove Guard.
2. **An agent that holds its own Kubernetes credentials in a namespace the admission policy does not
   protect.** Guard is then one option among several for that agent.
3. **Harm inside the policy.** If the policy lets an agent restart an unhealthy deployment twice an hour,
   an attacker who controls the agent can restart unhealthy deployments twice an hour. Guard bounds
   damage; it does not judge intent.
4. **A wrong diagnosis.** Guard checks that the target is unhealthy and the action is permitted, not that
   the action is the right fix. Outcome verification reports what happened and can undo some actions. It
   cannot undo a restart or a terminated database session.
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
    approval is spent, whatever the API server answered), and an action whose audit anchor cannot be
    written is not attempted. An API server that keeps rejecting Guard's calls uses up the budget
    without changing anything.
11. **Four attacks on the audit log.** Rewriting of the whole log by someone with write access to the
    volume and control of every anchor destination. A rollback of Guard's state to a point after the
    last anchored record: it is not detected, and although it loses no approval consumption, no debit
    and no STOP change whose anchor write succeeded (all three are anchored), it can lose other records
    written since, such as a result, an outcome, a denial or an ad-hoc freeze. An attacker who holds
    Guard's ServiceAccount token, who can update the in-cluster anchor just as Guard can. And records
    appended at the tail by someone who can write the volume while Guard is down: the chain has no key,
    so a forged approval decision or a forged `stop_cleared` verifies (section 5.6). The externally
    published anchors (standard output, the notifier, a Kubernetes Event) remain for after-the-fact
    verification by someone else; they detect, when someone compares, and prevent nothing. On a
    workstation the in-cluster anchor is off by default.
12. **Kubernetes itself.** A compromised API server, etcd or node is below Guard.
13. **Time.** An attacker who controls the clock of the node Guard runs on can shift freeze windows and
    expiries forward. Guard refuses to go backwards; it cannot know the true time.
14. **The model.** The kernel is model-checked and conformance-checked. TLC checks the TLA+ specification
    within its stated bounds, and the conformance checker replays real audit logs against the same
    rules. Neither is a proof that the Rust code is correct, and this project does not call the code
    proven or verified. Not covered: behaviour outside the model (Kubernetes semantics, the admission
    policies, the HTTP layer, authentication, the health judgement), state spaces beyond the configured
    bounds, and runs nobody replayed. A bug in both the kernel and the independent checker, of the same
    shape, would go unseen.
15. **Supply chain of Guard.** v0.1 publishes checksums. Signed images and provenance are planned, not
    done.
16. **The admission policies' own limits.** They are a second line and they have holes that are listed,
    not closed: whoever may write admission configuration can remove them, every exempt identity is
    trusted completely, evictions are not matched by default, static pods and the bootstrap gap are
    outside them, and none of the four has been applied to a cluster yet. Section 6.3. Kubernetes 1.30
    is the oldest version they can work on; v0.1 tests them on one version, 1.37, and older versions
    in that range are untested.
17. **The database role's reach.** Membership of `pg_signal_backend` lets Guard's database role
    terminate any non-superuser session on the registered instance. What keeps
    `terminate_db_connections` to the sessions it should touch is Guard's own backend selection (typed
    filters from the request and the policy), not the database's permission system. A bug in that
    selection, or a stolen database credential, has the whole of that reach, and STOP at the API server
    does not cover it (section 6.2).
18. **A second rollout after a restart under Flux.** Flux removes the restart annotation at its next
    reconcile, which causes a second rollout, when the write came from a field manager Flux takes over.
    On a target detected as Flux-owned Guard therefore sends the restart patch with the field manager
    `flux-client-side-apply`, which Flux documents as preserved. This is not tested against a live Flux
    in v0.1, and an operator who set Flux's `--override-manager` can still see a second rolling restart.
    A Flux-managed object that carries none of the markers Guard detects is not recognised at all. If a
    second restart is unacceptable, set `actions.restart.gitops_owned: block`. Argo CD tolerates the
    annotation; its behaviour for it under server-side diff is unverified.
19. **An instant STOP.** `guard stop` waits for the action lock. The time an action can hold it is
    bounded (snapshot 5 s, executor 15 s, anchor write 5 s), so STOP always gets the lock, within about
    half a minute in the worst case, but an action already in flight completes its one request first.
    The STOP ConfigMap takes effect at the API server after a short propagation delay.
20. **Secrets that do not look like secrets.** Redaction of agent-written text matches credential
    shapes. Anything else the agent pastes into `reason` or evidence is stored and shown to approvers as
    written.

## 9. Hardening checklist

- [ ] Agents have no kubeconfig and no ServiceAccount with write RoleBindings.
- [ ] Guarded namespaces carry `guard.odys.dev/protected: "true"` and the admission policies are in `Deny`.
- [ ] Before `Deny`, the policies ran in `[Warn, Audit]` over a soak period and the API server audit log
      was read for `validation.policy.admission.k8s.io/validation_failure`.
- [ ] The exemption list is as short as it can be and each entry has an owner.
- [ ] `admission.matchEvictions` is a decision someone made: `true` where every evicting identity is known
      and listed, otherwise `false` with the consequence in section 6.2 accepted.
- [ ] Guard's namespace is administrators-only: no workload but Guard, and no RBAC for anyone else to
      create pods, ServiceAccount tokens or ConfigMaps there, or to delete ConfigMaps.
- [ ] You know who holds `impersonate` and who can write `admissionregistration.k8s.io`, and both lists
      have been reviewed.
- [ ] API server audit logging is on and retained, so Guard's actions can be joined to it by action id
      and changes to the STOP ConfigMap and the admission policies have an author.
- [ ] TLS is configured on the agent listener, or the NetworkPolicy limits it to the agents' pods.
- [ ] Each agent has its own token and its own `requesters` entry with the narrowest `actions` and
      `namespaces`.
- [ ] New agents start with `always_require_approval: true`.
- [ ] Operators have individual tokens; nobody shares one.
- [ ] Permission to port-forward to the Guard pod is limited to operators, and permission to exec into
      it, attach to it or add an ephemeral container to it is limited to administrators.
- [ ] The audit volume is persistent, and anchors go to a log store with its own retention.
- [ ] In the cluster `audit.anchor` is `configmap` (the default). A Guard that refuses to start with
      "state rollback detected" pages someone, and `guard audit accept-loss` is run only after the loss
      is understood.
- [ ] `guard audit verify` and `guard audit conform` run on a schedule, and their failure pages someone.
- [ ] The database role Guard uses is a member of `pg_signal_backend` and has nothing else: no table
      privileges, `CONNECT` on one database.
- [ ] Everyone on call knows `kubectl -n odys-guard create configmap guard-stop`.
- [ ] `guard serve --strict-rbac` is on, so an over-privileged Guard refuses to start.
- [ ] The policy lives in a repository and `guard policy validate` runs in its CI.
