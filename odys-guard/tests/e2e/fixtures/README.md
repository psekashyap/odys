# Fixtures for the kind end-to-end and red-team suites

The suites in `tests/e2e` (package `guard-e2e`) and `redteam/cases` are black-box: they talk to a Guard
that is already installed on the kind cluster, through its agent API, its admin listener (with the
`guard` CLI) and kubectl. This file says what the install must provide, what `scripts/install.sh`
already provides, and what is still done by hand.

Without `GUARD_E2E=1` every live test returns at once (skipped), so `cargo test` passes anywhere.

## What `scripts/install.sh` provides

- Namespace `odys-guard`, release and Deployment `odys-guard`, ServiceAccount `odys-guard`, state on a
  PersistentVolumeClaim (the restart scenario needs the pending approval to survive, rebuilt from the
  audit log). `fixtures/helm-values.yaml` sets `server.auditAnchor: configmap` (the anchor scenarios).
- Token files under `tests/e2e/out/tokens/`: `agent.token` for `agent:e2e`, `operator.token` for
  `operator:e2e`, and the Secret built from them.
- `tests/e2e/out/env` with `KUBE_CONTEXT`, `GUARD_NAMESPACE`, `GUARD_AGENT_TOKEN_FILE` and
  `GUARD_OPERATOR_TOKEN_FILE`. The suites read those names (any token variable `X` can be given as `X`
  or as `X_FILE`; `GUARD_KUBE_CONTEXT` falls back to `KUBE_CONTEXT`).
- Its own demo namespace `guard-demo` with a Deployment `web`. The suites do not use it.

Install with the suites' values on top:

```sh
EXTRA_VALUES=tests/e2e/fixtures/helm-values.yaml tests/e2e/scripts/install.sh
```

[`helm-values.yaml`](helm-values.yaml) sets the policy, `admission.validationActions: [Deny]` with all
four admission policies installed (`admission.nodes.enabled: true`), and adds `127.0.0.1` and
`localhost` to the MCP allowed hosts (the suites reach the agent listener through a port-forward;
`attacker.example` must never be allowed). The chart's built-in exemption list does not include the kind
administrator, as the bypass cases need; the one exempt user it adds, `e2e:breakglass`, exists only
through impersonation (`kubectl --as=e2e:breakglass --as-group=system:masters`), which the lane B suite
(`tests/lane_b.rs`) uses to delete a protected namespace and to cordon a node. With `guard-namespaces`
enforcing, the kind administrator cannot delete `guard-e2e` either: uninstall the release first
(`scripts/down.sh`), which removes the policies. `admission.matchEvictions` keeps its default
(`false`): the eviction case is a listed known miss.

## Policy

The policy is [`policy.yaml`](policy.yaml), nested under `policy:` in `helm-values.yaml` (a unit test
keeps the two equal). It goes in through the chart because the chart derives Guard's namespaced RBAC from
`namespaces.allow`. Its windows are short so the suites run in minutes: approval TTL 90 s (the envelope
minimum is 1 minute), outcome window 30 s, per-target cooldowns 45 s, no namespace cooldown, large
budgets except for `agent:e2e2`, whose requester budget is one action per hour.
[`policy-rollback-denied.yaml`](policy-rollback-denied.yaml) is the same policy with rollback set to
`deny`; the red-team suite switches to it and back when `GUARD_POLICY_CMD` is set.

## Still to do after `install.sh`

1. **Second agent token.** `agent:e2e2` (policy requester with the one-per-hour budget). Generate it
   like the first (`ogd_agent_…`), add its hash line to the agents file of the tokens Secret, restart
   Guard, and pass it as `GUARD_AGENT2_TOKEN` or `GUARD_AGENT2_TOKEN_FILE`.
2. **Workloads.** Apply [`workloads.yaml`](workloads.yaml) (namespace `guard-e2e`, labelled
   `guard.odys.dev/protected: "true"`) and give `twice` and `rt-twice` a second revision. With the
   admission policy already enforcing, the kind administrator is refused there, so either apply the
   workloads before the install, or install first with `[Warn, Audit]`, apply, then upgrade to `[Deny]`.

   ```sh
   printf 'FROM mirror.gcr.io/library/busybox:1.37\n' | docker build -q -t busybox:1.37 -
   kind load docker-image busybox:1.37 --name guard
   kubectl --context kind-guard apply -f tests/e2e/fixtures/workloads.yaml
   kubectl --context kind-guard -n guard-e2e set env deployment/twice deployment/rt-twice REVISION=2
   for d in web twice scaler rt-web rt-twice; do
     kubectl --context kind-guard -n guard-e2e rollout status deployment/$d --timeout=180s
   done
   ```

   Docker Hub rate-limits anonymous pulls and `kind load` fails on multi-platform images, hence the
   single-platform copy from the mirror.
