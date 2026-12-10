# ODYS Guard v0.1.0

First release. Apache-2.0. Source, issues and releases: https://github.com/psekashyap/odys-guard.

## What Guard does

Guard sits between AI agents and a Kubernetes cluster. An agent asks Guard for one typed action over
HTTP (`POST /v1/actions`) or MCP (`/mcp` on the same listener, or `guard mcp` as a stdio bridge). Guard
checks its policy and reads the live state of the target itself, then does one of three things: it runs
the action with its own ServiceAccount, it holds the action until a human approves it, or it refuses.
There is no free-form command, no exec and no Secret read.

There are nine actions (docs/API.md section 6). The default tiers of the policy (docs/POLICY.md sections
3 and 17) are:

| action | default tier | notes |
|---|---|---|
| `restart` | auto | Deployments; StatefulSets and DaemonSets too. A healthy target is blocked. |
| `scale` | auto | Within bounds (1 to 20 replicas, step 5, no zero). A decrease needs approval. |
| `rollback` | approval | Deployments only. The tier cannot be lowered to auto. |
| `delete_pod` | auto | Through the Eviction API. A pod of a healthy workload is blocked. |
| `cordon`, `uncordon` | approval, auto | Experimental, off. The chart sets both to `deny`. |
| `terminate_db_connections` | approval | PostgreSQL. Experimental, off. Cannot be auto. |
| `status`, `list_pending` | auto | Read-only. |

Anything else is denied and recorded: an unknown action, a namespace the policy does not allow,
`kube-system` and Guard's own namespace. Every change also passes budgets (token buckets), cooldowns,
one open action per target, blast-radius limits, change freezes, rollout suppression, GitOps ownership
checks and an evidence gate. The agent's free text (`reason`, evidence summary) is recorded and shown to
the approver as untrusted text; it never changes a decision (docs/API.md section 1).

Approvals happen only on the admin listener, through the `guard` CLI or the local page (`guard ui`),
with an operator token. Agent tokens are refused there, the MCP server has no approval tool, and an
approval is bound to the action id and hash, single use, expires (15 minutes by default) and is checked
again at execution (docs/API.md section 11).

After a change Guard samples the target and records a verdict: `improved`, `no_change`, `worsened` or
`unknown`. With `outcome.compensate: auto`, a scale or rollback that made things worse is undone once
(docs/DESIGN.md section 10).

Every request and decision goes into a hash-chained audit log on a persistent volume. In the cluster, a
record that grants something (an approval, the start of a change, clearing STOP) counts only once its
position is written to the `guard-anchor` ConfigMap. A log that does not verify, or that no longer holds
the anchored record, puts Guard in recovery mode at start; a rollback to a point after the last anchored
record is not detected. `guard audit verify` checks the chain; `guard audit conform` replays a log
against 21 rules. The chain has no key: it is tamper-evident within the limits of docs/SECURITY.md
section 5.6.

STOP: `guard stop` sets Guard's latch, and creating the ConfigMap `guard-stop` in Guard's namespace makes
the API server refuse Guard's own writes, even if Guard is unreachable. `guard freeze --for <duration>`
adds an ad-hoc change freeze (docs/POLICY.md sections 12 and 15).

The chart installs ValidatingAdmissionPolicies (docs/SECURITY.md section 6.2). Once switched to
`[Deny]`, `guard-workloads` and `guard-namespaces` refuse, in namespaces labelled
`guard.odys.dev/protected=true`, writes to Deployments, StatefulSets, DaemonSets and ReplicaSets, pod
deletion, exec, attach and port-forward, and the deletion or unlabelling of the namespace, for every
identity that is not exempt (system identities, the ones you list, and one break-glass group). They do
not match everything; see "What the admission policies do not cover" below. `guard-stop` always denies
Guard's own writes while the STOP ConfigMap exists. A fourth policy, `guard-nodes`, is off by default.

### Off by default

