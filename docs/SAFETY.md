# Safety and governance

ODYS injects real faults into real Kubernetes workloads, and it contains code that could act on a cluster. This page
lists what keeps both bounded: who may start an experiment, what limits an experiment, what the Brain may propose,
and why nothing it proposes is executed. Each control names its code; where a control is weaker than it may sound, the
limitation is stated next to it.

## Automation boundaries

| Actor | May | May not |
|---|---|---|
| Human operator | build, create clusters, run scenarios, answer a remediation decision that waits for a human, stop everything | loosen a guard ceiling past the compiled guard, or drop a safety invariant |
| `odys` entry point | build this checkout, create, bound and delete kind clusters that it owns (`odys-local`, `odys-local-2` to `-8`), hand bounded Factory episodes to the Factory's own runner on them, read status, run checks, process sealed evidence, serve Mission Control | touch another cluster or kubeconfig; run an episode on a cluster it did not create |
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

On the default governance path (`odys govern`), an allowed action is submitted through `NoExecutor`
(`governance.py`), which refuses and counts how often it was constructed; any construction is reported as a safety
violation. Executor code does exist in the repository, in two places, each behind its own explicit switch, and `odys`
routes neither. Three further controls hold the line there:

- **Connector modes.** The remediation connector (`ops/factory/v2/connector/`) has the modes OBSERVE, SHADOW and
  AUTO_RECOVER. A missing or invalid configuration means OBSERVE, a request can only lower the configured mode, and
  the configuration is read again just before any execution.
- **The bounded executor is reachable only through an operator's governed live submission, and it stays closed.**
  `connector/executor.py` runs one planned operation per call from a fixed verb list (rollout restart, scale, rollout
  undo, annotate), with an explicit cluster context, a timeout and no retry. Only the operator's own connector Engine
  may build it, for one governed decision: `governance.py govern` with `--connector-state`, `--connector-config` and
  `--live-dir` together, a `live` block in the governance configuration that pins the exact bytes of that connector
  configuration, a decision on LIVE data bound to a sealed live view, and a connector configuration in AUTO_RECOVER
  with its executor enabled and an adopted policy. The Engine then re-runs its own policy, conflict, approval, budget,
  cooldown and TTL checks. `odys` passes none of these options, and the live path is closed (`LIVE_CLOSED` in
  `governance.py`) until the executor's applied permissions are verified on the cluster: `odys rbac` prepares
  and checks them on the ODYS-owned local cluster only and leaves the executor off. The standalone connector server
  (`connector/server.py`) can build the executor under the same explicitly enabled configuration; `odys` does not
  route to it.
- **The arena executor carries no remediation of its own.** Its former in-executor remediation controller and the
  Brain's recovery-handoff path were removed from `arena`; the Factory still prepares every episode with
  `ARENA_FACTORY_AUTO_REMEDIATION` set to `false`. Remediation goes only through governance and the connector executor,
  under `odys run --mode` and `--approve-high`.

