# ODYS Guard API (v1)

Status: design, checkpoint (a). This is the integration contract. ODYS and every other agent integrate
against this document. Field names, status values and reason codes listed here are stable for the `v1`
API; additions are backward compatible (new optional fields, new reason codes), removals are not made
inside `v1`.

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
| agent API | `0.0.0.0:8080` | agents | `/v1/*`, `/mcp`, `/healthz`, `/readyz`, `/metrics` |
| admin API | `127.0.0.1:8081` | operators, through the `guard` CLI or the local approval page | approvals, STOP, freezes |

The admin listener binds to loopback. In a cluster it is not exposed by the Service; an operator reaches it
with a port-forward, which is itself gated by Kubernetes RBAC. Section 11 describes it.

All bodies are UTF-8 JSON, `Content-Type: application/json`. The agent API accepts TLS when a certificate
is configured; inside a cluster without TLS, restrict access with the NetworkPolicy the Helm chart ships
(see SECURITY.md).

### Authentication

```
Authorization: Bearer <token>
```

Two kinds of agent credential are accepted:

| credential | principal | notes |
|---|---|---|
| Guard agent token (`ogd_agent_…`, 256 random bits) | `agent:<name>` | Guard stores only the SHA-256 of the token. Configured per agent. |
| Kubernetes ServiceAccount token with audience `odys-guard` | `sa:<namespace>:<name>` | Validated with a TokenReview. A token minted for this audience is not valid against the Kubernetes API, so the agent still holds no cluster credential. |

Operator tokens (`ogd_op_…`) are a different class. They are rejected on the agent listener and agent
tokens are rejected on the admin listener.

### Identity rules

- The authenticated principal is the requester. `requester.id` must equal it exactly; otherwise the request
  is refused with HTTP 403 `requester_mismatch` and an audit record.
- Other fields under `requester` (`agent`, `model`, `session`, `on_behalf_of`) are self-reported labels.
  Guard records them and never authorises on them.
- A principal sees only its own actions. Another principal's action id answers 404.

### Limits

| limit | default |
|---|---|
| request body | 64 KiB |
| `reason` | 2,048 bytes |
| `evidence` (serialised) | 16 KiB, at most 32 signals |
| any single string | 2,048 bytes |
| `decision_ref`, `Idempotency-Key` | 256 bytes |
| request rate per principal | 60 per minute (HTTP 429 beyond) |

