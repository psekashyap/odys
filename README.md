<p align="center"><img src="docs/images/odys-wordmark.svg" alt="ODYS" width="240"></p>

# ODYS

ODYS is a Kubernetes fault-experiment and AIOps evaluation system. It generates disposable service worlds from a
seed, injects bounded faults into them, lets frozen machine-learning models and a rule-based Brain observe only what
an on-call engineer could have seen, and then judges what they detected and decided with an independent evaluator
that holds the ground truth they never saw.

**Why it matters.** Claims about automated incident detection and remediation are hard to check. Evaluation data
often leaks the answer, decisions are graded without having been recorded first, and automated actions run without
bounds. ODYS is built around three controls that make such claims checkable:

- **Ground-truth blinding.** The models and the Brain receive a Brain-safe projection of the telemetry. The injected
  fault, its target and its timing exist only on a separate evaluator plane.
- **Sealed before judged.** Every Brain decision is sealed with a content hash, and cites the evidence it rests on,
  before any evaluator reads the truth.
- **Governance that cannot act.** Every proposed action passes explicit governance rules, and the remediation
  executor is never constructed. The Brain runs in OBSERVE mode and the models in SHADOW mode.

> **Status: v0.1, a personal engineering and research project.** It is not production software. Nothing in this
> release acts on a system, no detection rate is claimed, and the experiment lab needs a dedicated Linux host and
> human approvals. The public repository runs the demonstration and the test suite; the trained model artifacts and
> the recorded lab evidence are private, and the lab workflow needs the operator's private release build and approval
> records, so it cannot be reproduced from this repository alone.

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
use the ground truth, orange is human authority, dashed purple is private, and dashed grey is blocked or planned. Every diagram in these
documents uses the same colours. [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) describes each part.

| Part | Path | Role |
|---|---|---|
| Factory control plane | `ops/factory/v2/` | scenario catalog, planning, admission, safety policy, lifecycle, campaign records |
| Arena executor | `arena/` (Go) | world generation, traffic, fault actuators, telemetry capture, cleanup; the only Kubernetes writer |
| Model streams | `apps/odys-models/` | six frozen anomaly models scored in SHADOW mode, or an explicit abstention |
| Brain | `apps/odys-brain/` | detection, competing hypotheses, bounded read-only investigation, sealed decisions |
| Governance | `ops/factory/v2/governance.py`, `ops/factory/v2/connector/` | policy verdicts on proposed actions; the executor stays disabled |
| Evaluator | `ops/factory/v2/` (`brain_scorecard.py`, `decision_eval*.py`, `tools/episode_science.py`) | judges detection, diagnosis, action and recovery against the truth |
| Mission Control | `apps/odys-mission-control/` (Go, React) | two read-only servers and a web interface; every response carries a data-state label |
| Contracts | `contracts/` | JSON Schemas and seal rules for features, scores, decisions and traces |

## What is verified, experimental or private

