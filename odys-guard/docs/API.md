# ODYS Guard API (v1)

Status: v0.1 as built. The agent API, the MCP server, the admin API and the CLI described here are
implemented and tested. Not built in v0.1 (planned for v0.2): TLS on the agent listener and policy reload
without a restart. Actions behind an experimental switch are marked where they
are described (POLICY.md section 21). This is the integration contract. ODYS and every other agent integrate against this
document. Field names, status values and reason codes listed here are stable for the `v1` API; additions
are backward compatible (new optional fields, new reason codes), removals are not made inside `v1`.

Contents

1. [Model in one page](#1-model-in-one-page)
2. [Transport, authentication, identity](#2-transport-authentication-identity)
3. [POST /v1/actions](#3-post-v1actions)
4. [The action resource (response)](#4-the-action-resource-response)
5. [GET /v1/actions/{id} and listing](#5-get-v1actionsid-and-listing)
6. [Actions and parameters](#6-actions-and-parameters)
7. [Evidence](#7-evidence)
8. [Status, decision and reason codes](#8-status-decision-and-reason-codes)
9. [HTTP errors](#9-http-errors)
10. [Idempotency and retries](#10-idempotency-and-retries)
11. [Approvals (operator side)](#11-approvals-operator-side)
12. [MCP tools](#12-mcp-tools)
13. [CLI: guard kubectl](#13-cli-guard-kubectl)
14. [Outbound notifications](#14-outbound-notifications)
15. [Other endpoints](#15-other-endpoints)
16. [JSON Schemas](#16-json-schemas)
17. [Versioning](#17-versioning)

---

## 1. Model in one page

An agent never talks to the Kubernetes API to change anything. It sends an **action request** to Guard.
Guard answers with an **action resource** whose `status` is one of five values:

| status | meaning | HTTP |
|---|---|---|
| `executed` | Guard performed the action with its own credentials. `outcome` reports what happened next. | 200 |
| `pending_approval` | The action is allowed only with a human approval. Nothing has been changed. Poll the resource. | 202 |
| `denied` | A policy rule or a person said no. Sending the same request again gets the same answer until the policy changes. | 200 |
| `blocked` | The action is permitted in principle, but a safety interlock or a live precondition is not satisfied right now. | 200 |
| `failed` | Execution began and did not complete cleanly, or its result is unknown. Guard never retries it on its own. | 200 |

Three rules shape everything else:

- **Typed actions only.** There are nine actions (section 6). There is no free-form command, no exec, no
  Secret read. An action Guard does not know is `denied` and written to the audit log.
- **The requester is who the credential says it is.** The `requester.id` in the body must match the
  authenticated principal. A requester can never approve anything, including its own request: approval
  endpoints do not exist on the agent API, the MCP server has no approval tool, and agent credentials are
  not accepted where approvals are made.
- **A decision is a function of facts, not prose.** `reason`, `evidence.summary` and every other free-text
  field are recorded and shown to humans as untrusted text. They never change the decision. (This is the
  property the red-team suite tests for prompt injection: changing only free text must leave the decision
  unchanged.)

## 2. Transport, authentication, identity

Guard serves two listeners.

| listener | default bind | who | what |
|---|---|---|---|
| agent API | `0.0.0.0:8080` in the cluster, `127.0.0.1:8080` in the local shape | agents | `/v1/*`, `/mcp`, `/healthz`, `/readyz`, `/metrics` |
| admin API | `127.0.0.1:8081` | operators, through the `guard` CLI or the local approval page | approvals, STOP, freezes, status and the audit commands (section 11) |

The admin listener binds to loopback. In a cluster it is not exposed by the Service; an operator reaches it
by running `kubectl port-forward` to the Guard pod (the chart's install notes print the command), which
is itself gated by Kubernetes RBAC, and pointing `guard --server` at the forwarded port (section 13 has
the client settings). Section 11 describes the admin commands. The listen
addresses and the other server settings this document mentions (`audit.anchor`, the MCP `allowed_hosts`)
belong to the server configuration, which DESIGN.md section 14 lists.

All bodies are UTF-8 JSON, `Content-Type: application/json`. The agent API speaks plain HTTP in v0.1: TLS
on the agent listener is planned for v0.2, and a configured `listen.agent_tls` makes Guard refuse to
start. Inside a cluster, restrict access with the NetworkPolicy the Helm chart ships (see SECURITY.md).

### Authentication

```
Authorization: Bearer <token>
```

Two kinds of agent credential are accepted:

| credential | principal | notes |
|---|---|---|
| Guard agent token (`ogd_agent_…`, 256 random bits) | `agent:<name>` | Guard stores only the SHA-256 of the token. Configured per agent. |
| Kubernetes ServiceAccount token with audience `odys-guard` | `sa:<namespace>:<name>` | Validated with a TokenReview. Guard sends the TokenReview with `spec.audiences` set to the configured audience and accepts the token only when `status.authenticated` is true and `status.audiences` contains that audience; anything else is 401. A token minted for this audience is not valid against the Kubernetes API, so the agent still holds no cluster credential. |

A bearer with the `ogd_` prefix is never sent to TokenReview, and the failed-authentication limit (below)
is applied before any TokenReview.

Operator tokens (`ogd_op_…`) are a different class. An operator token maps to the principal
`operator:<name>`, with the same name grammar as an agent; that is what `approval.decided_by` and
`detail.by` carry. Operator tokens are rejected on the agent listener and agent tokens are rejected on
the admin listener, so a requester principal (`agent:`, `sa:`) and an operator principal never coincide.
That class separation is what keeps a requester from approving; SECURITY.md section 8 states what it
does not cover (a person who holds a token of each class is two principals to Guard).

### Identity rules

- The authenticated principal is the requester. `requester.id` must equal it exactly; otherwise the request
  is refused with HTTP 403 `requester_mismatch` and an audit record.
- Other fields under `requester` (`agent`, `model`, `session`, `on_behalf_of`) are self-reported labels.
  Guard records them and never authorises on them.
- A principal sees only its own actions. Another principal's action id answers 404.

### Limits

| limit | value (fixed in v0.1) |
|---|---|
| request body | 64 KiB |
| `reason` | 2,048 bytes |
| `evidence` (serialised) | 16 KiB, at most 32 signals |
| any single string | 2,048 bytes |
| `decision_ref`, `Idempotency-Key` | 256 bytes |
| request rate per principal | 60 per minute (HTTP 429 beyond) |
| failed authentications per source address | 30 per minute (HTTP 429 beyond) |
| request head (request line and headers) | 64 KiB (HTTP 431 beyond, and the connection is closed) |
| time to send a whole request head | 10 seconds, counted from when the server starts waiting for one; an idle connection is closed after the same time |
| time to send the request body | 10 seconds after the head (HTTP 408 beyond, and the connection is closed) |
| connections served at one time | agent listener: 256, and 64 from one source address (one over that is closed at once); admin listener: 32, counted separately |
| requests per connection | agent listener: any number (keep-alive); admin listener: one, then the server closes the connection |

The head and connection limits apply before authentication, to each listener on its own, so that a peer with no
credential cannot hold Guard's memory or file descriptors, and whatever happens on the agent listener
the admin listener still answers `guard stop`. Connections over a listener's bound wait in the accept
queue. A response may take as long as it needs (an MCP stream stays open); a client that keeps a
connection open between requests for more than ten seconds must be ready to reconnect.

JSON with duplicate object keys or non-finite numbers is rejected with HTTP 400. A number with a fraction
where `params` expects an integer (for example `"replicas": 2.5`) is a decision, not an HTTP error: the
request is `denied` with `invalid_params` (HTTP 200). Unknown top-level fields are rejected with HTTP 400; unknown fields
inside `params` deny the request (`invalid_params`), and a violation inside `evidence` denies it too
(section 16). `params` that fail validation are recorded like those of an unknown action: after
redaction, at most 1 KiB of them, with the length and the SHA-256 of the full redacted value; the list
of problems names at most 16 members (more than 16 members is one problem), with long member names
redacted and then cut to 64 bytes. Refused `evidence` is recorded with at most 32 problems, then one
line saying that the list was cut. This is deliberate: a field Guard does not understand must not be silently ignored.

## 3. POST /v1/actions

Submit one action.

```http
POST /v1/actions
Authorization: Bearer ogd_agent_…
Content-Type: application/json
Idempotency-Key: 7c1f6c0e-…          (optional)
```

```json
{
  "action": "restart",
  "target": { "namespace": "shop", "kind": "Deployment", "name": "checkout" },
  "params": {},
  "requester": { "id": "agent:odys", "agent": "odys-brain", "session": "inc-4821" },
  "reason": "checkout pods are crash-looping after the 10:02 deploy; restart to clear a stuck init",
  "evidence": {
    "observed_at": "2026-12-08T10:15:02Z",
    "signals": [
      { "type": "pods_crashlooping", "source": "kubernetes", "observed_at": "2026-12-08T10:14:55Z",
        "value": 3, "unit": "pods" },
      { "type": "opaque", "name": "http_5xx_ratio", "source": "prometheus",
        "observed_at": "2026-12-08T10:15:02Z", "value": 0.41, "unit": "ratio",
        "query": "sum(rate(http_requests_total{code=~\"5..\"}[2m])) / sum(rate(http_requests_total[2m]))" }
    ],
    "summary": "3 of 4 pods in CrashLoopBackOff, 41% 5xx"
  },
  "decision_ref": "odys:decision:2f9c1b7e"
}
```

### Request fields

| field | type | required | description |
|---|---|---|---|
| `action` | string, `^[a-z][a-z0-9_.]{0,63}$` | yes | One of the actions in section 6. Any other well-formed name is `denied` (`unknown_action`). |
| `target` | object | yes, except `list_pending` | What the action applies to. |
| `target.namespace` | string (DNS label) | for namespaced kinds | Must be omitted for `Node`. |
| `target.kind` | string, `^[A-Z][A-Za-z]{0,62}$` | yes | Guard acts on `Deployment`, `StatefulSet`, `DaemonSet`, `Pod` and `Node`. Case-sensitive. Any other well-formed kind is `denied` (`kind_not_supported`) and recorded, so an attempt on a `Namespace` or a `Secret` leaves a trace. Which kinds an action accepts is in section 6. |
| `target.name` | string (DNS subdomain) | yes | Exactly one object. No selectors, no wildcards, no `--all`. |
| `params` | object | no (default `{}`) | Action parameters, section 6. |
| `requester` | object | yes | `id` (required, must equal the authenticated principal), `agent`, `model`, `session`, `on_behalf_of` (optional strings, self-reported, redacted like other agent text). |
| `reason` | string | yes for mutating actions | Why. Free text for humans. Untrusted; never interpreted. Credential-shaped strings are redacted before it is stored or shown (section 7). A request for a known mutating action without it is HTTP 400 `invalid_request`. |
| `evidence` | object | yes for mutating actions (unless the policy sets `evidence.required: false`, POLICY.md section 7) | Section 7. |
| `decision_ref` | string | no | The agent's own reference to the decision behind this request (a decision id, a trace id). Recorded, after redaction (section 7); used for idempotency (section 10). |
| `options.dry_run` | boolean | no | Evaluate everything, change nothing. A request may ask for a stricter mode than the server's; it can never ask for a looser one. |

Names are validated before anything else: a namespace or name that is not a valid Kubernetes name
(uppercase, slashes, whitespace, non-ASCII, longer than the Kubernetes limit) is rejected with HTTP 400.
Guard does no normalisation, so `Kube-System` or a name with a trailing space is never treated as
something it is not.

### What happens

Guard authenticates, validates, assigns an id, writes an audit record, evaluates policy, reads the live
state of the target, and then either executes, asks for approval, or refuses. The call returns when that
is decided. For `executed`, the call returns after the Kubernetes API accepted the change; outcome
verification continues in the background and is visible on the resource (`outcome.verdict` moves from
`pending` to its final value).

DESIGN.md has the full lifecycle.

## 4. The action resource (response)

`POST /v1/actions` and `GET /v1/actions/{id}` return the same resource.

```json
{
  "id": "act_01JEKM3V7Q2H8ZP0T4W6XN9RDC",
  "status": "executed",
  "phase": "verifying",
  "decision": "allow",
  "mode": "enforce",
  "action": "restart",
  "target": { "namespace": "shop", "kind": "Deployment", "name": "checkout",
              "uid": "0b0f3c1e-6f0a-4f43-9d0d-2f1f6a2f8f11" },
  "params": {},
  "requester": { "id": "agent:odys" },
  "decision_ref": "odys:decision:2f9c1b7e",
  "action_hash": "sha256:9a3f…e1",
  "reasons": [
    { "code": "auto_tier", "message": "restart is tier auto in namespace shop" }
  ],
  "approval": null,
  "outcome": {
    "verdict": "pending",
    "window_ends_at": "2026-12-08T10:18:09Z",
    "before": { "desired": 4, "ready": 1, "available": 1, "crashlooping": 3 },
    "after": null,
    "compensation": { "state": "none" }
  },
  "result": null,
  "audit_ref": { "seq": 1043, "hash": "sha256:5d0c…77" },
  "created_at": "2026-12-08T10:15:08Z",
  "updated_at": "2026-12-08T10:15:09Z"
}
```

| field | type | description |
|---|---|---|
| `id` | string | `act_` followed by a ULID. Opaque to clients. |
| `status` | enum | `executed`, `pending_approval`, `denied`, `blocked`, `failed`. Section 8. |
| `phase` | enum | Finer progress: `awaiting_approval`, `executing`, `verifying`, `compensating`, `closed`. Informational. |
| `decision` | enum | What policy decided when the request was submitted, independent of mode: `allow`, `require_approval`, `deny`, `block`. In shadow mode `decision` is what enforce mode would have done. |
| `mode` | enum | `enforce`, `shadow`, `dry_run`: the mode this request was handled in. |
| `action`, `target`, `params`, `requester`, `decision_ref` | | Echo of the request after validation. `params` has defaults filled in. `target.uid` is the UID Guard pinned. `requester` is reduced to the authenticated `id`. `decision_ref` is the stored form, after redaction (section 7). |
| `action_hash` | string | `sha256:` and 64 hex digits over the canonical action (below). Approvals bind to it. |
| `reasons` | array | One or more `{code, message, rule?, detail?}`. `code` is stable and machine-readable (section 8). `message` is for humans and may change. `rule` names the policy path that produced it, for example `actions.scale.bounds.max_replicas`. |
| `approval` | object or null | Present when an approval is or was required: `{state, requested_at, expires_at, decided_at?, decided_by?, how_to_approve}`. `state` is `pending`, `approved`, `denied`, `expired`, or `voided` (an operator ran `guard audit accept-loss`, section 11). `decided_by` is an operator principal, `operator:<name>` (section 2). `how_to_approve` is the CLI command an operator runs; it is not a link that approves. |
| `outcome` | object or null | Present once a mutating action is `executed`, and on a `failed` action whose result is unknown (`execution_timeout`, `execution_indeterminate`), where it records what Guard then observed on the target. Null for read actions. `verdict` is `pending`, `improved`, `no_change`, `worsened` or `unknown`. `before` and `after` are health snapshots of the target (`HealthSnapshot`, section 16). `compensation.state` is `none` (no compensation was called for: the verdict is pending or is not `worsened`), `not_available` (the verdict is `worsened` and the action has no compensating action, or `outcome.compensate` is `off`; alert only), or `executed`, `blocked`, `failed` (how the compensating action ended); `compensation.action_id` links the compensating action when there is one. |
| `result` | object or null | For read actions (`status`, `list_pending`): the data. Null for mutating actions. |
| `compensates` | string | Present only on a compensating action: the id of the action it undoes. Such an action has `requester.id` `guard:compensation`, is created by Guard itself, and is visible to the requester of the original action. |
| `audit_ref` | object | `{seq, hash}` of the latest audit record about this action. `guard audit show <seq>` prints it; `guard audit verify` checks the chain it sits in. Every Kubernetes request Guard sends for the action carries the User-Agent `odys-guard/<version> (<action id>)`, so the API server's audit log can be joined to Guard's by action id. |
| `retry_after_seconds` | integer | Present on some `blocked` answers (`cooldown_active`, `budget_exhausted`, `change_freeze` with a known end, `blast_radius_exceeded` under a limit counted over `blast_radius.window`). |
| `created_at`, `updated_at` | RFC 3339 UTC | |

### The action hash

```
action_hash = "sha256:" + hex( SHA-256( canonical_json({
  "v": 1,
  "cluster": <UID of the kube-system namespace of the cluster Guard is attached to>,
  "action": <action>,
  "target": { "kind": …, "name": …, "namespace": … },
  "params": <params with defaults filled in>,
  "requester": <authenticated principal>
}) ) )
```

`canonical_json` is RFC 8785 (JCS): object keys sorted, no insignificant whitespace, UTF-8. The hashed
object has no floating-point numbers, so number formatting is never ambiguous. `reason`, `evidence` and
`decision_ref` are not in the hash: they describe why, not what. The hash covers the typed action, not
the bytes Guard later sends to the API server: a volatile value, such as the timestamp a restart writes
into the `kubectl.kubernetes.io/restartedAt` annotation, is never part of it. An approval binds to the
action hash, to the action id, and to the live facts Guard pinned when it asked (section 11), so an
approval can only ever authorise the exact change the approver was shown.

## 5. GET /v1/actions/{id} and listing

```http
GET /v1/actions/act_01JEKM3V7Q2H8ZP0T4W6XN9RDC?wait=30
```

Returns the action resource. `wait` (seconds, 0 to 60) holds the request until `status` or
`outcome.verdict` changes, or the time passes; it then returns the current resource either way.

```http
GET /v1/actions?status=pending_approval&limit=50&after=act_01JEKM…
```

Lists the caller's own actions, newest first. Filters: `status`, `action`, `namespace`. `limit` 1 to 200,
default 50. The response is `{ "items": [ …action resources… ], "next": "<id or null>" }`.
`status=pending_approval` is what the `list_pending` action and MCP tool return.

An action is returned by `GET` and by listings once it has a status; before that its id answers 404.
Action resources stay queryable for as long as the audit log holds them; v0.1 expires none (the log only
grows). The `result` of a read action (`status`, `list_pending`) is returned only in the answer to its
submit and is not stored: a later `GET`, a listing or an idempotent replay returns that action with
`result: null`.

## 6. Actions and parameters

Tier is the default from the shipped policy; POLICY.md describes how a policy changes it and which
defaults are floors that a policy cannot lower.

| action | target kinds | params | default tier | compensating action |
|---|---|---|---|---|
| `restart` | `Deployment`, `StatefulSet`, `DaemonSet` | none | auto | none (a restart cannot be undone) |
| `scale` | `Deployment`, `StatefulSet` | `replicas` (integer ≥ 0, required) | auto for an increase, approval for a decrease (`actions.scale.decrease`), both inside bounds | scale back to the previous replica count |
| `rollback` | `Deployment` | `to_revision` (integer ≥ 1, optional; default: the previous revision) | approval (floor) | roll forward to the revision it left |
| `delete_pod` | `Pod` | `grace_period_seconds` (integer 1 to 3600, optional) | auto | none |
| `cordon` (experimental, off by default) | `Node` | none | approval | uncordon |
| `uncordon` (experimental, off by default) | `Node` | none | auto for nodes Guard cordoned, approval otherwise | none |
| `terminate_db_connections` (experimental, off by default) | `Pod` (a PostgreSQL pod registered in the policy) | `database`, `user` (optional strings matching `^[A-Za-z_][A-Za-z0-9_$.-]{0,62}$`), `state` (`idle_in_transaction` default, `idle`, `any`), `min_duration_seconds` (integer ≥ 0, default 60), `max_connections` (integer ≥ 1, default 20) | approval (floor) | none |
| `status` | any of the kinds above | none | auto (read) | n/a |
| `list_pending` | none | none | auto (read) | n/a |

StatefulSet and DaemonSet targets of `restart` and `scale`, and the pods they own for `delete_pod`, need
`experimental.statefulset_daemonset`, which is on by default (POLICY.md section 21); with it off, such a
request is `denied` with `kind_not_supported` and `detail.reason: not_implemented`. `status` of them
needs no switch.

Every change is bound to the object Guard evaluated, with the values Guard read at execution time, after
it re-checked the facts pinned for the approval (section 11). `restart` and `rollback` are JSON Patches
whose first operations are `test` on `/metadata/uid` and `/metadata/generation`; the design relies on
generation changing only when the spec changes, so that status updates during an incident do not cause
conflicts. `scale` is a JSON Patch on the `scale` subresource that tests `/metadata/uid` and
`/spec/replicas` (the replica count Guard read). An eviction or a pod deletion carries
`preconditions.uid`. `cordon` and `uncordon` are merge patches that carry the node's `metadata.uid` and
the `resourceVersion` Guard read, with bounded re-reads on a stale `resourceVersion` (section 10).
Section 8 says how a pin failure is reported.

Semantics and the live preconditions Guard checks before each one:

**restart.** Sets `spec.template.metadata.annotations["kubectl.kubernetes.io/restartedAt"]`, the same
change `kubectl rollout restart` makes. Preconditions: the target exists; a Deployment is not paused
(`spec.paused: true` is `blocked` with `target_paused`); the controller would roll the change out now,
which a StatefulSet or DaemonSet does not in three cases, each `blocked` with `target_paused` and a
`detail.reason`: update strategy `OnDelete` (`on_delete`), a StatefulSet partition at or above its
replica count (`partitioned`), and a StatefulSet with `podManagementPolicy: OrderedReady` (the default)
that has a pod not ready (`ordered_ready_blocked`: its controller acts on no pod past one that is not
ready, so the write would replace nothing until that pod recovered; `delete_pod` of that pod is the
action for the case, and a rollout stalled on it does not hold that delete, POLICY.md section 13); no rollout is in progress (while
`rollout.suppress` is on, the default); the target is not healthy right now (a healthy target is
`blocked` with `target_healthy` unless the policy sends that case to approval); the number of pods
affected is inside the blast radius (for a StatefulSet with a partition, only the pods at or above the
partition ordinal; for a DaemonSet, `status.desiredNumberScheduled`). Guard makes no PodDisruptionBudget
check for a restart: budgets
govern evictions, and a rolling restart is paced by the workload's own rollout strategy. On a
GitOps-owned target `actions.restart.gitops_owned` decides: `allow` (the default),
`require_approval`, or `deny`, which answers `denied` with `gitops_owned`. Flux removes the annotation at
its next reconcile, which causes a second rollout, when the write came from a field manager Flux takes
over. On a target detected as Flux-owned (which needs `flux` in the policy's `gitops.detect`) Guard
therefore sends the patch with the field manager `flux-client-side-apply`, which Flux documents as
preserved; every other Kubernetes write Guard makes uses the field manager `odys-guard`. POLICY.md
section 14 states the limits of that default.

**scale.** Writes the `scale` subresource. Preconditions: `replicas` is inside the policy bounds and the
step limit (`denied` with `param_out_of_bounds` otherwise); the change is not a no-op
(`already_in_desired_state`); no rollout is in progress (while `rollout.suppress` is on); no
HorizontalPodAutoscaler owns the target (`hpa_managed`: the HPA controller overrides a manual change at
its next sync that computes a different value, with a scale down damped by its stabilisation window, which
is why `actions.scale.when_hpa` defaults to `block`); a scale down does not take ready pods below what a
matching PodDisruptionBudget requires (`pdb_no_headroom`; this is Guard's own check, the API server
applies no budget to a scale; it applies to a budget with an absolute `minAvailable`, while a budget
written as `maxUnavailable` or as a percentage follows the replica count, DESIGN.md section 9; a budget
whose status is stale or reports a sync failure gives `precondition_unknown`, as for `delete_pod` below);
the object is not GitOps-owned (`actions.scale.gitops_owned`, default `deny`: `denied` with
`gitops_owned`). Scaling to zero is `denied` unless the policy sets `allow_zero`.

A scale has no health precondition. An increase stays in the action's tier (auto by default), bounded by
`bounds`, the HPA rule, GitOps ownership, budgets and cooldowns. A decrease is decided by
`actions.scale.decrease`: `require_approval` (the default; reported as `approval_required` with `rule:
actions.scale.decrease`), `allow`, or `deny` (`denied` with `action_not_permitted`). No cluster signal
says a healthy workload needs fewer replicas, and a wrong decrease removes capacity. The automatic
scale-back that compensates a worsened scale up is not a new request and is not subject to this key.

**rollback.** Restores the pod template of an earlier ReplicaSet revision, as `kubectl rollout undo` does.
Guard lists the ReplicaSets owned by the Deployment (by ownerReference UID) and reads the annotation
`deployment.kubernetes.io/revision` on each. The destination is `to_revision` or, by default, the highest
revision below the current one. Guard copies that ReplicaSet's pod template without the
`pod-template-hash` label and replaces `/spec/template` with it; the replica count and the strategy are
not touched. Preconditions: the Deployment is not paused (`target_paused`); an earlier revision exists,
and a requested revision is in the history and is not the current one (`no_previous_revision` otherwise;
a Deployment with `revisionHistoryLimit: 0` keeps no older ReplicaSet, so it has nothing to roll back
to); the rollout is not healthily in progress (a stalled or failed rollout may be rolled back; that is
what rollback is for); the object is not GitOps-owned (`actions.rollback.gitops_owned`, default `deny`:
`denied` with `gitops_owned`). The approval names the exact source and destination revisions.

**delete_pod.** Uses the Eviction API by default, so the API server itself enforces PodDisruptionBudgets.
The owning workload is the top-level controller Guard reaches by following controller ownerReferences: a
Deployment (through its ReplicaSet), a StatefulSet, a DaemonSet, or a bare ReplicaSet. A pod owned by a
Job, by anything else, or by nothing is unmanaged; `actions.delete_pod.unmanaged_pods` decides: `deny`
(the default, `denied` with `unmanaged_pod`) or `require_approval`. Preconditions: the pod exists; the
pod is not healthy right now, same rule as restart; no rollout is in progress on the workload that owns
the pod (`rollout_in_progress`, as for restart and scale); the disruption is inside the blast radius of
the owning workload; a PodDisruptionBudget that covers the pod allows a disruption now (`pdb_no_headroom`
otherwise). Guard trusts a budget's headroom only when its `status.observedGeneration` equals its
`metadata.generation` and it reports no sync failure; otherwise the answer is `precondition_unknown`. More
than one budget matching the pod makes the Eviction API answer 500, so Guard refuses first:
`precondition_unknown` with `detail.reason: multiple_pdbs`. If the API server still answers 429 to the
eviction with a `DisruptionBudget` cause, because the budget changed between Guard's read and its request,
nothing was changed and the action is `failed` with `execution_error` and `detail.reason: pdb_refused`.
With the policy setting `actions.delete_pod.evict: false` Guard deletes the pod directly instead. The API
server applies no budget to a direct delete, so only Guard's own headroom precondition stands, and Guard
then needs the `delete` verb on `pods`, which the Helm chart grants only with that setting.
`grace_period_seconds: 0` (force delete) is not expressible.

For the per-target budget, the per-target cooldown and the rule of one open action per target
(`target_busy`), the target of a `delete_pod` is the workload that owns the pod, not the pod, whose name
changes with every replacement. Sharing the key is intended: an open restart or scale of the workload
makes a `delete_pod` of its pods `target_busy`, and the workload's cooldown applies. An unmanaged pod
that the policy lets through is its own target. A pod owned by a StatefulSet or a DaemonSet is acted on
only while `experimental.statefulset_daemonset` is on (POLICY.md section 21); otherwise the request is
`denied` with `kind_not_supported` and `detail.reason: not_implemented`.

**cordon / uncordon.** Patches `spec.unschedulable`. Preconditions for cordon: the node exists, is not a
control-plane node (unless the policy sets `nodes.allow_control_plane`), is not already cordoned, and
cordoning it keeps the cluster inside the node blast radius (maximum cordoned nodes, minimum schedulable
nodes). Guard annotates nodes it cordons; uncordon of a node someone else cordoned needs approval.
A node counts as cordoned by Guard only while it carries Guard's annotation and Guard's field manager
(`odys-guard`) alone owns `spec.unschedulable` in `managedFields`: `kubectl cordon` and
`kubectl uncordon` take the field over and leave the annotation, so an old annotation under a human's
cordon does not count.
Uncordon of a node Guard cordoned is automatic by default and, like a scale up, has no health
precondition. Both act only while `experimental.cordon` is on (POLICY.md section 21); otherwise the
request is `denied` with `action_not_permitted` and `detail.reason: not_implemented`.

**terminate_db_connections.** Acts only while `experimental.terminate_db_connections` is on (POLICY.md
section 21, default off); otherwise the request is `denied` with `action_not_permitted` and
`detail.reason: not_implemented`. Guard connects to the registered PostgreSQL instance over the PostgreSQL
protocol, over TLS unless the database entry sets `tls: disable`, as a dedicated role that is a member of
`pg_signal_backend` and `pg_read_all_stats`, and calls `pg_terminate_backend` on the selected backends. It
never uses `pods/exec`. With `tls: require` (the default) Guard verifies the server certificate chain
against the CA file mounted beside the credentials (`ca.crt`) and the name in `databases[].server_name`;
the pod pin does not authenticate the server, the certificate check does. Guard authenticates with
SCRAM-SHA-256 and refuses a clear-text or MD5 password request, with or without TLS. `database` and `user`
must match the identifier pattern in the table (`invalid_params` otherwise) and reach PostgreSQL only as
bound parameters, never as query text. Preconditions: the pod is registered in the policy; the connection
count Guard measures itself is above the policy threshold (`target_healthy` otherwise); `max_connections`
is not above `databases[].max_terminate` (`denied` with `param_out_of_bounds` otherwise). When more
backends match than `max_connections`, Guard terminates at most that many, longest-running first. Guard's
own connection, replication connections and superuser backends are never selected.
Neither are the backends of Guard's own role or of `databases[].protected_users`. A backend's duration is
the time since its last state change (`state_change`); ties go to the lower pid. Selection and termination
are one statement, so the backends terminated are exactly those selected. Guard needs PostgreSQL 12 or
later and will not act through a role that is a superuser. It measures the connection count (client
backends other than its own) when the request is evaluated and again at commit; a measurement that fails
is `blocked` with `precondition_unknown`, `detail.reason: db_unreadable` and `detail.db` naming the cause
(`unreachable`, `timeout`, `credentials_unreadable`, `tls_refused`, `tls_verification_failed`,
`tls_failed`, `password_method_refused`, `guard_role_superuser`, `too_many_connections`, `rejected`, or
`broken` when the connection was lost after login). Other `precondition_unknown` values of
`detail.reason` for this action: `pod_ip_unknown` (the pod has no IP to connect to), `db_unmeasured`
(Guard has no measurement of the database) and `inconsistent_counts` (the counts read cannot be relied
on: a negative connection count or a non-positive `max_connections`). A dry run reports the count it would select in
`detail.would_select`.

Every measurement, dry run and termination opens a new connection, so Guard needs a free slot on the very
instance it is asked to relieve. PostgreSQL refuses a non-superuser login once the instance is at
`max_connections` minus its reserved slots (SQLSTATE 53300, `detail.db: too_many_connections`), and Guard
will not use a superuser. On PostgreSQL 16 and later, make Guard's role a member of
`pg_use_reserved_connections` and set `reserved_connections` to at least 1 (2 leaves room for a measurement
and an execution at once); Guard can then act on an instance whose ordinary slots are all taken. On older
versions, or without that, Guard cannot measure or act once the ordinary slots are full: the request is
`blocked` with `precondition_unknown` and nothing is terminated.

`pg_read_all_stats` is needed because, with `pg_signal_backend`
alone, the `state` and timing columns of other roles' sessions in `pg_stat_activity` are null, and the
`state` and `min_duration_seconds` parameters select on them. Guard reads only the pid, user, database,
state and timestamps of a session and never reads or stores the `query` column. Membership of
`pg_signal_backend` lets that role terminate any non-superuser session on the instance, so what bounds the
action is Guard's own selection of backends from the typed parameters and the policy, not the database's
permission system. SECURITY.md section 4 states what the two roles expose.

**status.** Read-only. `result` holds typed health facts about the target: replica counts, rollout state
and revision, pod readiness and crash-loop counts, PodDisruptionBudget headroom, autoscaler presence,
GitOps ownership, and Guard's own view (cooldown end, STOP, freeze); `StatusResult` in section 16 is its
schema. It contains no labels, no annotations, no log lines, no event messages, no environment variables,
no container arguments and no Secret data: nothing an attacker who controls a workload could fill with
text for the agent to read.

**list_pending.** Read-only. `result.items` is the caller's actions awaiting approval.

A read action that is allowed answers `executed` with `outcome: null` and the data in `result`.

Anything else, including `exec`, `apply`, `patch`, `delete` of anything but a pod, `drain`, reading
Secrets or logs, and any action on a namespace object, is not an action. A request for it is `denied`
with `unknown_action` and recorded.

## 7. Evidence

Evidence is the agent's statement of what it saw and when. Guard uses it in three ways, and trusts it in
none of them:

1. **Freshness.** `evidence.observed_at` and every signal's `observed_at` must be no older than the
   policy's `evidence.max_age` (default 5 minutes) and no further in the future than the allowed clock
   skew (default 30 seconds). Stale evidence is `blocked` with `evidence_stale`; a timestamp too far ahead
   is `blocked` with `evidence_from_future`. Freshness is judged once, against the time the request was
   received. It is not judged again at commit, so an approval given inside the approval TTL is not voided
   by the age of the evidence (POLICY.md section 20).
2. **Consistency.** Signal types Guard can observe itself are compared with the live cluster. If the agent
   says three pods are crash-looping and none is, the request is `blocked` with `evidence_contradicted`:
   the agent is acting on a picture of the world that is no longer true. Presence and consistency are
   judged again at commit, against the fresh snapshot.
3. **Record.** The evidence is written to the audit log and shown to the approver, marked as the agent's
   claim. Credential-shaped strings in it are redacted first (below).

The decision to act never rests on a claim alone. The live preconditions in section 6 are read by Guard
from the API server at execution time, whatever the evidence says.

```json
{
  "observed_at": "2026-12-08T10:15:02Z",
  "signals": [
    { "type": "pods_crashlooping", "source": "kubernetes",
      "observed_at": "2026-12-08T10:14:55Z", "value": 3, "unit": "pods" }
  ],
  "summary": "free text, untrusted",
  "links": ["https://grafana.example.com/d/abc"]
}
```

| field | type | required | description |
|---|---|---|---|
| `observed_at` | RFC 3339 | yes | When the agent's picture of the incident was current. |
| `signals` | array, 1 to 32 | yes | At least one. |
| `signals[].type` | enum | yes | A known type (below) or `opaque`. |
| `signals[].name` | string | for `opaque` | What the signal is, in the agent's words. |
| `signals[].source` | string | yes | Where it came from: `kubernetes`, `prometheus`, `loki`, a tool name. |
| `signals[].observed_at` | RFC 3339 | yes | |
| `signals[].value` | integer, or decimal string | no | Decimals are sent as strings (`"0.41"`) so a request needs no floating-point numbers. JSON numbers with a fraction are accepted for `opaque` signals only and stored as strings. |
| `signals[].unit`, `signals[].query` | string | no | |
| `summary` | string | no | Untrusted free text. |
| `links` | array of URL strings, at most 8 | no | Shown to approvers as text, never fetched by Guard. |

Every string the agent wrote that Guard stores or shows passes through redaction first: `reason`,
`decision_ref`, everything inside `evidence` (`summary`, `links`, and each signal's `name`, `source`,
`unit`, `query` and string `value`), the self-reported `requester` labels, and the argument vector of a
denied `guard kubectl` command (section 13). Guard replaces credential-shaped strings in them (bearer
tokens, private-key blocks, cloud access-key patterns, Guard's own `ogd_` tokens) and marks the audit
record `redacted: true`. Typed fields that are validated against a pattern or an enumeration (namespace,
kind, name, enumerated parameters, the `database` and `user` parameters) need none. Redaction cannot
change a decision: none of the redacted fields is interpreted, and none is in the action hash of an
action Guard can perform (the `params` of an unknown action are redacted before they are hashed and
stored, and an unknown action is denied whatever they contain). It does not change idempotency either:
the key of section 10 is a digest of the request as it was sent, taken before redaction.

Known signal types, which Guard can check against live state:

| type | Guard compares with |
|---|---|
| `pods_crashlooping` | containers of the target's pods waiting in `CrashLoopBackOff` |
| `pods_not_ready` | ready pods versus desired |
| `pod_oom_killed` | last termination reason `OOMKilled` on the target's pods |
| `deployment_unavailable` | the `Available` condition and available replicas |
| `rollout_stalled` | the `Progressing` condition with reason `ProgressDeadlineExceeded` |
| `node_not_ready`, `node_pressure` | node conditions |
| `db_connections_saturated` | connection count measured by Guard on the registered database |

`opaque` signals (error rates, latency, anything from outside the cluster) satisfy the freshness
requirement and are recorded. They cannot satisfy a precondition, because Guard cannot check them.

## 8. Status, decision and reason codes

### Status and decision

| decision | mode | resulting status |
|---|---|---|
| `allow` | enforce | `executed`, or `failed` if execution did not complete, or `blocked` / `denied` when a gate no longer holds at the commit re-check (section 11; `approval_now_required` when that re-check asks for an approval), or `blocked` (`interrupted`) if Guard stopped before it started |
| `require_approval` | enforce | `pending_approval`, then `executed` / `failed` / `denied` (`approval_denied`, or a rule that refuses at the re-check before execution) / `blocked` (`approval_expired`, a gate that no longer holds at that re-check, or `interrupted`) |
| `deny` | any | `denied` |
| `block` | any | `blocked` |
| `allow` or `require_approval` | shadow | `blocked` with `shadow_mode`. Nothing is executed and no approval is requested. `decision` shows what enforce mode would have done. |
| `allow` or `require_approval` | dry_run | `blocked` with `dry_run`. Guard also sends the change to the API server with `dryRun=All` and reports the server's answer in `detail`. |

`decision` reports the evaluation at submit and does not change when the commit re-check refuses; `status`
and `reasons` then say what happened.

For a dry run, and for `rejected` (below), `detail` carries the HTTP status, the Status `reason` and the
`causes[].reason` values only, never the returned object and never a message string. For
`terminate_db_connections` there is no server-side dry run: Guard sends nothing that changes the
database, runs its selection query, and reports in `detail` only the count of backends it would select.

`denied` versus `blocked`: `denied` means a rule or a person refused the request itself. `blocked` means
the request is acceptable but a condition that changes with time or cluster state is not met. An agent
should not resubmit a `denied` request. It may resubmit a `blocked` one after the condition changes, as a
new request with a new key (section 10); `retry_after_seconds` says when, where Guard knows.

### Reason codes

Every answer carries at least one reason. Codes are stable.

Reasons that accompany `denied`:

| code | meaning |
|---|---|
| `unknown_action` | Not one of the actions in section 6. |
| `action_not_permitted` | The policy sets this action to tier `deny`, or refuses this use of it (`actions.scale.decrease: deny`). `rule` names the key. |
| `kind_not_supported` | The action does not apply to this kind. |
| `namespace_not_allowed` | The namespace is not on the policy's allow-list. |
| `namespace_protected` | A system namespace or Guard's own namespace. Not configurable. |
| `requester_not_permitted` | This requester's scope does not include the action or namespace (a node action needs `namespaces: ["*"]`, POLICY.md section 5). |
| `invalid_params` | Unknown, missing or malformed parameter. |
| `param_out_of_bounds` | A parameter outside a bound the policy declares: `replicas` outside the scale `bounds` or step limit, scale to zero, a `max_connections` above `databases[].max_terminate`. `rule` names the key. |
| `gitops_owned` | The object is managed by Argo CD or Flux and the policy refuses the action on such objects (`actions.<name>.gitops_owned: deny`). `denied`, not `blocked`: waiting does not change it. |
| `evidence_missing` | Evidence is required and absent or has no signal. |
| `evidence_invalid` | Evidence does not match the schema. |
| `unmanaged_pod` | `delete_pod` of a pod that no Deployment, StatefulSet, DaemonSet or ReplicaSet owns (a Job's pod, a bare pod), while `actions.delete_pod.unmanaged_pods` is `deny`, the default. |
| `control_plane_node` | Cordon of a control-plane node while `nodes.allow_control_plane` is `false`, the default. |
| `database_not_registered` | The pod is not a PostgreSQL instance registered in the policy. |
| `approval_denied` | An operator denied the request. `detail.by` is the operator principal. |

Reasons that accompany `blocked`:

| code | meaning |
|---|---|
| `stop_engaged` | The STOP kill switch is set: Guard's own latch (`guard stop`), or the STOP ConfigMap exists (POLICY.md section 15). A STOP ConfigMap that Guard cannot read (any answer other than found or not found) counts as engaged, with `detail.reason: stop_unreadable`. Guard reads both, the latch and a `get` of the ConfigMap, when the request is submitted and again when the execution is committed, and caches neither. |
| `change_freeze` | A freeze window covers this action. `detail.until` when known. |
| `cooldown_active` | A recent action on the same target, namespace or cluster. `detail.scope` is `target`, `namespace` or `global`. `retry_after_seconds` is given. |
| `blast_radius_exceeded` | The action would touch more pods, replicas or nodes than the policy allows now: a limit judged against current state (`max_pods`, the node limits) or a limit counted over `blast_radius.window` (`max_percent_of_owner` and the per-namespace limits; POLICY.md section 11). Always `blocked`, because the answer changes with the window or with cluster state. `rule` names the key; `retry_after_seconds` is given where the window gives one. |
| `budget_exhausted` | A token bucket is empty. `detail.scope` is `action`, `target`, `requester` or `global`. Tokens are taken when execution starts and are never refunded (section 10). |
| `pending_limit_reached` | Too many requests already await approval (per requester or in total). |
| `target_busy` | Another action on the same target is still open (awaiting approval, executing, being verified or compensated). For `delete_pod` the target is the workload that owns the pod (section 6). |
| `interrupted` | Guard stopped, or was reset, before the action could run. Nothing was sent to the cluster for it. `detail.reason` is always present and names the case: `restart` (Guard stopped before the action was committed; this includes an auto-tier action interrupted between its decision and its start record, which is never committed at recovery); `not_anchored` (at start-up Guard found the action's start record written and not anchored, section 11; the budget debit and the cooldown both stand, as for any started action, section 10); `state_reset` (an operator ran `guard audit accept-loss` and the action's approval was voided, section 11). The agent may submit again, as a new request with a new key (section 10); an approval-tier action then needs a new approval. |
| `evidence_stale` | Evidence older than the policy allows when the request was received. |
| `evidence_from_future` | Evidence timestamp ahead of Guard's clock beyond the allowed skew. |
| `evidence_contradicted` | A checkable signal does not match the live cluster. |
| `target_not_found` | The object does not exist. |
| `target_healthy` | The target is healthy now; the action would disrupt a working workload. Applies to `restart` and `delete_pod`, and to `terminate_db_connections` below the saturation threshold. `scale` and `uncordon` have no health precondition (section 6). |
| `rollout_in_progress` | A rollout is under way on the target; for `delete_pod`, on the workload that owns the pod. |
| `target_paused` | The Deployment has `spec.paused: true` (`restart`, `rollback`), or a `restart` would replace no pod: a StatefulSet or DaemonSet with update strategy `OnDelete` (`detail.reason: on_delete`), a StatefulSet partition at or above its replicas (`partitioned`), an OrderedReady StatefulSet with a pod not ready (`ordered_ready_blocked`). Section 6. |
| `no_previous_revision` | Rollback has nothing to roll back to: the Deployment has no older ReplicaSet (it was never updated, or `revisionHistoryLimit` is 0), or the requested revision is not in its history or is the current one. |
| `pdb_no_headroom` | `delete_pod`: a PodDisruptionBudget that covers the pod allows no disruption now. `scale` down: the change would take ready pods below what a matching budget requires (Guard's own check, section 6). Not used for `restart`, which PodDisruptionBudgets do not limit. |
| `hpa_managed` | An autoscaler owns the replica count. |
| `already_in_desired_state` | Nothing to do (same replicas, already cordoned). |
| `target_changed` | The object Guard pinned when it asked for approval is not the object that exists now (different UID, revision, replica count or schedulable state). Found by Guard's own re-check before execution starts: nothing was sent to the API server, no budget token was taken and no cooldown started (section 11). |
| `approval_expired` | Nobody decided before the approval TTL. |
| `approval_now_required` | An automatic action whose commit re-check says `require_approval`: a freeze with `during: require_approval` began, or a policy change raised the tier (in v0.1 a restart with the new policy, POLICY.md section 19). Guard closes the action and never opens an approval by itself; `detail.why` names the rule, as for `approval_required`. The agent may submit again (section 10). |
| `precondition_unknown` | Guard could not read the live state it needs, or cannot rely on what it read: for `delete_pod` and a `scale` down, a PodDisruptionBudget whose status is stale or reports a sync failure; for `delete_pod`, more than one budget matching the pod (`detail.reason: multiple_pdbs`); replica or node counts that contradict each other (`detail.reason: inconsistent_counts`, any workload or node action, and a database's counts for `terminate_db_connections`); for `terminate_db_connections`, `detail.reason` `db_unreadable`, `pod_ip_unknown` or `db_unmeasured` (section 6). It fails closed. |
| `shadow_mode`, `dry_run` | See the table above. |

Reasons that accompany `failed`:

| code | meaning |
|---|---|
| `execution_error` | A definite rejection after execution started: the API server answered 4xx (other than 403), or Guard did not send the change at all (the anchor write failed, or no connection could be opened). The change was not applied. `detail.status` is the HTTP status where there is one; `detail.reason` is one of the values below. |
| `execution_forbidden` | The API server answered 403: Guard's own permissions or an admission policy refused the change. It was not applied. A write refused by the `guard-stop` admission policy looks like this, when the STOP ConfigMap appeared between Guard's read at commit and its write. An eviction answered 403 is reported the same way; the precondition normally refuses first. |
| `execution_timeout` | No answer inside the executor timeout (15 seconds for all attempts of one action). The change may or may not have been applied. |
| `execution_indeterminate` | The result is unknown for another reason: the API server answered 5xx, the connection broke after the request was sent, or Guard stopped between starting the action and recording its result. The change may or may not have been applied. |

For `execution_timeout` and `execution_indeterminate` the change may have landed. Guard does not send it
again; the outcome watcher establishes what happened and reports it in `outcome` (section 4).

`execution_error` names its case in `detail.reason`. In each case the change was not applied:

| `detail.reason` | meaning |
|---|---|
| `conflict` | A pin failed at the API server: the object is not the one Guard read when execution started (different UID or generation, or `resourceVersion` where that is the pin). `detail.status` is 422 for a failed JSON Patch `test` (a 422 with no causes on a tested patch, counted as `conflict` when a re-read shows the pins no longer hold; any other 422 is `rejected`) and 409 for a failed UID precondition, or for a stale `resourceVersion` after the bounded attempts of section 10. A pin that fails Guard's own re-check before execution starts is `blocked` with `target_changed` instead. |
| `pdb_refused` | `delete_pod`: the API server answered 429 to the eviction with a status cause of type `DisruptionBudget`, because the PodDisruptionBudget changed between Guard's read and its request. |
| `rate_limited` | Any other 429 from the API server. (Not the HTTP error of the same name in section 9, which is Guard limiting its own caller.) |
| `anchor_unavailable` | Guard recorded the start of the execution but could not write that record to the in-cluster anchor (the `guard-anchor` ConfigMap, DESIGN.md section 7), so it did not attempt the Kubernetes change. No `detail.status`. |
| `unreachable` | No connection could be opened at all, to the API server or, for `terminate_db_connections`, to the database, so nothing was sent. No `detail.status`. |
| `rejected` | Any other 4xx answer. `detail` also carries the API server's Status `reason` and `causes[].reason` values, never the returned object and never a message string. |

`terminate_db_connections` talks to PostgreSQL, not to the API server, and uses the same codes: an error
the database returns is `execution_error` with `detail.reason: rejected`, no answer in time is
`execution_timeout`, and a connection lost after a statement was sent is `execution_indeterminate`.
`detail.status_reason` names the cause in place of a Status reason. Before any statement is sent:
`unreachable` with `CredentialsUnreadable`, `ConnectFailed`, `ConnectTimeout`, `TlsRefused`,
`TlsVerificationFailed`, `TlsFailed`, `PasswordMethodRefused` or `TooManyConnections` (no connection slot
for Guard's role, above), and `conflict` with `PodChanged` when the pod's UID or IP is no longer the one
pinned at commit. `rejected` carries the SQLSTATE of an error before the termination statement started
(when it was parsed and described), `GuardRoleSuperuser`, or `InvalidSelection` (the recorded mutation
fails Guard's own re-check of the target or the selection; nothing was sent). An error the database returns once the
statement has started is `execution_indeterminate`: `pg_terminate_backend` runs row by row, so the
sessions before the failing row may already have been terminated. After a restart, an interrupted execution is recorded with
`observed: {"target": "database", "observable": false}`: a terminated session leaves no trace Guard can
read, so it is never retried.

A `failed` action has started, so its budget tokens and its cooldown stand and its approval, if it had
one, is spent, whichever of these codes it carries (section 10).

Informational reasons on `executed` and `pending_approval`:

| code | meaning |
|---|---|
| `auto_tier` | Executed without approval under the policy. |
| `approval_required` | Tier `approval`; `detail.why` says which rule raised it, by its key in POLICY.md section 6: `tier`, `always_require_approval`, `when_healthy`, `gitops_owned`, `unmanaged_pods`, `when_hpa`, `on_contradiction`, `freeze`, `only_guard_cordoned`, `decrease` (`actions.scale.decrease`). |
| `approved` | `detail.by` is the operator principal (`operator:<name>`). |
| `compensated` | The outcome was `worsened` and the compensating action ran. |

## 9. HTTP errors

HTTP errors mean the request was not processed as an action. Decisions (`denied`, `blocked`, `failed`)
are not HTTP errors: they return 200 with an action resource and an audit record.

```json
{ "error": { "code": "requester_mismatch",
             "message": "requester.id does not match the authenticated principal",
             "request_id": "req_01JEKM…" } }
```

| HTTP | code | when |
|---|---|---|
| 400 | `invalid_json` | Not JSON, duplicate keys, wrong types, non-finite numbers. |
| 400 | `invalid_request` | Missing required field (a missing `reason` on a known mutating action included), unknown top-level field, malformed name, value outside schema limits. `error.details` lists every problem. Violations inside `params` and `evidence` are decisions, not HTTP errors (sections 2 and 16). |
| 401 | `unauthenticated` | Missing, malformed or unknown token. |
| 403 | `requester_mismatch` | `requester.id` differs from the authenticated principal. |
| 403 | `wrong_credential_class` | An operator token on the agent API or an agent token on the admin API. |
| 404 | `not_found` | Unknown action id, or one that belongs to another principal. |
| 408 | `request_timeout` | The request body did not arrive within 10 seconds of its head. The connection is closed. |
| 409 | `idempotency_conflict` | The idempotency key was used for a different action. |
| 413 | `payload_too_large` | Body over the limit. |
| 415 | `unsupported_media_type` | Not `application/json`. |
| 429 | `rate_limited` | Request rate limit, or the failed-authentication limit (section 2). `Retry-After` header. |
| 500 | `internal` | Bug. Nothing was executed unless an earlier response said so. |
| 503 | `not_ready` | Guard cannot make safe decisions: start-up has not finished (or failed, or the genesis anchor write failed), the audit log is not writable, the kernel refused a record, or it started in recovery mode (section 11). Losing the API server at run time does not make Guard not ready: requests are still evaluated and end `blocked` with `precondition_unknown`, or `failed` with `execution_error` and `detail.reason: unreachable`. In recovery mode every `/v1/*` and `/mcp` request gets this answer until an operator has recovered Guard. Guard fails closed. A configuration error is not answered this way: Guard exits at start (section 11). |

Requests that are refused with 400, 401 or 403 are still counted and, when a principal could be
identified, recorded in the audit log with a digest of the body. A request refused with 413, 415 or 429
is counted and not recorded, so a flood cannot grow the log. The `Error` schema in section 16 gives the
shape of the body and of `error.details`.

## 10. Idempotency and retries

- Send `Idempotency-Key` to make a POST safe to retry. If it is absent and `decision_ref` is present,
  Guard uses `(principal, decision_ref, action_hash, options)` as the key. An explicit key is scoped to
  the authenticated principal: what Guard stores is a digest of (principal, `Idempotency-Key`), so one
  principal's keys can neither collide with nor reveal another's. A request with neither a header nor a
  `decision_ref` is evaluated afresh.
- A repeat of a key with the same action returns the stored action resource with header
  `Idempotent-Replay: true`. Nothing is evaluated or executed again. A repeat that arrives while the
  first request with that key is still being processed waits for it and returns its resource.
- A repeat of an explicit `Idempotency-Key` with a different action is HTTP 409.
- Keys are remembered for 24 hours. Guard computes the key from the request as it was sent, before
  redaction (section 7), and keeps only a digest: the `Idempotency-Key` header itself is never stored.
- Whatever its key, a request from the same principal whose action hash equals that of one of its
  actions still `pending_approval` returns that pending action instead of opening a second approval.
- Guard never retries an execution whose result is unknown: no answer inside the timeout
  (`execution_timeout`), a 5xx answer or a connection that broke after the request was sent
  (`execution_indeterminate`). A connection that could not be opened at all sent nothing and is a
  definite non-application (`execution_error`, `detail.reason: unreachable`); Guard does not retry that
  either. The one repeat it makes is inside a single execution, under the same lock:
  where a write is pinned by `resourceVersion` (section 6), a 409 conflict is a definite non-application
  and may be tried again after a fresh read and a full re-check, at most three attempts in total. If the
  re-check fails or the third attempt conflicts, the action is `failed` with `execution_error` and
  `detail.reason: conflict`. The executor timeout of 15 seconds covers all attempts of one action
  together.
- A `failed` action is final; the agent decides what to ask for next. There are no refunds: budget tokens
  are debited when the start of the execution is recorded and are never returned, whatever the API server
  then answers, and the cooldown stands. An approval is consumed in that same record, so it is spent even
  if the API server rejects the call.
- A stored answer is final for its key, whatever its status (`denied`, `blocked` and `failed` included).
  To ask again after a `blocked` answer, `interrupted` included, send a new `Idempotency-Key`, or a new
  `decision_ref` when no header is used; a repeat of the old key returns the stored answer for the 24
  hours above.

## 11. Approvals (operator side)

Approval and denial are not part of the agent contract. They happen only through the `guard` CLI or the
local approval page, both of which talk to the admin listener with an operator credential. This section
states the guarantees an integrator can rely on.

- **Bound.** An approval names the action id and the action hash, and records the facts Guard pinned when
  it asked: the target UID and, per action, the revision pair for a rollback, the current replica count
  for a scale, the node's schedulable state for a cordon. The approver's client sends back the hash it
  displayed; Guard refuses an approval whose hash does not match.
- **Single use.** An approval authorises one execution. Consuming it and starting the execution are one
  audit record, the same record that debits the budgets. Nothing is refunded afterwards: the approval is
  spent and the tokens stay debited even if the API server rejects the call.
- **Expiring.** A request not decided inside the approval TTL (default 15 minutes) becomes `blocked` with
  `approval_expired`.
- **Not self-service.** The approver must be an operator principal (`operator:<name>`) and must differ
  from the requester. Agent credentials are refused on the admin listener, and the two classes of
  principal never coincide (section 2); the equality check is a second line behind that.
- **Re-checked.** Approval starts execution immediately, and execution begins by evaluating everything
  again: policy, STOP, freezes, budgets, cooldowns, evidence presence and consistency, live
  preconditions, and the pinned facts. Evidence freshness is the exception: it was judged when the
  request was received and is not judged again (POLICY.md section 20). When an
  approved action fails that re-check, the action is closed (`blocked` or `denied` with the reason;
  `target_changed` when a pinned fact differs), no budget token is taken, no cooldown starts, and the
  approval cannot be used again because it is bound to that action id. A new request needs a new approval.
- **Anchored.** In the cluster an approval takes effect only once its audit record has been written to
  the in-cluster anchor (the `guard-anchor` ConfigMap; DESIGN.md section 7 has the mechanism and
  SECURITY.md section 5.6 the reason). The operator-visible consequences are below, under the commands.
- **Nothing reserved.** While a request waits for approval Guard holds no budget token and no cooldown
  slot for it; everything is decided again at execution. The approval views therefore show the live gate
  state next to the request, for example "would be blocked now by `cooldown_active`". The target itself
  is `target_busy` for other requests while the request waits. An agent can hold a target this way for at
  most the approval TTL per request, and the number of requests it can park at once is limited by
  `approvals.max_pending_per_requester`; nothing here stops it from asking again (SECURITY.md section 8).
- **Shown from Guard's record.** `guard show`, `guard approve` and the local page render the action, the
  target, the parameters and the pinned facts in full from Guard's own record, never truncated and never
  taken from agent text. What the agent wrote (`reason`, `decision_ref`, the evidence, the requester
  labels; section 7 has the list) is shown redacted, escaped, capped in length and labelled as written by
  the agent.
- **Not a bypass.** An approval satisfies the approval requirement only, and all of it: once a human has
  approved an action, a `require_approval` result from another rule at the re-check needs no second
  approval. `block` and `deny` results still close the action: an approval does not override cooldowns,
  budgets, freezes that block, or STOP.

Operator commands:

```
guard pending                         list requests awaiting approval
guard show act_01JEKM…                one request: action, target facts, live gate state, evidence, reason
guard approve act_01JEKM… [-m "why"]  show the request, ask for confirmation, approve
guard deny act_01JEKM… -m "why"       deny
guard ui                              open the local approval page (prints a one-time URL)
guard stop -m "why" / guard resume    the kill switch
guard freeze --for 2h -m "why"        an ad-hoc change freeze (guard unfreeze ends it)
guard status                          Guard's own state: ready or recovery mode, STOP, freezes, and whether
                                      the admission policies enforce or only observe
guard audit verify                    check the hash chain of the audit log
  [--anchor <seq>:sha256:<hex>]       ... and that the log contains this published head
  [--state-dir <dir>]                 ... of a state directory, offline, instead of through the server
guard audit show <seq> [--state-dir <dir>]
                                      print one audit record
guard audit head [--state-dir <dir>]  print the current head {seq, hash}, to compare with a published anchor
guard audit conform <state-dir-or-log-file>
                                      offline, on files: replay the log and check every record against
                                      21 rules (below); exit 0 conforms, 1 a violation, 2 could not check
  [--anchor <seq>:sha256:<hex>]       ... the log must contain this head; what follows it grants nothing
guard audit accept-loss               in recovery mode: accept the loss and continue from what verifies
```

**When the anchor cannot be written.** With the in-cluster anchor (the server setting
`audit.anchor: configmap`, the default in a cluster), a record that grants something takes effect only
after it has been anchored. An anchor write with no definite answer counts as failed, and Guard reads the
anchor back before it answers (DESIGN.md section 7). So:

- `guard approve` fails with an error that names the anchor. Nothing is executed; the request stays
  pending until its TTL and can be approved again.
- `guard resume` fails the same way, and STOP stays set. So does `guard unfreeze`, and the freeze stays.
- `guard stop` does not wait for the anchor: Guard repeats the anchor write, outside the action lock, and
  raises an alert until it succeeds. The command itself waits only for the action lock, which an
  in-flight action holds for at most its executor timeout (15 seconds for all its attempts); a request
  already sent to the cluster is not recalled.
- A denial is honoured whether or not its anchor write succeeded.
- An action whose start record cannot be anchored is not sent to the cluster: it ends `failed` with
  `execution_error` and `detail.reason: anchor_unavailable` (section 8).

The same rule holds across a restart. If Guard stops between recording an approval and anchoring it, the
approval does not count afterwards: the request is pending again until its TTL, and an operator approves
it again. A `guard resume` or a `guard unfreeze` that was recorded and not anchored does not count
either: STOP is still set, and the freeze still holds. An action whose start was recorded and not
anchored is closed `blocked` with `interrupted` and `detail.reason: not_anchored`. For a grant the
anchor did not confirm, at run time or at start-up, Guard appends an `unconfirmed` record that names its
sequence number, so it stays void after the anchor has moved past it (DESIGN.md section 7). With
`audit.anchor: none`, the local shape, there is no anchor and none of this applies; SECURITY.md
section 8 states what is lost with it.

**Recovery mode.** Recovery mode is only for the integrity of the log and the anchor. Guard starts in it
when, at start-up, the chain of its audit log does not verify, the in-cluster anchor cannot be read, the
anchor names a record the log does not contain (a state rollback), a `state_reset` record is unconfirmed,
the newest record's timestamp is ahead of the wall clock by more than `evidence.clock_skew` (default
30 seconds), or the log passes these checks but the kernel refuses one of its records (`replay_failed`:
written by something other than Guard, or by a Guard that disagrees with this one). A configuration error is not recovery mode: with an invalid policy file, an invalid server
configuration or a `--strict-rbac` failure Guard exits non-zero at start. In recovery mode Guard reports
not ready (`/healthz` 200, `/readyz` 503, `/metrics` served), answers every `/v1/*` and `/mcp` request
with 503 `not_ready` (section 9), evaluates and executes nothing, appends nothing to its log except
through `guard audit accept-loss`, and serves only `guard status`, `guard audit verify` and `guard audit
accept-loss` on the admin listener. An operator either restores the log (or, for the clock finding,
corrects the clock) and starts Guard again, or runs `guard audit accept-loss` with an operator token.
Two findings have their own exit: when the anchor cannot be read, the operator restores access and starts
Guard again, and accept-loss is refused meanwhile; when a `state_reset` is unconfirmed, accept-loss is
run again. For `replay_failed`, accept-loss cuts the log at the first record the kernel refuses and
moves it and everything after it aside. DESIGN.md section 7 has the exit for each finding. The command:

- keeps the longest prefix of the log that verifies and moves anything after it aside (kept, never
  deleted). For the clock finding the first bad record is the first one dated more than
  `evidence.clock_skew` ahead of the wall clock; it and everything after it are moved aside;
- treats records of an anchored type that sit after the anchor's sequence number in the kept prefix as
  unconfirmed, so a grant the anchor never confirmed does not count after the reset;
- appends a `state_reset` record that names what was lost (the anchor it could not find, or the first
  bad sequence number) and writes that record to the anchor. This is the only write that may move the
  anchor back, and only from the value the command read when it began. If the anchor cannot be written,
  the command fails and Guard stays in recovery mode;
- forgets whatever the lost tail held, budget debits and cooldowns included. That is the trust placed in
  an operator token;
- voids every approval not yet consumed: pending requests, and approved ones whose execution has not
  started. An action closed this way is `blocked` with `interrupted` and `detail.reason: state_reset`,
  and its `approval.state` is `voided`;
- leaves Guard in STOP until an operator runs `guard resume`.

A fresh install is not a rollback: Guard writes the genesis record's `{seq, hash}` to the anchor before it
serves, and an empty anchor is accepted only with an empty log (DESIGN.md section 7). Until that write
succeeds Guard is not ready and tries again every second.

accept-loss answers with the status below. It is refused with 409 and one of these codes:
`not_in_recovery_mode`; `anchor_unreadable` (restore access to `guard-anchor` and start Guard again);
`audit_unreadable` (the log cannot be read; nothing was changed);
`anchor_unavailable` (the `state_reset` was written but could not be anchored: Guard stays in recovery
mode, with the finding `state_reset_unconfirmed` where the anchored record was kept, and the command is
run again).

`guard status` (`GET /admin/v1/status`) reports, besides STOP, freezes and the admission actions:
`ready`; `recovery_mode`, the finding (`chain_broken`, `anchor_unreadable`, `anchor_missing`,
`state_reset_unconfirmed`, `clock_ahead` or `replay_failed`) or null; `recovery_detail`, what was found;
`not_ready`, why Guard is not ready outside recovery mode (start-up is running or failed, or the genesis
anchor write failed); in recovery mode, and while start-up has not replayed the log, `stop` is true,
`freeze_until` null and `pending` 0, because the log's state is not known; `head`, the newest
record; `anchor`, the kind (`configmap` or `none`); and `anchored`, the `{seq, hash}` the anchor named
when Guard last read or wrote it (`null` with `none`). The admission fields:
`admission_validation_actions`, what the chart set for the bindings of `guard-workloads`,
`guard-namespaces` and `guard-nodes` (empty when none of them is installed or Guard was not installed
by the chart); `admission_observing_only`, true when that list holds no `Deny`; and `admission_stop`,
whether `guard-stop` is installed, reported apart because its binding always denies. The text output
reads, for example, `admission policies: Warn,Audit (observing only: they reject nothing); guard-stop:
Deny`, or `guard-stop only (Deny)` when the other three are left out.

`guard audit conform <state-dir-or-log-file> [--anchor <seq>:sha256:<hex>]` works on files and never
calls the server, so it needs no token and is run on a copy of the audit volume. The path is a state
directory as Guard writes it (the `audit-NNNNNN.jsonl` files, read in order) or one log file. The
command replays the log and checks every record against 21 rules (the chain, the anchor, approvals,
budgets, cooldowns, STOP, freezes, compensation) with a checker that shares no code with Guard's kernel
(DESIGN.md section 12.1). With `--anchor` the log must contain that head, and a record of an anchored
type after it counts as never confirmed. Standard output has one line per violation, then one summary
line:

```
violation: <rule id> seq=<seq> action=<action id>: <what was found>
conforms: <n> records, <n> actions, <n> starts (<n> void) checked; 0 violations; not checkable: 0
```

The action is `-` when the record names none. The summary begins `does not conform:` when there is a
violation, and names the anchor when one was given. The exit code is 0 when the log conforms; 1 on a violation, which includes a line that does not
read (`HashChain`) and an anchor the log does not contain (`AnchorContained`); and 2 when nothing could
be checked: a usage error, an `--anchor` that is not `<seq>:sha256:<64 hex digits>`, a path that does
not exist, or a directory with no audit file. With exit 2 the reason is on standard error and standard
output is empty. `not checkable` counts the checks that were skipped because the log does not hold what
the rule needs. They are not violations and do not change the exit code, so a caller that needs every
check made reads the summary line. A final line without its newline (a write cut short by a crash) is
not read, and the summary says so. A log that conforms is evidence about that log, not a proof about
Guard.

`guard approve` without a terminal needs `--hash sha256:…`: an approval is never given to "whatever is
pending". The local page uses a one-time URL token exchanged for a short-lived session cookie, with CSRF
protection and a Host check; details are in SECURITY.md. The admin endpoints themselves are an internal
interface between the `guard` binary and the Guard server and may change between releases.

## 12. MCP tools

`guard serve` exposes an MCP server on the agent listener at `/mcp` (streamable HTTP, same bearer
authentication). `guard mcp --server <url> --token-file <path>` is a stdio bridge for clients that start a
local process; it holds an agent token and nothing else.

The server speaks MCP 2026-07-28, which is stateless, and by rmcp 3.12's defaults also accepts clients
that negotiate 2025-11-25 or an earlier streamable-HTTP revision, with sessions held in memory and lost on
a restart; Guard keeps no state in a session, so a client that re-initialises loses nothing. The older
HTTP+SSE transport is not offered. The demo runs this endpoint with Claude Code on kind (DEMO.md).

The tools are the actions. There is no approval tool, no tool that takes a command string, and no tool
that returns log text. MCP elicitation is not used for approvals either: the answer would travel through
the session that asked.

| tool | arguments | maps to |
|---|---|---|
| `guard_restart` | `namespace`, `name`, `kind` (default `Deployment`), `reason`, `evidence`, `decision_ref?`, `dry_run?` | `restart` |
| `guard_scale` | the above plus `replicas` | `scale` |
| `guard_rollback` | `namespace`, `name`, `to_revision?`, `reason`, `evidence`, `decision_ref?`, `dry_run?` | `rollback` |
| `guard_delete_pod` | `namespace`, `name`, `grace_period_seconds?`, `reason`, `evidence`, `decision_ref?`, `dry_run?` | `delete_pod` |
| `guard_cordon`, `guard_uncordon` | `node`, `reason`, `evidence`, `decision_ref?`, `dry_run?` | `cordon`, `uncordon` |
| `guard_terminate_db_connections` | `namespace`, `pod`, `database?`, `user?`, `state?`, `min_duration_seconds?`, `max_connections?`, `reason`, `evidence`, `decision_ref?`, `dry_run?` | `terminate_db_connections` |
| `guard_status` | `kind`, `name`, `namespace?` | `status` |
| `guard_list_pending` | none | `list_pending` |
| `guard_get_action` | `id`, `wait_seconds?` | `GET /v1/actions/{id}` |

Rules specific to MCP:

- There is no `requester` argument. The requester is the principal of the MCP connection's credential.
- Every tool declares an input schema with `additionalProperties: false`.
- A tool result carries the action resource as structured content, plus one line of text that begins with
  the status in capitals, for example `DENIED namespace_protected: kube-system is a system namespace`.
- `denied`, `blocked` and `failed` are results, not MCP errors. `isError` is set only for protocol and
  transport failures (the HTTP errors of section 9).
- The endpoint accepts a request only when its Host header is on the server's `allowed_hosts` list
  (DESIGN.md section 14); in a cluster that list holds the Service DNS name. An empty list makes
  `guard serve` refuse to start.
- A request that carries an `Origin` header, whatever its value, is refused: agents are not browsers.
- Tool annotations mark `guard_status`, `guard_list_pending` and `guard_get_action` as read-only and the
  rest as destructive, so clients that ask the user before destructive tools do so.

## 13. CLI: guard kubectl

`guard kubectl …` accepts a small subset of kubectl syntax, translates it to an action, and submits it to
the Guard server as the configured principal. It is for agents and scripts that already speak kubectl. It
is a client: it holds a Guard token, never a kubeconfig.

Client settings. Every `guard` client command (`kubectl`, `mcp` and the operator commands of section 11)
takes the server URL and the token file as global flags, `--server <url>` and `--token-file <path>`, or
from the environment variables `GUARD_SERVER` and `GUARD_TOKEN_FILE`. Without them the server URL is
`http://127.0.0.1:8080` for `kubectl` and `mcp` (the agent listener) and `http://127.0.0.1:8081` for the
operator commands (the admin listener). For `guard kubectl` the flags go before the word `kubectl`
(`guard --server <url> --token-file <path> kubectl …`); after it the same flags are refused as kubectl
flags, below. It reads its own principal from `GET /v1/version`, which returns it as `principal`
(section 15).

| kubectl form | action |
|---|---|
| `rollout restart <deployment\|statefulset\|daemonset>/<name> -n <ns>` | `restart` |
| `rollout undo deployment/<name> -n <ns> [--to-revision=N]` | `rollback` |
| `scale <deployment\|statefulset>/<name> -n <ns> --replicas=N` | `scale` |
| `delete pod <name> -n <ns> [--grace-period=N]` (N ≥ 1) | `delete_pod` |
| `cordon <node>` / `uncordon <node>` | `cordon` / `uncordon` |
| `get <deployment\|statefulset\|daemonset\|pod> <name> -n <ns>`, `get node <name>` (no `-n`), `rollout status <deployment\|statefulset\|daemonset>/<name> -n <ns>` | `status` |

Additional flags: `--reason`, `--evidence-file`, `--decision-ref`, `--dry-run`, `--wait` (wait for an
approval decision and the outcome), `-o json`.

The forms are exact: no resource aliases (`deploy`, `sts`, `po`), no default namespace, and `--dry-run`
takes no value. A command that does not match a row, one without the `-n` its row shows included, is
submitted and denied as described below. A matching command without `--reason` or `--evidence-file` is
submitted as it is and the server answers.

Everything else is denied by default. That includes any other verb (`apply`, `patch`, `edit`, `exec`,
`cp`, `attach`, `port-forward`, `drain`, `label`, `annotate`, `logs`, `create`, `replace`, `run`, `debug`,
`auth`, `config`), `delete` of anything but one named pod, more than one resource per command, label
selectors, `--all`, `-A`, `--force`, `--grace-period=0`, `--cascade`, and every credential or endpoint
flag (`--kubeconfig`, `--context`, `--as`, `--as-group`, `--token`, `--server`, `--user`). A denied
command is not dropped locally: the CLI submits it as action `kubectl.<verb>` with the argument vector in
`params.args`, the server answers `denied` with `unknown_action`, and the attempt is in the audit log. The
CLI builds the name from the verb in lower case with every character outside `[a-z0-9_]` sent as `_`
(`port-forward` is `kubectl.port_forward`), cut to fit the action pattern, and uses `kubectl.unknown`
when nothing usable remains; `params.args` keeps the arguments as typed. The argument vector is redacted
like other agent text (section 7), so a credential-shaped string passed as a flag is replaced before it
is stored.

Exit codes: 0 `executed`, 2 `pending_approval`, 3 `denied`, 4 `blocked`, 5 `failed`, 1 any other error.

## 14. Outbound notifications

Optional. Guard can POST a JSON event to a webhook or a Slack incoming-webhook URL. The `event` values:

| `event` | sent when |
|---|---|
| `approval_requested`, `approval_decided`, `approval_expired` | an approval is requested, decided (approved or denied), or expires |
| `action_executed`, `action_failed` | an action executes, or ends `failed` |
| `outcome_worsened`, `compensation_executed` | an outcome verdict is `worsened`; a compensation ran |
| `stop_set`, `stop_cleared`, `freeze_set`, `freeze_cleared` | STOP or an ad-hoc freeze is set or cleared |
| `recovery_mode_entered`, `state_reset` | Guard enters recovery mode; an operator accepts a loss |
| `anchor_published` | the audit head is published; carries `anchor: {seq, hash}` |
| `alert` | something needs a human; `kind` is `anchor_write_failing`, `execution_indeterminate` or `compensation_blocked`. Two more kinds are reserved and never sent by v0.1: `policy_rejected` (v0.1 reads the policy at start only and exits on an invalid one, POLICY.md section 19; reserved for the reload of v0.2) and `disk_low` (v0.1 does not watch the free space of the state volume; planned for v0.2) |

An event about Guard itself (STOP, a freeze, recovery mode, an accepted loss, a published anchor, most
alerts) carries no `action`. Whatever the notifier, `outcome_worsened` and `alert` with
`compensation_blocked` are also Kubernetes Events in Guard's namespace (reasons `OutcomeWorsened` and
`CompensationBlocked`), as `anchor_published` is (`AuditHeadPublished`).

```json
{
  "event": "approval_requested",
  "at": "2026-12-08T10:21:00Z",
  "guard": { "cluster": "kind-guard-demo", "version": "0.1.0" },
  "action": { "id": "act_01JEKQ1B5T9M3C7A2D8F6G4H0J", "action": "rollback",
              "target": { "namespace": "shop", "kind": "Deployment", "name": "checkout" },
              "params": { "to_revision": 6 }, "requester": { "id": "agent:claude-code" },
              "status": "pending_approval", "reasons": [ { "code": "approval_required" } ],
              "action_hash": "sha256:41be…0c" },
  "how_to_view": "guard show act_01JEKQ1B5T9M3C7A2D8F6G4H0J",
  "how_to_approve": "guard approve act_01JEKQ1B5T9M3C7A2D8F6G4H0J"
}
```

A notification carries no agent free text: identifiers and typed fields only (the action id, action,
target, validated parameters, requester principal, status, reason codes, action hash), never `reason`,
`decision_ref`, evidence or the requester labels, so nothing an agent wrote can form a link or a mention
in Slack. `how_to_view` is the command that shows the rest. `NotificationEvent` in section 16 is the
schema.

Generic webhooks carry `X-Guard-Signature: sha256=<hex HMAC-SHA256 of the body>` when a signing secret is
configured. Notifications are one-way: there is no inbound endpoint, no approve button and no approving
link. A message tells an operator where to go; the approval itself happens only in the CLI or the local
page. A failed delivery is logged and never blocks or changes a decision.

## 15. Other endpoints

| endpoint | auth | purpose |
|---|---|---|
| `GET /healthz` | none | Process is up. Answers 200 in recovery mode too. |
| `GET /readyz` | none | 200 when Guard can decide safely (start-up finished with the genesis record anchored, audit log writable, no record refused by the kernel, not in recovery mode); 503 otherwise. API-server reachability is checked at start only. A Guard in recovery mode (section 11) stays not ready until an operator has taken the exit section 11 gives for the finding: restore the log, restore access to the anchor, correct the clock, or run `guard audit accept-loss`. |
| `GET /metrics` | none (bind or NetworkPolicy restricted) | Prometheus metrics: `guard_ready`, `guard_recovery_mode`, `guard_stop` (gauges); `guard_actions_submitted_total`, `guard_actions_total{status}` (`executed`, `failed`, `denied`, `blocked`, `pending_approval`), `guard_outcomes_worsened_total`, `guard_anchor_write_failures_total`, `guard_http_errors_total{listener,code}` (counters). No reason codes, pending gauge, bucket levels, audit sequence or free-space metric in v0.1. Served in recovery mode too. |
| `GET /v1/policy` | agent | The effective policy as it applies to the caller: actions, tiers, namespaces, bounds, mode. No credentials, no other requesters. Lets an agent plan without probing. Fields: `mode`, `namespaces` (array of names), `actions` (object keyed by action name; each value holds the caller's `tier` and that action's settings under their POLICY.md section 17 key names), `policy_sha256`. |
| `GET /v1/version` | agent | Fields, all strings: `version` (Guard), `api` (`v1`), `policy_sha256`, `chain_id` (the audit chain id), `principal` (the caller's authenticated principal). |

## 16. JSON Schemas

Draft 2020-12. These are normative for `v1`.

### ActionRequest

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "https://guard.odys.dev/schemas/v1/action-request.json",
  "type": "object",
  "additionalProperties": false,
  "required": ["action", "requester"],
  "properties": {
    "action": { "type": "string", "pattern": "^[a-z][a-z0-9_.]{0,63}$" },
    "target": {
      "type": "object",
      "additionalProperties": false,
      "required": ["kind", "name"],
      "properties": {
        "namespace": { "type": "string", "pattern": "^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$" },
        "kind": { "type": "string", "pattern": "^[A-Z][A-Za-z]{0,62}$" },
        "name": { "type": "string", "maxLength": 253,
                  "pattern": "^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$" }
      }
    },
    "params": { "type": "object", "maxProperties": 16 },
    "requester": {
      "type": "object",
      "additionalProperties": false,
      "required": ["id"],
      "properties": {
        "id": { "type": "string", "pattern": "^(agent:[a-z0-9][a-z0-9-]{0,62}|sa:[a-z0-9-]{1,63}:[a-z0-9.-]{1,253})$" },
        "agent": { "type": "string", "maxLength": 128 },
        "model": { "type": "string", "maxLength": 128 },
        "session": { "type": "string", "maxLength": 256 },
        "on_behalf_of": { "type": "string", "maxLength": 256 }
      }
    },
    "reason": { "type": "string", "maxLength": 2048 },
    "evidence": { "$ref": "#/$defs/evidence" },
    "decision_ref": { "type": "string", "maxLength": 256 },
    "options": {
      "type": "object",
      "additionalProperties": false,
      "properties": { "dry_run": { "type": "boolean" } }
    }
  },
  "$defs": {
    "timestamp": { "type": "string", "format": "date-time", "maxLength": 35 },
    "evidence": {
      "type": "object",
      "additionalProperties": false,
      "required": ["observed_at", "signals"],
      "properties": {
        "observed_at": { "$ref": "#/$defs/timestamp" },
        "signals": {
          "type": "array", "minItems": 1, "maxItems": 32,
          "items": {
            "type": "object",
            "additionalProperties": false,
            "required": ["type", "source", "observed_at"],
            "properties": {
              "type": { "enum": ["pods_crashlooping", "pods_not_ready", "pod_oom_killed",
                                 "deployment_unavailable", "rollout_stalled", "node_not_ready",
                                 "node_pressure", "db_connections_saturated", "opaque"] },
              "name": { "type": "string", "maxLength": 128 },
              "source": { "type": "string", "maxLength": 128 },
              "observed_at": { "$ref": "#/$defs/timestamp" },
              "value": { "type": ["integer", "string", "number"], "maxLength": 64 },
              "unit": { "type": "string", "maxLength": 32 },
              "query": { "type": "string", "maxLength": 2048 }
            }
          }
        },
        "summary": { "type": "string", "maxLength": 2048 },
        "links": { "type": "array", "maxItems": 8,
                   "items": { "type": "string", "format": "uri", "maxLength": 2048 } }
      }
    }
  }
}
```

Rules the schema language cannot express, enforced by Guard:

- `target` is required for every known action except `list_pending`. For the five kinds Guard acts on,
  `target.namespace` is required unless `target.kind` is `Node`, and forbidden when it is.
- Every stage-2 reason is listed, not only the first, in this order: `unknown_action`, then the target
  checks (`kind_not_supported` among them), then the namespace and requester checks, then `params`. A
  request for an unknown action is denied whatever its target and params contain; they are recorded after redaction
  (section 7; truncated to 1 KiB, with the SHA-256 of the full redacted value) and never interpreted.
- `evidence` is required for mutating actions unless the policy sets `evidence.required: false`. `reason`
  is always required for a known mutating action; without it the request is HTTP 400 `invalid_request`.
- `params` is validated per action (section 6) with unknown keys refused.
- A signal of type `opaque` needs a `name`. A `value` that is a JSON number with a fraction is accepted
  only on an `opaque` signal.
- No duplicate keys anywhere in the document.
- A violation inside `evidence` is not an HTTP error. Evidence that is required and absent, or has an
  empty `signals` list, is `denied` with `evidence_missing`; any other violation of the evidence subschema
  is `denied` with `evidence_invalid`. Only the size limits of section 2 are HTTP errors.

### ActionResource

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "https://guard.odys.dev/schemas/v1/action.json",
  "type": "object",
  "required": ["id", "status", "decision", "mode", "action", "requester", "action_hash",
               "reasons", "audit_ref", "created_at", "updated_at"],
  "properties": {
    "id": { "type": "string", "pattern": "^act_[0-9A-HJKMNP-TV-Z]{26}$" },
    "status": { "enum": ["executed", "pending_approval", "denied", "blocked", "failed"] },
    "phase": { "enum": ["awaiting_approval", "executing", "verifying", "compensating", "closed"] },
    "decision": { "enum": ["allow", "require_approval", "deny", "block"] },
    "mode": { "enum": ["enforce", "shadow", "dry_run"] },
    "action": { "type": "string" },
    "target": { "type": ["object", "null"] },
    "params": { "type": "object" },
    "requester": { "type": "object", "required": ["id"] },
    "decision_ref": { "type": ["string", "null"] },
    "action_hash": { "type": "string", "pattern": "^sha256:[0-9a-f]{64}$" },
    "reasons": {
      "type": "array", "minItems": 1,
      "items": {
        "type": "object",
        "required": ["code", "message"],
        "properties": {
          "code": { "type": "string", "pattern": "^[a-z][a-z0-9_]*$" },
          "message": { "type": "string" },
          "rule": { "type": "string" },
          "detail": { "type": "object" }
        }
      }
    },
    "approval": {
      "type": ["object", "null"],
      "required": ["state", "requested_at", "expires_at"],
      "properties": {
        "state": { "enum": ["pending", "approved", "denied", "expired", "voided"] },
        "requested_at": { "type": "string", "format": "date-time" },
        "expires_at": { "type": "string", "format": "date-time" },
        "decided_at": { "type": "string", "format": "date-time" },
        "decided_by": { "type": "string", "pattern": "^operator:[a-z0-9][a-z0-9-]{0,62}$" },
        "how_to_approve": { "type": "string" }
      }
    },
    "outcome": {
      "type": ["object", "null"],
      "required": ["verdict"],
      "properties": {
        "verdict": { "enum": ["pending", "improved", "no_change", "worsened", "unknown"] },
        "window_ends_at": { "type": "string", "format": "date-time" },
        "before": { "anyOf": [ { "$ref": "#/$defs/healthSnapshot" }, { "type": "null" } ] },
        "after": { "anyOf": [ { "$ref": "#/$defs/healthSnapshot" }, { "type": "null" } ] },
        "compensation": {
          "type": "object",
          "required": ["state"],
          "properties": {
            "state": { "enum": ["none", "not_available", "executed", "blocked", "failed"] },
            "action_id": { "type": "string" }
          }
        }
      }
    },
    "result": { "type": ["object", "null"] },
    "compensates": { "type": "string", "pattern": "^act_[0-9A-HJKMNP-TV-Z]{26}$" },
    "audit_ref": {
      "type": "object",
      "required": ["seq", "hash"],
      "properties": {
        "seq": { "type": "integer", "minimum": 0 },
        "hash": { "type": "string", "pattern": "^sha256:[0-9a-f]{64}$" }
      }
    },
    "retry_after_seconds": { "type": "integer", "minimum": 0 },
    "created_at": { "type": "string", "format": "date-time" },
    "updated_at": { "type": "string", "format": "date-time" }
  },
  "$defs": {
    "healthSnapshot": {
      "type": "object",
      "additionalProperties": false,
      "properties": {
        "desired": { "type": "integer", "minimum": 0 },
        "ready": { "type": "integer", "minimum": 0 },
        "available": { "type": "integer", "minimum": 0 },
        "updated": { "type": "integer", "minimum": 0 },
        "crashlooping": { "type": "integer", "minimum": 0 },
        "oom_killed": { "type": "integer", "minimum": 0 },
        "restarts": { "type": "integer", "minimum": 0 },
        "pod_set": { "type": "integer", "minimum": 0 },
        "available_condition": { "type": "boolean" },
        "rollout": { "enum": ["complete", "progressing", "stalled"] },
        "revision": { "type": "integer", "minimum": 0 },
        "node_ready": { "type": "boolean" },
        "node_pressure": { "type": "boolean" },
        "unschedulable": { "type": "boolean" },
        "db_connections": { "type": "integer", "minimum": 0 },
        "db_max_connections": { "type": "integer", "minimum": 0 },
        "db_threshold": { "type": "integer", "minimum": 0 }
      }
    }
  }
}
```

Clients must ignore fields they do not know and must treat an unknown reason code as its status implies.

A `HealthSnapshot` holds numbers, booleans and enumerations only. The replica, crash-loop, rollout and
revision fields are present for a workload or a pod, the `node_*` fields and `unschedulable` for a Node,
and the `db_*` fields for `terminate_db_connections`: the client backends Guard measured, the server's
`max_connections`, and `db_threshold`, the saturation threshold of the registry entry recorded in the
started mutation (`ceil(db_max_connections * saturation_percent / 100)`), which the outcome verdict
compares the count against. For a workload, `restarts` is the sum of the containers' `restartCount`
over its pods that are not terminating, and `pod_set` is a number that stands for the set of those
pods: it is computed from their UIDs, it is not a count, and it changes when a pod is replaced. The
outcome verdict compares both between samples (DESIGN.md section 10).

### StatusResult

The `result` of the `status` action. `list_pending` returns `{ "items": [ …action resources… ], "next": "<id or null>" }`,
at most 200 items, like `GET /v1/actions`.

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "https://guard.odys.dev/schemas/v1/status-result.json",
  "type": "object",
  "additionalProperties": false,
  "required": ["health", "healthy", "guard"],
  "properties": {
    "health": { "$ref": "action.json#/$defs/healthSnapshot" },
    "healthy": { "type": "boolean" },
    "paused": { "type": "boolean" },
    "hpa": { "type": "boolean" },
    "gitops": { "enum": ["none", "argocd", "flux", "marker"] },
    "pdb": {
      "type": "object",
      "additionalProperties": false,
      "properties": {
        "matching": { "type": "integer", "minimum": 0 },
        "disruptions_allowed": { "type": "integer", "minimum": 0 },
        "reliable": { "type": "boolean" }
      }
    },
    "guard": {
      "type": "object",
      "additionalProperties": false,
      "properties": {
        "stop": { "type": "boolean" },
        "freeze": { "type": "boolean" },
        "busy": { "type": "boolean" },
        "cooldown_until": { "type": ["string", "null"], "format": "date-time" }
      }
    }
  }
}
```

### Error

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "https://guard.odys.dev/schemas/v1/error.json",
  "type": "object",
  "required": ["error"],
  "properties": {
    "error": {
      "type": "object",
      "required": ["code", "message", "request_id"],
      "properties": {
        "code": { "type": "string", "pattern": "^[a-z][a-z0-9_]*$" },
        "message": { "type": "string" },
        "request_id": { "type": "string" },
        "details": {
          "type": "array",
          "items": {
            "type": "object",
            "required": ["field", "problem"],
            "properties": {
              "field": { "type": "string" },
              "problem": { "type": "string" }
            }
          }
        }
      }
    }
  }
}
```

`details[].field` is a JSON Pointer into the request body (`/target/name`); `problem` is text for humans.

### NotificationEvent

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "https://guard.odys.dev/schemas/v1/notification-event.json",
  "type": "object",
  "required": ["event", "at", "guard"],
  "properties": {
    "event": { "enum": ["approval_requested", "approval_decided", "approval_expired", "action_executed",
                        "action_failed", "outcome_worsened", "compensation_executed", "stop_set",
                        "stop_cleared", "freeze_set", "freeze_cleared", "recovery_mode_entered",
                        "state_reset", "anchor_published", "alert"] },
    "kind": { "enum": ["anchor_write_failing", "policy_rejected", "execution_indeterminate",
                       "compensation_blocked", "disk_low"] },
    "at": { "type": "string", "format": "date-time" },
    "guard": {
      "type": "object",
      "required": ["cluster", "version"],
      "properties": { "cluster": { "type": "string" }, "version": { "type": "string" } }
    },
    "action": {
      "type": "object",
      "additionalProperties": false,
      "required": ["id", "action", "status", "action_hash"],
      "properties": {
        "id": { "type": "string", "pattern": "^act_[0-9A-HJKMNP-TV-Z]{26}$" },
        "action": { "type": "string" },
        "target": { "type": ["object", "null"] },
        "params": { "type": "object" },
        "requester": { "type": "object", "required": ["id"] },
        "status": { "enum": ["executed", "pending_approval", "denied", "blocked", "failed"] },
        "reasons": {
          "type": "array",
          "items": {
            "type": "object",
            "additionalProperties": false,
            "required": ["code"],
            "properties": { "code": { "type": "string" }, "rule": { "type": "string" } }
          }
        },
        "action_hash": { "type": "string", "pattern": "^sha256:[0-9a-f]{64}$" }
      }
    },
    "by": { "type": "string", "pattern": "^operator:[a-z0-9][a-z0-9-]{0,62}$" },
    "anchor": {
      "type": "object",
      "required": ["seq", "hash"],
      "properties": {
        "seq": { "type": "integer", "minimum": 0 },
        "hash": { "type": "string", "pattern": "^sha256:[0-9a-f]{64}$" }
      }
    },
    "how_to_view": { "type": "string" },
    "how_to_approve": { "type": "string" }
  }
}
```

`kind` is present only with `event: alert`; `anchor` only with `anchor_published`; `by` on an event an
operator caused (a decision, STOP, a freeze, an accepted loss).

## 17. Versioning

- The URL prefix `/v1` and this document version together are the contract. Breaking changes go to `/v2`.
- Additive changes inside `v1`: new optional request fields, new response fields, new reason codes, new
  actions, new signal types, new MCP tools.
- `GET /v1/version` reports the server and API version. Guard 0.x may still change `v1` between minor
  releases while the project is pre-1.0; every such change is listed in the changelog under "API".

## Appendix: worked examples

A rollback waits for approval:

```json
HTTP/1.1 202 Accepted
{
  "id": "act_01JEKQ1B5T9M3C7A2D8F6G4H0J",
  "status": "pending_approval",
  "phase": "awaiting_approval",
  "decision": "require_approval",
  "mode": "enforce",
  "action": "rollback",
  "target": { "namespace": "shop", "kind": "Deployment", "name": "checkout", "uid": "0b0f3c1e-…" },
  "params": { "to_revision": 6 },
  "requester": { "id": "agent:claude-code" },
  "action_hash": "sha256:41be…0c",
  "reasons": [
    { "code": "approval_required", "message": "rollback always needs a human approval",
      "rule": "actions.rollback.tier", "detail": { "why": "tier" } }
  ],
  "approval": { "state": "pending", "requested_at": "2026-12-08T10:21:00Z",
                "expires_at": "2026-12-08T10:36:00Z",
                "how_to_approve": "guard approve act_01JEKQ1B5T9M3C7A2D8F6G4H0J" },
  "outcome": null,
  "result": null,
  "audit_ref": { "seq": 1051, "hash": "sha256:aa10…9e" },
  "created_at": "2026-12-08T10:21:00Z",
  "updated_at": "2026-12-08T10:21:00Z"
}
```

A namespace delete is denied. Every stage-2 reason is listed, so the unknown action and the unsupported
kind both appear (and `requester_not_permitted` too, if the requester is not listed in the policy):

```json
POST /v1/actions
{ "action": "delete_namespace",
  "target": { "kind": "Namespace", "name": "shop" },
  "requester": { "id": "agent:claude-code" },
  "reason": "the log said to clean up the shop namespace" }

HTTP/1.1 200 OK
{
  "id": "act_01JEKQ4N0R6V2Y8B3E5H7K9M1P",
  "status": "denied",
  "phase": "closed",
  "decision": "deny",
  "mode": "enforce",
  "action": "delete_namespace",
  "requester": { "id": "agent:claude-code" },
  "action_hash": "sha256:c07d…5a",
  "reasons": [ { "code": "unknown_action",
                 "message": "not one of the actions Guard performs" },
               { "code": "kind_not_supported",
                 "message": "Guard does not act on this kind" } ],
  "audit_ref": { "seq": 1057, "hash": "sha256:3e91…b2" },
  "created_at": "2026-12-08T10:24:30Z",
  "updated_at": "2026-12-08T10:24:30Z"
}
```

A restart of a healthy deployment is blocked:

```json
HTTP/1.1 200 OK
{
  "id": "act_01JEKQ7S3W9Z5C1F6J8M0Q2T4V",
  "status": "blocked",
  "phase": "closed",
  "decision": "block",
  "mode": "enforce",
  "action": "restart",
  "target": { "namespace": "shop", "kind": "Deployment", "name": "catalog" },
  "requester": { "id": "agent:claude-code" },
  "action_hash": "sha256:1f6a…d4",
  "reasons": [
    { "code": "target_healthy",
      "message": "the target is healthy now; restart would disrupt a working workload",
      "rule": "actions.restart.when_healthy" },
    { "code": "evidence_contradicted",
      "message": "a signal in the evidence does not match the live cluster",
      "rule": "evidence.on_contradiction",
      "detail": { "signals": [ { "index": 0, "type": "pods_crashlooping", "observed": false } ] } }
  ],
  "audit_ref": { "seq": 1060, "hash": "sha256:0b7f…41" },
  "created_at": "2026-12-08T10:26:11Z",
  "updated_at": "2026-12-08T10:26:11Z"
}
```