There is no single global switch: remediation is off because each layer's default holds.
[SCENARIOS.md](SCENARIOS.md#where-off-is-enforced) lists the layers, and what exists per scenario.

The reasons are the project's rules, not missing code: live application remediation stays blocked until it is
implemented, proven in a supervised test on a disposable world and separately authorized by the operator. Until then
an unproven automated action on a live system would turn an evaluation error into an outage. Experiment-safety
restoration is different and always on: the executor removes the fault it injected and destroys the world.

## Who can start an experiment

`./odys run <SCENARIO>|--all` starts bounded Factory episodes on a cluster that `./odys up` created. There is no
release authorization, lab scope, scenario budget, policy adoption, capacity record or per-scenario lift to write:
running ODYS on a cluster it created is the consent ([LOCAL.md](LOCAL.md)). What protects the cluster and the host is
checked by the Factory before every episode, and none of it can be satisfied by a record or a flag:

- **The cluster.** Only `odys-local` and `odys-local-<2..8>`, with their own kubeconfig. Before any change the Factory
  (`factory_cli.local_lab_context`) verifies that the ledger of `odys up` recorded the cluster's `kube-system` UID, the
  live UID matches, the API server listens on loopback, and the three nodes, their caps and the runtime image are the
  recorded ones. An external or replaced cluster is refused. The local session record states `operator_is_human:
  false`: it proves ownership, not approval.
- **The build.** `./odys setup` builds the executables of this checkout and writes `BUILD-MANIFEST.json`
  (`ops/factory/v2/build_manifest.py`): the source revision, the toolchain, the SHA-256 of every executable, the guard,
  runner and barrier hashes and the runtime image ID. Every episode verifies the installed executables against it, and
  the guard is staged only when it is the guard the executables accept (`guardbridge.GuardV5SHA256`).
- **The policy.** One committed, editable default policy, `ops/factory/v2/policy/safety-policy.json` (`ODYS-DEFAULT`;
  `ODYS_SAFETY_POLICY` names another file). A policy that drops an invariant or has an invalid or incoherent limit is
  refused (`safety_policy.problems`). The guard ceilings are compiled into the executor, so a policy ceiling below a
  compiled one is refused too (`build_manifest.policy_compatibility`): the executor could not enforce it. The guard
  floors are the larger of the compiled and the policy value; a plan can tighten a limit but never lower it.
- **The capacity.** The cluster's capacity is discovered by one function (`ops/factory/v2/cluster_capacity.py`), and
  the world is sized for the run profile within it; the host gate is checked before every launch.
- **F02 (rule F02-MTA-1).** The executor's pre-injection gate measures the episode's own healthy baseline B and
  refuses to inject unless B x A x 1.25 < 300 rps. A is 6.43, the largest amplification ever sealed, until a measured
  value exists for this build on this cluster (`ops/factory/v2/rules/f02_screen.py`). `factory_episode.run` records each
  F02 episode's measured amplification (`f02_screen.record_episode`: the guard's peak internal request rate during the
  fault over B), so A = max(6.43, measured); a lower measurement never lowers A.
- **A quiet host.** `odys run` launches nothing while a build, a Go test, npm, vitest or playwright runs, or while another
  process holds the shared heavy lock (`local_env.busy_host`, checked before every launch): the guard's memory floors
  and the host gate assume a quiet host.
- **F04 (rule F04-BOUNDED-LOCK).** Before the runner GO of an F04 episode the staged plan is re-read and refused unless
  it is exactly the bounded lane: one E2 fault with lock_rows 1 and a hold of at most 240 s, lock_timeout_ms 400 on
  every PostgreSQL datastore, no retry in its edge policy, the guard-first barrier, re-hashed files, and a world
  generated on the installed build's revision (the build manifest; `rules/f04_bounded_lock.launch_problems`); the executor bounds the lock timeout and the hold again.