| Capability | State | How it is established |
|---|---|---|
| Install and run the Mission Control demonstration from a clone | Verified | run in a fresh clone with an empty home directory ([quick start](docs/QUICKSTART.md)) |
| Public test profile `./odys check --profile export` | Verified | 7,420 tests pass in a fresh clone with the pinned model runtime installed, the same in three consecutive full runs; without the runtime the model-contract item is `NOT RUN` and 7,409 pass ([details](docs/DEVELOPMENT.md#measured-result)) |
| Deterministic world generation from a seed | Verified | arena world-generation tests |
| Brain-safe projection with no ground-truth fields | Verified | arena leakage tests; Brain input guard tests |
| Brain decisions: OBSERVE or SHADOW only, sealed, every claim linked to evidence | Verified | Brain and contract tests on synthetic fixtures |
| Governance: decision TTL, deduplication, token buckets, blast radius, cooldown, human approval; executor never constructed | Verified | governance and connector tests |
| Independent evaluation reads the truth only after decisions are sealed | Verified | evaluator tests on synthetic fixtures |
| Mission Control: two origins, closed label set, the label `LIVE` never emitted | Verified | Mission Control Go tests |
| Live observation of a running episode | Experimental | implemented and offline-tested; no evaluated live run is reported |
| 5-second Brain telemetry plane | Experimental | opt-in; offline-tested |
| Model scoring | Private | needs the frozen model artifacts, which are not published; the public code abstains with `UNAVAILABLE` |
| Results of recorded lab episodes | Private | sealed evidence is not published; see [docs/EVALUATION.md](docs/EVALUATION.md) |
| Live remediation, a learning loop, lab worlds larger than about 25 services | Planned | blocked by project rule or not implemented |
| macOS, Windows, hosted Mission Control | Unsupported | |

## Screenshots

All screenshots show the public demonstration (`./odys demo`), which runs on **synthetic** records; each view
carries its SYNTHETIC label. No lab evidence is shown.

| | |
|---|---|
| [![World perspective: a generated service world with a synthetic fault window](docs/images/mission-control-world.png)](docs/images/mission-control-world.png) | [![ODYS Replay: the Brain's sealed investigation of a synthetic incident](docs/images/mission-control-replay.png)](docs/images/mission-control-replay.png) |
| **World.** A generated service world and its error symptoms over the episode timeline. | **Replay.** The Brain's sealed decisions on one incident: hypotheses, evidence, recommendation (SHADOW, never executed). |
| [![Brain perspective: the Brain-safe telemetry matrix](docs/images/mission-control-brain.png)](docs/images/mission-control-brain.png) | [![AI Observability: six SHADOW model streams with scores and abstentions](docs/images/mission-control-models.png)](docs/images/mission-control-models.png) |
| **Brain.** What the Brain may see: Brain-safe metrics, logs, traces and events, with no ground truth. | **Models.** The six frozen SHADOW streams of a synthetic episode: per stream, its records (or `NO_RECORD`), its parity status and why it did not score. |
| [![Evaluator origin: independent evaluation of the synthetic episode](docs/images/mission-control-evaluator.png)](docs/images/mission-control-evaluator.png) | |
| **Evaluator.** The separate, authenticated evaluator origin: episode science for the synthetic episode (the experiment worked; it is refused as a scientific sample). The demo loads no decision-evaluation records, and the panel says so. | |

## Quick start

On Linux with Python 3.12, Git, Go 1.24 (or 1.21 or newer) and Node 22.12 or newer:

```bash
git clone https://github.com/psekashyap/odys.git && cd odys
./odys setup --check     # prerequisites, with the version found
./odys setup             # web dependencies and Go modules (network access once)
./odys demo              # Mission Control: http://127.0.0.1:8740 (Brain-safe), http://127.0.0.2:8741 (evaluator)
./odys ui down           # stop it
```

The demonstration needs no Kubernetes cluster, no keys and no private data. Its records are synthetic and labelled as
such. [docs/QUICKSTART.md](docs/QUICKSTART.md) explains what you see and how to troubleshoot.

## How detection and decisions work

1. **Telemetry.** During an episode the executor captures metrics, logs, traces and Kubernetes status from the world
   and projects them through an allowlist into a Brain-safe view.
2. **Models (SHADOW).** Six frozen anomaly models (rules, isolation forest, autoencoder, gradient-boosted trees and
   two fitted formulas) score each service per 15-second window, or abstain with a recorded reason such as a runtime
   mismatch or missing history. Their scores never drive an action.
3. **Brain (OBSERVE).** The Brain detects symptoms with fixed thresholds against the opening baseline, forms competing
   hypotheses (error rate, latency, pod crash, bad deployment, database lock contention, cache, object-store and
   queue-consumer slowdowns, resource saturation), and runs a bounded, read-only investigation: at most 5 rounds,
   15 queries and 30 seconds. Its decision recommends an action, refuses, or finds no action needed, and every claim
   cites evidence items by source hash and JSON pointer. Admitted model scores are cited as context but carry no
   decision weight.
4. **Governance.** Each recommended action is checked against explicit rules. An allowed action goes to an executor
   stand-in that refuses and counts its own construction.
5. **Evaluation.** After the decisions are sealed, the evaluator reads the ground truth and judges detection delay,
   root cause, action or justified inaction, policy compliance and recovery.

Details: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).

## Safety and governance

- Every live experiment needs human approval records with expiry: a release authorization for the exact executor
  build and a lab scope naming the cluster, plus a scenario budget when a catalog campaign runs. The top-level `odys`
  command never authorizes or launches anything. The Factory command (`ops/factory/v2/bin/odys factory run`) starts an
  episode only when those records verify, and its `--authorize` flag records that one invocation as the operator's
  bounded authorization for exactly one episode on a Factory-owned lab ([details](docs/SAFETY.md#human-authority-over-experiments)).
- The arena executor is the only Kubernetes writer, under a single-writer lock, a STOP latch, an independent resource
  guard that checks every 15 seconds, and a host capacity gate. Cleanup and world destruction always run; a failed
  cleanup fails the run and stops a campaign.
- Application remediation is off. Governance limits are demonstration defaults, approvals are files rather than
  signatures, and the executor is never built. Experiment-safety restoration (removing the injected fault) stays on.

[docs/SAFETY.md](docs/SAFETY.md) lists every control, its code and its limits.

## Testing and reproducibility

`./odys check --profile export` runs the public test profile: the product checks plus every Go package of the arena
module, with refusing stand-ins for `kubectl`, `docker` and `kind`, the Go module proxy off and nothing written outside
its output directory. Tests that need private lab evidence, the model artifacts or the private Git history are
declared `UNAVAILABLE` by exact test id, with a reason, and are never counted as passed.
[docs/DEVELOPMENT.md](docs/DEVELOPMENT.md) explains the profile and its declarations.

The GitHub Actions workflow runs the same profile with the pinned model runtime installed, and a second job runs the
Mission Control web unit tests, typecheck, lint and production build.

World specifications are reproducible from their seed. Runtime telemetry is not byte-identical across hosts.

## Evaluation results

No result of a recorded lab episode is published or reproducible from this repository, and none is claimed here: the
sealed evidence is private, the evaluation is retrospective and not blind, and no episode qualifies as a scientific
sample. What this repository establishes is that the code behaves as its tests describe:

| Measured on 2026-11-27, fresh clone, empty home directory | Result |
|---|---|
| Product items of `./odys check --profile export` | all 12 pass, 1,684 tests, with the pinned model runtime installed (`./odys setup --models`); without it the model-contract item is `NOT RUN` and the other 11 pass with 1,673 tests |
| Arena module (`arena-go` item) | 5,736 tests pass in each of four full runs ([details](docs/DEVELOPMENT.md#measured-result)) |
| Declared unavailable, never counted as passed | 5 items, 4 commands and 73 tests that need private evidence, research records or Git history |
| Mission Control demonstration | 45 records verified by the servers, 0 refused |

[docs/EVALUATION.md](docs/EVALUATION.md) describes the evaluation method, its denominators and what the private
records do and do not show.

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
| [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) | components, telemetry, models and the Brain |
| [docs/SAFETY.md](docs/SAFETY.md) | governance, permissions and automation boundaries |
| [docs/EVALUATION.md](docs/EVALUATION.md) | evaluation method, results and their limits |
| [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md) | repository layout, tests and contributing |
| [apps/odys-mission-control/README.md](apps/odys-mission-control/README.md) | the Mission Control servers and web interface |
| [contracts/README.md](contracts/README.md) | the shared record formats |

## Limitations and roadmap

- **Lab.** Linux only, one world at a time, small worlds of about 15 to 25 services. The generator can describe
  worlds of up to 200 services; running them in the lab is roadmap work.
- **Scenarios.** 12 of the 14 catalog scenarios are supported on the pinned lab release (a private build, not
  distributed); the other two need a new release.
- **Models.** The model artifacts are private, so the public code abstains. No detection rate or accuracy is claimed
  for any model or for the Brain.
- **Evaluation.** No episode is a qualified scientific sample: the qualification protocol is proposed, not adopted.
- **Remediation.** Blocked by rule until it is implemented, proven in a supervised test and separately authorized.
- **Mission Control.** Loopback only; no operator approval screen; a hosted deployment is not supported.

Roadmap items, without dates: an evaluated live-observed episode on the pinned release, larger lab worlds, a
prospective qualification protocol, and a supervised remediation test after the operator authorizes one.

## License

Apache License 2.0: see [LICENSE](LICENSE) and [NOTICE](NOTICE). Third-party notices are in
[THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).

## Author

ODYS is designed and built by Kashyap Pingala ([github.com/psekashyap](https://github.com/psekashyap)).
