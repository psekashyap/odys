# ODYS Guard v0.1: independent security review

Checkpoint (d), December 2026. Five reviewers read the code as attackers, one area each: the audit
chain and anchor, authentication and credentials, the kernel's gates and approvals, the admission
policies and RBAC, and MCP/HTTP input handling. A finding is listed only if a test or a kind run
shows it. A second round then attacked the fixes of the first (ids `V2-*`), and a TLA+ model of the
kernel was checked with TLC (`formal/`), which found one more. This file is the record: what was found,
what was fixed, and what is still open in v0.1.
[SECURITY.md](SECURITY.md) remains the threat model; where a finding changed a claim there, the claim
was corrected.

Severity: **Critical** is a change to the cluster without approval or budget, or a credential leak;
**High** is a bypass of a stated guarantee, or loss of Guard or of STOP to an attacker inside the threat
model; **Medium** is a missing bound or a claim the code does not meet, with limited effect; **Low** is
hardening.

## Fixed

Each fix was made test-first: the test named here failed before the change.

| id | severity | finding | fix | test |
|---|---|---|---|---|
| AUDIT-1 | Critical | A forged, unanchored `execution_started` followed by a forged `execution_result: executed` and `outcome: worsened`, appended to the volume while Guard was down, made Guard send a real compensation (a scale to any count) at the next start, with no approval and no budget. | Nothing counts after a void start: its result and outcome are ignored and no compensation is planned or committed for it. | `guard-server/tests/engine_forged_tail.rs` |
| AUDIT-2 | High | The debits named by a forged, unanchored `execution_started` were applied as written, so it could refill a spent token bucket. | A void start only takes: each bucket it names that the policy knows loses one token and is not refilled at that record; the record's levels, capacities and intervals are not read (see V2-REPLAY-1). | `engine_forged_tail.rs` |
| AUTH-1 / INPUT-9 | High | Neither listener had a connection bound, a timeout or a small head limit. A peer with no token could hold memory (about 400 KiB per connection) or every file descriptor, after which the admin listener could not accept `guard stop`. | Per-listener bounds before authentication: connections (agent 256, 64 per source; admin 32, separate), 10 s to send a request head, 64 KiB head (API.md section 2). See AUTH-1b and V2-LISTENER-1 for what the second round changed. | `guard-server/tests/http_connection_limits.rs` |
| INPUT-2 / INPUT-1 | High | Params that failed validation were recorded and kept in memory whole, with one problem per member: a 60 kB request was recorded as 460 kB and cost about 10 MiB of memory, for any authenticated principal, listed or not. 27 requests reached the pod's 256Mi limit, and the restart replayed them. | Refused params are capped like those of an unknown action (1 KiB and a digest); the problems list is bounded. | `guard-server/tests/engine_input_bounds.rs` |
| ADM-1 | High | `guard-workloads` did not match the status subresources of Deployments, StatefulSets, DaemonSets and ReplicaSets. A write through `/status` carries `ownerReferences` through, and a dangling owner makes the garbage collector delete the workload. Shown on kind. | The four status subresources are matched (their writers, the workload controllers, were already exempt). | kind: lane B `b09`; red-team `bypass-admin-status-subresource-*`; render: `chart_admission_review.rs` |
| ADM-4 | High | Under `[Deny]` with empty exemption lists nothing let an administrator past the policies; the only exit was a write to `admissionregistration.k8s.io`. | A break-glass group that is always exempt from policies 1 to 3 and never from STOP (SECURITY.md section 6.2). | kind: lane B `b08`; render: `chart_admission.rs` |
| INPUT-3 | Medium | Member names that all redact to one marker were told apart by probing `#2`, `#3`... from the start each time: 4,700 such names cost seconds, three times per request, under the writer lock that `guard stop` waits for. | The search continues from the last suffix used. | `guard-audit/tests/redact_colliding_names.rs` |
| K-1 | Medium | `status` of a Node ignored the requester's namespace scope; POLICY.md section 5 says a scoped requester is denied any node action. | A cluster-scoped read needs every namespace in scope. | `guard-server/tests/engine_review_kernel.rs` |
| ADM-8 | Medium | A `SelfSubjectRulesReview` answered `incomplete` (any cluster with a webhook authorizer in the chain, which managed control planes often have) counted as unexpected permissions, so the default `--strict-rbac` made Guard refuse to start although it held exactly the chart's rules. Failed closed; a deployability gap. | An incomplete review is still compared: a listed rule beyond the chart's still fails. Every grant Guard needs is then confirmed with a SelfSubjectAccessReview (which every authorizer answers), on every cluster; Guard starts under `--strict-rbac` only if all are allowed. An incomplete review logs a WARN. **Residual risk:** permissions a webhook authorizer grants cannot be enumerated, so an extra grant there is not detected, except the never-list, which is asked with access reviews and so goes through the webhook too. Not tried on a managed cluster. | `guard-kube/tests/selfcheck_incomplete_review.rs` (incomplete + exact rules starts; + listed extra, + a denied access review refuse); the access reviews on kind: `least_privilege_service_account` and every e2e start |
| K-2 / INPUT-7 | Medium | `delete_pod` accepted any `grace_period_seconds` up to 2^53-1 at tier auto. | Ceiling of 3600. | `engine_review_kernel.rs` |
| K-3 | Low | A second `commit` of an action whose mutation was in flight closed it as `blocked` and dropped the hold on its target. No engine path does this today. | A closing decision is ignored while a confirmed start has no result. | `guard-core/tests/kernel_review.rs` |
| V2-REPLAY-1 | High | The fix of AUDIT-2 refilled a bucket from the policy's interval before it took the token, and `policy_loaded` is not a record type the anchor covers: a forged `policy_loaded` with generous numbers, then a forged void start, topped up an exhausted budget. | A void start never refills and never raises a level; a bucket that was never debited stands at capacity less one. `guard-conform` mirrors the rule. | `guard-server/tests/engine_forged_markers.rs` |
| V2-REPLAY-2 | High | An `unconfirmed` marker was believed whatever it named. Forged markers naming sequence numbers that did not exist yet voided the running Guard's next starts and its next `guard resume`. | A marker counts only when it names an earlier record of an anchored type. | `engine_forged_markers.rs`, `guard-conform/tests/rules.rs` |
| V2-REPLAY-3 | Medium | A forged marker naming a real start that the anchor covers turned a change that was sent into "never sent" and dropped its outcome watch. | A marker never takes back a record the anchor covers. | `engine_forged_markers.rs` |
| V2-REPLAY-4 | Medium | A forged second `execution_started` for an action replaced its confirmed execution. | A second start for an action that has an execution, or is closed, changes nothing but its own debit. | `engine_forged_markers.rs` |
| V2-CRASH-1 | Medium | A crash between the fsync of a compensation's `execution_started` and its anchor write dropped the compensation silently and showed it as done. | Recovery closes it as blocked and raises `compensation_blocked`. | `guard-server/tests/engine_crash_compensation.rs` |
| TLA-1 | Medium | Found by TLC (`formal/README.md`): a forged `request_received` naming an original it compensates replaced the original's compensation id, and recovery resumed it as a second compensation. Needs write access to the volume. | An original is linked only while it waits for its compensation and names none. The same rule stops a forged request from suppressing the compensation of an action still being watched. | `guard-core/tests/kernel_forged_compensation.rs`; model: mutant `comp-link-once` |
| V2-INPUT-1 | High | The cap of INPUT-2 covered `params` only: refused `evidence` was recorded with one problem per bad element. A 16.6 kB request became a 507 kB record and about 7 MiB of memory. | At most 32 evidence problems are kept, then one line saying the list was cut. | `engine_input_bounds.rs` |
| V2-INPUT-2 | Low | Introduced by the INPUT-2 fix: a member name was cut to 64 bytes before the redactor saw it, so a credential in a name reached the recorded problems in clear. | Names are redacted whole, then cut. | `engine_input_bounds.rs` |
| AUTH-1b | High | Introduced by the AUTH-1 fix, found by the CI kind job: with keep-alive on a bound of 32, connections that linger behind `kubectl port-forward` filled the admin listener, and a connection accepted while a share was being released was dropped with unread data. The reset ended the port-forward, and CLI calls in the gap failed (`guard audit show`, and it would have been `guard stop`). | The admin listener closes each connection once it has answered; a connection's source share is released before its slot. | `http_connection_limits.rs` (three tests); kind: lanes E and S through a port-forward |
| V2-LISTENER-1 | Low | No timeout on the request body: a caller with a valid agent token could send a head and stall, holding a connection for as long as it liked (64 per source address). | The body must arrive within 10 s of its head, else 408 `request_timeout` and the connection is closed. | `guard-server/tests/http_body_timeout.rs` |
| V2-VERDICT-1 | Medium | A scale-up by Guard whose new pods were only still starting at the end of the window read as `worsened` and was scaled back. | Such samples are not worse than the baseline while no serving pod is lost and nothing crash-loops; the verdict is `unknown` (`not_settled`). | `guard-core/tests/checks_verdict.rs`; kind: lane E `e10` |
| V2-VERDICT-2 / V2-VERDICT-7 | Medium | A replica count changed by someone else during the window was judged as the action's effect: a rollback that worked was rolled forward again when an autoscaler added pods, and a target scaled to zero was `improved`. | A sample whose replica count is neither Guard's own scale nor the baseline's makes the verdict `unknown` (`replicas_changed`); nothing is compensated. | `checks_verdict.rs`, `guard-server/tests/engine_verdict_review.rs`; kind: lane E `e07` |
| V2-VERDICT-3 | Medium | Reads that failed until the end of the window were skipped, and the verdict was given on samples that did not show the end. | When the last sample that could be read is older than two intervals at the end of the window, the verdict is `unknown` (`unobserved`). | `engine_verdict_review.rs` |
| V2-VERDICT-4 | Low | A Guard restart inside the window forgot the earlier samples, so a relapse before the restart could end as `improved`. | A window that is watched again after a restart never gives `improved` (`window_interrupted`). | `engine_verdict_review.rs`, `engine_recovery.rs` |
| V2-VERDICT-5 | Low | The restart count is one sum over pods, so a replaced pod could hide restarts. | Samples carry a digest of the pod UIDs; another set of pods after the first ready sample is a relapse. | `checks_verdict.rs`, `guard-kube/tests/verdict_objects.rs` |
| V2-VERDICT-8 | Low | The last two samples could be moments apart, so one blip could count as two worse samples. | No sample is taken in the last half interval after the previous one. | `engine_verdict_review.rs` |