- **The seed, STOP and the writer lock.** As in [Experiment safety](#experiment-safety).

The options `--authorize`, `--i-am-the-human-operator`, `--i-state` and `--provider-opt-in` are gone and are usage
errors. A remediation decision that needs a human is answered with `./odys approve`, `./odys deny` and
`./odys pending` (`ops/factory/v2/governance.py`).

Limitations, stated plainly:

- Nothing verifies which person typed a command.
- `BUILD-MANIFEST.json` is not signed: it binds the installed executables to the checkout they were built from, on the
  same machine; it does not prove that the checkout was reviewed.
- Not covered by a hash: `world-judge`, which the queue scenarios execute from the build directory; the planner binary
  (`factory-plan`), which is built once per source tree and then reused from the store; and the Python and shell
  control plane, which is bound by the source revision only.

## Experiment safety

| Control | Code | Behaviour |
|---|---|---|
| Single Kubernetes writer | `ops/factory/v2/arena_episode.py`, `admission.py` | an exclusive lock on the store's `WRITER.lock`; a second writer is refused |
| STOP latch | `ops/factory/v2/local_env.py`, `factory_cli.py`, `factory_episode.py`, `lifecycle.py` | checked before every launch, at admission, at the runner GO and before every phase |
| Isolation | `arena/internal/worldgen`, `episodeharness` | one generated world in its own namespace, destroyed afterwards |
| Bounded faults | `ops/factory/v2/safety_policy.py`, `arena/internal/fault/actuator/` | a closed set of invariants that a plan can only tighten; wall-clock bounds; actuator parameter ranges |
| Resource guard | `tools/guard/guard_v5_def010.py`, `arena/internal/factory/guardbridge` | an independent process checks request rates, queue depth, span volume, memory and disk every 15 s; two consecutive breaches stop the episode and delete its namespace; a check that cannot be evaluated counts as a breach |
| Host gate | `ops/factory/v2/host_capacity.py`, `preflight.py` | memory, memory balloon and disk checked before a launch; a model of the host, not a guarantee |
| Cleanup | `lifecycle.py`, `arena/internal/episodeharness/cleanup.go` | always runs, also after STOP or an error; a failed cleanup fails the run (the episode is invalid or inconclusive) and stops a campaign |

### The two disk floors

Free disk is measured on the host each time it is judged; no stored value is trusted. Two separate floors apply, and
both must hold.

| Floor | Value | Set by | Enforced by |
|---|---|---|---|
| Host gate, `host_gate.disk_free_min_gib` | 6 GiB in the default policy | `ops/factory/v2/policy/safety-policy.json` | `host_capacity.host_gate` before every launch, `preflight.check_resources` |
| Guard, `guard.floors.disk_free_min_gib` | 12 GiB | compiled into the executor release (`guardbridge.MinFloors`) and the guard thresholds; a plan may only raise it | `preflight.check_resources` before a launch; the guard every 15 s during an episode, where two consecutive breaches stop it |

The host-gate floor was lowered from a share of the disk (`min(50, 25 %)`, 36 GiB on the reference host) to 6 GiB
by an owner decision on 2026-11-29. A plan can tighten a limit but never lower it.
Because the guard floor is above the host-gate floor, a host with between 6 and 12 GiB free passes the host gate and is
still refused by the preflight, and an episode during which free disk falls below 12 GiB is stopped by the guard.

## Record integrity

A sealed record is useful only if the bytes on disk are the bytes that were sealed.

- The Factory's record writer (`ops/factory/v2/common.py`, `write_bytes_once`) writes the complete bytes to a
  temporary file, flushes it, reads it back, flushes the directory, and only then gives the record its final name with
  a hard link, which is atomic and exclusive. The live observer uses the same function; the Brain has its own copy of
  the same steps, because it imports nothing of the Factory.
- What that gives, each point covered by a test with other processes writing, reading or being killed
  (`ops/factory/v2/tests/test_v2_record_integrity.py`): a reader sees no file or the whole record; of several writers
  of one path exactly one succeeds and nothing is ever replaced; a short write, a full disk, an I/O error or a killed
  writer leaves nothing at the final path; and the hash the writer returns, which callers record, is the hash of the
  stored file.
- It fails closed. A filesystem without hard links, or whose directories cannot be flushed, is refused with nothing
  written; there is no weaker fallback. If the last directory flush fails after the record is visible, the writer
  raises a distinct error saying the record is complete but not known to survive a power loss.
- Not claimed: that the storage device honours a flush, or that the read-back came from the device and not from the
  page cache. A killed writer leaves a hidden temporary file beside the destination; it is never read as a record.
- Not yet converted, and reported as open: the executor-configuration writer (`executor_config.py`, whose bytes an
  operator script pins), the evidence-pack view writer (`apps/odys-demo/evidence_pack.py`), the campaign ledger
  append (`live_campaign.py`), one dry-run receipt in the frozen arena module, and the Mission Control bundle writer.
  These write without flushing to storage or record hashes of the intended bytes.
- Historical records are never rewritten by any of this.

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