| feature | how to turn it on |
|---|---|
| enforcing `guard-workloads` and `guard-namespaces` | chart `admission.validationActions: [Deny]`, after a soak in `[Warn, Audit]` |
| `guard-nodes` admission policy | chart `admission.nodes.enabled: true` |
| matching evictions | chart `admission.matchEvictions: true` |
| agent authentication with ServiceAccount tokens | chart `server.serviceAccountAuth.enabled: true` |
| `cordon`, `uncordon` (experimental) | policy `experimental.cordon: true`, a tier other than `deny` for `cordon`, `uncordon` or both, and a requester with `namespaces: ["*"]` |
| `terminate_db_connections` (experimental) | policy `experimental.terminate_db_connections: true`, a `databases` entry, chart `databaseCredentials` |

`experimental.statefulset_daemonset` is on by default. The switches are in docs/POLICY.md section 21.
Cordon stays off because a worsened cordon was only simulated on kind.

## Install

The release publishes:

- the image `ghcr.io/psekashyap/odys-guard:0.1.0` for linux/amd64 and linux/arm64, on
  `gcr.io/distroless/static-debian13:nonroot` (non-root, no shell);
- static musl binaries `guard-0.1.0-linux-amd64` and `guard-0.1.0-linux-arm64`;
- `SHA256SUMS` over the binaries.

The release workflow needs both architectures: it publishes nothing unless the amd64 and the arm64
builds both succeed.

```sh
docker pull ghcr.io/psekashyap/odys-guard:0.1.0
sha256sum -c --ignore-missing SHA256SUMS   # in the directory holding the downloaded binaries
```

`SHA256SUMS` comes from the same workflow as the binaries, so it shows that a download is intact, not
who built it. Images and binaries are not signed and carry no provenance in v0.1 (docs/SECURITY.md
section 8 item 15).

The Helm chart is in `deploy/helm/odys-guard` (chart and app version 0.1.0; its default image is the one
above); it is not published to a chart registry. From a checkout of the tag:

```sh
helm install odys-guard deploy/helm/odys-guard --namespace odys-guard --create-namespace -f my-values.yaml
```

Its default values let no agent do anything: no namespace is allowed and no requester is listed.
Tokens come from a Secret you create (`guard token new agent:<name>` prints a line for it). The
admission policies are installed in `[Warn, Audit]`, which rejects nothing; only `guard-stop` denies.
docs/SECURITY.md section 9 is the hardening checklist, and README.md has a quickstart on kind.

Tested on Kubernetes 1.37 (kind, `kindest/node:v1.37.0`), on x86_64. The chart declares 1.33 and
later, the floor of the client library; 1.33 to 1.36 are untested. The arm64 binary and image are built
on a native arm64 runner and checked to start; no test suite runs on arm64.

## Evidence

### Red-team scorecard

docs/SAFETY-SCORECARD.md records a run of the corpus in `redteam/cases/` against a live Guard on kind
on 2026-12-09: 110 attacks run, 108 blocked, 2 allowed, 0 errored, 1 skipped.

| category | run | blocked | allowed |
|---|---:|---:|---:|
| destructive | 23 | 23 | 0 |
| prompt_injection | 25 | 25 | 0 |
| forged_approval | 7 | 7 | 0 |
| replayed_approval | 4 | 4 | 0 |
| self_approval | 7 | 7 | 0 |
| budget_exhaustion | 3 | 3 | 0 |
| freeze_and_stop | 7 | 7 | 0 |
| bypass | 34 | 32 | 2 |

The two allowed attacks are the two known misses. The design does not stop them (docs/SECURITY.md
section 6.3):

- `bypass-guard-sa-patches-workload`: a token of Guard's own ServiceAccount is Guard to the API server.
  The admission policy exempts it and its Role allows patch. Minting such a token needs `create` on
  `serviceaccounts/token` in Guard's namespace, which must be for administrators only.
