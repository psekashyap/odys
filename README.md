<p align="center"><img src="docs/images/odys-wordmark.svg" alt="ODYS" width="240"></p>

# ODYS

An autonomous SRE for Kubernetes: it fixes low-risk incidents itself, asks a human before risky ones, and is scored
by an evaluator it can't see.

| Approval request, live run of 2026-12-10 | Verdict for the same episode |
|---|---|
| [![The approval request for terminate_db_connections on postgres: HIGH risk, 1 pod, expires in 4:39, with the Brain's reasoning and Approve and Deny buttons](docs/images/approval-modal-2026-12-10.png)](docs/images/approval-modal-2026-12-10.png) | [![Post-seal verdict for episode ep-b6e400f4de12718ca725: recovered in 30 s, credited to ODYS; terminate_db_connections (HIGH), approval APPROVED after 80 s](docs/images/verdict-credited-2026-12-10.png)](docs/images/verdict-credited-2026-12-10.png) |
| postgres-lock-contention: ODYS asks before ending the other database sessions. | Scored after the decisions were sealed: recovered in 30 s and credited to ODYS ([row 42](docs/LIVE-VALIDATION.md#recorded-runs-before-release-2026-12-10-third-set-same-host-f04-rerun-after-two-fixes-cluster-recreated-on-build-ca316e1b)). |

ODYS builds a disposable service world on a local kind cluster, injects one fault, and lets an agent diagnose and fix
it using only the telemetry an on-call engineer would have. A separate evaluator holds the answer (which fault, where,
when) and grades the agent after its decisions are sealed. This is a personal engineering and research project, not
production software.

## Results

| Result | Source |
|---|---|
| 14 of 14 fault scenarios validated live (each has at least one valid live run) | [LIVE-VALIDATION.md, tally](docs/LIVE-VALIDATION.md#tally-across-all-rows-recomputed-from-the-rows-2026-12-11-through-row-46) |
| Low-risk restart executed by ODYS on its own; the service recovered in 30 s and the evaluator credited the recovery | [LIVE-VALIDATION.md, row 43](docs/LIVE-VALIDATION.md#recorded-runs-2026-12-11-same-host-build-a9ac44bd-cluster-recreated-same-limits) (service-errors, 2026-12-11) |
| High-risk action (terminating database connections) approved by a human, executed, recovered in 30 s, credited | [LIVE-VALIDATION.md, row 42](docs/LIVE-VALIDATION.md#recorded-runs-before-release-2026-12-10-third-set-same-host-f04-rerun-after-two-fixes-cluster-recreated-on-build-ca316e1b) (postgres-lock-contention, 2026-12-10) |
| Largest live world: 84 services (fault detected in 27 s, recovered in 30 s, credited) | [SCALE.md](docs/SCALE.md#pushing-further-same-host-2026-12-09-0500-0610z) |
| TLA+ model of the safety kernel: 26.9 million distinct states (26,913,550) with no violation; 2 real race conditions found and fixed | [FORMAL-VERIFICATION.md](docs/FORMAL-VERIFICATION.md#results) |
| 3,891 tests pass under plain `pytest` on Linux with the model release installed (0 failed, 0 errors, 3 skipped; 66 tests that need unpublished lab data are deselected). `go test ./...` passes in both Go modules | [TEST-RESULTS.md](docs/TEST-RESULTS.md) |

These are single live runs on one host, not rates. A valid run means the experiment worked as designed; whether the
agent was right is graded separately. Both credited runs above were graded PARTIAL overall: in row 42 the cause and
the action were right, but not every evidence claim in the decision could be verified. No detection rate or accuracy
is claimed.

## Try it

The demo runs Mission Control, the web UI, on synthetic records. It needs no Kubernetes cluster, no keys and no
private data. It needs Linux: macOS is not supported yet. You also need Python 3.12, Git, Go 1.24, Node 22.12 or newer,
and `flock` (from util-linux).

```bash
git clone https://github.com/psekashyap/odys.git && cd odys
./odys setup --check   # lists each prerequisite, the version found, and what to do if one is missing
./odys setup           # installs web dependencies and Go modules (needs the network once)
./odys demo            # open http://127.0.0.1:8740
./odys ui down         # stop it
```

On a fresh Ubuntu 24.04 machine, `./odys setup` and `./odys demo` took about 5 minutes together, most of it in the
first `./odys demo`, which builds the web UI and the Go servers before it starts them. Without Docker, `./odys setup`
skips the build that `./odys up` needs and says so; the demo does not use it.

To run real fault scenarios you need a Linux host with Docker, kind, kubectl and Go, and room for the worlds (the
smallest needs about 7.5 CPUs and 11 GiB of memory):

```bash
./odys up                     # create a bounded kind cluster that ODYS owns
./odys scenarios              # list the 14 scenarios
./odys run service-errors     # run one scenario end to end
./odys pending                # list high-risk actions waiting for approval
./odys approve <DECISION>     # or: ./odys deny <DECISION>
./odys ui up                  # open the results in Mission Control
./odys down                   # delete the cluster
```

[docs/QUICKSTART.md](docs/QUICKSTART.md) covers every command, the exit codes and troubleshooting.

## Architecture

```mermaid
flowchart TB
  runner["Experiment runner, odys run<br/>the only writer to the cluster"]:::writer
  world[("Test cluster (kind)<br/>generated services, one injected fault")]:::writer
  tel["Metrics, logs and traces,<br/>with the answer removed"]:::agent
  brain["Decision engine<br/>with advisory anomaly models"]:::agent
  policy{"Risk policy"}:::agent
  human(["Human approval"]):::human
  act["Action executor<br/>restart, scale, rollback"]:::writer
  truth[("Ground truth<br/>fault, target, timing")]:::truth
  eval["Evaluator<br/>detection, cause, action, recovery"]:::truth
  ui["Mission Control web UI"]:::ui

  runner --> world --> tel --> brain --> policy
  policy -- "LOW risk" --> act
  policy -- "HIGH risk" --> human --> act
  act -- "fix" --> world
  runner -- "sealed before the fault" --> truth
  brain -- "sealed decisions" --> eval
  truth -- "opened after decisions are sealed" --> eval
  eval --> ui

  classDef agent fill:#dbeafe,stroke:#1d4ed8,color:#0f172a
  classDef writer fill:#dcfce7,stroke:#15803d,color:#0f172a
  classDef truth fill:#fee2e2,stroke:#b91c1c,color:#0f172a
  classDef human fill:#ffedd5,stroke:#c2410c,color:#0f172a
  classDef ui fill:#f1f5f9,stroke:#475569,color:#0f172a
```

An SVG export of this diagram is in [docs/images/odys-architecture.svg](docs/images/odys-architecture.svg).
Green boxes write to the cluster, blue boxes see only what the agent may see, red boxes hold or use the answer, and
orange is a person.

| Part | Path | What it does |
|---|---|---|
| Control plane | `factory/` | scenario catalog, planning, admission, safety policy, governance, the action executor (`factory/connector/`), evaluation |
| Experiment runner | `arena/` (Go) | generates worlds from a seed, drives traffic, injects and removes faults, captures telemetry, cleans up; the only Kubernetes writer |
| Decision engine | `apps/odys-brain/` | detection, competing hypotheses, a bounded read-only investigation, sealed decisions |
| Anomaly models | `apps/odys-models/` | six frozen models that score each service; their scores are advisory |
| Command line | `apps/odys-cli/`, `./odys` | one entry point for setup, clusters, runs, approvals and reports |
| Incident reports | `apps/odys-reports/` | a report per incident from sealed records, from a template or with a grounded LLM narrator |
| Mission Control | `apps/odys-mission-control/` (Go, React) | two local web servers: one shows what the agent saw, the other the evaluator's records |
| Contracts | `contracts/` | JSON Schemas for features, scores, decisions and traces |
| Formal model | `formal/`, `tools/formal/` | the TLA+ specification of the safety kernel and its mutants |

## How it works

1. `./odys run <scenario>` plans a world from a seed and checks it against the safety policy and the host's capacity.
   The experiment runner creates the world on a cluster ODYS created, seals the ground truth (fault, target, timing),
   and then injects the fault.
2. While the episode runs, the runner captures metrics, logs, traces and Kubernetes events. An allowlist removes
   anything that would reveal the answer before the agent sees it.
3. Six frozen anomaly models score each service every 15 seconds, or abstain with a reason. Their scores can raise
   the agent's confidence but are never the basis of an action.
4. The decision engine detects symptoms, weighs competing hypotheses (error rate, latency, pod crash, bad deployment,
   database lock contention, cache, object store and queue slowdowns, resource saturation), and runs a bounded,
   read-only investigation. Each decision recommends at most one action, cites its evidence by content hash, and is
   sealed before anything reads it.
5. Governance checks the recommended action against the remediation policy. Low-risk actions (restart, scale,
   escalate) run right away. High-risk actions (rollback, terminating database connections, load shedding) wait for a
   person to run `./odys approve` or click approve in Mission Control. One action per episode, at most.
6. After the episode, the evaluator opens the sealed ground truth and grades detection, root cause, the action and
   recovery. It also checks that no part of the answer leaked into what the agent saw.

[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) describes each part in detail.

## Safety

- ODYS acts only on kind clusters it created and recorded. It never reads or changes `~/.kube/config` or a cluster it
  did not create.
- The experiment runner is the only Kubernetes writer during an experiment. It runs under a single-writer lock, a STOP
  latch (`./odys stop`), a resource guard that checks the world every 15 seconds, and a host capacity gate. Cleanup
  always runs, and a failed cleanup fails the run.
- One component, the connector Engine, can execute a remediation. Before each action it re-checks the policy, the
  blast radius, namespace ownership, the locks, STOP and, for a high-risk action, the approval of that exact
  decision. It runs one kubectl operation with a timeout and no retry, using permissions granted for that one world
  and removed at teardown.
- A high-risk request expires after 300 seconds. If nobody approves it, nothing runs.
- The anomaly models can never trigger a high-risk action.
- The safety kernel is modelled in TLA+. Model checking found two race conditions (around STOP and the action lock),
  both fixed, and 20 deliberately broken variants of the model are each refuted.

[docs/SAFETY.md](docs/SAFETY.md) lists every control, the code that enforces it, and its limits.
[docs/FORMAL-VERIFICATION.md](docs/FORMAL-VERIFICATION.md) has the model, its bounds and the races.

## Evaluation

The agent and the evaluator never share data. The ground truth of an episode is sealed before the fault is injected,
and the evaluator reads it only after every decision of that episode is sealed and hashed. Every read of the truth is
logged.

The evaluator grades each episode on detection, root cause, the chosen action, governance, and recovery. A recovery
is credited only when it follows the agent's own action within the fixed time budget; an approval later than 420
seconds after the fault started earns no credit. Removing the injected fault at the end of an experiment is never
counted as a fix.

A separate step decides whether each episode may be used as a scientific sample. The qualification protocol is
proposed, not adopted, so no episode counts as a sample yet.

[docs/EVALUATION.md](docs/EVALUATION.md) describes the method and what cannot be claimed from it.

## Known limitations

- The live results come from one host and a small number of runs per scenario. They show that each path works, not
  how often the agent is right. No detection rate, accuracy or mean time to detect is claimed.
- Every fault is injected into a generated world. Nothing here was tested on a production system.
- ODYS runs on Linux only. On macOS the Go servers do not build yet, because they read Linux-only file metadata.
  Worlds are not a laptop workload.
- The trained models and the dataset are published as release assets (`data-v1`), not in the Git tree.
  `./odys setup --models` downloads and verifies them ([docs/DATASET.md](docs/DATASET.md)). Without them, the models
  abstain and the rest of ODYS still runs.
- Some scenarios are hard to plan: `chained-latency-pod-crash` worlds are rare, and the first attempt often refuses.
- The incident report narrator (an LLM, when `ANTHROPIC_API_KEY` is set) is held to a per-sentence grounding check
  that rejects often; when it does, the template report is shown.
- Mission Control listens on loopback only.

[docs/QUICKSTART.md](docs/QUICKSTART.md#known-limitations) and the open items in
[docs/LIVE-VALIDATION.md](docs/LIVE-VALIDATION.md) have the details.

## Related projects

- ODYS Guard: coming soon.
- [k8s-microservices-platform](https://github.com/psekashyap/k8s-microservices-platform): the application platform
  ODYS started on. An API gateway, orders and inventory services, a Redis queue worker and a
  React frontend run on Kubernetes with Prometheus, Grafana, Loki and Jaeger. GitHub Actions runs the tests on every
  push and can also build the images, push them to GHCR and pin their digests in the Kubernetes manifests; Argo CD
  rolls out the orders service as a canary.

## License

Apache License 2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE). Third-party notices are in
[THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
