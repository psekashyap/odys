# Local environment

`./odys local` manages one disposable Kubernetes cluster on your workstation: a [kind](https://kind.sigs.k8s.io/)
cluster named `odys-local` that ODYS creates, bounds, records and deletes. It needs no approval record and asks no
question. This page covers what it does, how to install its prerequisites on Linux and macOS, its limits, and what
does not work yet.

> **State of this feature.** The cluster lifecycle (`up`, `status`, `down`) is implemented and tested against a
> simulated container runtime. It has not yet been run against a real Docker daemon, on Linux or on macOS; the
> [verification steps](#verification-still-to-do) are listed below. `./odys local run` plans a scenario, including
> its seed, and then stops: no fault scenario can be started from this repository yet, and the command reports why.
> Its output always begins `PLAN ONLY, NO EPISODE EXECUTED`.

## Commands

```bash
./odys setup --check        # shows whether docker, kind and kubectl are present
./odys local up             # create the cluster, cap it, install the telemetry stack, issue a local session
./odys local status         # what exists, who owns it, the limits in force
./odys local run F03        # plan one scenario: a seed is chosen and recorded for you; then the blockers
./odys local run F03 --seed 588   # plan it on the world of a seed you name
./odys local run --all      # plan all 14, each with its own seed, as one campaign
./odys local down           # verify ownership, then delete the cluster
```

To prepare the remediation connector's permissions on this cluster, give an ADOPTED remediation policy (`odys policy
adopt`) and its pinned `content_sha256`:

```bash
./odys local rbac --policy ADOPTED.json --policy-sha256 SHA256
```

`rbac` applies exactly the least-privilege RBAC that the policy renders (`odys policy check --rbac-out` shows the same
manifest) to the service account `odys-connector/odys-remediation-connector`. It refuses a policy that does not load
under the pinned sha256, a cluster this tool does not own, an expired session, STOP, the namespace it reserves for that
service account and a namespace that does not exist. Running it twice changes nothing. It then asks the cluster, as
that service account, for every verb the policy grants (each must be allowed) and for a fixed set that must be denied
(cluster-wide wildcards, `kube-system`, secrets, `pods/exec`, deletes, pod creation, role bindings); any difference
reports `NOT_VERIFIED`, exit 2. The executor stays off and the mode stays OBSERVE.

The defaults (4 CPUs, 8 GiB, 60 pods, 10 GiB free disk) suit a laptop and hold no scenario world. `status` and `run`
state whether the smallest generated world fits in the caps after what the cluster itself takes (control plane,
kube-system, storage and observability pods, node memory beyond requests, image disk; partly estimated). A profile that
fits, for a host whose container runtime has at least 9 CPUs and 15 GiB:

```bash
./odys local up --cpus 9 --memory-gib 14 --max-pods 64 --min-free-disk-gib 20
```

With such a session `run` no longer lists `WORLD_SIZE`; the release, admission and calibration blockers still hold, and
Factory admission measures the cluster and the host again before any episode.

Every command takes `--json` and then prints exactly one JSON document on standard output, also when it refuses.

| Exit status | Meaning |
|---|---|
| 0 | done |
| 2 | refused by a safety rule or a precondition (the message says which, and what to do) |
| 3 | a prerequisite is missing: a tool, or a container runtime that does not answer |
| 5 | blocked: the capability is not available in this checkout (`local run`, today) |
| 9 | a host hold file exists (`local up` only) |
| 64 | usage error |

`up` takes `--cpus N` (2 to 16, default 4), `--memory-gib N` (4 to 32, default 8), `--max-pods N` (20 to 110,
default 60), `--min-free-disk-gib N` (default 10), `--ttl-hours N` (1 to 24, default 12) and `--no-observability`.
`run` takes `--seed N` (a whole number from 0 to 2^63-1, with one scenario) and `--reuse-seed`.

`--min-free-disk-gib` is the local profile's own check before a cluster is created. It is neither of the Factory's
two disk floors, the host gate (6 GiB in a newly derived candidate profile) and the runtime guard (12 GiB), which apply
to Factory launches and episodes ([SAFETY.md](SAFETY.md#the-two-disk-floors)).

## What `up` does

1. Checks, read-only: `docker`, `kind` and `kubectl` are on `PATH`; the container runtime answers; it has at least
   the CPUs and the memory of the limits (plus 1 GiB); the disk has the free space of the floor.
2. Writes a **local session record** under the local home (see below).
3. Creates a one-node kind cluster on the node image the repository pins, with the API server on `127.0.0.1` and the
   pod cap in the kubelet configuration.
4. Caps the node container with `docker update --cpus --memory --memory-swap` and reads the caps back. If the cluster
   cannot be recorded or capped, it is deleted again, under the rules of the next section.
5. Applies the telemetry stack (`infra/arena-observability`: one Prometheus) and waits for it.
6. Verifies ownership, the node, the caps, the pod cap and the ledger, and reports each check.

Running `up` again changes nothing but the idempotent telemetry apply. The limits are fixed for the life of the
cluster; to change them, run `down` first.

### When `up` is interrupted or fails

- `up` does not cut `kind create` short. A first Ctrl-C, SIGTERM or SIGHUP while it runs is held until kind returns,
  and then stops the start; a second signal stops `up` at once, while kind, which runs in its own session, may still
  finish. The same holds for the `kind delete` of a rollback.
- A start that does not finish deletes the cluster again only when its own `kind create` returned 0 and the node
  container is still the one kind made. A failed or cut-short `kind create` deletes nothing: a cluster of that name may
  be somebody else's.
- The removal is recorded only once the cluster is seen to be gone.
- Before `kind create`, the ledger marks the start (`creating_since`, and later how it ended). While that mark stands,
  `status`, `up` and `down` explain a leftover cluster of that name, without caps, as possibly left by that start, and
  give the command that removes it. They do not remove it: nothing shows that it is ODYS's. The mark is cleared once a
  start has recorded and capped its cluster, its removal was seen, `down` deleted it, or its `kind create` failed and
  nothing of that name is there.

This is covered by the local tests with stand-ins for `kind` and `docker`. It has not been exercised against a real
kind cluster in this repository's checks.

## Safety model

| Rule | How it is enforced |
|---|---|
| Only its own cluster | The name is `odys-local`, or `odys-local-<suffix>` through `ODYS_LOCAL_CLUSTER`. No other name is accepted, so no other cluster can be addressed. `kubectl` always gets an explicit `--context`. |
| No other kubeconfig | kind and kubectl run with `KUBECONFIG` set to `<local home>/kubeconfig`. `~/.kube/config` is neither read nor written, and your current context does not change. |
| Ownership before any change | A cluster is created only when absent. An existing one is used or deleted only when the ledger of this tool recorded its `kube-system` UID, the live UID matches and the API server listens on loopback. Anything else is refused and left alone. |
| Resource limits | CPU and memory are capped on the node container and read back; pods are capped in the kubelet; free disk and runtime capacity are checked before creation. |
| One writer | `up`, `down`, `rbac` and the planning of `run` take an exclusive lock (`<local home>/LOCAL.lock`). A second writer is refused, not queued. Seeds have their own lock, shared with the Factory's seed code. |
| STOP | While `<local home>/STOP` exists, `up` and `rbac` refuse and `run` reserves no seed. `down` still works: removing what ODYS owns is always allowed. |
| Bounded execution | Every external command has a timeout. |
| Verified cleanup | `down` refuses while an experiment namespace (`arena-ep-*`) exists, deletes the cluster, and then verifies that neither the cluster nor its containers remain. |
| Observation only | The mode is OBSERVE and automatic application remediation is off. No option of `odys local` changes either; `rbac` grants permissions but never enables the executor. |
| Audit | Every change is appended to a hash-chained ledger, `<local home>/infra/LAB-odys-local.events.jsonl`. |

### The local session record

`up` writes `<local home>/sessions/SESSION-<time>.json`, read-only and sealed with a content hash. It names the
cluster, its limits, the mode and an expiry (12 hours by default, at most 24). It is generated by the command: it
records the operating-system user who ran `odys local up`, states `operator_is_human: false` and
`separate_human_review: false`, and lists what it is not valid for. After it expires, `status` says so and `up` issues
a new one without recreating the cluster. Earlier records are kept.

It is not an approval, and the Factory does not accept it. A Factory lab still needs a human lab scope under the
operator store, a release authorization and an adopted safety policy ([SAFETY.md](SAFETY.md)); the local session is a
different record type in a different place, and the tests plant one in a store to confirm that the Factory refuses it
(`ops/factory/v2/tests/test_v2_local_env.py`). External and production clusters inherit nothing from it.

## Where the state lives

The local home is `ODYS_LOCAL_HOME`, by default `$XDG_STATE_HOME/odys/local` or `~/.local/state/odys/local`. It must
be a private directory of your user, outside every Git checkout and Factory store. It holds the kubeconfig, the
session records, the ledger, the seed streams (`seeds/`), the plan records (`plans/`), the lock and the STOP latch.
To use the cluster directly:

```bash
kubectl --kubeconfig ~/.local/state/odys/local/kubeconfig --context kind-odys-local get nodes
```

## Seeds

A seed fixes a generated world: its services, calls, queues and datastores. You do not choose or track seeds to plan
an ordinary run; ODYS does.

**Where a seed comes from.** Each scenario has a stream of candidate seeds on each cluster. The seed at index *i* is
the first 8 bytes of `sha256("odys.factory.v2.campaign-seed.v1|odys-factory/<cluster UID prefix>/<scenario>|<scenario>.<i>")`,
shifted right by one bit. It is fixed by the cluster, the scenario and the index before any world exists, so it cannot
depend on an outcome. This is the Factory's derivation, unchanged (`ops/factory/v2/campaign.py`, `entry_seed`), and
the local streams are the Factory's stream records kept in the local home (`ops/factory/v2/local_seeds.py`).

**Three things that are not the same.** The *seed* fixes the world. The *scenario* is the fault put into that world.
The *key* (`f03.1`) says where the seed came from. One seed under two scenarios is the same world with two faults.

| Step | What happens | Recorded as |
|---|---|---|
| Allocation | `run` takes the lowest index of the scenario's stream whose seed is not consumed, not retired and not held by a running command. The choice and the reservation are one step under the seed lock, so two commands never get the same seed. | `RESERVED`, with the holder and its process lease |
| Explicit seed | `--seed N` is validated and reserved in a stream of its own. It is refused when a running command holds it, or when it was already used in this local home. | `RESERVED`, origin `EXPLICIT` |
| Reproduction | `--seed N --reuse-seed` repeats a world that already ran here. The plan lists the episodes it repeats. A reproduction is never an independent sample. | `reproduction_of` |
| Release | A plan that stops before anything was created releases its seed, and the next command is offered it again. A run that created a world and then failed retires its seed: it is never offered again. | `RELEASED`, with `reoffer` |
| Consumption | Immediately before anything is started, the seed is checked against every record and marked consumed, under the seed lock. A consumed seed is never allocated again, whatever happens to the run. | `CONSUMED`, and a ledger line |

A reservation is a lease held by a running command, not ownership of the seed. When the command has exited, its
reservation is offered again. What makes a seed run at most once is consumption. This is the contract of the Factory's
seed stream; an earlier observation that "a later process was offered a seed that an earlier process had reserved" is
that contract at work, and no seed ran twice because of it.

**What `run` records today.** With a local cluster, `run` reserves a seed per scenario, writes a sealed plan record
under `<local home>/plans/`, and then, because it is a plan only, releases every seed for re-use. The
plan record has `status: BLOCKED` and `executed: false`, and carries:

- per scenario: the seed as a number and as text (seeds exceed 2^53, which some JSON readers round), its origin, key,
  index, stream, world regime, and `judged: false`;
- the cluster name and UID, the limits and the session it was planned under;
- the source revision and the tree of the world generator (`arena/`), and whether the checkout had modified files;
- the world profile (load profile, generation-config and schema versions) and the runtime image (none yet);
- a campaign identity: one hash over all of the above.

`judged: false` matters: a seed allocated here is a candidate. Whether its world can carry the scenario (a target
service, a datastore on the request path, capacity) is decided by the planner when the world is generated, and the
planner may then move to a later index of the same stream. That step needs the executor build and is part of what is
blocked.

**Reproducing a world.** The same seed, world regime, world profile and generator revision give the same world
specification. To plan a recorded world again on any cluster, pass its seed with `--seed`. Re-deriving a recorded seed
from its recorded inputs is tested (`local_env.verify_plan`). Telemetry of two runs of one world is not byte-identical.

**Truth stays on the evaluator side.** A scenario and its seed identify the injected fault. They are written to the
plan records, the seed streams and the ledger under the local home, and nowhere else; the Brain and the models read
Brain-safe views only.

## Installing the prerequisites

`./odys setup --check` lists each tool, the version found and what to do when one is missing.

**Linux** (tested host: Ubuntu 24.04, x86_64)

- Docker Engine: <https://docs.docker.com/engine/install/>. Add your user to the `docker` group and log in again;
  `docker info` must work without `sudo`.
- kind 0.30 or newer: <https://kind.sigs.k8s.io/docs/user/quick-start/#installation>.
- kubectl: <https://kubernetes.io/docs/tasks/tools/>.

**macOS** (Apple silicon or Intel; not yet verified, see below)

- A container runtime: Docker Desktop, or Colima (`brew install colima docker && colima start --cpu 6 --memory 12`).
  Give it at least the CPUs of `--cpus` and 1 GiB more memory than `--memory-gib`. On a 16 GiB Mac, 10 to 12 GiB for
  the runtime and the default 8 GiB cap for the cluster leave room for the rest of the system.
- `brew install kind kubectl`.
- Python 3.12 (`brew install python@3.12`, then `ODYS_PYTHON=python3.12`), and for the Mission Control demonstration
  Go and Node as in [QUICKSTART.md](QUICKSTART.md).

The node image (`kindest/node`) and the Prometheus image are pulled from their public registries by digest. When a
pull fails, `up` stops with the runtime's error and leaves no cluster behind.

## Limits of the local profile, and what a scenario needs

The default limits are 4 CPUs, 8 GiB and 60 pods. What admission asks for, computed from the resource model
(`ops/factory/v2/resources.py`) and the two world profiles the planner launches:

| World profile | Services | Admission need | Scenarios |
|---|---|---|---|
| `small-sparse` | 15 to 25 | about 7.5 CPUs, 10.9 GiB, 51 pods | the nine single faults and the three chained compounds (DC-1v2, DC-2v2, QW-1v2) |
| `small-dense` | 25 to 45 | about 14.2 CPUs, 23.0 GiB, 83 pods | the two independent compounds (IC-1, IC-2v2): no small-sparse world has two structurally independent services |

On top of the world come the cluster's own components and Prometheus, and the host needs memory for everything else.

**A 16 GiB laptop.** With 10 to 12 GiB given to the container runtime:

- the `small-sparse` worlds are at or beyond the limit: 10.9 GiB of admission need against at most about 11 GiB, and
  7.5 CPUs against the 4 to 8 a laptop has. Scenarios with Kafka, RabbitMQ or MinIO add those datastores;
- the `small-dense` worlds do not fit at all, so IC-1 and IC-2v2 cannot run on such a machine with the existing
  regimes.

So the Factory's worlds are not a laptop workload. A laptop profile needs a smaller world regime (for example 5 to 8
services), which is a change to the executor and therefore a release change. Nothing has been measured about running
any world on a laptop, and results from a reduced local world would not be comparable to the lab's records without
their own validation.

## Executing scenarios: `local run --execute`

`./odys local run <SCENARIO>` (or `--all`) plans and starts nothing ([Seeds](#seeds)): it prints what stands in the way of
each scenario and exits 5, and its plan record says `BLOCKED` and `executed: false`.

`./odys local run <SCENARIO> --execute` (or `--all --execute`) is your explicit request for a bounded execution. It needs
the Factory-topology local cluster and an operator store (`ODYS_FACTORY_STORE`) that holds the owner's release
authorization and adopted safety policy:

```bash
./odys local down
./odys local up --topology factory --runtime-image sha256:<ID>   # the Factory's pinned three-node kind configuration
./odys local run F01 --execute --kubectl /usr/local/bin/kubectl --modcache ~/factory-work/gomod-build
./odys local run --all --execute                                 # every offered scenario, one after the other
```

`--provider-opt-in YOURNAME` is your consent to run the provider actuators (implemented, not qualified) of F07 to F09 in
this invocation. It reaches only those scenarios' children, is refused when no provider scenario is asked for, and is
recorded as a self-declared name next to your OS account (`provider_consent` in the output, `provider_opt_in` in each
episode's lab authority); it is not an authenticated identity. Nothing assumes it: without it the provider scenarios are
not offered, and `factory status` shows them as `OFFERED` but not `AUTHORIZED`.

Each scenario the local profile offers (F01, F03, F05; F07 to F09 only with `--provider-opt-in YOURNAME`) is one Factory
episode, run by the Factory's own runner (`factory_cli.run_family`) in a child process, one at a time
(`ops/factory/v2/local_env.py` `execute`):

- Before each episode: no STOP latch (local home or store), no host hold (`HOLD_FILES`, or `~/odys-work/completion/LIVE-HOLD`
  and `<store>/STOP`), the session in force and unchanged, the Factory topology, caps that hold the smallest world, and
  the local writer lock held for the whole run.
- In the child: the owned cluster named by the session is verified again (`factory_cli.local_lab_context`: the recorded
  cluster UID, loopback, three nodes, the runtime image on each, KUBECONFIG of the local home), then the release
  authorization and the adopted policy of the store, the capacity admission, the seed reservation, the guard, STOP and
  the verified cleanup, exactly as on a Factory lab.
- Each child gets an invocation directory that `execute` creates (`<store>/factory/<UTC>[-N]`, new, empty, mode 0700) and
  that the child claims once (`INVOCATION.json`). A result is read only from the `RESULT.json` of a directory its own
  child claimed: only `VALID_EPISODE` with `CLEAN` cleanup is a success. A child that ends without a record is a refusal
  only if it exited 3 before the runner GO; after the runner GO its cleanup is unknown and the run reports it as unsafe.
- The first episode that is not a success, an unclean cleanup, a STOP, a hold or a signal ends the run. Ctrl-C, SIGTERM
  and SIGHUP reach the running episode, which finishes its guard and cleanup; it is waited for and never killed.
- Exit 0 complete (every requested scenario ran VALID and CLEAN), 2 refused, 3 an episode failed, 4 incomplete (`--all`
  ran what is offered and names every requested scenario it did not offer, with its gate), 130 interrupted.

`--execute` runs Factory experiments only. It enables no remediation (LIVE_CLOSED is unchanged), an external or replaced
cluster is refused, and no option of the Factory itself is passed on. It has been verified offline only: the tests run
the Factory's own authorization, policy, capacity and lab-authority checks without doubles and replace only the episode
runner and the cluster. It has not yet run on a real system.

### What the operator prepares once

`./odys local prepare` lists these steps for the store in use, in order, each `DONE` or still to do, with the exact
command that does it; `--json` gives the same as one document (exit 0 when every step is done, 5 otherwise). Its kinds
are `ADMIN` (a command), `LIVE` (needs the real host or cluster) and `DECISION` (only the owner takes it). The one step it
does itself is the administrative `store init`, and only when you pass `--operator NAME` and the store directory is
absent or empty; it writes no authorization, policy, first-launch record, decision or verification record. It also names
the two scenario-specific owner steps: the F04 bounded-lock decision, which must name this cluster's context and
kube-system UID (the value is printed), and the faulty-image records of F06 / IC-1 (`ops/factory/v2/f06_image_verify.py`).

The F04 decision has its own public route through the existing F04 governance. `./odys local f04-decide --operator <you>
--dossier <the package you decide on> --i-am-the-human-operator` writes the decision exactly as the governance reads it
(this cluster's context and the kube-system UID of the ledger, the installed release, the package's sha256), a copy of
the package, and the lift draft, write-once under `<store>/proposals/f04/`. It refuses unless you are the operator of the
human release authorization of this cluster. It writes no review. With an independent review of that draft (first line
`VERDICT: NO BLOCKER`, naming the draft, package and rule sha256 it prints), `./odys local f04-adopt --draft <DRAFT.json>
--review <file>` adopts the one write-once lift. The Factory then binds each F04 episode to this cluster again when
it plans (`factory_cli.plan_episode`) and at the runner GO. Verified offline only.

1. The runtime image: `python3 -I -B ops/factory/v2/cli.py setup image-build --gomod <module cache>`, then
   `./odys local up --topology factory --runtime-image sha256:<ID>`.
2. The store: `python3 -I -B ops/factory/v2/cli.py store init --operator <you> <store>`, and
   `export ODYS_FACTORY_STORE=<store>`.
3. The executor release: a candidate built by the release check from a committed revision (`release candidate`), its
   binaries under `~/factory-release/<release id>/bin`, and the candidate file copied byte-identical to
   `<store>/releases/CANDIDATE.json`. No public command stages the binaries yet.
4. The release authorization (owner's decision): `release lab-authorize ... --i-am-the-human-operator <candidate>`
   writes `<store>/approved/LAB-RELEASE-<id>-*.json`. The operator scripts of the private release are not part of a
   public checkout; the public command is the one above.
5. The safety policy (owner's decision): `store propose-policy --environment <env> --mem-total-gib <N> <store>`, then
   `store adopt-policy --candidate <candidate> --go approved/<GO>.json <store>` with the owner's GO placed read-only.
6. The first launch (owner's decision): `cd ops/factory && python3 -B -m v2.host_capacity bootstrap --store <store>
   --policy <adopted policy> --operator <you> --services-max <N> --i-state "<the exact statement its --help prints>"`. The record
   admits one launch. Later launches are admitted by the capacity calibration that a `VALID_EPISODE` with `CLEAN`
   cleanup and a guard that did not abort records; until one has, `--all --execute` stops after the first episode.

| Blocker (shown by the plan) | What is in the way | What resolves it |
|---|---|---|
| `RELEASE_BUILD` | The Factory runs the executor release that the store's release authorization names. | The owner's release authorization in the store; the Factory checks it before each episode. |
| `LOCAL_ADMISSION` | The Factory starts an episode on the local profile only on the Factory-topology cluster that odys created. | `odys local up --topology factory --runtime-image sha256:<ID>`; the plan drops this blocker for such a session. |
| `CAPACITY_CALIBRATION` | A new store has no capacity calibration, and only a completed valid episode writes one. | The explicit first-world record (`python3 -m v2.host_capacity bootstrap`, every floor still measured), for one launch. |
| `WORLD_SIZE` | The smallest world exceeds the default local limits (above). | The execution caps of the Factory topology, or a larger host. |

Scenario-specific gates (an adoption record for the latency and lock scenarios, the faulty image for bad-deployment
scenarios, provider actuators that are implemented but not qualified, a release binding for the versioned compounds)
are listed per scenario in [SCENARIOS.md](SCENARIOS.md), by `./odys local run --all --json`, and by `--all --execute`,
which names every scenario it does not offer.

## Verification still to do

None of the following has been done. Until it has, treat `local up` and `local down` as implemented and not verified.

1. On a Linux host with Docker: `./odys local up --json`, confirm every check is `PASS`; confirm `kubectl config
   current-context` and `~/.kube/config` are unchanged; `docker inspect odys-local-control-plane` shows the caps;
   `./odys local status`; `./odys local down`; confirm `kind get clusters` and `docker ps -a` show nothing left.
2. With another kind cluster present, repeat step 1 and confirm that cluster is untouched (same node container ids,
   same `kube-system` UID).
3. The same on macOS with Docker Desktop and with Colima. Known points to check there: `docker update` on the node
   container inside the runtime's VM; the kubelet honouring `maxPods`; `bash` 3.2 running `./odys`.
4. A second `up` while the first is running is refused; `touch <local home>/STOP` makes `up` refuse.
5. With the cluster up: `./odys local run F03` twice gives the same seed; `./odys local run --all --json` gives 14
   distinct seeds and one plan record; `./odys local status` shows the streams with nothing reserved or consumed.
6. Press Ctrl-C once while `up` is creating the cluster: `up` ends after kind returns and the cluster is gone. Press it
   twice: `up` stops at once, and `./odys local status` explains the leftover cluster and names the command that
   removes it.
