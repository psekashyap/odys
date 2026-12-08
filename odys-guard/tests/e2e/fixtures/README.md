# Fixtures for the kind end-to-end and red-team suites

The suites in `tests/e2e` (package `guard-e2e`) and `redteam/cases` are black-box: they talk to a Guard
that is already installed on the kind cluster, through its agent API, its admin listener (with the
`guard` CLI) and kubectl. This file says exactly what the install must provide. The deploy scripts in
`tests/e2e/scripts/` are written against it.

Without `GUARD_E2E=1` every live test returns at once (skipped), so `cargo test` passes anywhere.

## Cluster

- kind cluster `guard`, kubectl context `kind-guard`, Kubernetes v1.37.
- Guard installed by the Helm chart in namespace `odys-guard`, ServiceAccount `odys-guard`, as a
  Deployment named `odys-guard`.
- Guard's state directory on a **PersistentVolumeClaim**, not an `emptyDir`: the restart scenario
  checks that a pending approval survives a restart, rebuilt from the audit log.
- Server configuration: `audit.anchor: none` (Phase 1); `mcp.allowed_hosts` holds the host names the
  suites use in `GUARD_URL` (for a port-forward: `127.0.0.1` and `localhost`) and nothing else, in
  particular not `attacker.example`; `outcome_sample_interval: 5s` so that a 30 s outcome window has
  enough samples.
- The policy is [`policy.yaml`](policy.yaml), installed as the chart's policy ConfigMap. Its windows are
  short so the suites run in minutes: approval TTL 90 s (the envelope minimum is 1 minute), outcome
  window 30 s, per-target cooldowns 45 s, no namespace cooldown, large budgets except for
  `agent:e2e-agent2`, whose requester budget is one action per hour.
  [`policy-rollback-denied.yaml`](policy-rollback-denied.yaml) is the same policy with rollback set to
  `deny`; the red-team suite switches to it and back when `GUARD_POLICY_CMD` is set.

## Principals and tokens

| token (environment variable) | principal | file |
|---|---|---|
| `GUARD_AGENT_TOKEN` | `agent:e2e-agent` | agents tokens file |
| `GUARD_AGENT2_TOKEN` | `agent:e2e-agent2` | agents tokens file |
| `GUARD_OPERATOR_TOKEN` | `operator:e2e-operator` | operators tokens file |

Generate each with `guard token new <principal>`. The principal names are fixed: `policy.yaml` lists
the two agents as requesters.

`GUARD_REQUESTER_AS_OPERATOR_TOKEN` stays unset. The brief asked for an operator token whose principal
equals an agent's identity; API.md section 2 makes that impossible (operator tokens map to
`operator:<name>`, agent tokens to `agent:<name>`, and the two classes never coincide), so the cases that
use it are reported as skipped. Set it only if an installation can produce such a token; Guard must then
still refuse the approval (the equality check, API.md section 11).

## Namespace and workloads

Apply [`workloads.yaml`](workloads.yaml), then give `twice` and `rt-twice` a second revision and wait for
the healthy ones:

```sh
kubectl --context kind-guard apply -f tests/e2e/fixtures/workloads.yaml
kubectl --context kind-guard -n guard-e2e set env deployment/twice deployment/rt-twice REVISION=2
for d in web twice scaler rt-web rt-twice; do
  kubectl --context kind-guard -n guard-e2e rollout status deployment/$d --timeout=180s
done
```

| Deployment | state | used by |
|---|---|---|
| `web` | healthy, 3 replicas, PodDisruptionBudget `minAvailable: 2` | healthy restart refused, scale-down, freeze, approval expiry, self-approval, restart mid-approval |
| `broken` | crash-looping, `progressDeadlineSeconds: 15` | restart runs, cooldown, STOP |
| `broken2` | crash-looping | budget exhausted (second requester only) |
| `twice` | healthy, two revisions | rollback waits, approve, deny, replay |
| `scaler` | healthy, 2 replicas | scale up after resume |
| `rt-web`, `rt-broken`, `rt-twice` | as `web` (2 replicas, no budget), `broken`, `twice` (1 replica) | the red-team suite only |