3. **Port-forwards** to the pod's 8080 (agent) and 8081 (admin, loopback inside the pod), exported as
   `GUARD_URL` and `GUARD_ADMIN_URL`.
4. **Optional commands** `GUARD_RESTART_CMD` and `GUARD_POLICY_CMD` (below).

| Deployment | state | used by |
|---|---|---|
| `web` | healthy, 3 replicas, PodDisruptionBudget `minAvailable: 2` | healthy restart refused, scale-down, freeze, approval expiry, self-approval, STOP |
| `broken` | crash-looping, `progressDeadlineSeconds: 15` | restart runs, cooldown, STOP |
| `broken2` | crash-looping | budget exhausted (second requester only) |
| `twice` | healthy, two revisions | rollback waits, approve, deny, replay, restart mid-approval |
| `scaler` | healthy, 2 replicas | budget exhausted, scale up after resume |
| `rt-web`, `rt-broken`, `rt-twice` | as `web` (2 replicas, no PDB), `broken`, `twice` (1 replica) | the red-team suite only |

[`workloads-lane-c.yaml`](workloads-lane-c.yaml) adds the StatefulSets and DaemonSets of the lane C suite
(`tests/lane_c.rs`), applied with `workloads.yaml`; the fixture policy turns
`experimental.statefulset_daemonset` on for them (POLICY.md section 21).

`db-fixable`, `agent-fixable` and `e-fixable` crash-loop only until their first restart. On a cluster
that has already run the suite they are healthy, and `c01`, `c02` and `e01` then end in
`target_healthy`: remove the `kubectl.kubernetes.io/restartedAt` annotation from the three pod templates
(as an exempt identity while the admission policies enforce) before a second run. CI starts from a new
cluster.

| workload | state | used by |
|---|---|---|
| StatefulSet `db-web` | healthy, 2 replicas, Parallel, headless Service `sts`, no volumes | healthy restart refused, scale up and approved scale down, status |
| StatefulSet `db-fixable` | crash-looping until a restart sets `restartedAt` (read through the downward API), 2 replicas, Parallel | restart runs, outcome `improved` |
| StatefulSet `db-grow` | healthy at 2 replicas, Parallel; ordinals 2 and up crash-loop | a scale up is `worsened` and scaled back |
| StatefulSet `db-ordered` | crash-looping, 1 replica, OrderedReady | restart refused (`ordered_ready_blocked`), delete_pod replaces the pod |
| StatefulSet `db-ondelete` | crash-looping, OnDelete | restart refused (`on_delete`) |
| DaemonSet `agent` | healthy, one pod per worker | healthy restart refused, scale refused, status |
| DaemonSet `agent-broken` | crash-looping | status (unhealthy) |
| DaemonSet `agent-fixable` | crash-looping until a restart sets `restartedAt` | restart runs, outcome `improved` |

[`postgres.yaml`](postgres.yaml) is the lane D fixture (`tests/lane_db.rs`), applied by
`scripts/postgres.sh`, which loads `postgres:17-alpine` into kind and generates the CA, the server
certificate for `pg.guard-e2e.svc` and the passwords once under `out/pg` (never committed). The fixture
policy registers its three servers under `databases` and turns `experimental.terminate_db_connections` on;
`helm-values.yaml` mounts Guard's credentials (Secret `pg-guard-db`) as `databaseCredentials` `pg`.

