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
| `odys local` | create, bound and delete one kind cluster named `odys-local` that it owns; on your explicit `run --execute`, hand bounded Factory episodes to the Factory's own runner on that cluster | touch another cluster or kubeconfig; pass on any Factory option; issue anything the Factory accepts as a lab approval; enable remediation |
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
  `governance.py`) until the executor's applied permissions are verified on the cluster: `odys local rbac` prepares
  and checks them on the ODYS-owned local cluster only and leaves the executor off. The standalone connector server
  (`connector/server.py`) can build the executor under the same explicitly enabled configuration; `odys` does not
  route to it.
- **Factory runs refuse remediation and the Brain's recovery handoff.** The arena executor has its own remediation
  controller (`arena/internal/remediation/`, rollout undo and rollout restart in the episode's namespace), switched by
  `ARENA_FACTORY_AUTO_REMEDIATION`, and an opt-in path for one governed recovery request per episode
  (`handoff.go`). `arena-gate factory-run` refuses to start when either is configured
  (`arena/cmd/arena-gate/factoryrun.go`), and the Factory prepares every episode with the switch set to `false`.

There is no single global switch: remediation is off because each layer's default holds.
[SCENARIOS.md](SCENARIOS.md#where-off-is-enforced) lists the layers, and what exists per scenario.

The reasons are the project's rules, not missing code: live application remediation stays blocked until it is
implemented, proven in a supervised test on a disposable world and separately authorized by the operator. Until then
an unproven automated action on a live system would turn an evaluation error into an outage. Experiment-safety
restoration is different and always on: the executor removes the fault it injected and destroys the world.

## Human authority over experiments

A live episode on a Factory lab needs approval records, each with an expiry: a release authorization for the exact
executor build, a lab scope that names the cluster and pinned images, and, for a catalog campaign, a scenario budget. The operator's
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

Limitations, stated plainly:

- Approval records are protected by file permissions, ownership and location, not by signatures. "Human" in a record
  is a field (`operator_is_human`, `approver_is_human`) that the person writing the record sets; nothing verifies
  which person typed a command.
- `--authorize`, `--provider-opt-in NAME` and the acknowledgement flags of the release tool are assertions made on the
  command line by whoever runs the command. They are recorded with the account, the terminal and the process lineage.
- A campaign started with `--authorize` writes its own campaign record with `approver_is_human: false`; the release
  authorization and the lab scope it runs under are the human records.
- The pre-launch guard checks the release authorization and the lab scope by their fields; it does not hash the
  installed binaries itself (the Factory's release verification does, for the eight executables it lists). The
  scenario budget is optional and is enforced when the runner starts the episode.

### What a release verification covers

`release_proof.verify` compares the SHA-256 of eight installed executables with the release candidate: `arena-gate`,
`arena-ctl`, `d8lv3-tool`, `d8lv2-gatea`, `episode-inspect`, `v2-q01`, `v2-target` and `v2-stage-seal`. The workload
binaries (`arena-node`, `arena-traffic`, `arena-trace-sink`) are covered by the runtime image digest, and the guard,
the runner and the startup barrier by pinned hashes. Not covered by a hash, and reported as open:

- `nf-diagplan`, which the queue scenarios execute from the release directory;
- the planner binary (`factory-plan`), which is built once per source tree and then reused from the store without
  re-verification;
- the Python and shell control plane, which is bound by the release revision and a clean checkout, not by file
  hashes.

Closing the first two changes files whose bytes are part of pinned identities (`planner.py` is hashed into the
planner's rule identity), so they need their own reviewed adoption.

### What the release check verifies about its inputs

`tools/day9/release/portable-check.sh` builds a release from a fresh clone of one commit, in a Go image pinned by
digest. The build, the tests and the two release builds run with `docker run --network none`. The clone, the hashing of
the module cache, the test selection and the control-plane check run on the host and are not network-isolated by the
script; the candidate records each phase as it ran (`network` in the candidate). Its inputs are identified as follows.

| Input | How it is verified |
|---|---|
| Source | the clone is at the given commit, its tree is the expected tree, every tracked file is present and nothing else is; each binary's build information must name that commit and an unmodified tree |
| Toolchain | the image digest written in the script, and `GOTOOLCHAIN=local` |
| Go modules | every module zip, every `go.mod` and every extracted module tree in the cache must hash to its line in the clone's `arena/go.sum`; a file that is none of these and not download metadata is refused, as is any link. Then the cache is either byte-identical to the committed manifest, or `go mod verify` must pass offline in the pinned image |
| Go tests | every test of every package of the frozen arena module is listed first. The tests left out are the ones `tools/check/manifest.json` declares unavailable for item `arena-go` of the `export` profile, selected by `tools/check/go_selection.py`: the list `./odys check --profile export` uses. Because the manifest is an ordinary file, the selection is also pinned in `tools/day9/release/GO-TEST-SELECTION`, part of the frozen path `tools/day9`: the SHA-256 of `go_selection.py` and of `tools/check/fast_check.py` (which it imports) must equal the pin before the selection runs, and the selection (command, directory, skip count and every test left out, by package and name) and the skip pattern must equal the pin before any test runs. A declaration that matches no test, a name that would also remove a test of another package, or a malformed manifest fails the step. After the run, every other listed test must have run to pass or skip, and the number of skips must be the declared one; a failed test, a test that did not run, or a declared test that ran fails the step. The script writes `GO_TEST_EVIDENCE` (the hashes of the pin, both helper files, the selection, the listing, the skip pattern and the test events) and keeps those files |
| Result | two builds of each executable must be bit-identical; their SHA-256 is the identity a release authorization pins |
| Control plane | the clone's own offline check for the items `imports`, `pins` and `factory-contracts` |

No module cache is distributed. `PC_MODFETCH=1` fills a new cache with `go mod download` in the same image; that step
is the only one with network access, and what it fetched is verified like any other cache. The extracted trees are
hashed explicitly because the Go build does not re-hash them: measured with Go 1.22.12, a changed file in an
extracted tree is not noticed by `go list`, and is noticed by `go mod verify` and by this check.

`release_proof.py candidate` reads the result again and refuses it unless: each evidence record appears exactly once;
the builder script, `go.sum`, the module-cache manifest and the selection pin are the bytes of the release revision;
the module-fetch hosts are the ones that revision's script names; the kept helper files, selection, listing, skip
pattern and events hash to `GO_TEST_EVIDENCE`; and `select` re-run on the kept listing and `ran` re-run on the kept
events give the same files and the same result lines.

Limits of this. Trust starts at the frozen pin: a change to the pin is a reviewed change to a frozen path, not
something the check can judge. The builder's work directory is not signed, so a fully consistent forgery of every kept
file is not detected; what is re-checked is consistency with the revision and between the files. A builder PASS is
not release verification: a release is verified only when `release_proof.verify` compares the installed executables
with a candidate that `candidate` accepted, and adopted only by a human release authorization.

Not verified: download metadata (`list`, `.info`, `.lock` and checksum-database files), which is never compiled and
differs between downloads. Not run: the Go tests declared unavailable (15 of the 3,045 listed in the arena module;
`cmd/factory-plan` has a single test, which is one of them, so that package is built and vetted but runs no test).
Run as root, the tests that need root run instead of skipping, the skip count differs and the test step fails closed;
run the builder as an ordinary account. Open: the check has been run in the pinned image only on trial copies of an
earlier tree, not on a reviewed commit, and the selection pin and evidence have been exercised only by the regression
tests (no container runtime was available for them), so no release has been built or verified by it yet.

### The local profile is a separate authority

`./odys local up` is the user's request for one bounded, disposable cluster, and it needs no approval record
([LOCAL.md](LOCAL.md)). The separation from the Factory path is enforced, not assumed:

- The local session is its own record type (`odys.local.session.v1`), stored under the local home, and states
  `operator_is_human: false`. The Factory selects only human lab scopes under `<store>/approved/`
  (`factory_cli.lab_context`) and refuses a local session planted there (`lab_env.scope_problems`); both are tested.
- The local commands accept only the cluster names `odys-local` and `odys-local-<suffix>`, use their own kubeconfig,
  and verify ownership by the recorded cluster UID before any change.
- The local profile starts an experiment only on the operator's explicit `odys local run ... --execute`, through the
  Factory's own runner and its own admission path for the owned cluster (`factory_cli.local_lab_context`): the human lab
  scope is replaced by the verified ownership of that cluster (its recorded UID, loopback API, three nodes, runtime image,
  own kubeconfig); the lab-authority record names the local session instead of a lab scope. The other checks are the
  Factory's own and unchanged (release authorization, adopted policy, capacity, seed reservation, guard, STOP, verified
  cleanup); the offline tests run them without doubles. An external or replaced cluster is refused.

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

### The first world on a host without capacity history

Capacity admission projects a world from the measured footprint of earlier valid episodes, so a new store can admit
nothing. For that case alone an operator may write one first-world record:

```sh
cd ops/factory && python3 -m v2.host_capacity bootstrap --store STORE --policy ADOPTED-POLICY.json \
    --operator NAME --services-max N --i-state "<the required statement, printed by --help>"
```

The record stands in for the missing model and for nothing else.

- **What is still measured.** The world is projected at its full requested memory. It must fit the measured available
  memory with the 1 GiB reserve and the guard's memory floor kept, its requested CPU must fit the physical CPUs, and
  free disk must be at or above the policy's host-gate floor. A deficit is refused; no statement or risk acceptance
  changes that. Accepting the balloon risk only allows a host whose balloon size is unknown to be considered at all.
- **What it is bound to.** The cluster UID and the SHA-256 of the adopted safety profile, a largest world size, and a
  validity of at most 24 hours.
- **One launch.** Under the store's seed lock, the runner GO records the record's use, write-once under
  `capacity/bootstrap-use/`, before seed consumption and before the GO file is written, whatever the episode's outcome.
  Of two concurrent GOs exactly one records the use. A record already used, expired or replaced since the preflight
  refuses the GO, and nothing is started.
- **When it stops applying.** After its one launch; when it expires; when a run has left any capacity measurement in
  the store (a calibration or a diagnostic record); and never in a store that holds a calibration file, which is judged
  by its calibration exactly as before.
- **What is refused.** A record with a missing or unknown field, an edited record, a link, two records in force at
  once, or a malformed record beside a valid one.

The host gate, the guard, the STOP latch, the single-writer lock and the cleanup are separate code and unchanged.

### The two disk floors

Free disk is measured on the host each time it is judged; no stored value is trusted. Two separate floors apply, and
both must hold.

| Floor | Value | Set by | Enforced by |
|---|---|---|---|
| Host gate, `host_gate.disk_free_min_gib` | 6 GiB in a newly derived candidate profile (`safety_policy.HOST_GATE_DISK_FREE_MIN_GIB`); an adopted profile keeps the value it was adopted with | the adopted safety profile of the cluster | `host_capacity.host_gate` before every launch, `preflight.check_resources`, first-world admission |
| Guard, `guard.floors.disk_free_min_gib` | 12 GiB | compiled into the executor release (`guardbridge.MinFloors`) and the guard thresholds; a plan may only raise it | `preflight.check_resources` before a launch; the guard every 15 s during an episode, where two consecutive breaches stop it |

The candidate default was lowered from a share of the disk (`min(50, 25 %)`, 36 GiB on the reference host) to 6 GiB
by an owner decision on 2026-11-29. It changes what a new candidate proposes. It does not change any adopted profile:
a profile is used live only after a human adoption with a review, and a plan can tighten a limit but never lower it.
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
