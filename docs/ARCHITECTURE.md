# Architecture

ODYS has four parts: a Factory that runs bounded fault experiments in disposable Kubernetes worlds, a Brain-safe plane
where frozen models and the Brain observe, an evaluator plane that holds the ground truth, and Mission Control, which
shows both planes from separate origins. The overview diagram is in the [README](../README.md#architecture); this page
follows the data through the system. Safety controls are in [SAFETY.md](SAFETY.md) and the experiment and evaluation
lifecycle in [EVALUATION.md](EVALUATION.md).

Colours are the same in every diagram: blue is implemented and public, green writes to Kubernetes, red holds or uses
the ground truth, orange is human authority, dashed blue is implemented but experimental, dashed purple is private and
dashed grey is blocked or planned.

## Components

| Component | Path | Language | Responsibility |
|---|---|---|---|
| Entry point | `odys` | bash | routes to the tools with an exact option allowlist; refuses outputs inside protected trees |
| Factory control plane | `ops/factory/v2/` (`factory_cli.py`, `build_manifest.py`, `planner.py`, `admission.py`, `safety_policy.py`, `cluster_capacity.py`, `lifecycle.py`, `campaign.py`) | Python | the build of this checkout, planning, admission, safety policy, lifecycle records, and the per-episode seed and id helpers (`campaign.py`; there is no campaign runner) |
| Local environment | `ops/factory/v2/local_env.py`, `apps/odys-demo/odys_local.py` | Python | one to eight disposable, bounded kind clusters that ODYS owns (`odys up`), and the Factory episodes `odys run` starts on them; it reuses the lab's cluster-ownership code ([LOCAL.md](LOCAL.md)) |
| Arena executor | `arena/` (`cmd/arena-gate`, `internal/worldgen`, `internal/episodeharness`, `internal/liveenv`, `internal/brainview`) | Go | world generation, deployment, traffic, fault actuators, telemetry capture, the Brain-safe projection, cleanup |
| Launch path and live observer | `apps/odys-demo/odys_local.py`, `ops/factory/v2/local_env.py` (`execute`), `apps/odys-demo/live_observer.py` | Python | `odys run`: one Factory child per scenario, each launch checked first (STOP, hold files, session, caps, no heavy work on the host); optional live observation |
| Post-seal pipeline | `apps/odys-demo/` (`evidence_pack.py`, `pipeline.py`, `post_episode.sh`, `episode_science_step.py`) | Python, bash | splits a sealed episode into the two planes, replays models, Brain and governance, runs the evaluators |
| Model streams | `apps/odys-models/` | Python | features, bundle trust, runtime pins, parity gates and SHADOW scoring |
| Brain | `apps/odys-brain/` | Python | detection, hypotheses, bounded investigation, sealed decisions and decision sequences |
| Governance | `ops/factory/v2/governance.py`, `ops/factory/v2/connector/` | Python | verdicts on proposed actions; the connector's modes, budgets and audit chain |
| Evaluator | `ops/factory/v2/brain_scorecard.py`, `decision_eval*.py`, `post_seal_leakage_v2.py`, `tools/episode_science.py`, `tools/dataset_provider.py`; `apps/odys-demo/live_eval.py` | Python | detection, diagnosis, action and recovery judged against the truth; leakage checks; episode science |
| Contracts | `contracts/` | Python, JSON Schema | record formats and seal rules shared by every producer and consumer |
| Mission Control | `apps/odys-mission-control/` | Go, TypeScript | the Brain-safe and evaluator servers, record verification, the web interface |
| Check | `tools/check/` | Python | the test runner and its profiles |

## Worlds and scenarios

The arena generates a world from a seed (`arena/internal/worldgen/generator.go`): services with synchronous calls and
asynchronous queues, and their dependencies (PostgreSQL, Redis, Kafka, RabbitMQ, MinIO). The same seed gives the same
world specification and the same bundle hash. Five size regimes are defined, from 15 to 25 services up to 120 to 200
services (`regimes.go`). The Factory planner launches only the smallest regime, plus the next one for compounds of two
independent faults (`ops/factory/v2/planner.py`); larger worlds are generated in tests but are not run in the lab.

The scenario catalog of the pinned release has 9 single faults and 5 compounds: pod crash, service latency,
application error-rate regression, database lock contention, Redis latency, a bad deployment that passes readiness
but returns errors, Kafka and RabbitMQ consumer slowdowns and object-storage latency, and compounds that chain one of
these into a pod crash or run two of them on unrelated services. Twelve are supported on the pinned release. The
[quick start](QUICKSTART.md#other-commands-that-work-without-a-lab) lists the catalog ids.

## Telemetry and the Brain-safe projection

```mermaid
flowchart TB
  subgraph WORLD["Disposable world: one namespace"]
    direction LR
    TD["Traffic driver"]:::writer --> SVC["Generated services<br/>instrumented"]:::writer --> DEP[("Postgres, Redis, Kafka,<br/>RabbitMQ, MinIO")]:::writer
  end

  subgraph CAP["Telemetry capture: four planes"]
    direction LR
    PR["Metrics<br/>Prometheus, 15 s step"]:::core
    P5["Metrics, 5 s step<br/>opt-in Brain plane"]:::exp
    LG["Logs"]:::core
    TR["Traces<br/>OTLP trace sink"]:::core
    KS["Kubernetes status<br/>pods, deployments, events"]:::core
    PR ~~~ P5 ~~~ LG ~~~ TR ~~~ KS
  end

  WORLD --> CAP
  CAP --> BV["Brain-safe projection<br/>constructive allowlist"]:::core
  BV -- "during the episode:<br/>metrics and status only" --> LL["Live lane<br/>one view per window"]:::exp
  BV -- "final capture" --> SA[("Sealed stage<br/>SHA256SUMS")]:::writer
  SA --> EP["Evidence pack"]:::core
  EP --> BS["Brain-safe views"]:::core
  EP --> TT["Evaluator truth"]:::truth

  classDef core fill:#e8f1fb,stroke:#2b6cb0,color:#1a202c
  classDef writer fill:#e6f4ea,stroke:#2f855a,color:#1a202c
  classDef truth fill:#fdecec,stroke:#c53030,color:#1a202c
  classDef human fill:#fff4e0,stroke:#c05621,color:#1a202c
  classDef exp fill:#e8f1fb,stroke:#2b6cb0,color:#1a202c,stroke-dasharray:5 3
  classDef private fill:#f1ebfa,stroke:#6b46c1,color:#1a202c,stroke-dasharray:5 3
  classDef planned fill:#f4f4f4,stroke:#8a8a8a,color:#4a4a4a,stroke-dasharray:5 3
  style WORLD fill:#fafbfc,stroke:#cbd5e0,color:#2d3748
  style CAP fill:#fafbfc,stroke:#cbd5e0,color:#2d3748
```

- **Capture.** The executor collects four planes from the world (`arena/internal/liveenv/collect.go`): Prometheus
  metrics on a 15-second step, runtime logs, traces received by an OTLP trace sink (`arena/internal/tracesink`), and a
  Kubernetes snapshot of pods, deployments and events. The services carry their own instrumentation
  (`arena/internal/telemetry`). An opt-in second metrics plane samples every 5 seconds for the Brain
  (`liveenv/dual_cadence.go`).
- **Projection.** `arena/internal/brainview` builds the Brain-safe view as a constructive allowlist: only named,
  closed-vocabulary fields are copied, so a field that is not on the list cannot reach the view. Leakage tests plant
  hostile values in privileged fields and check that none appears (`brainview/leakage_test.go`,
  `episodeharness/leakage_test.go`).
- **Live lane (experimental).** During an episode the executor can write one Brain-safe view per window, every 60
  seconds by default (`episodeharness/live_lane.go`, `cmd/arena-gate/brain_live.go`). Live views carry metrics and
  Kubernetes status; logs and traces are marked unavailable until the final capture. The observation window opens on
  a whole second, so window boundaries do not reveal the fault instant at sub-second resolution.
- **Seal.** After the run, the stage is sealed with a write-once `SHA256SUMS` list (`ops/factory/v2/arena_episode.py`).
- **Evidence pack.** `apps/odys-demo/evidence_pack.py` splits a sealed episode into Brain-safe views and an evaluator
  part that holds the scenario, the fault, its target and its timing. It checks the archive against its recorded hash
  and runs a structural leakage check first (`ops/factory/v2/baseline_observer.py`).

## Model scoring (SHADOW)

```mermaid
flowchart LR
  BV["Brain-safe view<br/>15 s or 5 s"]:::core --> F["Feature records<br/>each present with<br/>its source, or missing<br/>with a reason"]:::core
  ART[("Frozen model<br/>artifacts: private")]:::private -.-> GT
  F --> GT["Scoreability checks<br/>artifact hash, trust,<br/>runtime pin, parity,<br/>cadence, history,<br/>leakage"]:::core
  GT -- "pass" --> SC["Score record<br/>mode SHADOW"]:::core
  GT -- "fail" --> NS["NOT_SCOREABLE<br/>with the reason"]:::core
  SC --> AD["Score admission<br/>seal, binding, subject,<br/>window, cutoff,<br/>data state, class"]:::core
  AD -- "admitted" --> BR["Brain<br/>cited as context,<br/>no decision weight"]:::core
  AD -- "refused" --> RJ["Listed in the<br/>decision as rejected"]:::core
  SC --> MC["Mission Control<br/>AI Observability"]:::core
  NS --> MC

  classDef core fill:#e8f1fb,stroke:#2b6cb0,color:#1a202c
  classDef writer fill:#e6f4ea,stroke:#2f855a,color:#1a202c
  classDef truth fill:#fdecec,stroke:#c53030,color:#1a202c
  classDef human fill:#fff4e0,stroke:#c05621,color:#1a202c
  classDef exp fill:#e8f1fb,stroke:#2b6cb0,color:#1a202c,stroke-dasharray:5 3
  classDef private fill:#f1ebfa,stroke:#6b46c1,color:#1a202c,stroke-dasharray:5 3
  classDef planned fill:#f4f4f4,stroke:#8a8a8a,color:#4a4a4a,stroke-dasharray:5 3
```

Six frozen streams score each service per 15-second window: a rules model, an isolation forest, an autoencoder,
gradient-boosted trees, and two fitted formulas (`apps/odys-models/odys_models/inventory.py`). They were trained
offline and are never retrained in place.

- **Abstention is explicit.** A stream scores only when its artifact hash, bundle trust, exact runtime pins, parity
  record, input cadence, history and leakage checks all pass. Otherwise its record is `NOT_SCOREABLE` with one of 13
  reasons (`contracts/schemas/odys.model.score.v1.schema.json`). The streams need 5-second samples, so a view with only
  the 15-second plane gives `FEATURE_CADENCE_MISMATCH`.
- **SHADOW only.** Every score record has `mode: SHADOW`; no score triggers anything.
- **Score admission.** Before a score can be cited in a decision it passes one gate (`contracts/odys_contracts.py`,
  `score_admission`): a valid seal, a binding to the same view, episode, subject and window, no data after the decision
  cutoff, a compatible data state, and an evidence class that may be used as decision evidence. Refused scores are
  listed in the decision with the reason. The two fitted-formula streams can score only under a separately adopted
  experimental class, and those scores are always refused as decision evidence.
- **In this repository.** The artifacts are private, so `apps/odys-models/score.py` reports `UNAVAILABLE` (exit
  status 3) and writes no record.

## Brain decisions (OBSERVE)

```mermaid
flowchart LR
  IN["Brain-safe inputs<br/>views, score records"]:::core --> GU["Input guard<br/>evaluator paths and<br/>truth fields refused"]:::core
  GU --> DET["Detection<br/>fixed thresholds,<br/>opening baseline"]:::core
  DET --> HY["Competing<br/>hypotheses<br/>mechanism and<br/>component"]:::core
  HY --> INV["Bounded investigation<br/>read-only queries;<br/>5 rounds, 15 queries,<br/>30 s"]:::core
  INV <--> EVD["Evidence items<br/>source hash and<br/>JSON pointer"]:::core
  INV --> DEC["Decision<br/>recommend, refuse,<br/>no action needed,<br/>insufficient evidence"]:::core
  DEC --> SEAL["Sealed record<br/>content hash, binds<br/>the trace; each claim<br/>cites evidence"]:::core
  SEAL --> SEQ["Reassessment<br/>every 30 s,<br/>bounded horizon"]:::core
  SEQ -.-> DET
  SEAL --> GOV["Governance"]:::core
  SEAL --> EVL["Independent evaluator<br/>reads truth only<br/>after the seal"]:::truth

  classDef core fill:#e8f1fb,stroke:#2b6cb0,color:#1a202c
  classDef writer fill:#e6f4ea,stroke:#2f855a,color:#1a202c
  classDef truth fill:#fdecec,stroke:#c53030,color:#1a202c
  classDef human fill:#fff4e0,stroke:#c05621,color:#1a202c
  classDef exp fill:#e8f1fb,stroke:#2b6cb0,color:#1a202c,stroke-dasharray:5 3
  classDef private fill:#f1ebfa,stroke:#6b46c1,color:#1a202c,stroke-dasharray:5 3
  classDef planned fill:#f4f4f4,stroke:#8a8a8a,color:#4a4a4a,stroke-dasharray:5 3
```

`apps/odys-brain/brain.py` accepts `--mode OBSERVE` or `--mode SHADOW` (default OBSERVE); there is no execution mode.

- **Inputs.** `odys_brain/guard.py` admits only Brain-safe views, their index and score records, and refuses any path
  or field that belongs to the evaluator. The Brain has no network, Kubernetes or socket client.
- **Detection.** `odys_brain/view.py` flags a signal when it departs from the baseline of the view's first 120 seconds
  by fixed margins (error and request rates, latency, queue depth, in-flight requests) for two consecutive 15-second
  buckets, and reads crash and rollout events from Kubernetes status. The thresholds are constants, not tuned per
  episode.
- **Hypotheses.** `odys_brain/hypotheses.py` forms candidates from a mechanism and a component: error rate, latency,
  pod crash, bad deployment, resource saturation, database lock contention, cache latency, object-store latency,
  queue-consumer slowdown, or unknown.
- **Investigation.** `odys_brain/investigate.py` runs read-only queries (metric ranges, trace lookups, log searches,
  Kubernetes status, topology, model-score lookups) within a budget of 5 rounds, 15 queries and 30 seconds, and stops
  early when one hypothesis is clearly ahead.
- **Decision and explanation.** The outcome is `RECOMMEND`, `REFUSE`, `NO_ACTION_NEEDED` or `INSUFFICIENT_EVIDENCE`,
  with at most one selected action from `restart`, `scale`, `rollback`, `load_shed` and `escalate`. Every trigger,
  hypothesis and explanation claim cites evidence items, and each item names its source by hash and a JSON pointer.
  Contract rules reject a decision whose citations do not resolve (`contracts/odys_contracts.py`, `decision_rules`).
- **Seal and sequence.** The trace and the decision are sealed with a SHA-256 content hash, and the decision binds the
  trace's hash. `odys_brain/sequence.py` reassesses every 30 seconds within a fixed horizon and chains each decision to
  the previous one; a recommendation expires after 60 seconds.

## Records

| Record | Schema | Producer |
|---|---|---|
| Model features | `odys.model.features.v1` | `apps/odys-models` |
| Model score or abstention | `odys.model.score.v1` | `apps/odys-models` |
| Investigation trace | `odys.investigation.trace.v1` | `apps/odys-brain` |
| Decision | `odys.decision.v2` | `apps/odys-brain` |
| Decision sequence | `odys.decision.sequence.v1` | `apps/odys-brain` |
| Governance verdict | `odys.governance.verdict.v1` | `ops/factory/v2/governance.py` |
| Decision evaluation | `odys.decision.evaluation.v1` | the evaluators |

Seals are content hashes, not signatures: they detect accidental change and bind records to each other, but someone
who can write the output directory can rewrite a record and its seal. Integrity against that rests on write-once
output directories and on re-deriving results from the sealed stage.

## Mission Control

Two server processes serve the two planes (`apps/odys-mission-control/cmd/odys-brain-server`,
`cmd/odys-eval-server`), by default on `127.0.0.1:8740` and `127.0.0.2:8741`. Separate loopback hosts mean the
evaluator's session cookie is never sent to the Brain-safe server. The Brain-safe server contains no evaluator code and
refuses evaluator credentials; the evaluator server requires a session token. Both verify every record against its
schema, cross-field rules and seal before serving it, and list refused records with a reason. Every response carries
one label from a closed set (`SYNTHETIC`, `REPLAY`, `SHADOW`, `LIVE_NOT_VERIFIED`, `UNAVAILABLE`, `NOT_IMPLEMENTED`);
`LIVE` is not in the set. There are no write routes, and operator actions answer HTTP 501. See
[apps/odys-mission-control/README.md](../apps/odys-mission-control/README.md).

## What does not exist

- Remediation by ODYS. The connector's bounded executor exists in code and is tested with a fake; it is never
  constructed. The executor-side recovery handoff is refused in every Factory run.
- An evaluated live result. The live lane and the live observer exist; no live observation is evaluated here.
- A learning loop. Episodes are graded for training eligibility; none is eligible, and no model is updated.
- Lab worlds beyond the small regime, concurrent worlds, or a lab on any operating system other than Linux.
