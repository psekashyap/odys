# Quick start

This page installs ODYS on a Linux workstation, starts Mission Control on the synthetic demonstration records, and then
covers the local Kubernetes clusters that `./odys run` executes scenarios on. The demonstration needs no Kubernetes
cluster, no cloud account, no keys and no private data; its commands were run as written in a fresh clone with an empty
home directory. The cluster commands are tested offline against simulated Docker, kind and kubectl, and were run on one
cloud VM for the live runs of 2026-12-07 to 2026-12-11 ([LIVE-VALIDATION.md](LIVE-VALIDATION.md);
[Verification still to do](#verification-still-to-do)).

## Requirements

| Tool | Version | Used for |
|---|---|---|
| Linux, x86_64 | tested on Ubuntu 24.04 | everything. macOS is not verified ([Installing the prerequisites](#installing-the-prerequisites)); Windows is not supported |
| `python3` | 3.12 | the `odys` tools (standard library only) |
| `git` | 2.38 or newer | the checkout and its integrity checks |
| `bash`, `flock` (util-linux), `curl`, GNU coreutils | any current | the entry point and the demo launcher |
| `go` | 1.24, or 1.21 or newer, which fetches the go1.24.0 toolchain on first use | the Mission Control servers and the arena executables; the Go tests run under go1.24.0, which `odys check` pins and `odys setup` fetches |
| `node` and `npm` | Node 22.12.0 or newer | the Mission Control web build |

`go`, `node` and `npm` must be on `PATH`. Docker, kind and kubectl are needed only for the local clusters. `zstd` is
needed only by replays of 5-second telemetry and by the test suite. `./odys setup --check` lists every tool, marks the
optional ones and says how to install what is missing. The first `./odys setup` downloads packages from the npm registry
and Go modules from the Go module proxy.

## Install and run the demo

```bash
git clone https://github.com/psekashyap/odys.git
cd odys
./odys setup --check      # lists each prerequisite with the version found; installs nothing
./odys setup              # installs the web dependencies and the Go modules, then reports which modes are ready
./odys demo               # builds and starts Mission Control on the synthetic records
```

`./odys demo` prints the two addresses it serves. By default:

- `http://127.0.0.1:8740` is the Brain-safe view: what the Brain and the models were allowed to see.
- `http://127.0.0.2:8741` is the evaluator view. Sign in with the token that `./odys ui token` prints.

Stop it with `./odys ui down`. `./odys ui clean` also removes its runtime state.

## What you are looking at

The demonstration serves synthetic records that ship with the repository: two small generated episodes (a bad
deployment and an object-storage latency fault), example model scores, Brain decisions and governance verdicts. None of these records comes from a real experiment, and the interface labels them `SYNTHETIC`. The Fault
Catalog perspective is the one exception: it is a static file of facts about each scenario, such as how many recorded
episodes cite it and the dates and short digests of the private lab records it cites (those records are not in this
repository). It holds no episode identifiers, fault targets or fault timings.

| Perspective | Shows |
|---|---|
| World | the service topology and its health at the timeline cursor |
| Brain | the Brain-safe telemetry: metrics, logs, traces and Kubernetes status |
| AI Observability | the model streams, their provenance and why a stream did not score |
| Evaluator | on the evaluator origin only: the experiment record and the injected fault |
| ODYS Replay | incidents, the Brain's investigation and decisions with their evidence, governance verdicts, incident reports where an episode has them, and (evaluator origin only) the independent evaluation |
| Fault Catalog | facts about each fault scenario, from a file shipped with the web build |

Every response carries one data-state label, and the interface never upgrades it:

| Label | Meaning |
|---|---|
| `SYNTHETIC` | generated test records, not evidence. Everything in the demo |
| `REPLAY` | sealed records of a real lab episode, processed again after the fact |
| `SHADOW` | model output computed on Brain-safe data and never acted on |
| `LIVE_NOT_VERIFIED` | records of the live observer during a running episode. `LIVE` itself is reserved and never emitted |
| `UNAVAILABLE`, `NOT_IMPLEMENTED` | no data, or a capability that is not built. These panels show no values |

## Commands that work without a cluster

```bash
./odys help                       # every command and option
./odys doctor --offline           # the status sheet: tools found, no cluster here
./odys scenarios                  # the 14 fault scenarios and the run profiles
./odys check --profile export     # the public test profile (docs/DEVELOPMENT.md)
./odys status                     # build, safety policy, clusters and what `odys run` would refuse on; read-only
```

`./odys scenarios` lists the scenarios by name, with the short code each one also answers to (`./odys run pod-crash`
and `./odys run F01` are the same run; the records keep the code):

| Name | Scenario |
|---|---|
| `pod-crash` | pod crash and restart |
| `service-latency` | service latency injection |
| `service-errors` | application error-rate regression |
| `postgres-lock-contention` | database lock contention |
| `redis-latency` | Redis latency |
| `bad-deploy` | bad deployment (a rollout that passes readiness but returns errors) |
| `kafka-consumer-lag` | Kafka consumer slowdown |
| `rabbitmq-consumer-lag` | RabbitMQ consumer slowdown |
| `object-store-latency` | object-storage (MinIO) latency |
| `chained-latency-pod-crash` | latency on a caller, then a pod crash of its direct synchronous callee |
| `chained-errors-pod-crash` | error rate on a caller, then a pod crash of a direct callee |
| `errors-plus-bad-deploy` | error rate plus a bad deployment, on unrelated services |
| `errors-plus-pod-crash` | error rate plus a pod crash, on unrelated services |
| `chained-kafka-lag-pod-crash` | Kafka consumer slowdown (queue backlog), then a pod crash of that consumer |

`./odys run` hands each of them to the Factory. Each has at least one VALID live episode on one ODYS-owned cluster
([LIVE-VALIDATION.md](LIVE-VALIDATION.md)); [SCENARIOS.md](SCENARIOS.md) has the status and the remediation capability of
each.

## Local Kubernetes clusters

ODYS runs its fault scenarios on disposable [kind](https://kind.sigs.k8s.io/) clusters that it creates and owns on your
machine. Each cluster has its own kubeconfig, caps, writer lock, STOP latch, Prometheus port and Factory store. ODYS never
reads or writes `~/.kube/config` and never addresses a cluster it did not create. What protects the cluster and the
host is in [SAFETY.md](SAFETY.md); what a world needs is in [SCALE.md](SCALE.md).

> **Status.** These commands and their refusals are covered by tests on a simulated Docker, kind and kubectl
> (`factory/tests/test_odys_spine.py`, `factory/tests/test_local_env.py`, `tools/check/test_odys_cli.py`). On a real
> container runtime they were run on one cloud VM for the live runs in [LIVE-VALIDATION.md](LIVE-VALIDATION.md); the
> checks not recorded there are in [Verification still to do](#verification-still-to-do).

### Commands

```bash
./odys setup                          # build THIS checkout: the arena executables, the runtime image, BUILD-MANIFEST.json
./odys up                             # one cluster (odys-local) with the Factory topology, caps and provider images
./odys up --clusters 3                # three clusters: odys-local, odys-local-2, odys-local-3
./odys run service-errors             # one bounded Factory episode of service-errors on cluster 0
./odys run --all --profile medium     # the 14 scenarios on medium-mixed worlds
./odys run --all --clusters 3         # the 14 scenarios spread over the three clusters, one episode per cluster at a time
./odys run errors-plus-bad-deploy --cluster 2   # on cluster 2 (odys-local-3, Prometheus port 19094)
./odys run --all --plan               # stop at each verified plan; nothing starts
./odys run --resume <campaign id>     # continue an interrupted campaign
./odys status                         # build, policy, clusters (each with its store, STOP and writer lock), locks, host gate
./odys status --clusters              # each cluster as it is now (Docker, kind, kubectl; read-only) and its cost estimate
./odys stop                           # set the STOP latch of every cluster: a running episode stops and cleans up
./odys down                           # verify that odys created the cluster(s), then delete them
```

There is no approval step. `odys run` is the request, and the Factory checks what protects the cluster and the host
before every episode. The options `--authorize`, `--i-am-the-human-operator`, `--i-state` and `--provider-opt-in` were
removed and are usage errors (exit 64), as are the commands `odys local`, `odys lab` and `odys plan`.

### `odys setup`

`./odys setup [--check] [--offline] [--models [PATH]] [--json]` installs the Mission Control dependencies and builds the
arena executables of this checkout (`CGO_ENABLED=0 -trimpath`, offline from the module cache) and the runtime image
`localhost/arena-runtime`. It then writes `BUILD-MANIFEST.json` under `ODYS_BUILD_HOME` (default
`~/.local/state/odys/build`): the source revision (and whether the checkout was modified), the toolchain, the content
hash of every executable, the guard, runner and barrier hashes and the runtime image ID. `--check` only reports.
When the Go module cache for that build (`ODYS_GOMOD`, default `~/factory-work/gomod-build`) does not exist yet, setup
downloads the modules the arena executables import (`go list -deps ./cmd/...`), and the image build checks that cache
against `tools/build/MODCACHE-MANIFEST.sha256`. Without `docker` on PATH, setup skips this build and says so; that is
not a failed step, and the demo does not need it. `up` refuses until Docker is installed and `./odys setup` has run again.

`--models` also prepares the pinned model runtime and installs the model bundle and the training dataset from the release
`data-v1`, each archive checked by size and sha256 before anything is extracted ([DATASET.md](DATASET.md)). The
release is still a draft: until it is published, only an authenticated `gh` can download it. `--models PATH` installs
from a local copy instead.

### `odys up`

`./odys up [--clusters N] [--cpus N] [--memory-gib N] [--max-pods N] [--min-free-disk-gib N] [--ttl-hours N]
[--no-observability] [--no-preload] [--json]`

For each of the N clusters (1 to 8, default 1):

| Cluster | Name | Home | Store | Prometheus port |
|---|---|---|---|---|
| 0 | `odys-local` | `ODYS_LOCAL_HOME` | `ODYS_FACTORY_STORE` | 19092 |
| i | `odys-local-<i+1>` | `ODYS_LOCAL_HOME/clusters/odys-local-<i+1>` | `ODYS_FACTORY_STORE/clusters/odys-local-<i+1>` | 19092 + i |

Clusters can run episodes at the same time, so no two share a store. The `STOP` file of `ODYS_FACTORY_STORE` itself
stops every cluster; each cluster's own home and store `STOP` stops that cluster. A store that does not exist yet is
created before anything is written under it.

1. `up` refuses before anything is created when there is no build manifest (`./odys setup`) or it names no runtime
   image. It also refuses when a cluster recorded by an earlier `up` beyond the N asked for still exists (`stop`,
   `status` and `down` could no longer reach it: run `./odys down --cluster I` first), and when the caps of all N
   clusters added up (an existing cluster counted with its own caps) do not fit the container runtime's CPUs and memory
   less a 1 GiB reserve.
2. It checks, read-only, that `docker`, `kind` and `kubectl` are on `PATH`, that the runtime answers and has the CPUs
   and memory of the caps, and that the disk has the free space of the floor.
3. It writes a local session record, creates the cluster with the Factory's three-node kind configuration (API server
   on `127.0.0.1`), caps the node containers (`docker update`) and reads the caps back, loads the build's runtime image
   and applies the telemetry stack.
4. It pulls the provider images that Docker lacks (Kafka, RabbitMQ, MinIO, PostgreSQL, Redis, from
   `arena/internal/liveworld/deploy_cli.go`) and loads them on the nodes (`--no-preload` skips this).
5. It verifies ownership, the nodes, the caps and the ledger, and records the number of clusters in
   `ODYS_LOCAL_HOME/CLUSTERS.json`, which is what `stop`, `status` and `down` address.

The caps default to 9 CPUs, 14 GiB, 64 pods and 20 GiB of free disk, which fits the smallest world. `up` accepts up to
32 CPUs, 128 GiB and 250 pods; a 200-service world needs the 32-vCPU caps in [SCALE.md](SCALE.md). The caps are fixed
for the life of a cluster; to change them, run `down` first.

When `up` is interrupted, a first Ctrl-C, SIGTERM or SIGHUP is held until `kind create` returns, then stops the start. A
start that does not finish deletes the cluster again only when its own `kind create` returned 0. A failed or cut-short
`kind create` deletes nothing.

### `odys run`

`./odys run <NAME>|--all [--profile small-sparse|small-dense|medium|large-sparse|large-dense] [--mode auto|observe]
[--approve-high auto] [--plan] [--cluster I | --clusters N] [--kubectl PATH] [--modcache DIR] [--json]`, or
`./odys run --resume CAMPAIGN [--cluster I | --clusters N] [--kubectl PATH] [--modcache DIR] [--json]`

A run is a campaign, recorded in `<store>/campaigns/<id>/CAMPAIGN.json`. Each scenario is one Factory child process
(`factory/cli.py factory ... run --family S`) on its cluster, with `KUBECONFIG` set to that cluster's kubeconfig. The
child verifies the cluster again (ledger UID, live UID, topology, caps), the build and the policy; discovers the cluster
capacity (`factory/cluster_capacity.py`); sizes the world for the profile; reserves a seed; admits the episode; runs it
under the guard; and verifies its cleanup. `bad-deploy` and `errors-plus-bad-deploy` first get their bad-deploy image
built offline, loaded on every node and verified. If that fails, that scenario is reported `REFUSED` and `--all` goes on with the next one.

| `--profile` | Scenario profile | World regime |
|---|---|---|
| `small-sparse` (default) | `small-sparse` | `small_sparse` |
| `medium` | `medium-mixed` | `medium_mixed` |
| `large-sparse` | `large-dense` (an upper bound) | `large_sparse` |
| `large-dense` | `large-dense` | `large_dense` |

After each valid episode its post-seal pipeline runs: the evidence pack, the models, the Brain, governance and the
evaluator, writing into `ODYS_POST_SEAL_ROOT` (default `~/odys-work/post-seal`)`/<campaign id>`. `./odys ui` then opens
the latest campaign's output in Mission Control. The incident report step starts detached after each post-seal
([`odys report`](#odys-report)). Once every scenario has been launched, the episode science step records Q1 (did the
experiment work) and Q2 (may it be used as a sample) for every episode, valid or invalid, in `episode-science/` of the
same directory ([EVALUATION.md](EVALUATION.md#episode-science)). It never changes the campaign's result.

With `--all`, a scenario that is refused or not valid is reported and the next one runs. An unclean cleanup, a STOP or
an interruption ends the invocation; `--resume <id>` continues it, and also runs a post-seal pipeline or an episode
science step that did not finish.

**F02** runs behind the executor's pre-injection gate (rule F02-MTA-1): B x A x 1.25 < 300 rps. B is the episode's own
healthy baseline, measured by the executor immediately before it injects. A is max(6.43, measured): 6.43 is the
largest amplification ever sealed, and A stays at 6.43 until a measured value exists for this build on this cluster; a
lower measurement never lowers A (`factory/rules/f02_screen.py`).

### Remediation decisions and approvals

`--mode` (default `auto`) and `--approve-high` reach the remediation side. The one remediation policy is
`factory/policy/remediation-policy.json` (`ODYS_REMEDIATION_POLICY` names another file). In `auto`, governance treats
LOW actions (restart, scale, escalate) as allowed to run and makes HIGH actions (rollback, terminate_db_connections,
load_shed) wait for a person. `observe` decides and records only. `--approve-high auto` approves HIGH actions for that
one campaign; it is off by default, it is recorded in `CAMPAIGN.json`, and nothing in the policy file or the
environment can turn it on.

During each episode the live remediation loop (`apps/odys-cli/live_loop.py`) runs the Brain and governance on the
episode's live views. In `auto` the connector Engine executes an allowed LOW action once, and a HIGH action once only
after it is approved; in `observe` nothing is executed. After the episode is sealed, its decision sequence is governed
again without an executor: governance records its verdict and the connector Engine assesses the action without building
one. [SAFETY.md](SAFETY.md#the-executor) describes the executor and the path a live action takes.

A HIGH action waiting for a person is listed with `./odys pending` and answered with `./odys approve <DECISION>` or
`./odys deny <DECISION>` (`factory/governance.py`). The request expires after 300 s, and during `odys run` the live loop
stops waiting 420 s after the incident opened. The evaluator has the final say on that budget: it counts from the fault
onset, and an approval later than onset + 420 s earns no recovery credit
([EVALUATION.md](EVALUATION.md#fixed-episode-timing)). `./odys approvals-root` prints the one approvals root they share
(`ODYS_APPROVALS_DIR`, else `<local home>/connector/approvals`). Mission Control shows the same requests: `./odys ui`
prints a Brain-safe URL with a random per-session token, and only a browser holding that URL can approve or deny from
the page.

From another machine, forward the port and open the forwarded address:

```bash
ssh -L 8740:127.0.0.1:8740 <host>    # then open http://127.0.0.1:8740, not http://localhost:8740
./odys ui token --approve            # on the host: prints the approval token for "Unlock decisions"
```

The server accepts an approve or deny only from the origin `http://127.0.0.1:8740`, so a page opened as `localhost`
cannot decide. Over a tunnel the page has no session token: press "Unlock decisions" and paste the token that
`./odys ui token --approve` prints (`./odys ui token` alone prints the evaluator token). The page keeps it for that tab only.

### `odys report`

`./odys report <EPISODE> [--post-seal DIR] [--template] [--json]` writes the incident reports of one episode next to
its post-seal output (the latest campaign under `ODYS_POST_SEAL_ROOT`, or `DIR`). `odys run` starts the same step
detached after each post-seal and never waits for it. The step reads only the Brain's sealed records and the governance
verdicts (`apps/odys-reports/`); the Brain, governance, the executor and the evaluator never read what it writes.

For each decision it writes `reports/<episode>/dNNN/INCIDENT-REPORT.md` and `INCIDENT-REPORT.json`, and records the
state of the step in `reports/<episode>/REPORT-STEP.json`. A report has the sections Summary, Impact, Timeline, Likely
root cause, Evidence, Actions taken and rejected, Recovery and Open questions.

- The template report is always written first. It needs no key and no network.
- The default provider is `auto`: Claude (Anthropic, with the model in `models.anthropic`) when `ANTHROPIC_API_KEY`
  is set, otherwise the template report with status `NO_KEY` and no network request. `REPORT-STEP.json` records what
  `auto` chose. `none`, `anthropic` and `openai` can be set explicitly; an OpenAI model has no default and must be
  named in `models.openai`.
- With a key, and unless `--template` is given, the narrator rewrites only Summary, Impact, Timeline, Likely root cause
  and Evidence, as plain prose. The template always writes the other three sections.
- Every sentence the narrator writes must pass a strict check: it ends with a citation of the record's evidence; every
  number, percentage and time in it is written, in the same unit, by the evidence it cites (times only as UTC
  instants); every other word is a plain narrative word or a word of the record; and it holds no advice, no judgement
  of what to do, no list and no markup. One failing sentence rejects the whole text: the template is shown, the status
  is `REJECTED`, and each failing sentence is recorded (section, sentence number, rule, offending word) in
  `INCIDENT-REPORT.json` and `REPORT-STEP.json`.
- The check is strict and rejects often, including some correct sentences. The template report is always available
  and states only what the records hold.
- Configuration: `apps/odys-reports/reports-config.json`, overridden field by field by `ODYS_REPORTS_CONFIG=<file>` or
  `~/.odys/reports.json`. Set `"provider": "none"` to write template reports only.
- Keys: only `ANTHROPIC_API_KEY` or `OPENAI_API_KEY`, or that line of `~/.odys/llm.env`, which must be a regular file
  of your user with mode 0600 or stricter. A key is never logged, recorded, cached or committed.

### Exit codes

| Command | Exit status |
|---|---|
| any `odys` command | 64 usage error of `odys` itself, also for a removed option or command; 9 a hold file exists, so a command that changes a cluster or the host (`up`, `run`, `rbac`, `setup`) does not start; 2 a refusal |
| commands run under the hold watchdog (`setup` except `setup --check`, `check` except `check --list`, `report` except `report --factory`, `replay`, `evaluate`, `govern` except `govern outcome`, `learn`, `package`, `models parity`, `ui up` and `ui synthetic`) | 8 ABORTED_BY_HOLD: a hold file appeared while the command ran (`tools/odys-hold/hold-run.sh`) |
| `odys run` | 0 complete (or planned with `--plan`); 2 refused; 3 an episode failed, was invalid or inconclusive, or a prerequisite is missing; 4 every episode valid but a post-seal pipeline did not finish (status `POST_SEAL_FAILED`; `--resume` runs it again); 130 interrupted (Ctrl-C, SIGTERM or SIGHUP) |
| `odys up`, `stop`, `down` | 0 done; 2 refused; 3 a prerequisite is missing |
| `odys report <EPISODE>` | 0 every decision has a report; 2 no post-seal output or no Brain sequence for the episode; 3 a decision did not verify, or the step failed or was stopped |
| the report step (`REPORT-STEP.json`, `apps/odys-reports/incident_report.py`) | 0 DONE; 1 PARTIAL; 2 NOT_RUN; 3 FAILED; 4 STOPPED by a signal; 8 ABORTED_BY_HOLD |

## Where the state lives

| What | Where |
|---|---|
| Cluster homes | `ODYS_LOCAL_HOME` (default `$XDG_STATE_HOME/odys/local` or `~/.local/state/odys/local`), outside every checkout and store |
| Build | `ODYS_BUILD_HOME` (default `~/.local/state/odys/build`): `BUILD-MANIFEST.json`, `bin/` |
| Safety policy | `factory/policy/safety-policy.json`, or the file `ODYS_SAFETY_POLICY` names ([SAFETY.md](SAFETY.md#who-can-start-an-experiment)) |
| Remediation policy | `factory/policy/remediation-policy.json`, or the file `ODYS_REMEDIATION_POLICY` names |
| Episodes and campaigns | `ODYS_FACTORY_STORE` (default `~/factory-store`), created on first use |
| Post-seal output, episode science and incident reports | `ODYS_POST_SEAL_ROOT` (default `~/odys-work/post-seal`)`/<campaign id>` |
| Models and dataset | `ODYS_MODEL_ROOT` (default `~/.odys/models`) and `ODYS_DATASET_ROOT` (default `~/.odys/datasets/day9-v1`) |

To look at a cluster yourself, name its kubeconfig and context explicitly:

```bash
kubectl --kubeconfig ~/.local/state/odys/local/kubeconfig --context kind-odys-local get nodes
```

## Seeds

A seed fixes a generated world, and ODYS chooses it. Each scenario has a stream of candidate seeds per cluster, derived
from the cluster UID, the scenario and an index before any world exists (`factory/campaign.py` `entry_seed`,
`factory/local_seeds.py`), so a seed cannot depend on an outcome. `run` reserves the lowest unconsumed seed under the
seed lock. The seed is consumed immediately before anything starts and is never offered again; a deliberate repeat is
recorded as a reproduction, never as a new sample. A plan that stops before anything was created releases its seed.

The seed records are append-only and hash-chained (`<store>/seeds/`). A torn or unreadable record makes the planner
refuse every selection in that store (`SEED_LEDGER_CORRUPT`, `STREAM_LOG_CORRUPT`, with the file and line). ODYS never
edits a seed record itself and has no repair command: the refusal names the file and line, and the person who owns the
store decides what to do with it. Selection in that store stays refused until the record reads cleanly again.

## Installing the prerequisites

`./odys setup --check` lists each tool, the version found and what to do when one is missing.

- Linux (tested host: Ubuntu 24.04, x86_64): Docker Engine with your user in the `docker` group, kind 0.30 or newer,
  kubectl, Go (for `odys setup`).
- macOS: a container runtime (Docker Desktop, or Colima), `brew install kind kubectl go`, Python 3.12. Not yet
  verified.

The worlds are not a laptop workload: the smallest (`small-sparse`, 15 to 25 services) needs about 7.5 CPUs, 10.9 GiB
and 51 pods on top of the cluster's own components. [SCALE.md](SCALE.md) has the other profiles.

## Verification still to do

The live runs of 2026-12-07 to 2026-12-11 used `./odys setup`, `./odys up`, `./odys run` and `./odys down` on one
cloud VM ([LIVE-VALIDATION.md](LIVE-VALIDATION.md)). The checks below are not recorded there; they are tested offline
only.

1. On a Linux host with Docker: `./odys setup`, `./odys up --json` (every check `PASS`), `kubectl config
   current-context` unchanged, `./odys status`, `./odys down`, and `kind get clusters` / `docker ps -a` show nothing left.
2. `./odys up --clusters 2`: two clusters, ports 19092 and 19093, separate homes; `./odys stop --cluster 1` stops only
   the second.
3. `./odys run service-errors`, then `./odys run --all --profile small-sparse`: every scenario reaches the Factory
   runner; `bad-deploy` and `errors-plus-bad-deploy` build and load their bad-deploy image; the cleanup of each episode verifies; the post-seal output opens in
   `./odys ui`.

### Known limitations

These describe how the current code behaves:

- On a host with a memory balloon device (common on cloud VMs), admission measures the balloon before each episode
  (`factory/host_capacity.py`). An inflated balloon (larger than the safety policy's `host_gate.balloon_kb_max`) refuses
  the episode, and the reason names the measured size. A balloon that is not inflated takes nothing, and the episode is
  admitted on the normal memory budget. If the host does not report the balloon size, the policy file decides:
  `host_gate.balloon_unreported` is `refuse` by default and can be set to `admit`. There is no command-line option for
  this. `CAMPAIGN.json` records the balloon state of every episode, admitted or refused.
- `odys run --plan` builds no image. On a cluster where no executed run has built the bad-deploy image yet, `bad-deploy`
  and `errors-plus-bad-deploy` are planned up to the world selection and the image is reported as `WOULD_BUILD`: the executed run builds it
  from `arena/Dockerfile.bad-deploy`, loads it on every node and verifies it before the episode. Their plan has no
  inputs and no preflight, because those need the verified image.
- `chained-latency-pod-crash` worlds are rare: most generated candidates fail the front-door ceiling, the traffic projection or the
  causal-chain pairing. In offline planning the planner found one eligible small-sparse world among about
  1,092 judged (counted under the earlier balloon rule; the first live run re-measures it). So `odys run chained-latency-pod-crash` usually refuses on its first invocation and continues the seed stream on the next.

## Options and troubleshooting

- **Other addresses, or a second instance.** Set `ODYS_BRAIN_ADDR` and `ODYS_EVAL_ADDR` (for example
  `127.0.0.1:18750` and `127.0.0.2:18751`). A second instance beside a running one also needs its own `ODYS_STATE` and
  `ODYS_DEMO_HOME`; otherwise `./odys demo` replaces the running one. All settings and their defaults are in
  [odys.env.example](../odys.env.example).
- **Offline install.** `./odys setup --offline` installs from the local npm and Go module caches only. It works when
  an earlier online setup filled those caches; with an empty npm cache it stops with `ENOTCACHED` and says so.
- **"an ancestor of the state is writable by group or others".** The launcher refuses to keep its state (binaries,
  the evaluator session key) below a directory that other users can write. Run `chmod go-w` on the directory it names,
  or set `ODYS_STATE` to a directory below private ones.
- **Go cannot build offline.** Go older than 1.24 downloads the go1.24.0 toolchain on first use. Without network
  access it must already be in the Go module cache; `./odys setup --check` reports this.
- **Work directory.** `odys` creates `~/odys-work` (mode 700) on first use for its lock and outputs. Every location
  can be moved: see [odys.env.example](../odys.env.example).
- **One heavy job at a time.** `setup`, `check` and the evaluation commands wait for the shared lock
  (`ODYS_HEAVY_LOCK`). A command that seems to hang is waiting for another one to finish.
- **Model scoring.** Without the model bundle, `apps/odys-models/score.py` reports `UNAVAILABLE` (exit status 3) and
  writes no record, and `./odys setup` shows SHADOW scoring as not ready. `./odys setup --models` installs the bundle.

## Next

- [Scenarios](SCENARIOS.md): the 14 fault scenarios and what can be done with each.
- [Architecture](ARCHITECTURE.md): how the parts fit together.
- [Safety](SAFETY.md): what ODYS may and may not do.
- [Scale](SCALE.md): what each world profile needs.
- [Evaluation](EVALUATION.md): how results are judged, and what has been measured.
- [Dataset](DATASET.md): the model bundle, the training dataset and the datasets ODYS builds.
- [Development](DEVELOPMENT.md): repository layout and tests.
