# Safety and governance

ODYS injects real faults into real Kubernetes workloads, and it contains code that could act on a cluster. This page
lists what keeps both bounded: who may start an experiment, what limits an experiment, what the Brain may propose,
and why nothing it proposes is executed. Each control names its code; where a control is weaker than it may sound, the
limitation is stated next to it.

## Automation boundaries

| Actor | May | May not |
|---|---|---|
| Human operator | approve a release, a lab scope and a scenario budget; start a live run; stop everything | change a safety floor or guard rule without its own review |
| `odys` entry point | read status, list scenarios, run checks, process sealed evidence, serve Mission Control | authorize, launch, or wrap any approval script |
| Arena executor | create one disposable world, inject the admitted fault, remove it, clean up, destroy the world | run a second world at the same time; accept a Brain recovery request in a Factory run |
| Model streams | score Brain-safe views in SHADOW mode, or abstain | trigger anything; read the evaluator plane |
| Brain | decide in OBSERVE or SHADOW mode, recommend at most one action | execute; read the evaluator plane |
| Governance | judge a recommended action and record the verdict | construct an executor |
| Evaluator | read the truth after the decisions are sealed | change a sealed record |

## Governance of proposed actions

```mermaid
flowchart TB
  D["Sealed Brain decision<br/>with a selected action"]:::core --> GOVR
  subgraph GOVR["Governance: every rule evaluated"]
    direction LR
    R1["Mode<br/>OBSERVE or<br/>SHADOW only"]:::core
    R2["Decision TTL<br/>and expiry"]:::core
    R3["Action<br/>deduplication"]:::core
    R4["Token buckets<br/>per action,<br/>global"]:::core
    R5["Blast radius,<br/>service budget"]:::core
    R6["Cooldown"]:::core
    R7["Human approval<br/>rollback and<br/>load shedding"]:::human
    R1 ~~~ R2 ~~~ R3 ~~~ R4 ~~~ R5 ~~~ R6 ~~~ R7
  end
  GOVR --> V["Verdict<br/>ALLOWED, or REFUSED<br/>with every failed<br/>rule explained"]:::core
  V --> L[("Hash-chained<br/>ledger")]:::core
  V --> NX["NoExecutor<br/>refuses and counts<br/>constructions"]:::core
  NX -. "blocked by rule" .-> EXE["Live remediation<br/>executor"]:::planned

  subgraph SAFE["Experiment safety: always on, owned by the executor"]
    direction LR
    S1["STOP latch"]:::writer
    S2["Single<br/>writer lock"]:::writer
    S3["Guard<br/>15 s checks,<br/>abort after<br/>2 breaches"]:::writer
    S4["Host gate<br/>memory, disk"]:::writer
    S5["Fault removal,<br/>cleanup,<br/>world destroy"]:::writer
    S1 ~~~ S2 ~~~ S3 ~~~ S4 ~~~ S5
  end
  SAFE -- "Factory run refuses" --> HO["Brain recovery<br/>handoff"]:::planned

  classDef core fill:#e8f1fb,stroke:#2b6cb0,color:#1a202c
  classDef writer fill:#e6f4ea,stroke:#2f855a,color:#1a202c
  classDef truth fill:#fdecec,stroke:#c53030,color:#1a202c
  classDef human fill:#fff4e0,stroke:#c05621,color:#1a202c
  classDef exp fill:#e8f1fb,stroke:#2b6cb0,color:#1a202c,stroke-dasharray:5 3
  classDef private fill:#f1ebfa,stroke:#6b46c1,color:#1a202c,stroke-dasharray:5 3
  classDef planned fill:#f4f4f4,stroke:#8a8a8a,color:#4a4a4a,stroke-dasharray:5 3
  style GOVR fill:#fafbfc,stroke:#cbd5e0,color:#2d3748
  style SAFE fill:#fafbfc,stroke:#cbd5e0,color:#2d3748
```

`ops/factory/v2/governance.py` evaluates every rule for each decision that selects an action and records one verdict.
A refusal lists each failed rule with its values.

| Rule | What it enforces | Default |
|---|---|---|
| Mode | only OBSERVE or SHADOW; a request for automatic recovery is refused with a fixed reason | - |
| Decision TTL and expiry | a decision is judged at its own time and expires | 600 s, 60 s clock skew |
| Deduplication | the same incident, action and target within the window is one action, recorded once | 1,800 s |
| Token buckets | one token per action kind and one from a global bucket | global capacity 6 |
| Blast radius | distinct services and pods touched per hour | 3 services, 6 pods |
| Service budget | actions per service per hour, for decision sequences | 2 |
| Cooldown | no second allowed action on the same target within the window | 600 s |
| Human approval | rollback and load shedding need an approval record bound to the decision, action and target, unexpired, from an approver who is not the Brain, used once | - |

`odys govern --state NEWDIR --decision DECISION.json` shows the verdict for one decision.

Limitations:

- The limits are demonstration defaults (`DEFAULT_CONFIG`), chosen as safety bounds for small worlds, not tuned
  values. An operator sets real ones per environment.
- An approval is a JSON file with checked fields, permissions and placement, not a signature.
- Restart and scale need no human approval; they are limited by the buckets, cooldown and blast radius only.
- An `ALLOWED` verdict authorizes nothing: it is a statement of what the rules answer.

## Why actions are not executed

An allowed action is submitted through `NoExecutor` (`governance.py`), which refuses and counts how often it was
constructed; any construction is reported as a safety violation. Three further controls hold the same line:

