<p align="center"><img src="docs/images/odys-wordmark.svg" alt="ODYS" width="240"></p>

# ODYS

ODYS is a system for testing automated incident detection and response on Kubernetes. It generates disposable
service worlds from a seed, injects bounded faults into them, lets frozen anomaly models and a rule-based decision
engine (the Brain) observe only what an on-call engineer could have seen, and then judges what they detected and
decided with an independent evaluator that holds the ground truth they never saw.

> **Status: v1 (v1.0.0) in preparation, a personal engineering and research project. Not production software.**
> From this repository you can run the Mission Control demonstration on synthetic records, the test suite, local kind
> clusters that ODYS creates, and all 14 fault scenarios on them with `./odys run`. The cluster and scenario commands
> are tested offline only: the live run on a real VM has not happened yet, and the v1.0.0 tag follows it
> ([what works and what does not](#what-works-and-what-does-not)). No `odys` command executes a remediation on a
> cluster today, and no detection rate is claimed.

## The problem

Claims about automated incident detection and remediation are hard to check. Evaluation data often leaks the
answer, decisions are graded without having been recorded first, and automated actions run without bounds. ODYS is
built around three controls that make such claims checkable:

- **Ground-truth blinding.** The models and the Brain receive a Brain-safe projection of the telemetry, built from an
  allowlist. The injected fault, its target and its timing exist only on a separate evaluator plane.
- **Sealed before judged.** Every Brain decision is sealed with a content hash and cites the evidence it rests on
  before any evaluator reads the truth.
- **Governed remediation.** Every proposed action passes explicit rules and is recorded with its verdict. HIGH actions
  need an approval, models can never trigger one, and one connector Engine is the only code that can execute an
  action. The Brain decides in OBSERVE mode and the models score in SHADOW mode.

## Architecture

```mermaid
flowchart LR
  OP["Person<br/>odys run, approve<br/>HIGH actions"]:::human

  subgraph LAB["Lab host: Linux, kind"]
    CP["Factory control plane<br/>catalog, planner, admission"]:::core
    EX["Arena executor<br/>the only Kubernetes writer"]:::writer
    W[("Disposable world<br/>generated from a seed")]:::writer
  end

  subgraph BSP["Brain-safe plane"]
    M["Six frozen model streams<br/>SHADOW"]:::core
    B["ODYS Brain<br/>OBSERVE"]:::core
    G["Governance<br/>rules, approvals"]:::core
  end

  subgraph EVP["Evaluator plane"]
    T["Ground truth<br/>scenario, fault, target"]:::truth
    E["Independent evaluator<br/>and episode science"]:::truth
  end

  MC["Mission Control<br/>two loopback origins"]:::core
  R[("Model artifacts,<br/>sealed lab evidence")]:::private
  RX["Connector Engine<br/>live path, not<br/>routed by odys"]:::planned

  OP --> CP --> EX --> W
  EX -- "Brain-safe views" --> M --> B --> G
  EX -- "sealed episode" --> T --> E
  B -- "sealed decisions" --> E
  M --> MC
  B --> MC
  G --> MC
  E --> MC
  R -. "private" .-> M
  G -. "live only" .-> RX
  B -- "sealed decisions" --> IR["Incident reports"]:::core
  IR --> MC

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
use the ground truth, orange is human authority, dashed purple is private, and dashed grey is not yet exercised.
Every diagram in these documents uses the same colours. [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) describes each
part.

| Part | Path | Role |
|---|---|---|
| Factory control plane | `factory/` | scenario catalog, planning, admission, safety policy, lifecycle, campaign records |
| Arena executor | `arena/` (Go) | world generation, traffic, fault actuators, telemetry capture, cleanup; the only Kubernetes writer |
| Local environment | `factory/local_env.py`, `apps/odys-cli/odys_local.py` | one to eight disposable, bounded kind clusters that ODYS owns, and the episodes `odys run` starts on them |
| Model streams | `apps/odys-models/` | six frozen anomaly models scored in SHADOW mode, or an explicit abstention |
| Brain | `apps/odys-brain/` | detection, competing hypotheses, bounded read-only investigation, sealed decisions |
| Governance | `factory/governance.py`, `factory/connector/` | policy verdicts on proposed actions, approvals, and the connector Engine, the only executor |
| Evaluator | `factory/` (`decision_eval.py`, `post_seal_leakage.py`, `model_authority.py`, `tools/episode_science.py`) | judges detection, diagnosis, action and recovery against the truth; decides what model authority is earned |
| Incident reports | `apps/odys-reports/` | `./odys report <EPISODE>`: a report per incident from sealed records, as a template or with a grounded narrator |
| Mission Control | `apps/odys-mission-control/` (Go, React) | two loopback servers and a web interface; every response carries a data-state label; approve and deny are its only writes |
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

With Docker, kind, kubectl and Go installed:

```bash
./odys setup                        # build the arena executables and runtime image of THIS checkout
./odys up [--clusters N]            # N bounded, disposable kind clusters that ODYS owns (default 1)
./odys scenarios                    # the 14 scenarios by name: pod-crash, bad-deploy, chained-errors-pod-crash, ...
./odys run service-errors           # one bounded Factory episode, with a seed chosen for you
./odys run --all --profile medium   # the 14 scenarios, one after the other
./odys report <EPISODE>             # incident reports for one episode, after its post-seal output exists
./odys status                       # build, policy, clusters, STOP, locks, and what `run` would refuse on
./odys stop                         # STOP every cluster: a running episode stops and cleans up
./odys down                         # verify that ODYS created the cluster(s), then delete them
```

There is no approval step: `odys run` is the request, and the Factory checks what protects the cluster and the host
before every episode. ODYS never touches a cluster it did not create or your `~/.kube/config`. Every command takes
`--json` and has documented exit codes ([QUICKSTART.md](docs/QUICKSTART.md#exit-codes)), so it can be scripted.

How far each command has been verified:

| Command | Verified on a real system | Verified in tests only |
|---|---|---|
| `./odys setup`, `./odys demo`, `./odys check` | yes: fresh clone on Linux | |
| `./odys up`, `status`, `stop`, `down` | **no** | against a simulated Docker, kind and kubectl: creation, caps, ownership, several clusters, provider images, refusals, teardown |
| `./odys run <S>\|--all` | **no** | through the real entry point, odys_local.py and the adapter to a real Factory child and its `run_family`, with the episode runner and cluster replaced (`factory/tests/test_odys_spine.py`, `test_local_env.py`) |

[docs/QUICKSTART.md](docs/QUICKSTART.md) has the installation notes for Linux and macOS, the safety rules and the open
verification steps.

### Seeds, and reproducing a world

A seed fixes a generated world, and you never have to manage one. `./odys run service-errors` takes the next seed of that
scenario's stream, reserves it for the running command and records it in a sealed plan together with everything else
that determines the world: the world regime and profile, the source revision of the generator, and the limits.

A seed is derived from the cluster identity, the scenario and an index, before any world exists, so it cannot depend
on an outcome. Reservation and consumption are atomic under one lock; a consumed seed is never allocated again; a
deliberate repeat is recorded as a reproduction, never as a new sample. This is the Factory's seed stream, reused
unchanged. A plan that stops before anything was created releases its seed again.
[docs/QUICKSTART.md](docs/QUICKSTART.md#seeds) describes the lifecycle.

## What works and what does not

| Capability | State | How it is established |
|---|---|---|
| Install and run the Mission Control demonstration from a clone | Verified | run in a fresh clone with an empty home directory ([quick start](docs/QUICKSTART.md)) |
| Public test profile `./odys check --profile export` | Verified on an earlier tree; not yet measured on the current one | 7,420 tests passed on 2026-11-27 in a fresh clone with the pinned model runtime, in three consecutive runs; a baseline run on 2026-12-03 passed 12 items with 7,613 tests ([details](docs/DEVELOPMENT.md#earlier-measured-results)) |
| Deterministic world generation from a seed | Verified | arena world-generation tests |
| Brain-safe projection with no ground-truth fields | Verified | arena leakage tests; Brain input guard tests |
| Brain decisions: OBSERVE or SHADOW only, sealed, every claim linked to evidence | Verified | Brain and contract tests on synthetic fixtures |
| Governance: decision TTL, action basis, deduplication, token buckets, blast radius, cooldowns, approval of HIGH actions | Verified | governance and connector tests |
| Earned model authority (SHADOW, ADVISE per stream; capped at ADVISE in v1) | Implemented and tested; promotions are report-only, demotions apply; no level has been assessed on real evidence | model-authority and governance tests |
| Incident reports (`./odys report`) | Implemented and tested; a strict per-sentence check rejects any narrator text it cannot ground, and the template is shown | report tests on synthetic records |
| Independent evaluation reads the truth only after decisions are sealed | Verified | evaluator tests on synthetic fixtures |
| Mission Control: two origins, closed label set, the label `LIVE` never emitted | Verified | Mission Control Go tests |
| Local cluster lifecycle: `./odys up`, `status`, `stop`, `down`, one to eight clusters | Implemented, not verified on a real runtime | tests on a simulated runtime, including interrupted and failed starts; [open steps](docs/QUICKSTART.md#verification-still-to-do) |
| Automatic seed allocation, reservation, consumption, plan records | Implemented and tested; never exercised by a real run | 22 tests in `factory/tests/test_local_seeds.py`, including concurrent allocation across processes, killed processes and re-derivation of recorded seeds |
| Running a fault scenario from this repository (`./odys run`) | Implemented, not verified on a real runtime | the 14 scenarios reach the Factory runner in tests with the runner and cluster replaced; [docs/SCENARIOS.md](docs/SCENARIOS.md) |
| Live observation of a running episode | Experimental | implemented and offline-tested; no evaluated live run is reported |
| Model scoring | Private | needs the frozen model artifacts, which are not published; the public code abstains with `UNAVAILABLE` |
| Executed application remediation | **None from `odys run`; 0 of 14 scenarios verified** | [remediation capability](docs/SCENARIOS.md#remediation-capability) |
| macOS | **Not verified.** The `odys` entry point and the local cluster commands avoid Linux-only tools; the demonstration has not been tried there | [docs/QUICKSTART.md](docs/QUICKSTART.md#installing-the-prerequisites) |
| Large worlds | Admission calibrated on live usage; largest operated live: 84 services with a fault, an executed restart and a credited recovery, 55 services healthy (24-vCPU host, 2026-12-09); large-dense refused by the guard's traffic ceilings | [docs/SCALE.md](docs/SCALE.md#measured-2026-12-09-one-24-vcpu--96-gib-host) |
| Windows, hosted Mission Control | Unsupported | |

## What is automated

| Step | Automated | By |
|---|---|---|
| World generation, fault injection, fault removal, cleanup, world destruction | yes, on a cluster ODYS created | the arena executor |
| Telemetry capture and the Brain-safe projection | yes | the arena executor |
| Model scoring (SHADOW) | yes, with the private artifacts; otherwise an explicit abstention | the model streams |
| Detection, hypotheses, investigation, a sealed decision | yes | the Brain |
| A verdict on the recommended action | yes | governance |
| Approving a HIGH action | by a person, or by the campaign flag `--approve-high auto` | `./odys approve`, Mission Control |
| **Executing** the recommended action | **not from `odys run` today** | the connector Engine, on the live path only ([SAFETY.md](docs/SAFETY.md#the-executor)) |
| An incident report per incident | on request | `./odys report` |
| Evaluation against the ground truth | yes, after the decisions are sealed | the evaluator |
| Starting a Factory experiment | on request | `./odys run`, on a cluster ODYS created |

Removing an injected fault is experiment safety, done by the executor. It is never counted as remediation by the
Brain.

## How detection and decisions work

1. **Telemetry.** During an episode the executor captures metrics, logs, traces and Kubernetes status from the world
   and projects them through an allowlist into a Brain-safe view.
2. **Models (SHADOW).** Six frozen anomaly models (rules, isolation forest, autoencoder, gradient-boosted trees and
   two fitted formulas) score each service per 15-second window, or abstain with a recorded reason such as a runtime
   mismatch or missing history. In v1 a stream at most raises confidence (ADVISE): no model is the basis of an action,
   and no model can trigger a HIGH action ([EVALUATION.md](docs/EVALUATION.md#earned-model-authority)).
3. **Brain (OBSERVE).** The Brain detects symptoms with fixed thresholds against the opening baseline, forms competing
   hypotheses (error rate, latency, pod crash, bad deployment, database lock contention, cache, object-store and
   queue-consumer slowdowns, resource saturation), and runs a bounded, read-only investigation: at most 5 rounds,
   15 queries and 30 seconds. Its decision recommends at most one action (for example restart, scale, rollback or
   escalation to a human), refuses, or finds no action needed, and every claim cites evidence items by source hash and
   JSON pointer.
4. **Governance.** Each recommended action is checked against explicit rules; rollback, terminating database
   connections and load shedding are HIGH and also need an approval. In `odys run` this happens after the episode is
   sealed, and an allowed action goes to an executor stand-in that refuses and counts.
5. **Evaluation.** After the decisions are sealed, the evaluator reads the ground truth and judges detection, root
   cause, action, governance compliance and recovery, and checks that no truth leaked into the Brain's view or output.

Details: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).

## Mission Control

Mission Control is a web interface over two servers on separate loopback origins: one serves only what the Brain and
the models were allowed to see, the other serves the evaluator's records and requires a session token
(`./odys ui token`). `./odys demo` serves synthetic records; `./odys ui up [<post-seal dir>]` serves the records of a
campaign, including its incident reports. Its only writes are approve and deny of a waiting HIGH action, which need
the per-session token in the URL that `./odys ui up` prints. A tab opened without it, for example over an SSH tunnel
(`ssh -L 8740:127.0.0.1:8740 …`, then http://127.0.0.1:8740), offers "Unlock decisions": paste the token that
`./odys ui token --approve` prints; the tab keeps it until it is closed. Every response carries one data-state label (`SYNTHETIC`, `REPLAY`, `SHADOW`,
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

- **Only clusters ODYS created.** `./odys up` creates bounded, disposable kind clusters and records their identity;
  every later command verifies it before any change. Running ODYS on a cluster it created is the consent: there is
  no release authorization, lab scope, scenario budget or policy adoption to record.
- **Who can start an experiment.** `./odys run`, on such a cluster, with the build of this checkout
  (`BUILD-MANIFEST.json`, written by `./odys setup`) and the committed default safety policy
  (`factory/policy/safety-policy.json`, whose guard ceilings cannot be set below the ones the executor enforces)
  ([details](docs/SAFETY.md#who-can-start-an-experiment)).
- **Bounded experiments.** The arena executor is the only Kubernetes writer, under a single-writer lock, a STOP latch,
  an independent resource guard that checks every 15 seconds, and a host capacity gate. Cleanup and world destruction
  always run; a failed cleanup fails the run and stops a campaign.
- **One executor.** The connector Engine is the only code that can execute a remediation, under least-privilege RBAC
  that `odys run` grants per world and removes at teardown. `odys run` governs after the seal with an executor that
  refuses, so nothing is executed on a cluster today
  ([what stands between a decision and execution](docs/SCENARIOS.md#what-stands-between-a-decision-and-execution)).
- **What is not claimed.** Nothing verifies which person typed a command.

[docs/SAFETY.md](docs/SAFETY.md) lists every control, its code and its limits.

## Scientific method

- The truth of an episode is sealed before the fault is injected, and read only after the Brain's decisions are
  sealed. Every truth read is logged before the file is opened.
- The Brain and the models see data only up to their decision cutoff; evidence citations are verified by hash.
- A model that cannot score abstains with a reason. An abstention is never counted as a miss or a pass.
- Whether an experiment worked and whether it may be used as a scientific sample are two separate answers. The
  qualification protocol is proposed, not adopted, so every episode today is refused as a sample, and none is
  eligible for training.
- Content hashes protect data and evidence (sealed episodes, decisions, model artifacts, build manifests); the
  evaluator's own source is not hash-pinned, and every record names the commit that produced it.
- The sealed records of the Factory, the Brain and the live observer are published atomically: a reader sees no file
  or the whole record, an existing record is never replaced, and the hash the Factory records for one is the hash of
  the stored file ([what is and is not guaranteed, and the writers not yet converted](docs/SAFETY.md#record-integrity)).

[docs/EVALUATION.md](docs/EVALUATION.md) describes the method, its denominators and what the private records do and
do not show.

## Evaluation results

No result of a recorded lab episode is published or reproducible from this repository, and none is claimed here: the
sealed evidence is private, the evaluation is retrospective and not blind, and no episode qualifies as a scientific
sample. What this repository establishes is that the code behaves as its tests describe:

| Measured on 2026-11-27 on the first public export (commit 6669b64), fresh clone, empty home directory | Result |
|---|---|
| Product items of `./odys check --profile export` | all 12 pass, 1,684 tests, with the pinned model runtime installed (`./odys setup --models`); without it the model-contract item is `NOT RUN` and the other 11 pass with 1,673 tests |
| Arena module (`arena-go` item) | 5,736 tests pass in each of four full runs ([details](docs/DEVELOPMENT.md#earlier-measured-results)) |
| Declared unavailable at that time, never counted as passed | 5 items, 4 commands and 73 tests that need private evidence, research records or Git history |
| Mission Control demonstration | 45 records verified by the servers, 0 refused |

These counts are history. The tree has been restructured since, and the profile has not been measured again on it.

## Testing and reproducibility

`./odys check --profile export` runs the public test profile: the product checks plus every Go package of the arena
module, with refusing stand-ins for `kubectl`, `docker` and `kind`, the Go module proxy off and nothing written
outside its output directory. Tests that need private lab evidence, the model artifacts or the private Git history
are declared `UNAVAILABLE` by exact test id, with a reason, and are never counted as passed.
[docs/DEVELOPMENT.md](docs/DEVELOPMENT.md) explains the profile and its declarations.

The GitHub Actions workflow (`.github/workflows/odys-check.yml`) runs on pull requests to `main`, on pushes to `main`
and by hand. It runs the same profile with the pinned model runtime installed, and a second job runs the Mission
Control web unit tests, typecheck, lint and production build. It only reads the repository: it holds no secrets and
deploys nothing. The `main` branch does not exist yet; it and the v1.0.0 tag follow the live VM validation.

Three levels of evidence are kept apart in this repository:

- **Offline verification**: the tests above, with refusing stand-ins for the container runtime and the cluster. This
  is what `./odys check` and CI establish, and all that is claimed for the local cluster commands today.
- **Live verification**: a real container runtime, cluster or lab. The current tree has not been run live: the run on
  a real VM is still to do ([QUICKSTART.md](docs/QUICKSTART.md#verification-still-to-do)).
- **Build identity**: `./odys setup` builds the executables of this checkout and records their content hashes in
  `BUILD-MANIFEST.json`; every episode verifies the installed executables against it.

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
| [docs/QUICKSTART.md](docs/QUICKSTART.md) | installation, the demonstration, the local clusters, `odys run`, `odys report`, exit codes, known limitations |
| [docs/SCENARIOS.md](docs/SCENARIOS.md) | the 14 scenarios by name (`./odys scenarios`): what each injects, what can be executed, and the remediation capability of each |
| [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) | components, telemetry, models and the Brain |
| [docs/SAFETY.md](docs/SAFETY.md) | automation boundaries, cluster safety, governance, the executor, permissions |
| [docs/FORMAL-VERIFICATION.md](docs/FORMAL-VERIFICATION.md) | the TLA+ model of the safety kernel, its checked bounds and mutants, and conformance of real runs |
| [docs/EVALUATION.md](docs/EVALUATION.md) | evaluation method, the leakage verdict, model authority, results and their limits |
| [docs/SCALE.md](docs/SCALE.md) | world sizes, admission per profile, the caps of a 32-vCPU host |
| [docs/DATASET.md](docs/DATASET.md) | the training dataset release and how it is installed |
| [docs/OBSERVABILITY.md](docs/OBSERVABILITY.md) | ODYS's own metrics, traces, alerts and SLOs, kept apart from the world's telemetry |
| [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md) | repository layout, naming, tests and contributing |
| [apps/odys-mission-control/README.md](apps/odys-mission-control/README.md) | the Mission Control servers and web interface |
| [contracts/README.md](contracts/README.md) | the shared record formats |

## Limitations and roadmap

- **Scenarios.** The 14 reach the Factory runner from this repository in tests; no configuration has completed all 14
  on a real cluster.
- **Local environment.** Not verified on a real container runtime. The worlds are not a laptop workload: the
  smallest needs about 7.5 CPUs and 11 GiB ([installing](docs/QUICKSTART.md#installing-the-prerequisites)).
- **Worlds.** Linux only, one world per cluster at a time. Profiles up to 200 services are admitted on usage calibrated
  on live worlds ([SCALE.md](docs/SCALE.md)); the largest run live is 84 services.
- **Models.** The model artifacts are private, so the public code abstains. No detection rate or accuracy is claimed
  for any model or for the Brain.
- **Evaluation.** No episode is a qualified scientific sample: the qualification protocol is proposed, not adopted.
- **Remediation.** `odys run` executes nothing today. The live path through the connector Engine exists in code and
  has been tested against stand-ins only.
- **Incident reports.** The narrator (Claude when `ANTHROPIC_API_KEY` is set) is held to a strict per-sentence check
  that rejects often; one failing sentence means the template report is shown, with the reason recorded. The
  template-only report needs no key.
- **Known limitations** of the current code (memory balloon hosts, `--plan` with `bad-deploy` and `errors-plus-bad-deploy`, `chained-latency-pod-crash`) are listed in
  [QUICKSTART.md](docs/QUICKSTART.md#known-limitations).
- **Mission Control.** Loopback only; a hosted deployment is not supported.

Roadmap items, without dates: the live VM validation with all 14 scenarios, then `main` and the v1.0.0 tag; a smaller
world regime for laptops; an evaluated live-observed episode; a prospective qualification protocol; and a supervised
remediation test on a disposable world.

## License

Apache License 2.0: see [LICENSE](LICENSE) and [NOTICE](NOTICE). Third-party notices are in
[THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).

## Author

ODYS is designed and built by Kashyap Pingala ([github.com/psekashyap](https://github.com/psekashyap)).