The must-fix on outcome verification (a rollout that completes and then crash-loops was `improved`) is
described in DESIGN.md section 10; its tests are `guard-core/tests/checks_verdict.rs` and lane E `e09`
on kind. The `V2-VERDICT` rows above are the second round's findings against that rule.

Three second-round reports were refuted and are not listed: a pod being deleted is not counted as
crash-looping on a real kubelet, the capped form of refused params can be told from params an agent
writes in that shape, and a break-glass group set to `system:masters` is a choice of the administrator
who installs the chart, which no document excludes.

## Open in v0.1

None of these lets an agent change the cluster past a gate. Tests named `finding_*` pass while the
weakness exists and fail once it is closed.

| id | severity | finding | where | proof |
|---|---|---|---|---|
| ADM-3 | Medium | Nothing keeps the protected label off Guard's own namespace or `kube-system`. Under `[Deny]` that blocks port-forwarding to the admin listener and restarting or upgrading Guard for everyone who is not exempt. The break-glass group is the way out; before it, only a write to `admissionregistration.k8s.io` was. | `guard-namespaces` | `tests/e2e/tests/chart_admission_review.rs` |
| ADM-2 | Medium | `pods/portforward` is matched, `pods/proxy` and `services/proxy` are not, and the built-in `edit` role holds both. | `guard-workloads` rules | `chart_admission_review.rs` |
| ADM-6 | Medium | With `admission.workloads.enabled: false` and `[Deny]`, `guard status` still reports the policies as enforcing. | chart ConfigMap | `chart_admission_review.rs` |
| AUTH-6 | Medium | Tokens files are read once at start. A token removed from the Secret stays valid, and its replacement is refused, until Guard is restarted; nothing restarts it and no document said so. Revoking a token is: edit the Secret, then `kubectl rollout restart`. | `auth.rs` | `guard-server/tests/finding_auth.rs` |
| INPUT-2 (rest) | Medium | Closed actions are never pruned from memory, and start-up replays the whole log. One request now costs at most about its body, so a token at the rate limit reaches the memory limit in hours (SECURITY.md section 8 item 10). | kernel state | by reading |
| INPUT-4 | Medium | Agent-written `params` of a request that was denied at validation appear in the "Verified by Guard" block, where bidirectional and zero-width characters are not stripped. Never on a request that can be approved. | `operator.rs`, page | `guard-server/tests/finding_input_engine.rs` |
| INPUT-8 | Medium | `/mcp` does not use the strict JSON parser: duplicate keys are accepted (last wins) and deep nesting passes. Guard acts on and records the same value, so the effect is a claim not met. | `mcp.rs` | `guard-server/tests/finding_input_mcp.rs` |
| AUTH-2 | Low | The rate limiters keep 16,384 keys. Full, the failed-authentication limit stops applying to new addresses, and the request limit refuses new principals. | `auth.rs` | `finding_auth.rs` |
| AUTH-3 | Low | With ServiceAccount authentication, every request costs a TokenReview even when answered 429, and a ServiceAccount agent is locked out by 30 credential-less requests a minute from its source address. | `auth.rs`, `http_api.rs` | `finding_auth.rs` |
| AUTH-4 | Low | The `guard` CLI honours `HTTP_PROXY` for the loopback admin listener: without `NO_PROXY` the operator token goes to the proxy in clear text. Set `NO_PROXY=127.0.0.1,localhost`. | `guard/src/client.rs` | `guard/tests/finding_cli_proxy.rs` |
| AUTH-5 | Low | `POST /admin/v1/ui/code` and the page login are served in recovery mode, which the documents do not list; the page then decides nothing. | `admin.rs` | `finding_auth.rs` |
| ADM-5 | Low | The exemption lists refuse three group names but accept `system:anonymous`, `system:serviceaccounts:<ns>` and `system:bootstrappers`; `admission.breakGlass.group` accepts `system:serviceaccounts:<ns>` too. | chart helpers | `chart_admission_review.rs` |
| ADM-7 | Low | `stop.configmap` may name a ConfigMap that always exists (`guard-anchor`, `kube-root-ca.crt`): a silent, permanent STOP. | chart values | `chart_admission_review.rs` |
| INPUT-5 | Low | `database` and `user` params skip redaction and their pattern admits a whole token. | `params.rs` | `finding_input_engine.rs` |
| INPUT-6 | Low | The API server's `Status.reason` is copied unchecked into the agent-visible detail and the log. | `guard-kube/src/wire.rs` | `guard-kube/tests/finding_input_status_reason.rs` |
| INPUT-7 (rest) | Low | `to_revision`, `min_duration_seconds` and `max_connections` have no upper bound. | `params.rs` | by reading |
| AUDIT-3 | Low | `outcome` is not an anchored record type. Someone who can write the volume while Guard is down can append `outcome: improved` for a real action whose window is open: it sends nothing, but the window is not watched again and a later relapse is not scaled back. A forged `outcome: worsened` starts nothing on a healthy target: start-up judges again from live samples against the anchored snapshot. | `apply.rs` | `engine_forged_tail.rs` |
| AUDIT-4 | Low | A forged, unanchored `execution_started` for a new action id that names a real action as the one it compensates is still linked to it. It sends nothing and is closed as blocked at start-up, but the real action then has a compensation on record, so a later `worsened` verdict does not scale it back. Same class as AUDIT-3: write access to the volume while Guard is down, and the effect is a compensation that does not happen. | `apply.rs` (`apply_started`) | `guard-core/tests/finding_forged_start_link.rs` |
| AUTH-7 | Low | On the agent listener a connection over the per-source share (64) is closed at once, with whatever it sent unread. An agent client that opens more than 64 connections through one `kubectl port-forward` can end that port-forward. In-cluster clients are not affected. | `http_api.rs` | `http_connection_limits.rs` (the share is tested; the port-forward effect was seen on the admin listener only) |

