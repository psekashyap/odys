# Quick start

This page installs ODYS on a Linux workstation and starts Mission Control on the synthetic demonstration records. It
needs no Kubernetes cluster, no cloud account, no keys and no private data. The commands of the demonstration were
run as written in a fresh clone with an empty home directory. The local Kubernetes cluster has its own page,
[LOCAL.md](LOCAL.md).

## Requirements

| Tool | Version | Used for |
|---|---|---|
| Linux, x86_64 | tested on Ubuntu 24.04 | everything. macOS is not verified ([LOCAL.md](LOCAL.md#installing-the-prerequisites)); Windows is not supported |
| `python3` | 3.12 | the `odys` tools (standard library only) |
| `git` | 2.38 or newer | the checkout and its integrity checks |
| `bash`, `flock` (util-linux), `curl`, GNU coreutils | any current | the entry point and the demo launcher |
| `go` | 1.24, or 1.21 or newer, which fetches the go1.24.0 toolchain on first use | the Mission Control servers; the arena tests need 1.22 or newer |
| `node` and `npm` | Node 22.12.0 or newer | the Mission Control web build |

`go`, `node` and `npm` must be on `PATH`. Docker, kind and kubectl are needed only for the local cluster
([LOCAL.md](LOCAL.md)) or a Factory lab. `zstd` and `ssh-keygen` are needed only by replays of 5-second telemetry and
by the test suite. `./odys setup --check` lists all of them, marks the optional ones and says how to install what is
missing. The first `./odys setup` downloads packages from the npm registry and Go modules from the Go module proxy.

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
deployment and an object-storage latency fault), example model scores, Brain decisions and governance verdicts. None
of these records comes from a real experiment, and the interface labels them `SYNTHETIC`. The Fault Catalog
perspective is the one exception: it is a static file of release-level facts about each scenario, such as its release
status, how many recorded episodes cite it, the dates and short digests of the private lab records it cites (those
records are not in this repository), and no episode identifiers, fault targets or fault timings.

| Perspective | Shows |
|---|---|
| World | the service topology and its health at the timeline cursor |
| Brain | the Brain-safe telemetry: metrics, logs, traces and Kubernetes status |
| AI Observability | the model streams, their provenance and why a stream did not score |
| Evaluator | on the evaluator origin only: the experiment record and the injected fault |
| ODYS Replay | incidents, the Brain's investigation and decisions with their evidence, governance verdicts, and (evaluator origin only) the independent evaluation |
| Fault Catalog | release-level facts about each fault scenario, from a file shipped with the web build |

Every response carries one data-state label, and the interface never upgrades it:

| Label | Meaning |
|---|---|
| `SYNTHETIC` | generated test records, not evidence. Everything in the demo |
| `REPLAY` | sealed records of a real lab episode, processed again after the fact |
| `SHADOW` | model output computed on Brain-safe data and never acted on |
| `LIVE_NOT_VERIFIED` | records of the live observer during a running episode. `LIVE` itself is reserved and never emitted |
| `UNAVAILABLE`, `NOT_IMPLEMENTED` | no data, or a capability that is not built. These panels show no values |

## Other commands that work without a lab

```bash
./odys help                       # every command and option
./odys doctor --offline           # the status sheet: pins of this checkout, tools found, no lab here
./odys scenarios                  # the fault scenarios of the pinned Factory release and whether each is supported
./odys check --profile export     # the public test profile (see docs/DEVELOPMENT.md); 20 to 40 minutes
./odys local status               # the local cluster, if any; read-only (docs/LOCAL.md)
./odys local run --all            # which scenarios can run from this checkout, and what blocks each one (plan only)
```

`./odys scenarios` names scenarios by their catalog ids:

| Id | Scenario |
|---|---|
| F01 | pod crash and restart |
| F02 | service latency injection |
| F03 | application error-rate regression |
| F04 | database lock contention |
| F05 | Redis latency |
| F06 | bad deployment (a rollout that passes readiness but returns errors) |
| F07 | Kafka consumer slowdown |
| F08 | RabbitMQ consumer slowdown |
| F09 | object-storage (MinIO) latency |
| DC-1v2, DC-2v2 | dependent compound: latency (DC-1v2) or error rate (DC-2v2), then a pod crash |
| IC-1, IC-2v2 | independent compound: error rate plus a bad deployment (IC-1) or a pod crash (IC-2v2) on unrelated services |
| QW-1v2 | Kafka consumer slowdown (queue backlog), then a pod crash |

On the pinned Factory release 12 of the 14 are supported; F02 and DC-1v2 need a new release. From this repository none
can be executed yet; [SCENARIOS.md](SCENARIOS.md) has the status and the remediation capability of each.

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
- **Model scoring.** The six model streams need the frozen model artifacts, which are not published. In this
  repository `apps/odys-models/score.py` reports `UNAVAILABLE` (exit status 3) and writes no record, and
  `./odys setup` shows SHADOW scoring as not ready.

## Next

- [Local environment](LOCAL.md): a disposable kind cluster on your workstation.
- [Scenarios](SCENARIOS.md): the 14 fault scenarios and what can be done with each.
- [Architecture](ARCHITECTURE.md): how the parts fit together.
- [Safety and governance](SAFETY.md): what ODYS may and may not do.
- [Evaluation](EVALUATION.md): how results are judged, and what has been measured.
- [Development](DEVELOPMENT.md): repository layout and tests.