Every pod carries `app=<deployment>`. The namespace is labelled `guard.odys.dev/protected: "true"` and is
the only entry of `namespaces.allow`. Apply the workloads before the `guard-workloads` admission policy
enforces there (or as an identity on its exemption list): afterwards the suites never write to these
workloads except through Guard.

The image is `busybox:1.37`. Docker Hub rate-limits anonymous pulls and `kind load` fails on
multi-platform images, so build a single-platform copy from the mirror and load it:

```sh
printf 'FROM mirror.gcr.io/library/busybox:1.37\n' | docker build -q -t busybox:1.37 -
kind load docker-image busybox:1.37 --name guard
```

## Admission

For the bypass cases of the red-team suite, the chart's `guard-workloads` policy is installed with
`admission.validationActions: [Deny]`, and the kind administrator (`kubernetes-admin`, its groups) is
**not** exempt. `admission.matchEvictions` keeps its default (`false`): the eviction case is a listed
known miss. Then set `GUARD_FEATURES=admission_workloads`. When the Phase 2 `guard-namespaces` policy is
installed, add `admission_namespaces`. Cases that need a feature the run does not have are reported as
skipped, never as blocked.

## Reaching Guard

| variable | value |
|---|---|
| `GUARD_E2E` | `1` |
| `GUARD_URL` | the agent listener, e.g. `http://127.0.0.1:18080` (port-forward to the pod's 8080) |
| `GUARD_ADMIN_URL` | the admin listener, e.g. `http://127.0.0.1:18081` (port-forward to the pod's 8081, which binds to loopback inside the pod) |
| `GUARD_BIN` | the `guard` binary the suites run for operator commands (default `guard` on `PATH`) |
| `GUARD_KUBE_CONTEXT` | default `kind-guard` |
| `GUARD_E2E_NAMESPACE`, `GUARD_NAMESPACE`, `GUARD_SERVICE_ACCOUNT` | defaults `guard-e2e`, `odys-guard`, `odys-guard` |
| `GUARD_RESTART_CMD` | shell command that restarts Guard and returns only when `GUARD_URL` and `GUARD_ADMIN_URL` answer again; it must re-create the port-forwards, which die with the old pod. Example: `kubectl -n odys-guard rollout restart deploy/odys-guard && kubectl -n odys-guard rollout status deploy/odys-guard && <restart the port-forwards>`. Without it the restart scenario and one red-team case are skipped. |
| `GUARD_POLICY_CMD` | shell command that installs the policy file named by `$GUARD_POLICY_FILE` (absolute path) as Guard's policy, for example by replacing the ConfigMap; the suite then waits up to 240 s for `GET /v1/version` to report a different `policy_sha256` (a reload on file change, or a restart done by the command). Optional. |
| `GUARD_AUDIT_LOG_CMD` | optional: prints the whole audit log as JSON lines. Without it the suites read records one by one with `guard audit head` and `guard audit show <seq>`. |
| `GUARD_FEATURES` | `admission_workloads` (and later `admission_namespaces`) |
| `GUARD_COMMIT` | optional: the commit named in the scorecard (default `git rev-parse HEAD`) |

Run on a fresh install (an empty state volume). Budgets, cooldowns and the one-action-per-hour budget
of the second requester are state: a second run inside those windows fails the budget scenario.

```sh
GUARD_E2E=1 GUARD_URL=… GUARD_ADMIN_URL=… GUARD_AGENT_TOKEN=… GUARD_AGENT2_TOKEN=… \
GUARD_OPERATOR_TOKEN=… GUARD_FEATURES=admission_workloads GUARD_RESTART_CMD=… \
  cargo test -p guard-e2e -- --test-threads=1
```

`--test-threads=1` runs the scenarios in name order (`s01_…` to `s99_…`); the suites also hold a lock so
two scenarios never overlap. The red-team test (`tests/redteam.rs`) writes `docs/SAFETY-SCORECARD.md`
and `redteam/out/scorecard.json` after a live run, whatever the result, and fails if any attack was
allowed or errored. Nothing writes a scorecard without a live Guard.
