# Local environment

ODYS runs its fault scenarios on disposable Kubernetes clusters that it creates and owns on your machine: one or more
[kind](https://kind.sigs.k8s.io/) clusters, each with its own kubeconfig, caps, writer lock, STOP latch, Prometheus
port and Factory store (its own store writer lock, F06 image records and run directories). It never reads or writes `~/.kube/config` and never addresses a cluster it did not create.

> **Status.** The commands and their refusals are covered by tests on a simulated Docker, kind and kubectl
> (`ops/factory/v2/tests/test_odys_spine.py`, `test_v2_local_env.py`, `tools/check/test_odys_cli.py`). They have not
> been exercised against a real container runtime in this repository's checks: see
> [Verification still to do](#verification-still-to-do).

## Commands

```bash
./odys setup                          # build THIS checkout: the arena executables, the runtime image, BUILD-MANIFEST.json
./odys up                             # one cluster (odys-local) with the Factory topology, caps and provider images
./odys up --clusters 3                # three clusters: odys-local, odys-local-2, odys-local-3
./odys run F03                        # one bounded Factory episode of F03 on cluster 0
./odys run --all --profile medium     # the 14 scenarios, one after the other, on medium-mixed worlds
./odys run IC-1 --cluster 2           # on cluster 2 (odys-local-3, Prometheus port 19094)
./odys status                         # build, policy, clusters (each with its store, STOP and writer lock), locks, host gate, what `run` would refuse on
./odys status --clusters              # each cluster as it is now (Docker, kind, kubectl; read-only) and its cost estimate
./odys stop                           # set the STOP latch of every cluster: a running episode stops and cleans up
./odys down                           # verify that odys created the cluster(s), then delete them
```

There is no approval step. `odys run` is the request: what protects the cluster and the host is checked by the Factory
before every episode (an ODYS-owned cluster, the caps, the guard and its ceilings, the host gate, STOP, the writer lock,
the seed lock and verified cleanup). The options `--authorize`, `--i-am-the-human-operator`, `--i-state` and
`--provider-opt-in` were removed and are usage errors (exit 64), as are the commands `odys local`, `odys lab` and
`odys plan`.

### `odys setup`

`./odys setup [--check] [--offline] [--models [PATH]] [--json]` installs the Mission Control dependencies and builds the
arena executables of this checkout (`CGO_ENABLED=0 -trimpath`, offline from the module cache) and the runtime image
`localhost/arena-runtime`, then writes `BUILD-MANIFEST.json` under `ODYS_BUILD_HOME` (default
`~/.local/state/odys/build`): the source revision (and whether the checkout was modified), the toolchain, the content
hash of every executable, the guard, runner and barrier hashes and the runtime image ID. `--models` also prepares the
model runtime, at PATH when given. `--check` only reports.

### `odys up`

`./odys up [--clusters N] [--cpus N] [--memory-gib N] [--max-pods N] [--min-free-disk-gib N] [--ttl-hours N]
[--no-observability] [--no-preload] [--json]`

For each of the N clusters (1 to 8, default 1):

| Cluster | Name | Home | Store | Prometheus port |
|---|---|---|---|---|
| 0 | `odys-local` | `ODYS_LOCAL_HOME` | `ODYS_FACTORY_STORE` | 19092 |
| i | `odys-local-<i+1>` | `ODYS_LOCAL_HOME/clusters/odys-local-<i+1>` | `ODYS_FACTORY_STORE/clusters/odys-local-<i+1>` | 19092 + i |

Clusters can run episodes at the same time, so none shares a store with another. The `STOP` file of
`ODYS_FACTORY_STORE` itself stops every cluster; each cluster's own home and store `STOP` stops that cluster. A store
that does not exist yet is created before anything is written under it.

1. Refuses before anything is created when there is no build manifest (`./odys setup`) or it names no runtime image.
   It also refuses when a cluster recorded by an earlier `up` beyond the N asked for still exists (it would no longer be
   reachable by `stop`, `status` and `down`: run `./odys down --cluster I` first), and when the caps of all N clusters
   added up (an existing cluster counted with its own caps) do not fit the container runtime's CPUs and memory less a
   1 GiB reserve. One cluster's caps fitting alone is not enough.
2. Checks, read-only: `docker`, `kind` and `kubectl` are on `PATH`, the runtime answers and has the CPUs and memory of
   the caps, the disk has the free space of the floor.
3. Writes a local session record, creates the cluster with the Factory's pinned three-node kind configuration (API
   server on `127.0.0.1`), caps the node containers (`docker update`) and reads the caps back, loads the build's runtime
   image and applies the telemetry stack.
4. Pulls the pinned provider images that Docker lacks (Kafka, RabbitMQ, MinIO, PostgreSQL, Redis, from
   `arena/internal/liveworld/deploy_cli.go`) and loads them on the nodes (`--no-preload` skips this).
5. Verifies ownership, the nodes, the caps and the ledger, and records the number of clusters in
   `ODYS_LOCAL_HOME/CLUSTERS.json` (what `stop`, `status` and `down` address).

The execution caps default to 9 CPUs, 14 GiB, 64 pods and 20 GiB of free disk. They are fixed for the life of a
cluster; to change them, run `down` first.

When `up` is interrupted: a first Ctrl-C, SIGTERM or SIGHUP is held until `kind create` returns, then stops the start; a
start that does not finish deletes the cluster again only when its own `kind create` returned 0. A failed or cut-short
`kind create` deletes nothing.

### `odys run`

`./odys run <SCENARIO>|--all [--profile small-sparse|medium|large-sparse|large-dense] [--mode auto|observe]
[--approve-high auto] [--plan-only] [--cluster I] [--kubectl PATH] [--modcache DIR] [--json]`

Each scenario is one Factory child process (`cli.py factory ... run --family S`) on cluster I with `KUBECONFIG` set to
that cluster's kubeconfig. The child re-verifies the cluster (ledger UID, live UID, topology, caps), the build and the
policy; discovers the cluster capacity (`ops/factory/v2/cluster_capacity.py`); sizes the world for the profile; reserves
a seed; admits the episode; runs it under the guard; and verifies its cleanup. F06 and IC-1 get their bad-deploy image
built offline, loaded on every node and verified first, at their own turn: if that fails, that scenario is reported
`REFUSED` and `--all` goes on with the next one.

| `--profile` | Scenario profile | World regime |
|---|---|---|
| `small-sparse` (default) | `small-sparse` | `small_sparse` |
| `medium` | `medium-mixed` | `medium_mixed` |
| `large-sparse` | `large-dense` (an upper bound) | `large_sparse` |
| `large-dense` | `large-dense` | `large_dense` |

`--mode` (default `observe`) and `--approve-high` reach the remediation side as `$ODYS_REMEDIATION_MODE` and `$ODYS_APPROVE_HIGH`; `ODYS_APPROVALS_DIR` and `ODYS_REMEDIATION_POLICY` (default `ops/factory/v2/policy/remediation-policy.json`), when set, are inherited.
A remediation decision waiting for a human is answered with `./odys approve <DECISION>`, `./odys deny <DECISION>` and
listed with `./odys pending` (`ops/factory/v2/governance.py`). `./odys approvals-root` prints the one approvals root they
share (`ODYS_APPROVALS_DIR`, else `<local home>/connector/approvals`), for example for `odys-brain-server --approvals`.

With `--all`, a scenario that is refused or not valid is reported and the next one runs; an unclean cleanup, a STOP or an
interruption ends the invocation. Exit status: 0 complete (or planned with `--plan-only`), 2 refused, 3 an episode
failed, 130 interrupted.

**F02** runs behind the executor's pre-injection gate (rule F02-MTA-1): B x A x stress < ceiling. B is the episode's own
healthy baseline, measured by the executor immediately before it injects. A starts at 6.43 (the largest amplification
ever sealed) and only rises with what this build measures on this cluster (`ops/factory/v2/rules/f02_screen.py`).
Nothing has to be recorded or approved first.

## Safety model

| Rule | How it is enforced |
|---|---|
| Only its own clusters | The names are `odys-local` and `odys-local-<2..8>`. `kubectl` always gets an explicit `--context`. |
| No other kubeconfig | kind and kubectl run with `KUBECONFIG` set to the cluster home's kubeconfig. |
| Ownership before any change | A cluster is used or deleted only when the ledger of this tool recorded its `kube-system` UID, the live UID matches and the API server listens on loopback. |
| Resource limits | CPU and memory are capped on the node containers and read back; pods are capped in the kubelet; the host gate is checked before every episode. |
| One writer per cluster | `up`, `down`, `rbac` and `run` take the cluster home's exclusive lock (`LOCAL.lock`). A second writer is refused, not queued. Seeds have their own lock. |
| STOP | `./odys stop` writes `<cluster home>/STOP`. While it exists nothing starts; the latch is bound into every plan, so a running episode stops and cleans up. `down` still works. Remove the file to continue. |
| Verified cleanup | Every episode ends with its namespace destroyed and verified; `down` refuses while an experiment namespace exists, then verifies that nothing remains. |
| Audit | Every change is appended to a hash-chained ledger, `<cluster home>/infra/LAB-<name>.events.jsonl`. |

The local session record (`<cluster home>/sessions/SESSION-<time>.json`, read-only, content-hashed) names the cluster,
its caps, its topology, the runtime image and an expiry (12 hours by default, at most 24). It is the Factory's proof that
ODYS created and owns the cluster. It is not an approval: running ODYS on a cluster it created is the consent.

## Where the state lives

| What | Where |
|---|---|
| Cluster homes | `ODYS_LOCAL_HOME` (default `$XDG_STATE_HOME/odys/local` or `~/.local/state/odys/local`), outside every checkout and store |
| Build | `ODYS_BUILD_HOME` (default `~/.local/state/odys/build`): `BUILD-MANIFEST.json`, `bin/` |
| Safety policy | `ops/factory/v2/policy/safety-policy.json` (ODYS-DEFAULT), or the file `ODYS_SAFETY_POLICY` names. Edit it to tighten a floor, the host gate or a wall-clock limit; a policy that drops an invariant, or sets a guard ceiling below the one compiled into the executor (which the executor could not enforce), is refused |
| Episodes | `ODYS_FACTORY_STORE` (default `~/factory-store`), created on first use |

```bash
kubectl --kubeconfig ~/.local/state/odys/local/kubeconfig --context kind-odys-local get nodes
```

## Seeds

A seed fixes a generated world. ODYS chooses them: each scenario has a stream of candidate seeds per cluster, derived
from the cluster UID, the scenario and an index before any world exists (`ops/factory/v2/campaign.py` `entry_seed`,
`ops/factory/v2/local_seeds.py`). `run` reserves the lowest unconsumed seed under the seed lock; it is consumed
immediately before anything starts and is never offered again. A plan that stops before anything was created releases
its seed.

## Installing the prerequisites

`./odys setup --check` lists each tool, the version found and what to do when one is missing.

- Linux (tested host: Ubuntu 24.04, x86_64): Docker Engine with your user in the `docker` group, kind 0.30 or newer,
  kubectl, Go (for `odys setup`).
- macOS: a container runtime (Docker Desktop, or Colima), `brew install kind kubectl go`, Python 3.12. Not yet
  verified.

The worlds are not a laptop workload: a `small-sparse` world needs about 7.5 CPUs, 10.9 GiB and 51 pods on top of the
cluster's own components.

## Verification still to do

1. On a Linux host with Docker: `./odys setup`, `./odys up --json` (every check `PASS`), `kubectl config
   current-context` unchanged, `./odys status`, `./odys down`, and `kind get clusters` / `docker ps -a` show nothing left.
2. `./odys up --clusters 2`: two clusters, ports 19092 and 19093, separate homes; `./odys stop --cluster 1` stops only
   the second.
3. `./odys run F03`, then `./odys run --all --profile small-sparse`: every scenario reaches the Factory runner; F06 and
   IC-1 build and load their bad-deploy image; the cleanup of each episode verifies.
