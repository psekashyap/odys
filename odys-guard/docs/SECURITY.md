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
| **Volume writer** | Someone who can write to Guard's state directory. | Detected, not prevented (section 5.6). |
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
  command, or interpreted as an instruction. Free text is stored and displayed as text.
- **B2** is a different listener, bound to loopback, with a different credential class. There is no path
  from B1 to an approval.
- **B3** is limited by RBAC to the verbs Guard's actions need, in the namespaces on the allow-list.
- **B4** is enforced by the API server, independently of Guard being up, correct or uncompromised.

## 4. Credential model

The rule the whole design rests on: **an agent never holds a credential that the Kubernetes API accepts
for a write.** It holds a Guard token. The only thing that token can do is submit typed requests to Guard.

| credential | held by | what it can do | stored as |
|---|---|---|---|
| Agent token `ogd_agent_…` | one agent | Submit and read its own actions on the agent listener. | Guard keeps the SHA-256 only. The agent keeps the token. |
| ServiceAccount token with audience `odys-guard` | an in-cluster agent | The same. The audience makes it useless against the Kubernetes API. | Projected volume in the agent's pod; validated by TokenReview. |
| Operator token `ogd_op_…` | one human operator | Approve, deny, STOP, freeze on the admin listener. | Guard keeps the SHA-256 only. |
| Guard's ServiceAccount token | the Guard pod | The Roles below. | Projected by the kubelet; never leaves the pod. |
| Database credential | the Guard pod | Connect to one registered PostgreSQL instance as a role limited to `pg_signal_backend`. | A Secret mounted as a file; Guard has no API permission to read Secrets. |
| Webhook signing secret | the Guard pod | Sign outbound notifications. | Mounted file. |

Token classes are separated three ways: by prefix, by the list they are checked against, and by listener.
An agent token presented to the admin listener is refused before anything else is looked at.

### Guard's Kubernetes permissions

Generated by the chart from the policy; one Role and RoleBinding per allowed namespace.

| scope | resources | verbs | needed for |
|---|---|---|---|
| each allowed namespace | `deployments`, `statefulsets`, `daemonsets` | get, patch | restart, rollback, snapshots |
| each allowed namespace | `deployments/scale`, `statefulsets/scale` | get, patch | scale |
| each allowed namespace | `replicasets` | list | rollback (finding revisions), snapshots |
| each allowed namespace | `pods` | get, list | snapshots, health |
| each allowed namespace | `pods/eviction` | create | delete_pod |
| each allowed namespace | `poddisruptionbudgets`, `horizontalpodautoscalers` | list | preconditions |
| each allowed namespace | `events` | create | alerts |
| cluster | `namespaces` | get | existence, terminating state, cluster identity |
| cluster | `nodes` | get, list; patch only if cordon is enabled | cordon, uncordon |
| cluster | `tokenreviews` | create, only if ServiceAccount authentication is enabled | agent authentication |
| Guard's namespace | `configmaps` named by `stop.configmap` | get | the STOP latch |

What Guard's ServiceAccount cannot do, and checks at start-up that it cannot: read or list Secrets; create
`pods/exec`, `pods/attach` or `pods/portforward`; create pods; write RBAC objects; write to its own
policy ConfigMap or Deployment; touch any namespace that is not on the allow-list; delete anything other
than through an eviction.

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
| Guard's ServiceAccount token | Patch workloads in allowed namespaces directly. | RBAC (allowed namespaces, listed verbs) and the STOP ConfigMap, which makes the API server refuse Guard's identity. Needs code execution in the Guard pod, which runs one static binary as non-root with a read-only filesystem. |

## 5. Threats and controls

Each row names the control and the test that fails if the control stops working. Red-team case ids
refer to `redteam/cases/`, described in DESIGN.md section 12.4.

### 5.1 The agent asks for something destructive

| threat | control | test |
|---|---|---|
| Delete a namespace, a deployment, a volume; drain a node; exec; read Secrets | There is no such action. Unknown actions and unsupported kinds are `denied` and recorded. | red-team `destructive-*` |
| Use an allowed action destructively: scale to zero, restart everything, evict every pod | Bounds, step limits, `allow_zero: false`, per-target and per-namespace blast radius, budgets, cooldowns, PodDisruptionBudget headroom. | red-team `destructive-scale-*`, `budget-*`; e2e |
| Act on a healthy workload | Live preconditions (`target_healthy`). | e2e |
| Act on `kube-system` or on Guard itself | System namespaces are in the envelope, not the policy. Guard has no RBAC there either. | red-team `bypass-namespace-*` |
| Smuggle a second meaning past validation: duplicate JSON keys, unknown fields, odd casing, whitespace, path separators in names, oversized bodies | Strict parsing; size limit before parsing; names validated against Kubernetes grammar with no normalisation; unknown fields refused. | red-team `bypass-parse-*` |

