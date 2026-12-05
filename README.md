<p align="center"><img src="docs/images/odys-wordmark.svg" alt="ODYS" width="240"></p>

# ODYS

ODYS is a system for testing automated incident detection and response on Kubernetes. It generates disposable
service worlds from a seed, injects bounded faults into them, lets frozen anomaly models and a rule-based decision
engine (the Brain) observe only what an on-call engineer could have seen, and then judges what they detected and
decided with an independent evaluator that holds the ground truth they never saw.

> **Status: v0.1, a personal engineering and research project. Not production software.**
> From this repository you can run the Mission Control demonstration on synthetic records, the test suite, and the
> lifecycle of a local kind cluster. You cannot yet run a fault scenario: that needs the operator's private release
> build and approval records, and the local path to it is blocked
> ([what works and what does not](#what-works-and-what-does-not)). Nothing in this release acts on a system, and no
> detection rate is claimed.

## The problem

Claims about automated incident detection and remediation are hard to check. Evaluation data often leaks the
answer, decisions are graded without having been recorded first, and automated actions run without bounds. ODYS is
built around three controls that make such claims checkable:

- **Ground-truth blinding.** The models and the Brain receive a Brain-safe projection of the telemetry, built from an
  allowlist. The injected fault, its target and its timing exist only on a separate evaluator plane.
- **Sealed before judged.** Every Brain decision is sealed with a content hash and cites the evidence it rests on
  before any evaluator reads the truth.
- **Governance without execution.** Every proposed action passes explicit rules and is recorded with its verdict. No
  product path executes one: the Brain runs in OBSERVE mode and the models in SHADOW mode.

## Architecture

```mermaid
flowchart LR
  OP["Human operator<br/>approvals with expiry"]:::human

  subgraph LAB["Lab host: Linux, kind"]
    CP["Factory control plane<br/>catalog, planner, admission"]:::core
    EX["Arena executor<br/>the only Kubernetes writer"]:::writer
    W[("Disposable world<br/>generated from a seed")]:::writer
  end

  subgraph BSP["Brain-safe plane"]
    M["Six frozen model streams<br/>SHADOW"]:::core
    B["ODYS Brain<br/>OBSERVE"]:::core
    G["Governance<br/>no executor"]:::core
  end

  subgraph EVP["Evaluator plane"]
    T["Ground truth<br/>scenario, fault, target"]:::truth
    E["Independent evaluator<br/>and episode science"]:::truth
  end

  MC["Mission Control<br/>two loopback origins"]:::core
  R[("Model artifacts,<br/>sealed lab evidence")]:::private
  RX["Live remediation"]:::planned

  OP --> CP --> EX --> W
  EX -- "Brain-safe views" --> M --> B --> G
  EX -- "sealed episode" --> T --> E
  B -- "sealed decisions" --> E
  M --> MC
  B --> MC
  G --> MC
  E --> MC
  R -. "private" .-> M
  G -. "blocked" .-> RX

  classDef core fill:#e8f1fb,stroke:#2b6cb0,color:#1a202c
  classDef writer fill:#e6f4ea,stroke:#2f855a,color:#1a202c
  classDef truth fill:#fdecec,stroke:#c53030,color:#1a202c
  classDef human fill:#fff4e0,stroke:#c05621,color:#1a202c
  classDef exp fill:#e8f1fb,stroke:#2b6cb0,color:#1a202c,stroke-dasharray:5 3
  classDef private fill:#f1ebfa,stroke:#6b46c1,color:#1a202c,stroke-dasharray:5 3
  classDef planned fill:#f4f4f4,stroke:#8a8a8a,color:#4a4a4a,stroke-dasharray:5 3
  style LAB fill:#fafbfc,stroke:#cbd5e0,color:#2d3748
  style BSP fill:#fafbfc,stroke:#cbd5e0,color:#2d3748
  style EVP fill:#fafbfc,stroke:#cbd5e0,color:#2d3748
```

Blue boxes are implemented and public (dashed blue: experimental), green boxes write to Kubernetes, red boxes hold or
use the ground truth, orange is human authority, dashed purple is private, and dashed grey is blocked or planned.
Every diagram in these documents uses the same colours. [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) describes each
part.

| Part | Path | Role |
|---|---|---|
| Factory control plane | `ops/factory/v2/` | scenario catalog, planning, admission, safety policy, lifecycle, campaign records |
| Arena executor | `arena/` (Go) | world generation, traffic, fault actuators, telemetry capture, cleanup; the only Kubernetes writer |
| Local environment | `ops/factory/v2/local_env.py` | one disposable, bounded kind cluster that ODYS owns |
| Model streams | `apps/odys-models/` | six frozen anomaly models scored in SHADOW mode, or an explicit abstention |
| Brain | `apps/odys-brain/` | detection, competing hypotheses, bounded read-only investigation, sealed decisions |
| Governance | `ops/factory/v2/governance.py`, `ops/factory/v2/connector/` | policy verdicts on proposed actions |
| Evaluator | `ops/factory/v2/` (`decision_eval*.py`, `post_seal_leakage.py`, `tools/episode_science.py`) | judges detection, diagnosis, action and recovery against the truth |
| Mission Control | `apps/odys-mission-control/` (Go, React) | two read-only servers and a web interface; every response carries a data-state label |
| Contracts | `contracts/` | JSON Schemas and seal rules for features, scores, decisions and traces |

## Quick start

On Linux with Python 3.12, Git, Go 1.24 (or 1.21 or newer) and Node 22.12 or newer:

```bash
git clone https://github.com/psekashyap/odys.git && cd odys
./odys setup --check     # every prerequisite, with the version found and what to do when one is missing
./odys setup             # web dependencies and Go modules (network access once)
./odys demo              # Mission Control: http://127.0.0.1:8740 (Brain-safe), http://127.0.0.2:8741 (evaluator)
./odys ui down           # stop it
```

The demonstration needs no Kubernetes cluster, no keys and no private data. Its records are synthetic and labelled
as such. [docs/QUICKSTART.md](docs/QUICKSTART.md) explains what you see and how to troubleshoot.

### Local Kubernetes environment

With Docker, kind and kubectl installed:

```bash
./odys local up          # one bounded, disposable kind cluster (odys-local) with its own kubeconfig
./odys local status      # ownership, limits, session
./odys local run F03     # plans one scenario with a seed chosen for you, starts nothing and exits 5
./odys local run --all   # plans all 14 as one campaign, each with its own seed; lists what blocks each one
./odys local run F01 --execute   # runs one bounded Factory episode on the Factory-topology local cluster (below)
./odys local down        # verifies that ODYS created the cluster, then deletes it
```

`local up` needs no approval record and never touches a cluster it did not create or your `~/.kube/config`.
Every command takes `--json` and has documented exit codes, so it can be scripted.

How far each command has been verified:

| Command | Verified on a real system | Verified in tests only |
|---|---|---|
| `./odys setup`, `./odys demo`, `./odys check` | yes: fresh clone on Linux | |
| `./odys local up`, `status`, `down` | **no** | against a simulated Docker, kind and kubectl: creation, caps, ownership, refusals, teardown |
| `./odys local run` (planning and seeds) | **no** | seed allocation and plan records, including concurrent and killed processes |
| `./odys local run <S>\|--all --execute` (executing F01, F03, F05) | **no** | through the real entry point, odys_local.py and the adapter to a real Factory child and its `run_family`, with the episode runner and cluster replaced; the Factory's authorization, policy, capacity and lab-authority checks run without doubles (`test_v2_local_env.py` PublicExecute, LocalFactory, RealFactoryChecks). The operator's one-time preparation is listed in [LOCAL.md](docs/LOCAL.md#what-the-operator-prepares-once) |

[docs/LOCAL.md](docs/LOCAL.md) has the installation notes for Linux and macOS, the safety rules and the open
verification steps.

### Seeds, and reproducing a world

A seed fixes a generated world, and you never have to manage one. `./odys local run F03` takes the next seed of that
scenario's stream, reserves it for the running command and records it in a sealed plan together with everything else
that determines the world: the world regime and profile, the source revision of the generator, and the limits.
`./odys local run F03 --seed 588` plans the world of a seed you name instead, on any cluster.

A seed is derived from the cluster identity, the scenario and an index, before any world exists, so it cannot depend
on an outcome. Reservation and consumption are atomic under one lock; a consumed seed is never allocated again; a
deliberate repeat is recorded as a reproduction, never as a new sample. This is the Factory's seed stream, reused
unchanged. Because execution is blocked, no seed is consumed today: a plan releases its seed again.
[docs/LOCAL.md](docs/LOCAL.md#seeds) describes the lifecycle.

## What works and what does not

| Capability | State | How it is established |
|---|---|---|
| Install and run the Mission Control demonstration from a clone | Verified | run in a fresh clone with an empty home directory ([quick start](docs/QUICKSTART.md)) |
| Public test profile `./odys check --profile export` | Verified at the v0.1 export commit | 7,420 tests passed in a fresh clone with the pinned model runtime, in three consecutive runs ([details](docs/DEVELOPMENT.md#measured-result)). Tests added since are listed there. A baseline run on 2026-12-03 without `/usr/bin/ssh-keygen` passed 12 items with 7,613 tests and could not run `m5-gate` |
| Deterministic world generation from a seed | Verified | arena world-generation tests |
| Brain-safe projection with no ground-truth fields | Verified | arena leakage tests; Brain input guard tests |
| Brain decisions: OBSERVE or SHADOW only, sealed, every claim linked to evidence | Verified | Brain and contract tests on synthetic fixtures |
| Governance: decision TTL, deduplication, token buckets, blast radius, cooldown, human approval | Verified | governance and connector tests |
| Independent evaluation reads the truth only after decisions are sealed | Verified | evaluator tests on synthetic fixtures |
| Mission Control: two origins, closed label set, the label `LIVE` never emitted | Verified | Mission Control Go tests |
| Local cluster lifecycle: `./odys local up`, `status`, `down` | Implemented, not verified on a real runtime | 44 tests on a simulated runtime, including interrupted and failed starts; [open steps](docs/LOCAL.md#verification-still-to-do) |
| Automatic seed allocation, explicit seeds, reservation, consumption, plan records | Implemented and tested; never exercised by a real run | 34 tests, including concurrent allocation across processes, killed processes and re-derivation of recorded seeds |
| Running a fault scenario from this repository (`./odys local run`) | **Blocked: 0 of 14** | each scenario's blockers are in [docs/SCENARIOS.md](docs/SCENARIOS.md) |
| Running a fault scenario on the Factory lab | Private | needs the operator's release build and approval records |
| Live observation of a running episode | Experimental | implemented and offline-tested; no evaluated live run is reported |
| Model scoring | Private | needs the frozen model artifacts, which are not published; the public code abstains with `UNAVAILABLE` |
| Automatic application remediation | **Off; 0 of 14 scenarios verified** | [remediation capability](docs/SCENARIOS.md#remediation-capability) |
| macOS | **Not verified.** The `odys` entry point and the local cluster commands avoid Linux-only tools; the demonstration has not been tried there | [docs/LOCAL.md](docs/LOCAL.md#installing-the-prerequisites) |
| Windows, hosted Mission Control, lab worlds larger than about 25 services | Unsupported | |

## What is automated

| Step | Automated | By |
|---|---|---|
| World generation, fault injection, fault removal, cleanup, world destruction | yes, on a Factory lab | the arena executor |
| Telemetry capture and the Brain-safe projection | yes | the arena executor |
| Model scoring (SHADOW) | yes, with the private artifacts; otherwise an explicit abstention | the model streams |
| Detection, hypotheses, investigation, a sealed decision | yes | the Brain |
| A verdict on the recommended action | yes | governance |
| **Executing** the recommended action | **no** | nothing: the mode is OBSERVE on every product path |
| Evaluation against the ground truth | yes, after the decisions are sealed | the evaluator |
| Starting a Factory experiment, approving a release, a lab scope or a scenario budget | no | the human operator |

Removing an injected fault is experiment safety, done by the executor. It is never counted as remediation by the
Brain.

## How detection and decisions work

1. **Telemetry.** During an episode the executor captures metrics, logs, traces and Kubernetes status from the world
   and projects them through an allowlist into a Brain-safe view.
2. **Models (SHADOW).** Six frozen anomaly models (rules, isolation forest, autoencoder, gradient-boosted trees and
   two fitted formulas) score each service per 15-second window, or abstain with a recorded reason such as a runtime
   mismatch or missing history. Their scores never drive an action.
3. **Brain (OBSERVE).** The Brain detects symptoms with fixed thresholds against the opening baseline, forms competing
   hypotheses (error rate, latency, pod crash, bad deployment, database lock contention, cache, object-store and
   queue-consumer slowdowns, resource saturation), and runs a bounded, read-only investigation: at most 5 rounds,
   15 queries and 30 seconds. Its decision recommends at most one action (restart, scale, rollback or escalation to a
   human), refuses, or finds no action needed, and every claim cites evidence items by source hash and JSON pointer.
   Admitted model scores are cited as context but carry no decision weight.
4. **Governance.** Each recommended action is checked against explicit rules; rollback and load shedding also need a
   human approval record. An allowed action goes to an executor stand-in that refuses and counts its own
   construction.
5. **Evaluation.** After the decisions are sealed, the evaluator reads the ground truth and judges detection delay,
   root cause, action or justified inaction, policy compliance and recovery.

Details: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).

## Mission Control

Mission Control is a read-only web interface over two servers on separate loopback origins: one serves only what
the Brain and the models were allowed to see, the other serves the evaluator's records and requires a session token
(`./odys ui token`). `./odys demo` serves synthetic records; `./odys ui up <post-seal dir>` serves the records of a
replayed episode. Every response carries one data-state label (`SYNTHETIC`, `REPLAY`, `SHADOW`,
`LIVE_NOT_VERIFIED`, `UNAVAILABLE` or `NOT_IMPLEMENTED`), and the interface never upgrades it.
[apps/odys-mission-control/README.md](apps/odys-mission-control/README.md) describes the servers.

All screenshots below show the public demonstration, which runs on **synthetic** records; each view carries its
`SYNTHETIC` label. No lab evidence is shown.

| | |
|---|---|
| [![World perspective: a generated service world with a synthetic fault window](docs/images/mission-control-world.png)](docs/images/mission-control-world.png) | [![ODYS Replay: the Brain's sealed investigation of a synthetic incident](docs/images/mission-control-replay.png)](docs/images/mission-control-replay.png) |
| **World.** A generated service world and its error symptoms over the episode timeline. | **Replay.** The Brain's sealed decisions on one incident: hypotheses, evidence, recommendation (SHADOW, never executed). |
| [![Brain perspective: the Brain-safe telemetry matrix](docs/images/mission-control-brain.png)](docs/images/mission-control-brain.png) | [![AI Observability: six SHADOW model streams with scores and abstentions](docs/images/mission-control-models.png)](docs/images/mission-control-models.png) |
| **Brain.** What the Brain may see: Brain-safe metrics, logs, traces and events, with no ground truth. | **Models.** The six frozen SHADOW streams of a synthetic episode: per stream, its records (or `NO_RECORD`), its parity status and why it did not score. |
| [![Evaluator origin: independent evaluation of the synthetic episode](docs/images/mission-control-evaluator.png)](docs/images/mission-control-evaluator.png) | |
| **Evaluator.** The separate, authenticated evaluator origin: episode science for the synthetic episode (the experiment worked; it is refused as a scientific sample). The demo loads no decision-evaluation records, and the panel says so. | |

## Safety model

- **Two ways to get a cluster, kept apart.** The local environment creates only its own bounded, disposable cluster
  and can run no experiment. A Factory lab needs human approval records with expiry: a release authorization for the
  exact executor build, a lab scope naming the cluster, and a scenario budget for a catalog campaign. A local session
  is not such a record, and the Factory does not accept it.
- **Who can start an experiment.** The top-level `odys` command never authorizes or launches one. The Factory command
  (`ops/factory/v2/bin/odys factory run`) starts an episode only when the approval records verify. Its `--authorize`
  flag records that invocation, by the operating-system account that ran it, as the bounded authorization for exactly
  one episode on a Factory-owned lab; it is not a separate human review, and the record says so
  ([details](docs/SAFETY.md#human-authority-over-experiments)).
- **Bounded experiments.** The arena executor is the only Kubernetes writer, under a single-writer lock, a STOP latch,
  an independent resource guard that checks every 15 seconds, and a host capacity gate. Cleanup and world destruction
  always run; a failed cleanup fails the run and stops a campaign.
- **No application remediation.** It is off at every layer. Executor code exists in the repository behind separate,
  explicit switches and is not reachable from `odys`
  ([where "off" is enforced](docs/SCENARIOS.md#where-off-is-enforced)).
- **What is not claimed.** Approval records are protected by file permissions, ownership and location, not by
  signatures. Nothing verifies which person typed a command.

[docs/SAFETY.md](docs/SAFETY.md) lists every control, its code and its limits.

## Scientific method

- The truth of an episode is sealed before the fault is injected, and read only after the Brain's decisions are
  sealed. Every truth read is logged before the file is opened.
- The Brain and the models see data only up to their decision cutoff; evidence citations are verified by hash.
- A model that cannot score abstains with a reason. An abstention is never counted as a miss or a pass.
- Whether an experiment worked and whether it may be used as a scientific sample are two separate answers. The
  qualification protocol is proposed, not adopted, so every episode today is refused as a sample, and none is
  eligible for training.
- The evaluator's rule modules are pinned by SHA-256; a change to how results are judged shows as a changed pin and
  needs its own adoption.
- The sealed records of the Factory, the Brain and the live observer are published atomically: a reader sees no file
  or the whole record, an existing record is never replaced, and the hash the Factory records for one is the hash of
  the stored file ([what is and is not guaranteed, and the writers not yet converted](docs/SAFETY.md#record-integrity)).

[docs/EVALUATION.md](docs/EVALUATION.md) describes the method, its denominators and what the private records do and
do not show.

## Evaluation results

No result of a recorded lab episode is published or reproducible from this repository, and none is claimed here: the
sealed evidence is private, the evaluation is retrospective and not blind, and no episode qualifies as a scientific
sample. What this repository establishes is that the code behaves as its tests describe:

| Measured on 2026-11-27 at the v0.1 export commit, fresh clone, empty home directory | Result |
|---|---|
| Product items of `./odys check --profile export` | all 12 pass, 1,684 tests, with the pinned model runtime installed (`./odys setup --models`); without it the model-contract item is `NOT RUN` and the other 11 pass with 1,673 tests |
| Arena module (`arena-go` item) | 5,736 tests pass in each of four full runs ([details](docs/DEVELOPMENT.md#measured-result)) |
| Declared unavailable, never counted as passed | 5 items, 4 commands and 73 tests that need private evidence, research records or Git history |
| Mission Control demonstration | 45 records verified by the servers, 0 refused |

## Testing and reproducibility

`./odys check --profile export` runs the public test profile: the product checks plus every Go package of the arena
module, with refusing stand-ins for `kubectl`, `docker` and `kind`, the Go module proxy off and nothing written
outside its output directory. Tests that need private lab evidence, the model artifacts or the private Git history
are declared `UNAVAILABLE` by exact test id, with a reason, and are never counted as passed.
[docs/DEVELOPMENT.md](docs/DEVELOPMENT.md) explains the profile and its declarations.

The GitHub Actions workflow (`.github/workflows/odys-check.yml`) runs on pull requests to the integration branch
`release/v0.1-rc1` and on pushes to it. It runs the same profile with the pinned model runtime installed, and a
second job runs the Mission Control web unit tests, typecheck, lint and production build. It only reads the
repository: it holds no secrets and deploys nothing. It first ran on GitHub on 2026-12-03 and runs on every pull
request to that branch.

Three levels of evidence are kept apart in this repository:

- **Offline verification**: the tests above, with refusing stand-ins for the container runtime and the cluster. This
  is what `./odys check` and CI establish, and all that is claimed for the local cluster commands today.
- **Live verification**: a real container runtime, cluster or lab. The local cluster lifecycle and the release builder
  have not been run live from this repository's current state ([LOCAL.md](docs/LOCAL.md#verification-still-to-do),
  [SAFETY.md](docs/SAFETY.md#what-the-release-check-verifies-about-its-inputs)).
- **Release adoption**: a release built by `tools/day9/release/portable-check.sh`, accepted by
  `release_proof.py candidate`, its installed executables matched by `release_proof.verify`, and authorized by a
  human. A passing build or check is not an adoption. The release builder has not yet produced a release from a
  reviewed commit, so nothing built by it has been adopted.

World specifications are reproducible from their seed. Runtime telemetry is not byte-identical across hosts.

## Tech stack

| Area | Technology |
|---|---|
| Control plane, Brain, evaluator, tools | Python 3.12, standard library only |
| Model runtime | Python 3.12.3 with pinned NumPy, SciPy, scikit-learn, XGBoost and pandas |
| Arena executor | Go 1.22 or newer; Kubernetes in kind; Prometheus metrics, OpenTelemetry (OTLP) traces |
| World dependencies | PostgreSQL, Redis, Kafka, RabbitMQ, MinIO |
| Mission Control | Go 1.24 servers; React 19, TypeScript 5.9 and Vite 7; Vitest unit tests (in CI) and Playwright browser tests (run locally) |
| Records | JSON Schema contracts with SHA-256 content seals |

## Documentation

| Document | For |
|---|---|
| [docs/QUICKSTART.md](docs/QUICKSTART.md) | installation and the first demonstration |
| [docs/LOCAL.md](docs/LOCAL.md) | the local Kubernetes environment: install, commands, safety rules, limits |
| [docs/SCENARIOS.md](docs/SCENARIOS.md) | the 14 scenarios: what can be executed, and the remediation capability of each |
| [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) | components, telemetry, models and the Brain |
| [docs/SAFETY.md](docs/SAFETY.md) | governance, permissions and automation boundaries |
| [docs/EVALUATION.md](docs/EVALUATION.md) | evaluation method, results and their limits |
| [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md) | repository layout, tests and contributing |
| [apps/odys-mission-control/README.md](apps/odys-mission-control/README.md) | the Mission Control servers and web interface |
| [contracts/README.md](contracts/README.md) | the shared record formats |

## Limitations and roadmap

- **Scenarios.** None of the 14 runs from this repository. On the Factory lab, 12 of the 14 are supported on the
  pinned release (a private build, not distributed); the other two need a new release. No configuration has completed
  all 14.
- **Local environment.** Not verified on a real container runtime. Its default limits are below what the smallest
  generated world needs, and the worlds of the two independent compounds do not fit a 16 GiB machine at all
  ([capacity](docs/LOCAL.md#limits-of-the-local-profile-and-what-a-scenario-needs)).
- **Seeds.** A locally allocated seed is a candidate: it is not judged against the scenario until the planner
  generates its world, which is part of what is blocked.
- **Lab.** Linux only, one world at a time, small worlds of about 15 to 25 services. The generator can describe
  worlds of up to 200 services; running them in the lab is roadmap work.
- **Models.** The model artifacts are private, so the public code abstains. No detection rate or accuracy is claimed
  for any model or for the Brain.
- **Evaluation.** No episode is a qualified scientific sample: the qualification protocol is proposed, not adopted.
- **Remediation.** Blocked by rule until it is implemented end to end, proven in a supervised test and separately
  authorized.
- **Mission Control.** Loopback only; no operator approval screen; a hosted deployment is not supported.

Roadmap items, without dates: a release procedure for a public executor build and a reviewed local admission path, so
that scenarios run on the local cluster; a smaller world regime for laptops; an evaluated live-observed episode;
a prospective qualification protocol; and a supervised remediation test after the operator authorizes one.

## License

Apache License 2.0: see [LICENSE](LICENSE) and [NOTICE](NOTICE). Third-party notices are in
[THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).

## Author

ODYS is designed and built by Kashyap Pingala ([github.com/psekashyap](https://github.com/psekashyap)).