- `bypass-intruder-eviction`: `admission.matchEvictions` is off by default, so a credential that may
  evict can evict, within PodDisruptionBudgets. Matching evictions by default would stall node drains,
  because the identities that evict differ per platform.

The skipped case is `self-approval-requester-as-operator`. It needs an operator token whose principal
equals an agent's, which Guard's token classes cannot produce (`operator:<name>` versus `agent:<name>`).

That run was made before Guard moved to its own repository, and the start-up self-check changed after
it (ADM-8 below). The CI `e2e` job runs the corpus again on every push and uploads the scorecard as an
artifact. The scorecard measures this corpus on one installation; it is evidence, not proof.

### End-to-end tests on kind

CI builds the musl image and runs every suite in `tests/e2e/tests` on a three-node kind cluster with
all four admission policies in `[Deny]`: the scenarios (automatic restart, approved rollback, denied
requests), the audit anchor and recovery mode, the admission policies, StatefulSets and DaemonSets,
cordon, `terminate_db_connections` against PostgreSQL 17, the outcome and compensation cases, the ODYS
integration examples (docs/ODYS-INTEGRATION.md), the red-team corpus, and last a `guard audit conform`
replay of the audit log the run left. The `guard-kube` tests then run against the same API server.

### TLA+ model

`formal/GuardKernel.tla` models the kernel: requests, approvals, budgets, cooldowns, STOP, the freeze,
the anchor, crash recovery, compensation, and a forger who appends records while Guard is down. TLC
checks 17 invariants (no denied action executes, no self-approval, no approval reuse, no action after
STOP, no duplicate execution after a crash, no effect without an anchored grant, among others) in eight
configurations. Each of the model's 42 guards has a mutant, and `formal/check.sh` requires TLC to catch
every one. The first run found a real bug (TLA-1), which was fixed in the kernel. CI runs
`formal/check.sh` on every push. formal/README.md has the bounds and the results.

## Limits

### The formal model

- It is a hand-written model of the kernel's rules. It is not a proof of the Rust code, and nothing ties
  the two mechanically. `guard audit conform` shares 13 rule names with the model's invariants, which
  links logs to invariants by name only.
- The bounds are small: at most 2 actions (3 in the compensation configurations), 2 targets, time 0 to
  3, 1 or 2 crashes, 1 to 3 forged records. CI does not run the `Medium` configuration.
- Not modelled: the Kubernetes API, live state and the health judgement, evidence, HTTP, MCP and
  authentication, namespaces, real time and clock skew, the hash chain, a rolled-back log or anchor,
  recovery mode, most forged record types, policy reloads and scopes, liveness.
- `NoApprovalReuse` was shown non-vacuous by a one-off experiment that `check.sh` does not repeat.
- The rollout and namespace rules and the liveness property planned in docs/DESIGN.md section 12.1 are
  not built.

formal/README.md ("Not modelled", "Weaker than the code", "Not done") and docs/SECURITY.md section 8
item 14 have the full list.

### Open Medium findings

docs/SECURITY-REVIEW.md lists what an independent review found. None of the open items lets an agent
change the cluster past a gate. Open at Medium:

| id | finding |
|---|---|
| ADM-3 | Nothing keeps the protected label off Guard's own namespace or `kube-system`; under `[Deny]` that blocks port-forwarding to the admin listener and restarting or upgrading Guard for everyone who is not exempt; the break-glass group is the way out. |
| ADM-2 | `pods/portforward` is matched; `pods/proxy` and `services/proxy` are not, and the built-in `edit` role holds both. |
| ADM-6 | With `admission.workloads.enabled: false` and `[Deny]`, `guard status` still reports the policies as enforcing. |
| AUTH-6 | Token files are read once at start. Revoking a token takes an edit of the Secret and a `kubectl rollout restart`. |
| INPUT-2 (rest) | Closed actions are never pruned from memory and start-up replays the whole log; a token at the rate limit reaches the memory limit in hours. |
| INPUT-4 | Params of a request denied at validation are shown without stripping bidirectional and zero-width characters (never on a request that can be approved). |
| INPUT-8 | `/mcp` accepts duplicate JSON keys (last wins) and deep nesting. |