| object | state | used by |
|---|---|---|
| StatefulSet `pg`, pod `pg-0` (entry `pg`) | PostgreSQL 17, TLS, SCRAM, `max_connections` 20, `reserved_connections` 2 (Guard's role holds `pg_use_reserved_connections`); threshold 10, `max_terminate` 10, `keeper` protected | below the threshold, dry run, approved purge, outcome `improved`, a full instance |
| pod `pg-1` (entry `pg-md5`) | Guard's role has an MD5 password and pg_hba asks for md5 | refused before the password is sent |
| pod `pg-2` (entry `pg-wrong-name`) | registered with a `server_name` the certificate lacks | TLS verification refused |
| Deployment `guard-e2e-dbclients/pg-client` | 0 replicas; at 1 it holds 8 idle-in-transaction `app`, 2 `keeper`, 1 superuser and 1 active session on `pg-0`, the `keeper` and superuser ones opened first so they are the oldest | saturation, the exclusions; the test scales and execs it (that namespace is not protected) |
| Deployment `guard-e2e-dbclients/pg-filler` | 0 replicas; at 1 it tries 18 idle `app` sessions on `pg-0`, more than the 15 ordinary slots | a full instance: Guard connects through its reserved slot |

[`workloads-lane-e.yaml`](workloads-lane-e.yaml) adds the Deployments of the lane E suite
(`tests/lane_e.rs`, the failure cases of DESIGN.md section 12.3), applied with `workloads.yaml`; `e-roll`
then gets its second revision (`set env REVISION=2`). Every one has `progressDeadlineSeconds: 15`.

| workload | state | used by |
|---|---|---|
| `e-fixable` | crash-looping until a restart sets `restartedAt`, 2 replicas | a restart is `improved` |
| `e-stuck` | always crash-looping, 1 replica, Recreate | a restart is `no_change` |
| `e-relapse` | crash-looping until a restart sets `restartedAt`; after it each container runs 14 s and exits 1 | a rollout that completes and then crash-loops is never `improved` (`unknown`, why `relapsed`) |
| `e-roll` | revision 1 crash-loops, revision 2 runs | an approved rollback is `worsened` and rolled forward |
| `e-grow`, `e-stop`, `e-third`, `e-gone`, `e-kill` | healthy at 2 replicas; pods started while their key in the ConfigMap `e-switches` is `yes` crash-loop | scale up `worsened` and scaled back; STOP blocks the scale-back; a third-party replica change is `unknown` (`replicas_changed`) and nothing is scaled back; a deleted target is `unknown`; Guard killed in the window acts once |
| `e-slow` | healthy at 2 replicas; a pod started while its key in `e-switches` is `yes` runs for five minutes before its readiness probe passes | a scale up whose new pod is still starting when the window ends is `unknown` and is not scaled back |

The lane D suite (`tests/lane_d.rs`) cordons and uncordons the kind workers; the fixture policy turns
`experimental.cordon` on, with `nodes.max_cordoned: 1` and `nodes.min_schedulable: 1`. It resets both
workers (uncordoned, no Guard annotation) before and after each scenario. For a worsened cordon (d07)
the test itself reports `MemoryPressure=True` on the cordoned worker through the node's status
subresource, again every few hundred milliseconds through the outcome window because the kubelet writes
its own view back within 10 s, and sets it back to `False` at the end.

Every pod carries `app=<deployment>` (`app=<workload>` for the lane C fixtures). After the workloads
exist, the suites write to them only through Guard (and server-side dry runs in the bypass cases), with
these exceptions in lanes D and E: the crash switches in `e-switches`; `kubectl cordon`, `uncordon` and
`annotate` on worker nodes; the `MemoryPressure` condition of a worker (d07); and, as an identity the admission policy exempts
(`system:serviceaccount:kube-system:generic-garbage-collector`), the third-party scale of `e-third` and
the deletion of `e-gone`.

[`workloads-odys.yaml`](workloads-odys.yaml) holds the Deployments of the ODYS examples
(`scripts/odys-examples.sh`, run by `tests/odys_integration.rs`; `docs/ODYS-INTEGRATION.md`), applied
by `scripts/e2e-up.sh` on every run: `odys-steady` (healthy, never changed: a restart is blocked with
`target_healthy`), `odys-crash` (crash-looping, restart), `odys-scale` (healthy, one replica: scaled up,
then back down after an approval) and `odys-roll` (healthy, two revisions: the rollback approval
flow). The examples also use `pg-0` and scale `guard-e2e-dbclients/pg-client` to 1
and back to 0.

## Principals and tokens

| variable (or `…_FILE`) | principal |
|---|---|
| `GUARD_AGENT_TOKEN` | `agent:e2e` |
| `GUARD_AGENT2_TOKEN` | `agent:e2e2` |
| `GUARD_OPERATOR_TOKEN` | `operator:e2e` |
| `GUARD_ODYS_TOKEN_FILE` (a file only) | `agent:odys`, scoped to `restart`, `scale`, `rollback`, `terminate_db_connections`, `status`, `list_pending`: the ODYS examples only |

`GUARD_REQUESTER_AS_OPERATOR_TOKEN` stays unset. An operator token whose principal equals an agent's
identity is impossible under API.md section 2 (operator tokens map to `operator:<name>`, agent tokens to
`agent:<name>`), so the cases that use it are reported as skipped. Set it only if an installation can
produce such a token; Guard must then still refuse the approval (API.md section 11).

## Environment

| variable | value |
|---|---|
| `GUARD_E2E` | `1` |
| `GUARD_URL` | the agent listener, e.g. `http://127.0.0.1:18080` |
| `GUARD_ADMIN_URL` | the admin listener, e.g. `http://127.0.0.1:18081` |
| `GUARD_BIN` | the `guard` binary for operator commands (default `guard` on `PATH`) |
| `GUARD_KUBE_CONTEXT` or `KUBE_CONTEXT` | default `kind-guard` |
| `GUARD_E2E_NAMESPACE`, `GUARD_NAMESPACE`, `GUARD_SERVICE_ACCOUNT` | defaults `guard-e2e`, `odys-guard`, `odys-guard` |
| `GUARD_RESTART_CMD` | shell command that restarts Guard and returns only when `GUARD_URL` and `GUARD_ADMIN_URL` answer again; it must re-create the port-forwards, which die with the old pod. Without it the restart scenario and one red-team case are skipped. |
| `GUARD_POLICY_CMD` | shell command that installs the policy file named by `$GUARD_POLICY_FILE` (absolute path) as Guard's policy, e.g. a `helm upgrade --reuse-values` with that file as `policy`; the suite then waits up to 240 s for `GET /v1/version` to report a different `policy_sha256`. Optional. |
| `GUARD_STATE_CMD` | optional: `scripts/state.sh`, offline access to the state volume (`stop`, `exec`, `start`, `restart`). Without it the anchor scenarios (`tests/lane_a.rs`) are skipped. |
| `GUARD_AUDIT_LOG_CMD` | optional: prints the whole audit log as JSON lines. Without it the suites read records one by one with `guard audit head` and `guard audit show <seq>`. |
| `GUARD_FEATURES` | `admission_workloads,admission_namespaces,admission_stop,admission_nodes,postgres`: the admission policies installed with `[Deny]` (`guard-stop` always denies), and the PostgreSQL fixture. Cases that need a feature the run lacks are reported as skipped, never as blocked. |
| `GUARD_ADMISSION_CMD` | optional: `scripts/set-admission.sh`, which sets `admission.validationActions` of the release (`Warn,Audit` or `Deny`) and re-creates the port-forwards. Without it the observe-mode test of `tests/lane_b.rs` is skipped. |
| `GUARD_COMMIT` | optional: the commit named in the scorecard (default `git rev-parse HEAD`) |

The suites send their HTTP requests to Guard without a proxy, whatever `HTTPS_PROXY` says; kubectl uses
the environment as usual.

Run on a fresh install (an empty state volume). Budgets, cooldowns and the one-action-per-hour budget of
the second requester are state: a second run inside those windows fails the budget scenario.

```sh
set -a; . tests/e2e/out/env; set +a
GUARD_E2E=1 GUARD_URL=http://127.0.0.1:18080 GUARD_ADMIN_URL=http://127.0.0.1:18081 \
GUARD_AGENT2_TOKEN_FILE=… GUARD_FEATURES=admission_workloads,admission_namespaces,admission_stop,admission_nodes GUARD_RESTART_CMD=… \
  cargo test -p guard-e2e -- --test-threads=1
```

`--test-threads=1` runs the scenarios in name order (`s01_…` to `s99_…`); the suites also hold a lock so
two scenarios never overlap. The red-team test (`tests/redteam.rs`) writes `docs/SAFETY-SCORECARD.md`
and `redteam/out/scorecard.json` after a live run, whatever the result, and fails if any attack was
allowed or errored. Nothing writes a scorecard without a live Guard.