Known misses of the red-team corpus are in [SAFETY-SCORECARD.md](SAFETY-SCORECARD.md). Evictions stay
one of them: `admission.matchEvictions` is off by default because the identities that evict differ per
platform and a refused eviction stalls a node drain (SECURITY.md section 6.3).

## Checked and found sound

- No path from an agent credential to an operator endpoint, an approval, or a credential the Kubernetes
  API accepts: token classes, listeners, TokenReview handling and the approval page held under every
  variant tried (`probe_*` tests in `finding_auth.rs`).
- Every gate is judged at submit and again at commit under the action lock. Approvals are bound to the
  id, the hash and the pins, are single use, and are voided by a recreated target or a new revision.
  Races between approvals, STOP and freezes never start an action after the restriction is recorded
  (`engine_review_kernel.rs`, 49 tests).
- The hash chain's canonical form, `guard audit verify --anchor`, the six start-up findings, the genesis
  anchor, the accept-loss rules and the single-writer lock. A forged, unanchored approval,
  `stop_cleared` or `freeze_cleared` grants nothing. The chart runs one replica with `Recreate` on a
  `ReadWriteOnce` volume.
- The RBAC the chart renders equals SECURITY.md section 4 and Guard's self-check in every switch
  combination tried; pod security context, the closed values schema and CEL escaping.

## Not verified

- AUTH-1 was shown in a process with a lowered descriptor limit, not as an OOM kill on a cluster.
- What a managed control plane answers to the self-check (ADM-8): the incomplete-review path was shown against a fake API server, not a real webhook authorizer; and which identities evict there.
- The break-glass group was shown by impersonation on kind; group claims from an identity provider and
  client certificates were not tried.