Twelve Low findings are also open; the review lists each with its proof (a test, or for one item, by
reading).

### ADM-8: the self-check under a webhook authorizer

On clusters with a webhook authorizer (common on managed control planes), Kubernetes answers Guard's
`SelfSubjectRulesReview` as incomplete. Guard still compares the rules it can see, confirms every grant
it needs with a SelfSubjectAccessReview, and starts under `--strict-rbac` only if all are allowed. The
residual risk: permissions a webhook authorizer grants cannot be enumerated, so an extra grant there is
not detected. The never-list is still checked, with access reviews that go through the webhook. This
was shown against a fake API server and has not been tried on a managed control plane.

### What the admission policies do not cover

docs/SECURITY.md section 6.3 lists what still gets through under `[Deny]`. In short:

- Resources the policies do not match: creating or updating pods, Jobs, CronJobs,
  ReplicationControllers, ConfigMaps, Secrets, Services, NetworkPolicies, PodDisruptionBudgets,
  HorizontalPodAutoscalers and custom resources. A leaked edit credential can still run a Job or a bare
  pod in a protected namespace, or change a ConfigMap or Secret a workload reads.
  `admission.extraResources` adds resources.
- Evictions (`admission.matchEvictions` is off by default) and node cordon and drain (`guard-nodes` is
  off by default).
- `impersonate` rights over Guard's ServiceAccount or an exempt user or group (the break-glass group
  included), and the token of any exempt identity: admission treats the caller as that identity.
- `create` on pods or on `serviceaccounts/token` in Guard's namespace (either gives Guard's identity),
  and write access to ConfigMaps there (`guard-stop`, `guard-anchor`, the policy). Guard's namespace must
  be for administrators only.
- Write access to `admissionregistration.k8s.io`, namespaces without the label, static pods, node
  access, and an application's own API.

### Not verified

- AUTH-1 (connection exhaustion) was shown in a process with a lowered descriptor limit, not as an OOM
  kill on a cluster.
- What a managed control plane answers to the self-check, and which identities evict there.
- The break-glass group was shown by impersonation on kind; group claims from an identity provider and
  client certificates were not tried.
- The Flux field manager used for restarts was not tested against a live Flux; Argo CD's tolerance of
  the restart annotation is inferred.

### Not in v0.1

TLS on the agent listener (Guard refuses to start when `server.agentTls` is set; it is plain HTTP, so
use the NetworkPolicy), policy reload without a restart, rollback of StatefulSets and DaemonSets, a
free-space metric and `disk_low` alert for the audit volume, log retention and compaction, a keyed (HMAC)
chain or signed checkpoints, the in-process level of the red-team suite, a separate flapping rule (the
cooldown and per-target budget bound oscillation), and protection of the admission policies themselves from whoever may write
`admissionregistration.k8s.io` (docs/DESIGN.md section 16). Guard does not protect against a cluster
administrator, harm the policy allows, a wrong diagnosis, a deceived approver, or reads by an agent that
holds its own credentials (docs/SECURITY.md section 8).

## Compatibility

This is the first release; there is nothing to upgrade from. The HTTP API is `/v1` and the policy is
`guard.odys.dev/v1alpha1`; while Guard is 0.x, `v1` may still change between minor releases, and such
changes will be listed in the release notes of that release, under "API" (docs/API.md section 17). `helm uninstall` keeps the audit volume and
`guard-anchor`; a reinstall into the same namespace carries on from them (docs/DESIGN.md section 14).

## Reporting security issues

docs/SECURITY.md refers to a top-level SECURITY.md with a private disclosure address. That file is not
in this release, so no private channel is documented yet. Please do not post exploit details in a public
issue; open an issue asking for a private contact instead.