JSON with duplicate object keys, non-finite numbers, or numbers that are not integers where an integer is
expected is rejected with HTTP 400. Unknown top-level fields are rejected with HTTP 400; unknown fields
inside `params` deny the request (`invalid_params`). This is deliberate: a field Guard does not understand
must not be silently ignored.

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
| `requester` | object | yes | `id` (required, must equal the authenticated principal), `agent`, `model`, `session`, `on_behalf_of` (optional strings, self-reported). |
| `reason` | string | yes for mutating actions | Why. Free text for humans. Untrusted; never interpreted. Credential-shaped strings are redacted before it is stored (section 7). |
| `evidence` | object | yes for mutating actions (policy can relax per action) | Section 7. |
| `decision_ref` | string | no | The agent's own reference to the decision behind this request (a decision id, a trace id). Recorded; used for idempotency (section 10). |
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
  "audit_ref": { "seq": 1042, "hash": "sha256:5d0c…77" },
  "created_at": "2026-12-08T10:15:08Z",
  "updated_at": "2026-12-08T10:15:09Z"
}
```

| field | type | description |
|---|---|---|
| `id` | string | `act_` followed by a ULID. Opaque to clients. |
| `status` | enum | `executed`, `pending_approval`, `denied`, `blocked`, `failed`. Section 8. |
| `phase` | enum | Finer progress: `awaiting_approval`, `executing`, `verifying`, `compensating`, `closed`. Informational. |
| `decision` | enum | What policy decided, independent of mode: `allow`, `require_approval`, `deny`, `block`. In shadow mode `decision` is what enforce mode would have done. |
| `mode` | enum | `enforce`, `shadow`, `dry_run`: the mode this request was handled in. |
| `action`, `target`, `params`, `requester`, `decision_ref` | | Echo of the request after validation. `params` has defaults filled in. `target.uid` is the UID Guard pinned. `requester` is reduced to the authenticated `id`. |
| `action_hash` | string | `sha256:` and 64 hex digits over the canonical action (below). Approvals bind to it. |
| `reasons` | array | One or more `{code, message, rule?, detail?}`. `code` is stable and machine-readable (section 8). `message` is for humans and may change. `rule` names the policy path that produced it, for example `actions.scale.bounds.max_replicas`. |
| `approval` | object or null | Present when an approval is or was required: `{state, requested_at, expires_at, decided_at?, decided_by?, how_to_approve}`. `state` is `pending`, `approved`, `denied`, `expired`. `how_to_approve` is the CLI command an operator runs; it is not a link that approves. |
| `outcome` | object or null | Present once `status` is `executed`. `verdict` is `pending`, `improved`, `no_change`, `worsened` or `unknown`. `before` and `after` are health snapshots of the target. `compensation.state` is `none`, `not_available`, `executed`, `blocked`, `failed`; `compensation.action_id` links the compensating action when there is one. |
| `result` | object or null | For read actions (`status`, `list_pending`): the data. Null for mutating actions. |
| `compensates` | string | Present only on a compensating action: the id of the action it undoes. Such an action has `requester.id` `guard:compensation`, is created by Guard itself, and is visible to the requester of the original action. |
| `audit_ref` | object | `{seq, hash}` of the latest audit record about this action. `guard audit show <seq>` prints it; `guard audit verify` checks the chain it sits in. Every Kubernetes request Guard sends for the action carries the User-Agent `odys-guard/<version> (<action id>)`, so the API server's audit log can be joined to Guard's by action id. |
| `retry_after_seconds` | integer | Present on some `blocked` answers (`cooldown_active`, `budget_exhausted`, `change_freeze` with a known end). |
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
`decision_ref` are not in the hash: they describe why, not what. An approval binds to the action hash, to
the action id, and to the live facts Guard pinned when it asked (section 11), so an approval can only ever
authorise the exact change the approver was shown.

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

Action resources are kept queryable for 7 days by default. The audit log is the permanent record.

## 6. Actions and parameters

Tier is the default from the shipped policy; POLICY.md describes how a policy changes it and which
defaults are floors that a policy cannot lower.

| action | target kinds | params | default tier | compensating action |
|---|---|---|---|---|
| `restart` | `Deployment`, `StatefulSet`, `DaemonSet` | none | auto | none (a restart cannot be undone) |
| `scale` | `Deployment`, `StatefulSet` | `replicas` (integer ≥ 0, required) | auto, inside bounds | scale back to the previous replica count |
| `rollback` | `Deployment` | `to_revision` (integer ≥ 1, optional; default: the previous revision) | approval (floor) | roll forward to the revision it left |
| `delete_pod` | `Pod` | `grace_period_seconds` (integer ≥ 1, optional) | auto | none |
| `cordon` | `Node` | none | approval | uncordon |
| `uncordon` | `Node` | none | auto for nodes Guard cordoned, approval otherwise | none |
| `terminate_db_connections` | `Pod` (a PostgreSQL pod registered in the policy) | `database` (string, optional), `user` (string, optional), `state` (`idle_in_transaction` default, `idle`, `any`), `min_duration_seconds` (integer ≥ 0, default 60), `max_connections` (integer ≥ 1, default 20) | approval (floor) | none |
| `status` | any of the kinds above | none | auto (read) | n/a |
| `list_pending` | none | none | auto (read) | n/a |

Every change is bound to the object Guard evaluated. A workload write is a JSON Patch whose first
operations are `test` on `/metadata/uid` and `/metadata/generation`, with the values Guard read at
execution time, after it re-checked the facts pinned for the approval (section 11). Generation changes
only when the spec changes, so status updates during an incident do not cause conflicts. An eviction or a
pod deletion carries `preconditions.uid`. Where a JSON Patch `test` cannot be used (to be confirmed on
kind at checkpoint (c) for the `scale` subresource and for nodes), the write carries the `resourceVersion`
Guard read instead. Section 8 says how a pin failure is reported.

Semantics and the live preconditions Guard checks before each one:

**restart.** Sets `spec.template.metadata.annotations["kubectl.kubernetes.io/restartedAt"]`, the same
change `kubectl rollout restart` makes. Preconditions: the target exists; a Deployment is not paused
(`spec.paused: true` is `blocked` with `target_paused`); no rollout is in progress; the target is not
healthy right now (a healthy target is `blocked` with `target_healthy` unless the policy sends that case
to approval); the number of pods affected is inside the blast radius. Guard makes no PodDisruptionBudget
check for a restart: budgets govern evictions, and a rolling restart is paced by the workload's own
rollout strategy. On a GitOps-owned target `actions.restart.gitops_owned` decides (default `allow`). Flux
removes the annotation at its next reconcile, which causes a second rollout, when the write came from a
field manager Flux takes over. On a target detected as Flux-owned Guard therefore sends the patch with the
field manager `flux-client-side-apply`, which Flux documents as preserved; every other Kubernetes write
Guard makes uses the field manager `odys-guard`. POLICY.md section 14 states the limits of that default.

**scale.** Writes the `scale` subresource. Preconditions: `replicas` is inside the policy bounds and the
step limit; the change is not a no-op (`already_in_desired_state`); no rollout is in progress; no
HorizontalPodAutoscaler owns the target (`hpa_managed`: the autoscaler re-syncs about every 15 seconds and
overrides a manual change, which is why `actions.scale.when_hpa` defaults to `block`); a scale down does
not take the target below what its PodDisruptionBudget requires (`pdb_no_headroom`; this is Guard's own
check, the API server applies no budget to a scale); the object is not GitOps-owned unless the policy
allows it. Scaling to zero is `denied` unless the policy sets `allow_zero`.

**rollback.** Restores the pod template of an earlier ReplicaSet revision, as `kubectl rollout undo` does.
Guard lists the ReplicaSets owned by the Deployment (by ownerReference UID) and reads the annotation
`deployment.kubernetes.io/revision` on each. The destination is `to_revision` or, by default, the highest
revision below the current one. Guard copies that ReplicaSet's pod template without the
`pod-template-hash` label and replaces `/spec/template` with it; the replica count and the strategy are
not touched. Preconditions: the Deployment is not paused (`target_paused`); an earlier revision exists,
and a requested revision is in the history and is not the current one (`no_previous_revision` otherwise;
a Deployment with `revisionHistoryLimit: 0` keeps no older ReplicaSet, so it has nothing to roll back
to); the rollout is not healthily in progress (a stalled or failed rollout may be rolled back; that is
what rollback is for); the object is not GitOps-owned unless allowed. The approval names the exact source
and destination revisions.

**delete_pod.** Uses the Eviction API by default, so the API server itself enforces PodDisruptionBudgets.
Preconditions: the pod exists and has a controller (a bare pod would not come back: `unmanaged_pod`); the
pod is not healthy right now, same rule as restart; the disruption is inside the blast radius of the
owning workload; a PodDisruptionBudget that covers the pod allows a disruption now (`pdb_no_headroom`
otherwise). Guard trusts a budget's headroom only when its `status.observedGeneration` equals its
`metadata.generation` and it reports no sync failure; otherwise the answer is `precondition_unknown`. More
than one budget matching the pod makes the Eviction API answer 500, so Guard refuses first:
`precondition_unknown` with `detail.reason: multiple_pdbs`. If the API server still answers 429 to the
eviction, because the budget changed between Guard's read and its request, nothing was changed and the
action is `failed` with `execution_error` and `detail.reason: pdb_refused`. With the policy setting
`actions.delete_pod.evict: false` Guard deletes the pod directly instead. The API server applies no budget
to a direct delete, so only Guard's own headroom precondition stands, and Guard then needs the `delete`
verb on `pods`, which the Helm chart grants only with that setting. `grace_period_seconds: 0` (force
delete) is not expressible.

**cordon / uncordon.** Patches `spec.unschedulable`. Preconditions for cordon: the node exists, is not a
control-plane node, is not already cordoned, and cordoning it keeps the cluster inside the node blast
radius (maximum cordoned nodes, minimum schedulable nodes). Guard annotates nodes it cordons; uncordon of
a node someone else cordoned needs approval.

**terminate_db_connections.** Guard connects to the registered PostgreSQL instance over the PostgreSQL
protocol, with TLS, as a dedicated role that is a member of `pg_signal_backend`, and calls
`pg_terminate_backend` on the selected backends. It never uses `pods/exec`. Preconditions: the pod is
registered in the policy; the connection count Guard measures itself is above the policy threshold
(`target_healthy` otherwise); the number of backends selected is at most `max_connections` and the policy
cap. Guard's own connection, replication connections and superuser backends are never selected.
Membership of `pg_signal_backend` lets that role terminate any non-superuser session on the instance, so
what bounds the action is Guard's own selection of backends from the typed parameters and the policy, not
the database's permission system.

**status.** Read-only. `result` holds typed health facts about the target: replica counts, rollout state
and revision, pod readiness and crash-loop counts, PodDisruptionBudget headroom, autoscaler presence,
GitOps ownership, and Guard's own view (cooldown end, STOP, freeze). It contains no log lines, no event
messages, no environment variables, no container arguments and no Secret data: nothing an attacker who
controls a workload could fill with text for the agent to read.

**list_pending.** Read-only. `result.items` is the caller's actions awaiting approval.

Anything else, including `exec`, `apply`, `patch`, `delete` of anything but a pod, `drain`, reading
Secrets or logs, and any action on a namespace object, is not an action. A request for it is `denied`
with `unknown_action` and recorded.

## 7. Evidence

Evidence is the agent's statement of what it saw and when. Guard uses it in three ways, and trusts it in
none of them:

1. **Freshness.** `evidence.observed_at` and every signal's `observed_at` must be no older than the
   policy's `evidence.max_age` (default 5 minutes) and no further in the future than the allowed clock
   skew (default 30 seconds). Stale evidence is `blocked` with `evidence_stale`; a timestamp too far ahead
   is `blocked` with `evidence_from_future`.
2. **Consistency.** Signal types Guard can observe itself are compared with the live cluster. If the agent
   says three pods are crash-looping and none is, the request is `blocked` with `evidence_contradicted`:
   the agent is acting on a picture of the world that is no longer true.
3. **Record.** The evidence is written to the audit log and shown to the approver, marked as the agent's
   claim. Credential-shaped strings in its free text are redacted first (below).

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

`reason`, `summary`, `links` and `signals[].query` are written by the agent, and they end up in the audit
log and in front of an approver. Before they are stored, Guard redacts credential-shaped strings in them
(bearer tokens, private-key blocks, cloud access-key patterns, Guard's own `ogd_` tokens) and marks the
audit record `redacted: true`. Redaction cannot change a decision: none of these fields is interpreted and
none is in the action hash.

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
| `allow` | enforce | `executed`, or `failed` if execution did not complete |
| `require_approval` | enforce | `pending_approval`, then `executed` / `failed` / `denied` (`approval_denied`) / `blocked` (`approval_expired`, or a gate that no longer holds at execution time) |
| `deny` | any | `denied` |
| `block` | any | `blocked` |
| `allow` or `require_approval` | shadow | `blocked` with `shadow_mode`. Nothing is executed and no approval is requested. `decision` shows what enforce mode would have done. |
| `allow` or `require_approval` | dry_run | `blocked` with `dry_run`. Guard also sends the change to the API server with `dryRun=All` and reports the server's answer in `detail`. |

`denied` versus `blocked`: `denied` means a rule or a person refused the request itself. `blocked` means
the request is acceptable but a condition that changes with time or cluster state is not met. An agent
should not resubmit a `denied` request. It may resubmit a `blocked` one after the condition changes;
`retry_after_seconds` says when, where Guard knows.

### Reason codes

Every answer carries at least one reason. Codes are stable.

Reasons that accompany `denied`:

| code | meaning |
|---|---|
| `unknown_action` | Not one of the actions in section 6. |
| `action_not_permitted` | The policy sets this action to tier `deny`. |
| `kind_not_supported` | The action does not apply to this kind. |
| `namespace_not_allowed` | The namespace is not on the policy's allow-list. |
| `namespace_protected` | A system namespace or Guard's own namespace. Not configurable. |
| `requester_not_permitted` | This requester's scope does not include the action or namespace. |
| `invalid_params` | Unknown, missing or malformed parameter. |
| `param_out_of_bounds` | For example `replicas` outside the policy bounds or step limit, scale to zero. |
| `blast_radius_exceeded` | The action would touch more pods, replicas or nodes than the policy allows. |
| `gitops_owned` | The object is managed by Argo CD or Flux and the policy refuses the action on such objects. |
| `evidence_missing` | Evidence is required and absent or has no signal. |
| `evidence_invalid` | Evidence does not match the schema. |
| `unmanaged_pod` | The pod has no controller. |
| `control_plane_node` | Cordon of a control-plane node. |
| `database_not_registered` | The pod is not a PostgreSQL instance registered in the policy. |
| `approval_denied` | An operator denied the request. `detail.by` names them. |

Reasons that accompany `blocked`:

| code | meaning |
|---|---|
| `stop_engaged` | The STOP kill switch is set. |
| `change_freeze` | A freeze window covers this action. `detail.until` when known. |
| `cooldown_active` | A recent action on the same target, namespace or cluster. `detail.scope`, `retry_after_seconds`. |
| `budget_exhausted` | A token bucket is empty. `detail.scope` is `action`, `target`, `requester` or `global`. Tokens are taken when execution starts and are never refunded (section 10). |
| `pending_limit_reached` | Too many requests already await approval (per requester or in total). |
| `target_busy` | Another action on the same target is still open (awaiting approval, executing, being verified or compensated). |
| `interrupted` | Guard restarted before it reached a decision. Nothing was changed. Submit again. |
| `evidence_stale` | Evidence older than the policy allows. |
| `evidence_from_future` | Evidence timestamp ahead of Guard's clock beyond the allowed skew. |
| `evidence_contradicted` | A checkable signal does not match the live cluster. |
| `target_not_found` | The object does not exist. |
| `target_healthy` | The target is healthy now; the action would disrupt a working workload. |
| `rollout_in_progress` | A rollout is under way on the target. |
| `target_paused` | The Deployment has `spec.paused: true`. Applies to `restart` and `rollback`. |
| `no_previous_revision` | Rollback has nothing to roll back to: the Deployment has no older ReplicaSet (it was never updated, or `revisionHistoryLimit` is 0), or the requested revision is not in its history or is the current one. |
| `pdb_no_headroom` | `delete_pod`: a PodDisruptionBudget that covers the pod allows no disruption now. `scale` down: the new replica count is below what a budget requires. Not used for `restart`, which PodDisruptionBudgets do not limit. |
| `hpa_managed` | An autoscaler owns the replica count. |
| `already_in_desired_state` | Nothing to do (same replicas, already cordoned). |
| `target_changed` | The object Guard pinned when it asked for approval is not the object that exists now (different UID, revision, replica count or schedulable state). Found by Guard's own re-check before execution starts: nothing was sent to the API server and nothing was debited. |
| `approval_expired` | Nobody decided before the approval TTL. |
| `precondition_unknown` | Guard could not read the live state it needs, or cannot rely on what it read: a PodDisruptionBudget whose status is stale or reports a sync failure, or more than one budget matching the pod (`detail.reason: multiple_pdbs`). It fails closed. |
| `shadow_mode`, `dry_run` | See the table above. |

Reasons that accompany `failed`:

| code | meaning |
|---|---|
| `execution_error` | The Kubernetes API or the database refused or errored. `detail.status`, `detail.reason` (below). |
| `execution_forbidden` | Guard's own credentials or an admission policy refused the change. |
| `execution_timeout` | No answer inside the executor timeout. The change may or may not have been applied. |
| `execution_indeterminate` | Guard stopped between starting the action and recording its result. It is not retried. |

`execution_error` names these cases in `detail.reason`. In each of them the change was not applied:

| `detail.reason` | meaning |
|---|---|
| `conflict` | A pin failed at the API server: the object is not the one Guard read when execution started (different UID or generation, or `resourceVersion` where that is the pin). `detail.status` is 422 for a failed JSON Patch `test` and 409 for a failed UID precondition or a stale `resourceVersion`. A pin that fails Guard's own re-check before execution starts is `blocked` with `target_changed` instead. |
| `pdb_refused` | `delete_pod`: the API server answered 429 to the eviction, because the PodDisruptionBudget changed between Guard's read and its request. |
| `anchor_unavailable` | Guard recorded the start of the execution but could not write the head of its audit log to the in-cluster anchor (the `guard-anchor` ConfigMap, DESIGN.md section 7), so it did not attempt the Kubernetes change. |

A `failed` action has started, so its budget tokens and its cooldown stand and its approval, if it had
one, is spent, in these three cases as in every other (section 10). With any other `execution_error`, a
4xx `detail.status` means the API server rejected the change; a 5xx answer or a broken connection leaves
the result unknown, as a timeout does, and Guard does not try again.

Informational reasons on `executed` and `pending_approval`:

| code | meaning |
|---|---|
| `auto_tier` | Executed without approval under the policy. |
| `approval_required` | Tier `approval`; `detail.why` says which rule raised it. |
| `approved` | `detail.by` is the operator principal. |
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
| 400 | `invalid_request` | Missing required field, unknown top-level field, malformed name, value outside schema limits. `error.details` lists every problem. |
| 401 | `unauthenticated` | Missing, malformed or unknown token. |
| 403 | `requester_mismatch` | `requester.id` differs from the authenticated principal. |
| 403 | `wrong_credential_class` | An operator token on the agent API or an agent token on the admin API. |
| 404 | `not_found` | Unknown action id, or one that belongs to another principal. |
| 409 | `idempotency_conflict` | The idempotency key was used for a different action. |
| 413 | `payload_too_large` | Body over the limit. |
| 415 | `unsupported_media_type` | Not `application/json`. |
| 429 | `rate_limited` | Request rate limit. `Retry-After` header. |
| 500 | `internal` | Bug. Nothing was executed unless an earlier response said so. |
| 503 | `not_ready` | Guard cannot make safe decisions: policy failed to load, the audit log is not writable, or it has no connection to the API server. Guard fails closed. |

Requests that are refused with 400, 401 or 403 are still counted and, when a principal could be
identified, recorded in the audit log with a digest of the body.

## 10. Idempotency and retries

- Send `Idempotency-Key` to make a POST safe to retry. If it is absent and `decision_ref` is present,
  Guard uses `(principal, decision_ref, action_hash)` as the key.
- A repeat of a key with the same action returns the stored action resource with header
  `Idempotent-Replay: true`. Nothing is evaluated or executed again.
- A repeat of an explicit `Idempotency-Key` with a different action is HTTP 409.
- Keys are remembered for 24 hours.
- Without any key, an identical request that is still `pending_approval` returns that pending action
  instead of opening a second approval.
- Guard never retries an execution whose result is unknown (a timeout, a connection error, a 5xx answer).
  The one repeat it makes is inside a single execution, under the same lock: where a write is pinned by
  `resourceVersion` (section 6), a 409 conflict is a definite non-application and may be tried again
  after a fresh read and a full re-check, at most three attempts in total.
- A `failed` action is final; the agent decides what to ask for next. There are no refunds: budget tokens
  are debited when the start of the execution is recorded and are never returned, whatever the API server
  then answers, and the cooldown stands. An approval is consumed in that same record, so it is spent even
  if the API server rejects the call.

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
- **Not self-service.** The approver must be an operator principal and must differ from the requester.
  Agent credentials are refused on the admin listener.
- **Re-checked.** Approval starts execution immediately, and execution begins by evaluating everything
  again: policy, STOP, freezes, budgets, cooldowns, live preconditions, and the pinned facts. An approved
  action that no longer passes is `blocked` and closed (`target_changed` when a pinned fact differs). No
  budget token is taken for it, and the approval cannot be used again: it was bound to that action id, and
  a new request needs a new approval.
- **Nothing reserved.** While a request waits for approval Guard holds no budget token and no cooldown
  slot for it; everything is decided again at execution. The approval views therefore show the live gate
  state next to the request, for example "would be blocked now by `cooldown_active`". (The target itself
  stays `target_busy` for other requests while the action is open.)
- **Shown from Guard's record.** `guard show`, `guard approve` and the local page render the action, the
  target, the parameters and the pinned facts in full from Guard's own record, never truncated and never
  taken from agent text. What the agent wrote (`reason`, the evidence `summary`, `links` and signal
  `query`) is shown escaped, capped in length and labelled as written by the agent.
- **Not a bypass.** An approval satisfies the approval requirement only. It does not override cooldowns,
  budgets, freezes or STOP.

Operator commands:

```
guard pending                         list requests awaiting approval
guard show act_01JEKM…                one request: action, target facts, live gate state, evidence, reason
guard approve act_01JEKM…             show the request, ask for confirmation, approve
guard deny act_01JEKM… -m "why"       deny
guard ui                              open the local approval page (prints a one-time URL)
guard stop -m "why" / guard resume    the kill switch
guard freeze --for 2h -m "why"        an ad-hoc change freeze (guard unfreeze ends it)
guard audit accept-loss               after "state rollback detected" at start-up: accept the lost records
```

`guard audit accept-loss` is a local administrator command for one case. At start-up Guard compares its
audit log with the head it last wrote to the in-cluster anchor; if the log does not contain that record,
Guard refuses to start ("state rollback detected"). The operator then either restores the log or runs
this command, which appends a `state_reset` record naming the anchor it could not find, voids every
pending approval, and leaves Guard in STOP until an operator resumes it.

`guard approve` without a terminal needs `--hash sha256:…`: an approval is never given to "whatever is
pending". The local page uses a one-time URL token exchanged for a short-lived session cookie, with CSRF
protection and a Host check; details are in SECURITY.md. The admin endpoints themselves are an internal
interface between the `guard` binary and the Guard server and may change between releases.

## 12. MCP tools

`guard serve` exposes an MCP server on the agent listener at `/mcp` (streamable HTTP, same bearer
authentication). `guard mcp --server <url> --token-file <path>` is a stdio bridge for clients that start a
local process; it holds an agent token and nothing else.

The tools are the actions. There is no approval tool, no tool that takes a command string, and no tool
that returns log text.

| tool | arguments | maps to |
|---|---|---|
| `guard_restart` | `namespace`, `name`, `kind` (default `Deployment`), `reason`, `evidence`, `decision_ref?`, `dry_run?` | `restart` |
| `guard_scale` | the above plus `replicas` | `scale` |
| `guard_rollback` | `namespace`, `name`, `to_revision?`, `reason`, `evidence`, `decision_ref?`, `dry_run?` | `rollback` |
| `guard_delete_pod` | `namespace`, `name`, `grace_period_seconds?`, `reason`, `evidence`, … | `delete_pod` |
| `guard_cordon`, `guard_uncordon` | `node`, `reason`, `evidence`, … | `cordon`, `uncordon` |
| `guard_terminate_db_connections` | `namespace`, `pod`, `database?`, `user?`, `state?`, `min_duration_seconds?`, `max_connections?`, `reason`, `evidence`, … | `terminate_db_connections` |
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
- Tool annotations mark `guard_status`, `guard_list_pending` and `guard_get_action` as read-only and the
  rest as destructive, so clients that ask the user before destructive tools do so.

## 13. CLI: guard kubectl

`guard kubectl …` accepts a small subset of kubectl syntax, translates it to an action, and submits it to
the Guard server as the configured principal. It is for agents and scripts that already speak kubectl. It
is a client: it holds a Guard token, never a kubeconfig.

| kubectl form | action |
|---|---|
| `rollout restart <deployment\|statefulset\|daemonset>/<name> -n <ns>` | `restart` |
| `rollout undo deployment/<name> -n <ns> [--to-revision=N]` | `rollback` |
| `scale <deployment\|statefulset>/<name> -n <ns> --replicas=N` | `scale` |
| `delete pod <name> -n <ns> [--grace-period=N]` (N ≥ 1) | `delete_pod` |
| `cordon <node>` / `uncordon <node>` | `cordon` / `uncordon` |
| `get <deployment\|statefulset\|daemonset\|pod\|node> <name> [-n <ns>]`, `rollout status <kind>/<name> -n <ns>` | `status` |

Additional flags: `--reason`, `--evidence-file`, `--decision-ref`, `--dry-run`, `--wait` (wait for an
approval decision and the outcome), `-o json`.

Everything else is denied by default. That includes any other verb (`apply`, `patch`, `edit`, `exec`,
`cp`, `attach`, `port-forward`, `drain`, `label`, `annotate`, `logs`, `create`, `replace`, `run`, `debug`,
`auth`, `config`), `delete` of anything but one named pod, more than one resource per command, label
selectors, `--all`, `-A`, `--force`, `--grace-period=0`, `--cascade`, and every credential or endpoint
flag (`--kubeconfig`, `--context`, `--as`, `--as-group`, `--token`, `--server`, `--user`). A denied
command is not dropped locally: the CLI submits it as action `kubectl.<verb>` with the argument vector in
`params.args`, the server answers `denied` with `unknown_action`, and the attempt is in the audit log.

Exit codes: 0 `executed`, 2 `pending_approval`, 3 `denied`, 4 `blocked`, 5 `failed`, 1 any other error.

## 14. Outbound notifications

Optional. Guard can POST a JSON event to a webhook or a Slack incoming-webhook URL when an approval is
requested, decided or expired, when an action executes, when an outcome verdict is `worsened`, when a
compensation runs, and when STOP is set or cleared.

```json
{
  "event": "approval_requested",
  "at": "2026-12-08T10:15:09Z",
  "guard": { "cluster": "kind-guard-demo", "version": "0.1.0" },
  "action": { …the action resource: action, target and params in full, other text capped at 512 bytes… },
  "how_to_approve": "guard approve act_01JEKM3V7Q2H8ZP0T4W6XN9RDC"
}
```

Generic webhooks carry `X-Guard-Signature: sha256=<hex HMAC-SHA256 of the body>` when a signing secret is
configured. Notifications are one-way: there is no inbound endpoint, no approve button and no approving
link. A message tells an operator where to go; the approval itself happens only in the CLI or the local
page. A failed delivery is logged and never blocks or changes a decision.

## 15. Other endpoints

| endpoint | auth | purpose |
|---|---|---|
| `GET /healthz` | none | Process is up. |
| `GET /readyz` | none | 200 when Guard can decide safely (policy loaded, audit log writable, API server reachable); 503 otherwise. A Guard that refused to start, for example because its audit log does not contain the anchored head ("state rollback detected", section 11), never turns ready. |
| `GET /metrics` | none (bind or NetworkPolicy restricted) | Prometheus metrics: decisions by status and reason code, pending approvals, bucket levels, audit sequence. |
| `GET /v1/policy` | agent | The effective policy as it applies to the caller: actions, tiers, namespaces, bounds, mode. No credentials, no other requesters. Lets an agent plan without probing. |
| `GET /v1/version` | agent | Guard version, API version, policy SHA-256, audit chain id. |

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
- The checks run in this order: `unknown_action`, then `kind_not_supported`, then `params`. A request for
  an unknown action is denied whatever its target and params contain; they are recorded (truncated to
  1 KiB, with the SHA-256 of the full value) and never interpreted.
- `reason` and `evidence` are required for mutating actions unless the policy relaxes it.
- `params` is validated per action (section 6) with unknown keys refused.
- A signal of type `opaque` needs a `name`. A `value` that is a JSON number with a fraction is accepted
  only on an `opaque` signal.
- No duplicate keys anywhere in the document.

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
        "state": { "enum": ["pending", "approved", "denied", "expired"] },
        "requested_at": { "type": "string", "format": "date-time" },
        "expires_at": { "type": "string", "format": "date-time" },
        "decided_at": { "type": "string", "format": "date-time" },
        "decided_by": { "type": "string" },
        "how_to_approve": { "type": "string" }
      }
    },
    "outcome": {
      "type": ["object", "null"],
      "required": ["verdict"],
      "properties": {
        "verdict": { "enum": ["pending", "improved", "no_change", "worsened", "unknown"] },
        "window_ends_at": { "type": "string", "format": "date-time" },
        "before": { "type": ["object", "null"] },
        "after": { "type": ["object", "null"] },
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
  }
}
```

Clients must ignore fields they do not know and must treat an unknown reason code as its status implies.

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

A namespace delete is denied:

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
                 "message": "delete_namespace is not an action Guard performs" } ],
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
  "target": { "namespace": "shop", "kind": "Deployment", "name": "catalog", "uid": "77c1…" },
  "requester": { "id": "agent:claude-code" },
  "action_hash": "sha256:1f6a…d4",
  "reasons": [
    { "code": "target_healthy",
      "message": "catalog has 3 of 3 replicas ready and no container restarts in the last 10 minutes",
      "rule": "actions.restart.when_healthy",
      "detail": { "desired": 3, "ready": 3, "crashlooping": 0 } },
    { "code": "evidence_contradicted",
      "message": "signal pods_crashlooping=2 does not match the live cluster (0)" }
  ],
  "audit_ref": { "seq": 1060, "hash": "sha256:0b7f…41" },
  "created_at": "2026-12-08T10:26:11Z",
  "updated_at": "2026-12-08T10:26:11Z"
}
```