- **Connector modes.** The remediation connector (`ops/factory/v2/connector/`) has the modes OBSERVE, SHADOW and
  AUTO_RECOVER. A missing or invalid configuration means OBSERVE, a request can only lower the configured mode, and
  the configuration is read again just before any execution.
- **The bounded executor exists but is not used.** `connector/executor.py` would run one planned operation per call
  from a fixed verb list (rollout restart, scale, rollout undo, annotate), with an explicit cluster context, a timeout
  and no retry. No product path constructs it. A standalone connector server (`connector/server.py`) could build it
  under an explicitly enabled automatic-recovery configuration; `odys` does not route to it and this release does not
  use it.
- **Factory runs refuse the Brain's recovery handoff.** The executor has an opt-in path for one governed recovery
  request per episode (`arena/internal/remediation/handoff.go`); `arena-gate factory-run` refuses to start when it is
  configured (`arena/cmd/arena-gate/factoryrun.go`).

The reasons are the project's rules, not missing code: live application remediation stays blocked until it is
implemented, proven in a supervised test on a disposable world and separately authorized by the operator. Until then
an unproven automated action on a live system would turn an evaluation error into an outage. Experiment-safety
restoration is different and always on: the executor removes the fault it injected and destroys the world.

## Human authority over experiments

A live episode needs approval records, each with an expiry: a release authorization for the exact executor build, a
lab scope that names the cluster and pinned images, and, for a catalog campaign, a scenario budget. The operator's
scripts that write them are not part of this repository (it ships one evaluator-adoption script and the tool that
drafts a scenario-budget proposal). The records are verified by the Factory (`ops/factory/v2/release_proof.py`,
`catalog.py`) and by the pre-launch guard (`apps/odys-demo/live_guard.py`). `./odys lab` lists what is missing,
read-only.

Two commands can start an episode, and neither creates the release authorization or the lab scope:

- the live campaign launcher (`apps/odys-demo/live_campaign.py`), run by the operator after the pre-launch guard;
- the Factory command `ops/factory/v2/bin/odys factory run` (`ops/factory/v2/factory_cli.py`). Without `--authorize`
  it stops at a verified plan. With `--authorize`, the invocation itself is recorded as the operator's bounded
  authorization for exactly one episode (one spec, seed and cluster, with an expiry), naming the invoking user and the
  command line and stating that it is not a separate human review. It is refused unless the lab is Factory-owned
  under a human-approved lab scope, the release authorization verifies and the adopted policy is live-admissible.

The top-level `./odys` command has no subcommand that authorizes or launches anything.

Limitations: approval records are protected by file permissions, ownership and location, not by signatures. The
pre-launch guard checks the release authorization and the lab scope; the scenario budget is optional and is enforced
when the runner starts the episode.

## Experiment safety

| Control | Code | Behaviour |
|---|---|---|
| Single Kubernetes writer | `ops/factory/v2/arena_episode.py`, `admission.py` | an exclusive lock on the store's `WRITER.lock`; a second writer is refused |
| STOP latch | `ops/factory/v2/lifecycle.py`, `campaign.py` | checked before every phase and before every episode of a campaign |
| Isolation | `arena/internal/worldgen`, `episodeharness` | one generated world in its own namespace, destroyed afterwards |
| Bounded faults | `ops/factory/v2/safety_policy.py`, `arena/internal/fault/actuator/` | a closed set of invariants that a plan can only tighten; wall-clock bounds; actuator parameter ranges |
| Resource guard | `day8eng/c4-commander/guard_v5_def010.py`, `arena/internal/factory/guardbridge` | an independent process checks request rates, queue depth, span volume, memory and disk every 15 s; two consecutive breaches stop the episode and delete its namespace; a check that cannot be evaluated counts as a breach |
| Host gate | `ops/factory/v2/host_capacity.py`, `preflight.py` | memory, memory balloon and disk checked before a launch; a model of the host, not a guarantee |
| Cleanup | `lifecycle.py`, `arena/internal/episodeharness/cleanup.go` | always runs, also after STOP or an error; a failed cleanup fails the run (the episode is invalid or inconclusive) and stops a campaign |

## Ground-truth blinding

- The Brain-safe view is built from an allowlist (`arena/internal/brainview`); the Brain's input guard refuses
  evaluator paths and truth fields (`apps/odys-brain/odys_brain/guard.py`).
- The evaluators re-hash each sealed decision and log their access to the truth before reading it; reading the truth
  before the seal is refused (`ops/factory/v2/brain_scorecard.py`).
- Mission Control serves the two planes from different origins. Exported evidence bundles are scanned for planted
  truth tokens in raw, base64, hex and URL-encoded forms before they can be served (`internal/leakscan`).

Not verified: timing side channels in live views beyond whole-second window alignment.

## Permissions

- **Kubernetes.** The executor runs with the operator's local kind context. The connector can generate namespaced
  RBAC manifests scoped to named resources, but they are never applied, and no scoped service account is deployed.
- **Mission Control.** Loopback addresses only, unless a non-loopback bind is explicitly allowed. No write routes;
  operator actions answer HTTP 501. The launcher keeps its binaries and the evaluator session key in a private state
  directory and refuses one below a directory that other users can write.
- **The `odys` entry point.** Options must be written in full. Output paths inside a Factory store, a Git checkout or
  recorded outputs are refused (`apps/odys-demo/protected_paths.py`); this guards against mistakes and is not a
  sandbox. While a hold file exists, nothing that computes is started.
- **Credentials.** None belong in the repository. Generated worlds use fixed, disposable in-cluster credentials for
  their own datastores (`arena/internal/worldgen/kubernetes.go`); they exist only inside an episode namespace.
