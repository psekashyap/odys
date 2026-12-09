# ODYS and Guard: the integration contract

Status: v0.1. This document says how ODYS, the incident-response product, sends its remediation actions
to Guard instead of running them itself. It maps each ODYS action onto a Guard action, gives the tier
each side assigns, shows the exact HTTP calls, and states where the two do not match. The normative
contract stays in [API.md](API.md), [POLICY.md](POLICY.md) and [SECURITY.md](SECURITY.md); where this
document and those disagree, they win.

Every `sh` block below is run, verbatim, against a Guard installed on kind by the end-to-end suite
(`tests/e2e/scripts/odys-examples.sh`, run by `tests/e2e/tests/odys_integration.rs`; a plain test there
fails when a block of this document is not the whole body of one of the script's example functions, or
the other way round). The answers quoted are the ones that run checks (section 13).

Contents

1. [What changes for ODYS](#1-what-changes-for-odys)
2. [The actions at a glance](#2-the-actions-at-a-glance)
3. [Connecting: identity, token, policy, network](#3-connecting-identity-token-policy-network)
4. [The request: what ODYS sends today and what Guard needs](#4-the-request-what-odys-sends-today-and-what-guard-needs)
5. [The answers ODYS must handle](#5-the-answers-odys-must-handle)
6. [HIGH actions: the approval flow](#6-high-actions-the-approval-flow)
7. [restart](#7-restart)
8. [scale](#8-scale)
9. [rollback](#9-rollback)
10. [terminate_db_connections](#10-terminate_db_connections)
11. [ODYS actions Guard does not cover](#11-odys-actions-guard-does-not-cover)
12. [MCP instead of HTTP](#12-mcp-instead-of-http)
13. [How the examples are tested](#13-how-the-examples-are-tested)

## 1. What changes for ODYS

Today ODYS decides an action (its Brain), screens it (its governance and remediation policy, with
tiers LOW and HIGH and its own approvals of HIGH actions), and runs it itself: its connector executor
calls `kubectl` (`rollout restart`, `scale`, `rollout undo`, `annotate`) with a pinned kubeconfig of its
own ServiceAccount, and for PostgreSQL runs `psql` through `kubectl exec` in the database pod.

With Guard, ODYS keeps deciding and screening, and stops writing to the cluster. In place of the
executor step it sends one typed request to Guard's agent API with a Guard token. Guard checks the
request against its own policy and the live cluster, executes it with its own credentials, asks a
human operator first where its policy says so, records everything in its audit log, and watches the
outcome. Run in the cluster (section 3), ODYS then needs no Kubernetes credential at all: none that
can write, no `pods/exec` and no database password. Guard does not trust ODYS's checks and ODYS
should not rely on Guard's: both run.

## 2. The actions at a glance

Tiers are those of Guard's built-in default policy (POLICY.md section 3) and of ODYS's shipped
remediation policy. "Approval" in Guard means an operator approves that exact action through the
`guard` CLI or Guard's local approval page (section 6).

| ODYS action | ODYS tier | Guard action | Guard tier, default policy | match |
|---|---|---|---|---|
| `restart` | LOW | `restart` | auto; `blocked` (`target_healthy`) when the target is healthy, the usual case for an ODYS restart | partial: see section 7 |
| `scale` | LOW | `scale` | auto for an increase, approval for a decrease | partial: a decrease waits for a human |
| `rollback` | HIGH (floor) | `rollback` | approval (floor) | yes |
| `terminate_db_connections` | HIGH (floor) | `terminate_db_connections` | off: `denied`; approval (floor) once switched on | partial: see section 10 |
| `load_shed` | HIGH (floor) | none | | no equivalent (section 11) |
| `escalate` | LOW | none | | not a cluster action; stays in ODYS (section 11) |

Guard has three more actions ODYS does not use today: `delete_pod`, and the experimental `cordon` and
`uncordon` (API.md section 6).

## 3. Connecting: identity, token, policy, network

**Identity.** ODYS is one requester, `agent:odys`. The principal is what Guard authenticates; the
`requester.id` in every body must equal it, or the request is refused with HTTP 403
`requester_mismatch`. ODYS's own `authorization_context.principal` has no role in Guard.

**Token.** An agent token is minted once, outside the cluster, by whoever installs Guard:

```sh
guard token new agent:odys
```

It prints the token once (`ogd_agent_…`, 256 random bits) and the line `agent:odys sha256:<hex>` for
the tokens file. The line goes into the `agents` key of the Secret named by the chart value
`tokens.existingSecret` (the chart never generates or stores tokens); Guard keeps only the SHA-256. The
token goes to ODYS, in a file only ODYS's user can read; the examples read it from
`${ODYS_TOKEN_FILE}`. It is sent as `Authorization: Bearer <token>`. A token is not scoped by itself:
what `agent:odys` may do is the policy's `requesters` entry below. If ODYS runs as a pod, the chart can
instead accept its ServiceAccount token (`server.serviceAccountAuth.enabled: true`; the principal is then
`sa:<namespace>:<name>`, the token must be minted for the audience `odys-guard`, and Guard validates it
with a TokenReview; API.md section 2). ODYS must never hold an operator token (`ogd_op_…`): an operator
token approves, and the separation of the two classes is what keeps a requester from approving its own
request (SECURITY.md section 4).

**Policy.** A fresh install allows nothing: no namespace, no requester. The policy (chart value
`policy`) needs at least:

```yaml
namespaces:
  allow: [arena-shop]           # exact names; the chart grants Guard's RBAC per listed namespace
requesters:
  - id: "agent:odys"
    actions: [restart, scale, rollback, terminate_db_connections, status, list_pending]
experimental:
  terminate_db_connections: true   # only with a `databases` entry, section 10
```

`namespaces.allow` takes exact names, no patterns, and v0.1 reads the policy at start only. ODYS acts in
a namespace per world (`arena-<episode>`); each new world namespace is therefore a policy change, a
`helm upgrade` (which also creates Guard's Role and RoleBinding there) and a restart of Guard before
Guard can act in it. Until then the answer is `denied` with `namespace_not_allowed`. Reuse a fixed set
of world namespaces, or add the namespace before the episode starts. Guard does not read ODYS's
ownership labels on a namespace; its allow-list and RBAC replace that check. The three system namespaces
(`kube-system`, `kube-public`, `kube-node-lease`) and Guard's own are refused whatever is listed.

`GET /v1/policy` returns the effective policy as it applies to the caller (tiers, bounds, namespaces),
so ODYS can read the tiers instead of assuming them.

**Network.** The agent listener is plain HTTP on port 8080 in v0.1 (TLS is planned for v0.2). In the
cluster it is the Service `http://<release>.<namespace>.svc:8080`, and the chart's NetworkPolicy admits
only pods labelled `guard.odys.dev/agent: "true"`. Run ODYS as such a pod: that is the shape in which
it holds no Kubernetes credential. The examples use `${GUARD_URL}` for the URL.

From outside the cluster (ODYS's local shape) the only way in is `kubectl port-forward` to the Guard
pod, as the end-to-end suite does. That needs a Kubernetes credential with `create` on `pods/portforward`
in Guard's namespace, and a tunnel made with it reaches every port of the pod, the admin listener (8081,
where operators approve) included. ODYS then holds a credential that can reach the approval API, and
only the separation of the token classes (an agent token is refused there) keeps it from approving.
Use this shape for development, not to run ODYS against a cluster that matters.

## 4. The request: what ODYS sends today and what Guard needs

ODYS today builds a `brain-request.v1` for its connector. This is where each field goes:

| ODYS today | Guard (`POST /v1/actions`, API.md section 3) |
|---|---|
| `action.type` | `action`: the same four names (`restart`, `scale`, `rollback`, `terminate_db_connections`). |
| `action.params` | `params`: `replicas` and `to_revision` carry over as they are; `terminate_db_connections` needs parameters ODYS does not send today (section 10). |
| `target.namespace` | `target.namespace` |
| `target.workload.kind` (`deployment`, `statefulset`) | `target.kind`: `Deployment`, `StatefulSet`. Case-sensitive: `deployment` fails the kind pattern, HTTP 400. |
| `target.workload.name` | `target.name` |
| `target.dependency` (`postgres`) | `target.kind: Pod` and `target.name`: the PostgreSQL pod ODYS resolves from its world record (section 10). |
| `decision_id` | `decision_ref` (recorded, at most 256 bytes) and the `Idempotency-Key` header (below). |
| `idempotency_key` (`action_key`: incident, kind, target) | Do not use it as the `Idempotency-Key`: it stays the same across reassessments of one incident, and Guard returns a stored answer, `blocked` included, for the same key for 24 hours. |
| `correlation.incident_id`, `experiment_id` | `requester.session` (a self-reported label, recorded, never authorised on). |
| `effect_observed_at`, the decision's evidence | `evidence`: `observed_at` and at least one signal (section 4.1). Required for every mutating action. Not `effect_observed_at` as `observed_at`: ODYS sets it to the incident's `opened_at`, the first time the effect was seen, which is usually older than `evidence.max_age` by the time ODYS acts. `observed_at` is when ODYS last read the signals it sends. |
| the Brain's rationale | `reason`: required free text. Recorded and shown to the approver as untrusted text; it never changes a decision. |
| `evidence_ref`, `trace_ref` | `evidence.links` (at most 8 URL strings, shown as text, never fetched) or the `evidence.summary`. |
| `requested_mode` | `AUTO_RECOVER` (ODYS's live mode): a request without `options`; Guard's tiers then decide whether it runs, waits for an approval or is refused. `SHADOW`: `options.dry_run: true`, everything is evaluated and nothing changes. `OBSERVE`: do not call Guard. A request can only make Guard stricter. |
| `ttl_s` | No per-request TTL. An approval expires after the policy's `approvals.ttl` (default 15 minutes, 1 minute to 24 hours); evidence is judged once, against `evidence.max_age`. |
| `authorization_context.principal` | The token's principal (section 3). |
| `authorization_context.approval_ref` | None. Guard's approvals are Guard's own (section 6). |

**Idempotency.** Send `Idempotency-Key: <decision_id>` on every POST. A retry of the same decision then
gets the stored answer with `Idempotent-Replay: true` and nothing runs twice. After a `blocked` answer,
ODYS asks again under a new decision id (a new key); the old key keeps returning the old answer. The
same action from the same principal while one is still `pending_approval` returns that pending action,
whatever the key (API.md section 10).

### 4.1 Evidence

Guard uses evidence for freshness and consistency and trusts none of it (API.md section 7):

- `evidence.observed_at` and every signal's `observed_at` must be no older than `evidence.max_age`
  (default 5 minutes, 30 seconds to 1 hour) when Guard receives the request: older is `blocked` with
  `evidence_stale`. Set them to the time ODYS last read the signal, not to the incident's
  `effect_observed_at` (its `opened_at`): ODYS waits `min_effect_observed_s` (90 s) before acting and
  lets a decision live `decision_ttl_s` (600 s), so a request stamped with the opening time is stale
  whenever ODYS acts more than 5 minutes after the incident opened. A decision submitted more than 5
  minutes after its data was read needs fresh observations or a larger `max_age`.
- Signals of a type Guard can check against the cluster (`pods_crashlooping`, `pods_not_ready`,
  `pod_oom_killed`, `deployment_unavailable`, `rollout_stalled`, `db_connections_saturated`, two node
  types) must agree with what Guard sees, or the request is `blocked` with `evidence_contradicted`.
  A value of 0 claims the condition is absent, any value above 0 (or no value) claims it holds.
- Everything ODYS measures outside the cluster (error ratios, latency, queue depth, lock waits) is an
  `opaque` signal with a `name`. Decimals are strings (`"0.41"`). Opaque signals satisfy freshness and
  are recorded; they never satisfy a precondition. Guard reads the live state it needs itself.

## 5. The answers ODYS must handle

Every decision is an action resource (API.md section 4); HTTP errors are only for requests that were
not processed as actions.

| HTTP | `status` | what ODYS does | ODYS today |
|---|---|---|---|
| 200 | `executed` | Done. `outcome.verdict` moves from `pending` to `improved`, `no_change`, `worsened` or `unknown` after the outcome window; poll for it (section 6). | ACCEPTED, then COMPLETED |
| 202 | `pending_approval` | Nothing changed yet. Poll (section 6). | BLOCKED on APPROVAL |
| 200 | `denied` | A rule or an operator refused. Do not resend the same request; `reasons[].code` and `rule` say why. Escalate. | REJECTED |
| 200 | `blocked` | Acceptable in principle, not now. Resend as a new request (new key) after `retry_after_seconds` where given, or after the condition changes; escalate if it persists. | BLOCKED |
| 200 | `failed` | Execution began and did not complete, or its result is unknown (`execution_timeout`, `execution_indeterminate`). Final; Guard never retries. Read `outcome` before deciding anything else. | EXECUTION_FAILED / _TIMEOUT / _INDETERMINATE |
| 400 | error `invalid_json`, `invalid_request` | A bug in the request; `error.details` lists every problem. | REJECTED |
| 401, 403 | `unauthenticated`, `requester_mismatch`, `wrong_credential_class` | Configuration: wrong token, or `requester.id` is not `agent:odys`. | |
| 409 | `idempotency_conflict` | The key was used for a different action. | |
| 429 | `rate_limited` | 60 requests per minute per principal; honour `Retry-After`. | |
| 503 | `not_ready` | Guard cannot decide safely (starting, or recovery mode). Nothing ran; retry later or escalate. | |

A dry run (`options.dry_run: true`, ODYS's SHADOW) that Guard would have executed or sent for approval
answers HTTP 200 `blocked` with the reason `dry_run`: nothing changed and no approval was opened. Its
`detail` holds the API server's answer to the same change sent with `dryRun=All`, or, for
`terminate_db_connections`, `would_select`, the number of sessions Guard would end. Any other answer to a
dry run is what the real request would have got.

The reasons ODYS will meet most, by action, are in sections 7 to 10; the full list is API.md section 8.
`reasons[].message` is for humans and may change; act on `code`.

Guard's `outcome.verdict` is Guard's own health judgement of the target over the outcome window (replica
readiness and crash loops; the connection count for a database). It is not ODYS's recovery measurement,
which stays with ODYS's evaluator. A `worsened` verdict makes Guard run the compensating action where
one exists (scale back, roll forward) and raise an alert.

## 6. HIGH actions: the approval flow

ODYS's HIGH actions (`rollback`, `terminate_db_connections`) are approval-tier in Guard, and so is a
scale decrease. The flow:

1. ODYS sends the request. Guard checks every other gate first; if one fails, the answer is `denied` or
   `blocked` and no operator is asked. Otherwise the answer is HTTP 202 with `status:
   pending_approval`, `decision: require_approval`, a reason `approval_required` whose `detail.why`
   names the rule (`tier`, `decrease`, ...), and `approval: {state: pending, requested_at, expires_at,
   how_to_approve}`. ODYS keeps the id and the action hash:

```sh
ACTION_ID="$(jq -r .id answer.json)"
ACTION_HASH="$(jq -r .action_hash answer.json)"
```

2. ODYS can list what it has waiting, for its own incident view:

```sh
curl -sS -o pending.json -w '%{http_code}\n' "${GUARD_URL}/v1/actions?status=pending_approval" \
  -H "Authorization: Bearer $(cat "${ODYS_TOKEN_FILE}")"
```

3. A human operator, with an operator token on Guard's admin listener (loopback in the pod, reached with
   `kubectl -n <guard namespace> port-forward deploy/<release> 8081:8081`), looks at the request and
   approves it. At a terminal, `guard approve <id>` shows the request from Guard's record and asks for
   the first 12 hex digits of the action hash; without a terminal the hash must be given:

```sh
guard --server "${GUARD_ADMIN_URL}" --token-file "${OPERATOR_TOKEN_FILE}" \
  approve "${ACTION_ID}" --hash "${ACTION_HASH}" -m "approved from the ODYS incident view"
```

   `guard deny <id> -m "why"` refuses it; `guard pending` and `guard show <id>` list and show. ODYS has
   no way to approve: its agent token is refused on the admin listener, the agent API has no approval
   endpoint, and the MCP server has no approval tool. Guard's optional webhook (API.md section 14)
   sends `approval_requested` with the command to run, so an operator can be paged.

4. ODYS polls the action. `wait=30` holds the request until the status or the outcome verdict changes,
   or 30 seconds pass (at most 60):

```sh
curl -sS -o answer.json -w '%{http_code}\n' "${GUARD_URL}/v1/actions/${ACTION_ID}?wait=30" \
  -H "Authorization: Bearer $(cat "${ODYS_TOKEN_FILE}")"
```

   Approval starts the execution at once, after Guard has evaluated every gate again. The status then
   becomes `executed` (with the reason `approved`, `approval.state: approved`), `failed`, `blocked` (a
   gate that no longer holds, `target_changed` when the object changed since it was shown), or `denied`
   (`approval_denied`, `detail.by` the operator). Undecided within `approvals.ttl` it becomes `blocked`
   with `approval_expired`. Keep polling while `status` is `pending_approval` or `outcome.verdict` is
   `pending`.

Differences from ODYS's own approvals:

- ODYS approves a decision hash (`odys approve <hash>`, by the local user, or automatically for a
  campaign with `--approve-high auto`). Guard approves an action id and its action hash, by an
  `operator:<name>` principal. ODYS's approval does not reach Guard; with both in place a HIGH action
  is approved twice, once in each.
- Guard has no auto-approval. An action is automatic only by its tier, and `rollback` and
  `terminate_db_connections` cannot be made automatic (POLICY.md section 18). ODYS's
  `--approve-high auto` has no Guard counterpart; such a campaign gets `pending_approval` from Guard.
- There is no way for ODYS to withdraw a pending request; it expires after `approvals.ttl`, or an
  operator denies it. ODYS's per-action `ttl_s` (300 s) is shorter than Guard's default TTL (15
  minutes); set `approvals.ttl: 5m` to match.
- Nothing is reserved while a request waits; budgets, cooldowns and the live preconditions are decided
  again at execution.

## 7. restart

**Guard action:** `restart`, target `Deployment`, `StatefulSet` or `DaemonSet`, no parameters (API.md
section 6). It sets `kubectl.kubernetes.io/restartedAt` on the pod template, the change
`kubectl rollout restart` makes, as ODYS's executor does today.

**Mapping.** ODYS sends `params: {}` and a workload target; Guard needs nothing more. The kind becomes
`Deployment` or `StatefulSet`.

**Tier.** ODYS LOW, Guard auto. Guard adds preconditions ODYS does not have:

- The target must be unhealthy now (`actions.restart.when_healthy: block`). A target is healthy when
  its controller has observed its current generation, its replicas are all ready, updated and available
  (for a Deployment, its `Available` condition is true), and none of its containers is crash-looping,
  was recently OOM-killed or restarted within the last ten minutes. A healthy target is `blocked` with
  `target_healthy`.
- That is the answer ODYS will usually get. ODYS selects a restart for an error-rate or a latency
  incident ("errors originate in the workload itself", "own processing time rose"), measured outside
  Kubernetes, while the pods are usually ready; for crashing pods (its `POD_CRASH` mechanism) it
  escalates instead and rejects the restart, because the controller already restarts crashed pods. So
  under the default policy most ODYS restarts are refused. To let a human decide them instead, set
  `actions.restart.when_healthy: require_approval`; the answer is then HTTP 202 `pending_approval` and
  the flow of section 6.
- No rollout in progress (`rollout_in_progress`; ODYS checks the same), not paused (`target_paused`),
  at most `max_pods` pods (default 20), the namespace and per-target cooldowns (default 1 minute and 10
  minutes) and budgets (`cooldown_active`, `budget_exhausted`, with `retry_after_seconds`).
- A StatefulSet restart is refused (`target_paused` with `detail.reason`) when the controller would
  replace no pod: update strategy `OnDelete`, a partition, or an `OrderedReady` set with a pod not
  ready. StatefulSet targets need `experimental.statefulset_daemonset`, which is on by default.
- A restart has no compensating action; a `worsened` verdict only raises an alert.

**Example.** The request ODYS sends for an error-rate incident. The error ratio is ODYS's own
measurement, an opaque signal:

```sh
NOW="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
curl -sS -o answer.json -w '%{http_code}\n' -X POST "${GUARD_URL}/v1/actions" \
  -H "Authorization: Bearer $(cat "${ODYS_TOKEN_FILE}")" \
  -H 'Content-Type: application/json' \
  -H "Idempotency-Key: ${DECISION_ID}" \
  --data-binary @- <<EOF
{
  "action": "restart",
  "target": { "namespace": "${NAMESPACE}", "kind": "Deployment", "name": "${WORKLOAD}" },
  "params": {},
  "requester": { "id": "agent:odys", "agent": "odys-brain", "session": "${INCIDENT_ID}" },
  "reason": "errors originate in ${WORKLOAD} itself; a restart is the least disruptive action",
  "evidence": {
    "observed_at": "${NOW}",
    "signals": [
      { "type": "opaque", "name": "http_5xx_ratio", "source": "prometheus", "observed_at": "${NOW}",
        "value": "0.41", "unit": "ratio" }
    ],
    "summary": "ODYS decision ${DECISION_ID}"
  },
  "decision_ref": "odys:decision:${DECISION_ID}"
}
EOF
```

Answers: for a Deployment whose pods are healthy (the usual case, as above), HTTP 200 `status:
blocked`, `decision: block`, reason `target_healthy`; nothing runs. The same request for a Deployment
that crash-loops: HTTP 200, `status: executed`, `decision: allow`, reason `auto_tier`, and
`outcome.verdict: pending` until the outcome window ends, then a final verdict, which is not `improved`
here: a restart does not cure a crash loop.

## 8. scale

**Guard action:** `scale`, target `Deployment` or `StatefulSet`, `params.replicas` (integer, required).
Guard writes the `scale` subresource, pinned to the replica count it read; ODYS's `--current-replicas`
pin is therefore not needed.

**Mapping.** `params.replicas` is ODYS's `replicas` as it is.

**Tier.** ODYS LOW in both directions; Guard auto for an increase and approval for a decrease
(`actions.scale.decrease: require_approval`, reported as `approval_required` with `detail.why:
decrease`). ODYS today only scales up (current replicas plus one), which stays automatic. Also:

- Bounds: Guard's default `min_replicas` 1, `max_replicas` 20, `max_step` 5 and `max_step_percent`
  100 (of the current count, rounded up); ODYS's own are 1 to 5 and a step of 2. Outside Guard's bounds
  the answer is `denied` with `param_out_of_bounds`. Set Guard's `actions.scale.bounds` to ODYS's values
  so the two agree. Scaling to zero is refused unless `allow_zero`.
- An autoscaler on the target: `blocked` with `hpa_managed` (`when_hpa: block`). The same count:
  `blocked` with `already_in_desired_state`. A rollout in progress: `rollout_in_progress`. A GitOps-owned
  target: `denied` with `gitops_owned`.
- No health precondition. ODYS's `CAPACITY_HEADROOM` check has no Guard counterpart; keep it in ODYS.
- A `worsened` scale up is scaled back automatically (`compensation`).

**Example.** Up by one, then back down. The same request with a lower count waits for an approval:

```sh
NOW="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
curl -sS -o answer.json -w '%{http_code}\n' -X POST "${GUARD_URL}/v1/actions" \
  -H "Authorization: Bearer $(cat "${ODYS_TOKEN_FILE}")" \
  -H 'Content-Type: application/json' \
  -H "Idempotency-Key: ${DECISION_ID}" \
  --data-binary @- <<EOF
{
  "action": "scale",
  "target": { "namespace": "${NAMESPACE}", "kind": "Deployment", "name": "${WORKLOAD}" },
  "params": { "replicas": ${REPLICAS} },
  "requester": { "id": "agent:odys", "agent": "odys-brain", "session": "${INCIDENT_ID}" },
  "reason": "ODYS sizes ${WORKLOAD} to ${REPLICAS} replicas to drain in-flight work",
  "evidence": {
    "observed_at": "${NOW}",
    "signals": [
      { "type": "opaque", "name": "inflight_requests", "source": "prometheus", "observed_at": "${NOW}",
        "value": 180, "unit": "requests" }
    ],
    "summary": "ODYS decision ${DECISION_ID}"
  },
  "decision_ref": "odys:decision:${DECISION_ID}"
}
EOF
```

Answers: up, HTTP 200 `executed`, `decision: allow`, with `auto_tier`; down, HTTP 202
`pending_approval`, `decision: require_approval`, with `approval_required` and `detail.why: decrease`,
then the flow of section 6, which ends with HTTP 200 `executed` (reason `approved`) and an outcome whose
`after.desired` is the requested count.

## 9. rollback

**Guard action:** `rollback`, target `Deployment` only, `params.to_revision` (integer, optional; by
default the highest revision below the current one), as `kubectl rollout undo` does and ODYS's
executor does today.

**Mapping.** ODYS's `to_revision` (it sends the current revision minus one when it saw the revision,
nothing otherwise) carries over as it is. A rollback of a StatefulSet is `denied` with
`kind_not_supported` in Guard, and refused by ODYS too.

**Tier.** HIGH in ODYS, approval in Guard; both are floors that no policy lowers. Preconditions: an
earlier revision exists (`no_previous_revision` otherwise, also when `revisionHistoryLimit` is 0), the
Deployment is not paused, no healthy rollout is in progress (a stalled one may be rolled back), not
GitOps-owned (`denied`, `gitops_owned`). There is no health precondition. Default cooldown 30 minutes,
budget one per 30 minutes. The approval card names the source and destination revisions; if the
Deployment changes before the approval, the action ends `blocked` with `target_changed`. A `worsened`
rollback is rolled forward to the revision it left.

**Example**, the whole flow of section 6 (the four blocks there run after this one):

```sh
NOW="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
curl -sS -o answer.json -w '%{http_code}\n' -X POST "${GUARD_URL}/v1/actions" \
  -H "Authorization: Bearer $(cat "${ODYS_TOKEN_FILE}")" \
  -H 'Content-Type: application/json' \
  -H "Idempotency-Key: ${DECISION_ID}" \
  --data-binary @- <<EOF
{
  "action": "rollback",
  "target": { "namespace": "${NAMESPACE}", "kind": "Deployment", "name": "${WORKLOAD}" },
  "params": {},
  "requester": { "id": "agent:odys", "agent": "odys-brain", "session": "${INCIDENT_ID}" },
  "reason": "suspected bad rollout of ${WORKLOAD}; roll back to the previous revision",
  "evidence": {
    "observed_at": "${NOW}",
    "signals": [
      { "type": "opaque", "name": "http_5xx_ratio_since_rollout", "source": "prometheus",
        "observed_at": "${NOW}", "value": "0.37", "unit": "ratio" }
    ],
    "summary": "ODYS decision ${DECISION_ID}"
  },
  "decision_ref": "odys:decision:${DECISION_ID}"
}
EOF
```

Answers: HTTP 202 `pending_approval`, `decision: require_approval`, reason `approval_required` with
`detail.why: tier`, `approval.state: pending`; after the operator approves, the poll answers HTTP 200
`executed` with the reason `approved` and `approval.state: approved`, and later the outcome verdict, with
`after.revision` above `before.revision` (a rollback makes a new revision).

## 10. terminate_db_connections

**Guard action:** `terminate_db_connections`, target the PostgreSQL `Pod`, optional `params`:
`database`, `user` (identifiers), `state` (`idle_in_transaction` by default, `idle`, `any`),
`min_duration_seconds` (default 60), `max_connections` (default 20). Guard connects to the database over
the PostgreSQL protocol (TLS verified, SCRAM) as a dedicated role and calls `pg_terminate_backend` on the
backends it selects; it never uses `pods/exec` (API.md section 6, SECURITY.md section 4).

**Off by default.** With the default policy the switch `experimental.terminate_db_connections` is off,
and Guard answers as if the action did not exist:

```json
{
  "status": "denied",
  "decision": "deny",
  "action": "terminate_db_connections",
  "reasons": [ { "code": "action_not_permitted",
                 "message": "terminate_db_connections is not available in this build of Guard",
                 "detail": { "reason": "not_implemented" } } ]
}
```

ODYS should then escalate, as it does when its own approval is not given. Turning it on takes all of:
`experimental.terminate_db_connections: true`; a `databases` entry naming the pod, its port, a
`credentials` name, `tls` and `server_name`, the saturation threshold and `max_terminate`; the chart's
`databaseCredentials` entry with a Secret holding the role's username, password and the CA (the chart
fails to render without it, and Guard refuses to start when the files are missing); and on the database
a role that is a member of `pg_signal_backend` and `pg_read_all_stats` (and, on PostgreSQL 16 and later,
`pg_use_reserved_connections` with `reserved_connections` of at least 1, or Guard cannot connect to a
full instance). POLICY.md section 3 (`databases`) and section 21 have the details.

**Mapping.** ODYS targets `dependency/postgres` and resolves it, through its world record, to a pod, a
container, a user and a database. For Guard:

- `target`: `{namespace, kind: "Pod", name: <that pod>}`. The pod must be registered in the policy;
  any other pod is `denied` with `database_not_registered`. The container and ODYS's database user are
  not needed: Guard uses its own role.
- `params.database`: the world record's database.
- ODYS today ends every other session of that database, in any state, with no limit. Guard always
  bounds the selection: at most `max_connections`, which must not exceed the entry's `max_terminate`
  (`denied`, `param_out_of_bounds`), longest-running first, sessions in `state` for at least
  `min_duration_seconds`, never superusers, replication, Guard's own role or the entry's
  `protected_users`. ODYS's default `params: {}` asks for up to 20; with a `max_terminate` below 20 it
  must send `max_connections`. For lock contention, `state: idle_in_transaction` selects the sessions
  that hold locks while doing nothing; `state: any` comes closest to what ODYS does today.

**Tier.** HIGH in ODYS, approval in Guard; both floors. The partial match is the trigger: Guard acts
only when the connection count it measures itself is at or above the entry's `saturation_percent` of
`max_connections` (default 80). ODYS selects this action on a lock-contention signature, which can
occur with few connections; below the threshold Guard answers `blocked` with `target_healthy`, and ODYS
should escalate. A failed measurement is `blocked` with `precondition_unknown` and `detail.db` naming
the cause. There is no compensating action.

**Example**, as the end-to-end fixtures configure it (switch on, pod `pg-0` registered with
`saturation_percent: 50` of `max_connections` 20 and `max_terminate: 10`):

```sh
NOW="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
curl -sS -o answer.json -w '%{http_code}\n' -X POST "${GUARD_URL}/v1/actions" \
  -H "Authorization: Bearer $(cat "${ODYS_TOKEN_FILE}")" \
  -H 'Content-Type: application/json' \
  -H "Idempotency-Key: ${DECISION_ID}" \
  --data-binary @- <<EOF
{
  "action": "terminate_db_connections",
  "target": { "namespace": "${NAMESPACE}", "kind": "Pod", "name": "${PG_POD}" },
  "params": { "database": "${PG_DATABASE}", "state": "idle_in_transaction",
              "min_duration_seconds": 10, "max_connections": 5 },
  "requester": { "id": "agent:odys", "agent": "odys-brain", "session": "${INCIDENT_ID}" },
  "reason": "lock contention on ${PG_DATABASE}: end the sessions that hold locks idle in transaction",
  "evidence": {
    "observed_at": "${NOW}",
    "signals": [
      { "type": "db_connections_saturated", "source": "postgres", "observed_at": "${NOW}", "value": 1 },
      { "type": "opaque", "name": "lock_waiters", "source": "postgres", "observed_at": "${NOW}",
        "value": 6, "unit": "sessions" }
    ],
    "summary": "ODYS decision ${DECISION_ID}"
  },
  "decision_ref": "odys:decision:${DECISION_ID}"
}
EOF
```

On a calm database: HTTP 200 `blocked`, `decision: block`, with `target_healthy`, and with
`evidence_contradicted` as well, because the `db_connections_saturated` signal claims what Guard does not measure. On a saturated
one, a dry run first shows what would be ended, without opening an approval:

```sh
NOW="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
curl -sS -o answer.json -w '%{http_code}\n' -X POST "${GUARD_URL}/v1/actions" \
  -H "Authorization: Bearer $(cat "${ODYS_TOKEN_FILE}")" \
  -H 'Content-Type: application/json' \
  -H "Idempotency-Key: ${DECISION_ID}" \
  --data-binary @- <<EOF
{
  "action": "terminate_db_connections",
  "target": { "namespace": "${NAMESPACE}", "kind": "Pod", "name": "${PG_POD}" },
  "params": { "database": "${PG_DATABASE}", "state": "idle_in_transaction",
              "min_duration_seconds": 10, "max_connections": 5 },
  "requester": { "id": "agent:odys", "agent": "odys-brain", "session": "${INCIDENT_ID}" },
  "reason": "lock contention on ${PG_DATABASE}: how many sessions would be ended",
  "evidence": {
    "observed_at": "${NOW}",
    "signals": [
      { "type": "db_connections_saturated", "source": "postgres", "observed_at": "${NOW}", "value": 1 }
    ]
  },
  "decision_ref": "odys:decision:${DECISION_ID}",
  "options": { "dry_run": true }
}
EOF
```

Answer: HTTP 200 `blocked`, `decision: require_approval`, with the reason `dry_run` and
`detail.would_select` (5 in the test), next to `approval_required`, which says that the real request
would wait for an approval. The request without `options` then answers HTTP 202 `pending_approval`, and
the flow of section 6 follows; the outcome verdict is measured on the database (`improved` in the test:
12 client connections before, 7 after).

## 11. ODYS actions Guard does not cover

- **`load_shed`** (HIGH in ODYS). ODYS writes an annotation (`odys.io/load-shed-pct`) on the workload
  and removes it after `max_duration_s`. Guard has no annotate action and no generic patch; a request
  for `load_shed` is `denied` with `unknown_action` and recorded. Keep it off when ODYS acts through
  Guard (escalate instead), or run it outside Guard knowingly: it then has none of Guard's checks or
  audit, and with Guard's admission policies enforcing in a protected namespace ODYS's own write is
  refused.
- **`escalate`** (LOW in ODYS). Not a cluster action: an escalation record and a notification. It stays
  in ODYS and never goes to Guard.
- The Factory's experiment-safety restoration (fault removal, the rollback to a pinned digest at the
  end of an experiment, namespace teardown) is lab infrastructure, not remediation of an incident, and
  is outside Guard's scope.

## 12. MCP instead of HTTP

The same actions are MCP tools on `${GUARD_URL}/mcp` (streamable HTTP, the same bearer token). The MCP
endpoint checks the `Host` header against the chart's Service names only; through a port-forward
(`127.0.0.1`, `localhost`) it refuses every request unless the chart value
`server.extraMcpAllowedHosts` lists those names. The tools are
`guard_restart`, `guard_scale`, `guard_rollback`, `guard_terminate_db_connections`, `guard_status`,
`guard_list_pending` and `guard_get_action` for polling. The tool result carries the same action
resource as structured content. There is no approval tool. For a service like ODYS the HTTP API is the
simpler transport; API.md section 12 has the details.

## 13. How the examples are tested

`tests/e2e/scripts/odys-examples.sh` holds every `sh` block of this document, each the whole body of one
shell function, and a plain test fails when a block is not exactly such a body or a function of the
script's example section is not a block here. A second plain test loads the policy snippet of section 3
with Guard's own policy loader and compares its `agent:odys` entry with the fixture policy. On kind the
script runs the blocks against the end-to-end install as `agent:odys` (the fixture policy lists it with
the four actions and the two reads): `guard token new`, the restart of a healthy Deployment (`blocked`)
and of a crash-looping one (executed, then a final verdict other than `improved`), a scale up and the
approved scale down, the rollback flow (pending, listed, approved, polled, executed, a new revision),
and `terminate_db_connections` on the PostgreSQL fixture (calm: `blocked` with both reasons; saturated:
the dry run selecting 5, then the approval flow and the outcome `improved`, 12 connections before and 7
after). Each answer's HTTP status, `status`, `decision` and the reason codes and details stated above
are checked, and the run fails without the PostgreSQL fixture. The variables the blocks use are set by
the script: `GUARD_URL`, `GUARD_ADMIN_URL`, `ODYS_TOKEN_FILE`, `OPERATOR_TOKEN_FILE`, `NAMESPACE`,
`WORKLOAD`, `REPLICAS`, `PG_POD`, `PG_DATABASE`, `INCIDENT_ID`, `DECISION_ID` (a new one per request),
`ACTION_ID`, `ACTION_HASH`. The default-policy answer of section 10 is covered by Guard's engine tests,
not on kind (the e2e policy has the switch on).
