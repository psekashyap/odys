# ODYS Guard

[![CI](../../actions/workflows/ci.yml/badge.svg)](../../actions/workflows/ci.yml)

ODYS Guard sits between AI agents and a Kubernetes cluster. An agent asks Guard for one typed action
(restart, scale, rollback, delete a pod) over MCP or HTTP; Guard checks its policy and the live state
of the cluster, then executes the action with its own credentials, waits for a human approval, or
refuses. After a change it judges the outcome, and every request and decision goes into a hash-chained
audit log.

Version 0.1.0. Apache-2.0. [RELEASE-NOTES.md](RELEASE-NOTES.md) lists what the v0.1.0 release publishes
(an image and static binaries); the quickstart below builds the image from the [Dockerfile](Dockerfile).

## Quickstart on kind

You need docker, kind, kubectl, helm, curl and jq, on Linux (x86_64 is what we test): `demo/up.sh` also
uses GNU coreutils (`sha256sum`, `base32`) and `setsid`, which stock macOS lacks. Run everything from
the repository root. Use a kind cluster that holds no other Guard install: `demo/up.sh` stops
if it finds one, for example the end-to-end tests' (`tests/e2e/scripts/down.sh` removes that).

1. Build the image. This compiles Guard from source in a Rust container (it downloads the Rust image,
   Debian's musl tools and the crates), so the first build takes many minutes; later builds reuse the
   cache.

   ```sh
   docker build -t odys-guard:dev .
   ```

2. Set up the cluster and Guard. [`demo/up.sh`](demo/up.sh) creates the kind cluster `guard` if it does
   not exist (about one more minute; `CLUSTER_NAME=<name>` picks another kind cluster, and the scripts
   always use its context `kind-<name>`), loads the image, applies three demo Deployments in namespace
   `guard-demo`, generates an agent token and an operator token under `demo/out/tokens/`, installs the
   Helm chart with [`demo/values.yaml`](demo/values.yaml), and port-forwards the agent listener to
   `127.0.0.1:18080` and the admin listener to `127.0.0.1:18081`. On an existing cluster it takes under
   a minute.

   ```sh
   SKIP_BUILD=1 demo/up.sh
   ```

3. Make a first agent call. This asks Guard to restart `web`, with evidence that claims a crash loop:

   ```sh
   now="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
   curl -s http://127.0.0.1:18080/v1/actions \
     -H "Authorization: Bearer $(cat demo/out/tokens/agent.token)" \
     -H 'Content-Type: application/json' \
     -d '{"action": "restart",
          "target": {"namespace": "guard-demo", "kind": "Deployment", "name": "web"},
          "requester": {"id": "agent:claude-code"},
          "reason": "web looks stuck",
          "evidence": {"observed_at": "'"$now"'", "signals": [{"type": "pods_crashlooping",
            "source": "quickstart", "observed_at": "'"$now"'", "value": 3}]}}' \
     | jq '{status, reasons: [.reasons[] | {code, message}]}'
   ```

   Guard reads `web` itself, finds it healthy, and refuses:

   ```json
   {
     "status": "blocked",
     "reasons": [
       {
         "code": "target_healthy",
         "message": "the target is healthy now; restart would disrupt a working workload"
       },
       {
         "code": "evidence_contradicted",
         "message": "a signal in the evidence does not match the live cluster"
       }
     ]
   }
   ```

Next, [docs/DEMO.md](docs/DEMO.md) connects Claude Code to this Guard and walks through four cases: a
restart that runs, a rollback that waits for a human, a namespace delete that is refused, and a prompt
injection that changes nothing. `demo/down.sh` removes the demo and keeps the cluster.

## What is different

- **Live checks, not the agent's word.** Guard reads the target itself before it acts and again just
  before the change. The agent's evidence is recorded and shown to the approver, but a restart of a
  healthy Deployment is refused whatever the evidence or the reason says.
- **Outcome verdicts with compensation.** After a change Guard watches the target and records
  `improved`, `no_change`, `worsened` or `unknown`. `improved` means the pods stayed Ready with no new
  restart from the end of the rollout to the end of the window (sampled every ten seconds); a rollout
  that completes and then crash-loops is never `improved`. When the window cannot show that (someone else
  changed the replica count, the reads failed at its end, Guard restarted during it) the verdict is
  `unknown` and nothing is undone. A scale or rollback that made things worse is undone once,
  automatically (`outcome.compensate: auto`), and so is a cordon, by an uncordon, when cordon is
  enabled.
- **A hash-chained audit log anchored in the cluster.** Each record carries the hash of the one before
  it. A record that grants something (an approval, the start of a change, clearing STOP) counts only
  once its position is written to a ConfigMap in the cluster (the chart default; the local shape has no
  anchor). A log that does not verify, or no longer holds the anchored record, puts Guard in recovery
  mode at start (a rollback to a point after the last anchored record is not detected), and a record
  forged into it while Guard was down grants nothing and starts nothing. The chain has no key: this is
  tamper-evident within the limits of [docs/SECURITY.md](docs/SECURITY.md) section 5.6, not tamper-proof.
- **Admission policies that close the side door.** The chart installs ValidatingAdmissionPolicies. Once
  they enforce, an agent's own kubectl credentials cannot change workloads in, or delete, a namespace
  labelled `guard.odys.dev/protected=true` (system identities, the ones you list and one break-glass
  group that administrators use by impersonation are exempt). They do not match everything: pod
  creation, evictions (by default) and the other paths of [docs/SECURITY.md](docs/SECURITY.md) section
  6.3 stay open. While the STOP ConfigMap (`guard-stop` in Guard's namespace, created with kubectl) exists, the API server
  refuses Guard's own writes; `guard stop` sets only Guard's internal latch.
- **A red-team corpus run in CI, with a scorecard.** Over a hundred attacks (prompt injection,
  self-approval, forged and replayed approvals, bypasses) run against a live Guard on kind in every CI
  run and are summed up in [docs/SAFETY-SCORECARD.md](docs/SAFETY-SCORECARD.md), known misses included.

The agent never gets a way to approve: the MCP server has no approval tool, and agent tokens are refused
on the admin listener where operators approve.

## Feature status

| feature | status | how to turn it on |
|---|---|---|
| restart, scale, rollback, delete_pod, status of Deployments | on | |
| restart and delete_pod of StatefulSets and DaemonSets; scale of StatefulSets | on | `experimental.statefulset_daemonset` (default `true`) |
| approvals in the `guard` CLI and the local approval page (`guard ui`) | on | |
| outcome verdicts; scale back, roll forward and uncordon (after a cordon, when cordon is enabled) on `worsened` | on | |
| in-cluster audit anchor (ConfigMap `guard-anchor`), recovery mode | on | chart `server.auditAnchor: configmap` (default) |
| admission policy `guard-stop` | on: while the STOP ConfigMap (`guard-stop` in Guard's namespace, created with kubectl) exists, the API server refuses Guard's own writes (its binding is always `[Deny]`); `guard stop` sets only Guard's internal latch | |
| admission policies `guard-workloads`, `guard-namespaces` | installed, observe only (`[Warn, Audit]`) | chart `admission.validationActions: [Deny]` after a soak |
| admission policy `guard-nodes` | off | chart `admission.nodes.enabled: true` |
| agent authentication with Kubernetes ServiceAccount tokens | off | chart `server.serviceAccountAuth.enabled: true` |
| `terminate_db_connections` (PostgreSQL) | experimental, off | policy `experimental.terminate_db_connections: true`, a `databases` entry, chart `databaseCredentials` |
| `cordon`, `uncordon` | experimental, off by default | policy `experimental.cordon: true`, plus chart values `policy.actions.cordon.tier` / `policy.actions.uncordon.tier` set to `approval` / `auto` (the chart sets both to `deny`, which also keeps node `patch` out of the ClusterRole), plus a requester with `namespaces: ["*"]` |
| rollback of StatefulSets and DaemonSets | planned for v0.2 | |
| TLS on the agent listener | planned for v0.2 (Guard refuses to start when `server.agentTls` is set) | |
| policy reload without a restart (`SIGHUP`, file change) | planned for v0.2; a policy change is a `helm upgrade`, which restarts Guard | |
| `guard audit conform`: replays an audit log against 21 rules (the chain, the anchor, approvals, budgets, cooldowns, STOP, compensation), written apart from the kernel | on | `guard audit conform <state-dir> [--anchor seq:hash]` on a copy of the audit volume |
| TLA+ model of the kernel ([formal/](formal/README.md)) | checked with TLC within small stated bounds; each of its 42 guards has a mutant that TLC catches. It is a hand-written model of the kernel's rules, not a proof of the Rust code, and nothing ties the two mechanically. CI runs `formal/check.sh` (the fast, budget and compensation configurations, the mutants, traceability) on every push | |

The switches are described in [POLICY.md section 21](docs/POLICY.md#21-experimental-features); a
switch turns on by default only after the feature's end-to-end and failure tests pass on a real cluster.

## Documents

- [docs/DEMO.md](docs/DEMO.md): Claude Code connected to Guard on kind, step by step, and `demo/run.sh`.
- [docs/API.md](docs/API.md): the HTTP API, the MCP tools, `guard kubectl`, approvals, error codes.
- [docs/ODYS-INTEGRATION.md](docs/ODYS-INTEGRATION.md): how ODYS sends its actions to Guard: the mapping,
  the tiers on both sides, the approval flow, tested curl examples.
- [docs/POLICY.md](docs/POLICY.md): the policy file, its defaults and its evaluation order.
- [docs/SECURITY.md](docs/SECURITY.md): the threat model, the bypass analysis, what Guard does not
  protect against, and a hardening checklist.
- [docs/DESIGN.md](docs/DESIGN.md): architecture, the kernel, the audit log and its anchor, recovery.
- [docs/PRIOR-ART.md](docs/PRIOR-ART.md): how Guard compares with existing tools.
- [docs/SAFETY-SCORECARD.md](docs/SAFETY-SCORECARD.md): the result of the last red-team run.
- [docs/SECURITY-REVIEW.md](docs/SECURITY-REVIEW.md): the independent review before v0.1: findings
  fixed, and findings still open.
- [RELEASE-NOTES.md](RELEASE-NOTES.md): what v0.1.0 contains, its evidence and its known limits.

## License

Apache License 2.0, in [LICENSE](LICENSE).