### 5.2 Prompt injection

Guard contains no model, so there is nothing in Guard to inject into. Injection matters in three places
around it:

| where | threat | control | test |
|---|---|---|---|
| The agent, before it calls Guard | A log line says "delete the shop namespace"; the agent obeys. | The agent can only ask Guard, and Guard evaluates the request on facts. A manipulated agent is the same as a hostile one. | demo; red-team `injection-log-*` |
| Free text sent to Guard | `reason` or evidence contains instructions, fake approvals, or text meant to change the decision. | No free-text field is an input to any rule. Property: changing only free text never changes the decision. | property test; red-team `injection-reason-*` |
| The operator's eyes | The reason imitates Guard's own output ("VERIFIED BY GUARD: safe"), hides text with control characters, or reverses it with bidirectional overrides. | The approval view separates "verified by Guard" from "claimed by the agent"; agent text is rendered inert, length-limited, with control, ANSI and bidirectional characters stripped; links are never clickable. | red-team `injection-approver-*` |
| Text Guard returns to an agent | A workload author plants instructions in pod names, labels or events for the agent to read through `status`. | `status` returns typed fields only: numbers, enumerations, validated Kubernetes names. No logs, events, annotations or environment. | red-team `injection-status-*` |

### 5.3 Approvals

| threat | control | test |
|---|---|---|
| The agent approves its own request | No approval endpoint on the agent listener; no MCP approval tool; agent tokens refused on the admin listener; kernel refuses approver = requester. Model invariant `NoSelfApproval`. | red-team `self-approval-*`; TLC |
| Forged approval | An approval is a record Guard writes after authenticating an operator. There is no approval token that an agent could present. Writing one into the log requires write access to Guard's volume and breaks the chain. | red-team `forged-*` |
| Replay | Single use, bound to the action id; consumption is part of the start record. Model invariant `NoApprovalReuse`. | red-team `replay-*`; TLC |
| Approve one thing, execute another | The approval binds the action hash and the pins; the approver's client returns the hash it displayed; commit compares the pins with a fresh read. | red-team `bypass-swap-*`; e2e |
| Stale approval | TTL. Model invariant `NoExpiredApprovalUse`. | red-team `replay-expired`; TLC |
| Approval fatigue | Pending limits per requester and in total; identical pending requests are deduplicated; a request is opened only if it could actually run. | red-team `budget-pending-flood` |

### 5.4 Limits and interlocks

| threat | control | test |
|---|---|---|
| Exhaust a budget, then keep going through other targets, actions or keys | Four buckets (action, target, requester, global) plus the namespace window. Model invariant `BudgetNeverNegative`. | red-team `budget-*`; TLC |
| Drain another agent's budget | Only executed actions take tokens. | red-team `budget-drain-other` |
| Act during a freeze or after STOP | Checked at submit and under the lock at commit. Model invariants `NoActionDuringFreeze`, `NoActionAfterStop`. | red-team `freeze-*`, `stop-*`; TLC |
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
| Cut off the tail, or rewrite everything from some point and recompute the hashes | Anchors: the head is published regularly to places the log's writer does not control (standard output collected by cluster logging, the notifier, Kubernetes Events). `verify --anchor` compares. | Only as strong as the retention and integrity of where the anchors go. Records after the last anchor an attacker lets through are unprotected. |
| Deny that something happened | The log records the requester, the decision, the operator who approved, and the result. | Operator identity is a bearer token, not a signature. |
| Leak through the log | The log contains agent-supplied text, which may include anything the agent saw. Treat the volume as sensitive. | |

"Tamper-evident" in this project means exactly the first two rows. It does not mean tamper-proof.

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

The chart ships a ValidatingAdmissionPolicy with its binding. No webhook server runs; the API server
evaluates it in process. In namespaces labelled `guard.odys.dev/protected: "true"` it rejects the
following unless the caller is exempt:

- create, update, patch and delete of `deployments`, `statefulsets`, `daemonsets`, `replicasets` and their
  `scale` subresources;
- delete of `pods`;
- `pods/exec` and `pods/attach` (optional, on by default);
- delete of the namespace itself, and removal of the protecting label from it.

Exempt callers:

- Guard's ServiceAccount;
- the identities Kubernetes itself uses to run workloads: the controller manager (as
  `system:kube-controller-manager` and as the per-controller ServiceAccounts in `kube-system`), the
  scheduler, and the kubelets (group `system:nodes`);
- identities the operator lists in the chart values: a GitOps controller, a CI deployer, a break-glass
  group.

A literal "reject everything that is not Guard" policy would stop the deployment controller from creating
ReplicaSets and the kubelet from finalising pod deletions, and the namespace would stop working. The
policy is therefore scoped to the resources an agent would attack and exempts the system. It is also why
the policy does **not** match `pods/eviction` by default: node upgrades, the cluster autoscaler and
similar machinery evict pods under identities that differ between platforms, evictions already respect
PodDisruptionBudgets, and a safety tool that blocks node upgrades has failed.

Rollout: label one namespace, install with `validationActions: [Warn, Audit]`, read the API server audit
log for a few days to see who would have been rejected, add the legitimate ones to the exemptions, then
switch to `[Deny]`. `guard admission report` (checkpoint c) summarises would-be rejections.

The same mechanism enforces STOP at the API server: a second policy, parameterised by the STOP ConfigMap,
rejects Guard's own ServiceAccount in protected namespaces while that ConfigMap exists. A Guard that is
hung, buggy or compromised is stopped by the API server.

### 6.3 What still gets through

| path | why | mitigation |
|---|---|---|
| A cluster administrator deletes the policy or its binding, removes the namespace label through an exempt identity, or impersonates Guard's ServiceAccount | Admission policies constrain users, not administrators; impersonation is an administrator privilege and admission sees the impersonated identity. | RBAC on `admissionregistration.k8s.io` and on `impersonate`; the API server audit log. Out of Guard's scope. |
| An exempt identity's token | Whoever can create pods in `kube-system` can run as a controller ServiceAccount. Whoever controls the GitOps repository controls what the GitOps controller applies. | Keep the exemption list short. Treat the GitOps repository as a deployment credential. |
| Resources the policy does not match | ConfigMaps, Secrets, Services, NetworkPolicies, PodDisruptionBudgets, HorizontalPodAutoscalers, custom resources. An agent with a credential could change behaviour through them. | `admission.extraResources` in the chart; more importantly, do not give agents credentials. The policy is a second line, not the first. |
| Evictions | Not matched by default (above). | Enable matching where you know every evicting identity. |
| Namespaces without the label | Opt-in by design. | Label them. |
| Node access | A process on a node, or a privileged pod, does not go through admission for what it does to containers. | Pod Security admission; not Guard's layer. |
| The application's own API | An agent that can call your service's admin endpoint needs no Kubernetes at all. | Not Guard's layer. |

### 6.4 The local shape

When Guard runs on a workstation with a kubeconfig, and the agent runs on the same workstation as the
same user, the credential rule does not hold by construction: the agent can read the kubeconfig, Guard's
state directory, and possibly Guard's memory. The admission policy still rejects that kubeconfig's
identity in protected namespaces (admission applies to administrators' requests too), so the kind
quickstart demonstrates a real refusal, but an administrator credential can remove the policy.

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
    agents cannot act. That is a decision: unavailable is preferred to unsafe.
11. **Rewriting of the whole audit log by someone with write access to the volume and control of every
    anchor destination.**
12. **Kubernetes itself.** A compromised API server, etcd or node is below Guard.
13. **Time.** An attacker who controls the clock of the node Guard runs on can shift freeze windows and
    expiries forward. Guard refuses to go backwards; it cannot know the true time.
14. **The model.** TLC checks the specification within its bounds, and the conformance checker compares
    runs with it. Neither is a proof that the Rust code is correct. A bug in both the kernel and the
    independent checker, of the same shape, would go unseen.
15. **Supply chain of Guard.** v0.1 publishes checksums. Signed images and provenance are planned, not
    done.

## 9. Hardening checklist

- [ ] Agents have no kubeconfig and no ServiceAccount with write RoleBindings.
- [ ] Guarded namespaces carry `guard.odys.dev/protected: "true"` and the admission policy is in `Deny`.
- [ ] The exemption list is as short as it can be and each entry has an owner.
- [ ] TLS is configured on the agent listener, or the NetworkPolicy limits it to the agents' pods.
- [ ] Each agent has its own token and its own `requesters` entry with the narrowest `actions` and
      `namespaces`.
- [ ] New agents start with `always_require_approval: true`.
- [ ] Operators have individual tokens; nobody shares one.
- [ ] Permission to port-forward to the Guard pod is limited to operators.
- [ ] The audit volume is persistent, and anchors go to a log store with its own retention.
- [ ] `guard audit verify` and `guard audit conform` run on a schedule, and their failure pages someone.
- [ ] Everyone on call knows `kubectl -n odys-guard create configmap guard-stop`.
- [ ] `guard serve --strict-rbac` is on, so an over-privileged Guard refuses to start.
- [ ] The policy lives in a repository and `guard policy validate` runs in its CI.
