# Safety and governance

ODYS injects real faults into real Kubernetes workloads, and it contains an executor that can act on a cluster. This
page lists what keeps both bounded: who may start an experiment, what limits an experiment, what the Brain and the
models may propose, how a proposal is judged, and what can execute it. Each control names its code. Where a control
is weaker than it may sound, the limitation is stated next to it.

## Automation boundaries

| Actor | May | May not |
|---|---|---|
| Person at the keyboard | build, create clusters, run scenarios, approve or deny a HIGH action, stop everything | loosen a guard ceiling past the compiled guard, or drop a safety invariant |
| `odys` entry point | build this checkout; create, bound and delete the kind clusters it owns (`odys-local`, `odys-local-2` to `-8`); hand bounded Factory episodes to the Factory's runner on them; read status; run checks; process sealed evidence; serve Mission Control | touch another cluster or kubeconfig; run an episode on a cluster it did not create |
| Arena executor | create one disposable world, inject the admitted fault, remove it, clean up, destroy the world | run a second world at the same time; remediate anything itself |
| Model streams | score Brain-safe views, or abstain; raise confidence at ADVISE | be the basis of any action (v1 caps every stream at ADVISE); trigger a HIGH action; read the evaluator plane |
| Brain | decide in OBSERVE or SHADOW mode, recommend at most one action | execute; read the evaluator plane |
| Governance | judge a recommended action, record the verdict, submit an allowed action to the connector Engine | build an executor of its own |
| Connector Engine | re-check the action and run it through its bounded executor | act outside an ODYS world namespace, retry, or act on a HIGH action without an approval |
| Evaluator | read the truth after the decisions are sealed | change a sealed record |

## Local cluster safety model

These rules apply to every cluster that `./odys up` creates ([QUICKSTART.md](QUICKSTART.md#local-kubernetes-clusters)).

| Rule | How it is enforced |
|---|---|
| Only its own clusters | The names are `odys-local` and `odys-local-<2..8>`. `kubectl` always gets an explicit `--context`. |
| No other kubeconfig | kind and kubectl run with `KUBECONFIG` set to the cluster home's kubeconfig. |
| Ownership before any change | A cluster is used or deleted only when the ledger of `odys up` recorded its `kube-system` UID, the live UID matches and the API server listens on loopback. |
| Resource limits | CPU and memory are capped on the node containers and read back; pods are capped in the kubelet; the host gate is checked before every episode. |
| One writer per cluster | `up`, `down`, `rbac` and `run` take the cluster home's exclusive lock (`LOCAL.lock`). A second writer is refused, not queued. Seeds have their own lock. |
| STOP | `./odys stop` writes `<cluster home>/STOP`. While it exists nothing starts; the latch is bound into every plan, so a running episode stops and cleans up. `down` still works. Remove the file to continue. |
| Verified cleanup | Every episode ends with its namespace destroyed and verified, and with the world's executor RBAC removed and verified; `down` refuses while an experiment namespace exists, then verifies that nothing remains. |
| Audit | Every change is appended to a hash-chained ledger, `<cluster home>/infra/LAB-<name>.events.jsonl`. |

The local session record (`<cluster home>/sessions/SESSION-<time>.json`, read-only, content-hashed) names the cluster,
its caps, its topology, the runtime image and an expiry (12 hours by default, at most 24). It is the Factory's proof
that ODYS created and owns the cluster, and it states `operator_is_human: false`: it proves ownership, not approval.

## Who can start an experiment

`./odys run <NAME>|--all` starts bounded Factory episodes on a cluster that `./odys up` created. Running ODYS on a
cluster it created is the consent; there are no approval records to write. The release authorization, lab scope,
scenario budgets, policy adoption files and the options `--authorize`, `--i-am-the-human-operator`, `--i-state` and
`--provider-opt-in` are gone, and the options are usage errors (exit 64). What protects the cluster and the host is
checked by the Factory before every episode, and no record or flag can satisfy it:

- The cluster. Before any change the Factory (`factory_cli.local_lab_context`) checks the ownership rule above and that
  the three nodes, their caps and the runtime image are the recorded ones. An external or replaced cluster is refused.
- The build. `./odys setup` builds the executables of this checkout and writes `BUILD-MANIFEST.json`
  (`factory/build_manifest.py`): the source revision, the toolchain, the SHA-256 of every executable, the guard, runner
  and barrier hashes and the runtime image ID. Every episode verifies the installed executables against it. The guard
  is measured, not pinned in source: the executor is handed the measured SHA-256 of the guard that runs
  (`guardbridge.Evaluate`, field `GuardSHA256`).
- The policy. One committed, editable default policy, `factory/policy/safety-policy.json` (`ODYS-DEFAULT`;
  `ODYS_SAFETY_POLICY` names another file). A policy that drops an invariant or has an invalid or incoherent limit is
  refused (`safety_policy.problems`). The guard ceilings are compiled into the executor, so a policy ceiling below a
  compiled one is refused too (`build_manifest.policy_compatibility`): the executor could not enforce it. The guard
  floors are the larger of the compiled and the policy value. A plan can tighten a limit but never loosen it.
- The capacity. The cluster's capacity is discovered by one function (`factory/cluster_capacity.py`), the world is
  sized for the run profile within it, and the host gate is checked before every launch ([SCALE.md](SCALE.md)).
- F02 (rule F02-MTA-1). The executor's pre-injection gate measures the episode's own healthy baseline B and refuses
  to inject unless B x A x 1.25 < 300 rps. A is max(6.43, measured): 6.43 is the largest amplification ever sealed,
  and A stays at 6.43 until a measured value exists for this build on this cluster. `factory_episode.run` records each F02 episode's measured amplification (`f02_screen.record_episode`: the
  guard's peak internal request rate during the fault over B). A lower measurement never lowers A.
- A quiet host. `odys run` launches nothing while a build, a Go test, npm, vitest or playwright runs, or while another
  process holds the shared heavy lock (`local_env.busy_host`, checked before every launch). The guard's memory floors
  and the host gate assume a quiet host.
- F04 (rule F04-BOUNDED-LOCK). Before the runner GO of an F04 episode the staged plan is read again and refused unless
  it has exactly the bounded form: one E2 fault with lock_rows 1 and a hold of at most 240 s, lock_timeout_ms 400 on
  every PostgreSQL datastore, no retry in its edge policy, the guard-first barrier, and a world generated on the
  installed build's revision (`rules/f04_bounded_lock.launch_problems`). The executor bounds the lock timeout and the
  hold again.
- The seed, STOP and the writer lock, as in [Experiment safety](#experiment-safety).

Limitations:

- Nothing verifies which person typed a command.
- `BUILD-MANIFEST.json` is not signed. It binds the installed executables to the checkout they were built from, on the
  same machine; it does not prove that the checkout was reviewed.
- Not covered by a hash: `world-judge`, which the queue scenarios execute from the build directory; the planner binary
  (`factory-plan`), which is built once per source tree and then reused from the store; and the Python and shell
  control plane, which is bound by the source revision only.

## Experiment safety

| Control | Code | Behaviour |
|---|---|---|
| Single Kubernetes writer | `factory/arena_episode.py`, `admission.py` | an exclusive lock on the store's `WRITER.lock`; a second writer is refused |
| STOP latch | `factory/local_env.py`, `factory_cli.py`, `factory_episode.py`, `lifecycle.py` | checked before every launch, at admission, at the runner GO and before every phase |
| Isolation | `arena/internal/worldgen`, `episodeharness` | one generated world in its own namespace, destroyed afterwards |
| Bounded faults | `factory/safety_policy.py`, `arena/internal/fault/actuator/` | a closed set of invariants that a plan can only tighten; wall-clock bounds; actuator parameter ranges |
| Resource guard | `tools/guard/guard.py`, `arena/internal/factory/guardbridge` | an independent process checks request rates, queue depth, span volume, memory and disk every 15 s; two consecutive breaches stop the episode and delete its namespace; a check that cannot be evaluated counts as a breach |
| Host gate | `factory/host_capacity.py`, `preflight.py` | memory, memory balloon and disk checked before a launch; a model of the host, not a guarantee. The balloon is measured at admission: inflated (above `host_gate.balloon_kb_max`) refuses, not inflated is admitted on the normal budget, a size the host does not report is refused unless the policy sets `host_gate.balloon_unreported` to `admit`; no flag overrides it, and the campaign record keeps the state |
| Seed integrity | `factory/campaign.py`, `factory/local_seeds.py`, `factory/planner.py` | seeds are derived before any world exists, reserved under their own lock, consumed once, and kept in append-only, hash-chained records; a corrupt record makes the planner refuse ([QUICKSTART.md](QUICKSTART.md#seeds)) |
| Cleanup | `lifecycle.py`, `arena/internal/episodeharness/cleanup.go` | always runs, also after STOP or an error; a failed cleanup fails the run (the episode is invalid or inconclusive) and stops a campaign |

### The two disk floors

Free disk is measured on the host each time it is judged; no stored value is trusted. Two separate floors apply, and
both must hold.

| Floor | Value | Set by | Enforced by |
|---|---|---|---|
| Host gate, `host_gate.disk_free_min_gib` | 6 GiB in the default policy | `factory/policy/safety-policy.json` | `host_capacity.host_gate` before every launch, `preflight.check_resources` |
| Guard, `guard.floors.disk_free_min_gib` | 12 GiB | compiled into the executor (`guardbridge.MinFloors`) and the guard thresholds; a plan may only raise it | `preflight.check_resources` before a launch; the guard every 15 s during an episode, where two consecutive breaches stop it |

Because the guard floor is above the host-gate floor, a host with between 6 and 12 GiB free passes the host gate and is
still refused by the preflight, and an episode during which free disk falls below 12 GiB is stopped by the guard.

## Governance of proposed actions

```mermaid
flowchart TB
  D["Sealed Brain decision<br/>with a selected action"]:::core --> GOVR
  subgraph GOVR["Governance: every rule evaluated"]
    direction LR
    R1["Mode, TTL,<br/>expiry"]:::core
    R2["Action allowed,<br/>target, rollout<br/>evidence"]:::core
    R3["Action basis<br/>rule evidence"]:::core
    R4["Dedup, token<br/>buckets, blast<br/>radius, cooldowns"]:::core
    R5["Approval<br/>for HIGH"]:::human
    R1 ~~~ R2 ~~~ R3 ~~~ R4 ~~~ R5
  end
  GOVR --> V["Verdict<br/>ALLOWED, or REFUSED<br/>with every failed<br/>rule explained"]:::core
  V --> L[("Hash-chained<br/>ledger")]:::core
  V --> ENG["Connector Engine<br/>re-checks policy,<br/>approval, STOP,<br/>writer lock"]:::core
  ENG -- "replay, sealed<br/>sequences after<br/>the episode" --> NX["NoExecutor<br/>refuses and counts"]:::core
  ENG -. "live path: the odys run<br/>live loop, or<br/>governance.py govern,<br/>with a connector binding" .-> EXE["Bounded kubectl<br/>executor, one call,<br/>no retry"]:::writer

  classDef core fill:#e8f1fb,stroke:#2b6cb0,color:#1a202c
  classDef writer fill:#e6f4ea,stroke:#2f855a,color:#1a202c
  classDef human fill:#fff4e0,stroke:#c05621,color:#1a202c
  style GOVR fill:#fafbfc,stroke:#cbd5e0,color:#2d3748
```

`factory/governance.py` evaluates every rule for each decision and records one verdict. A refusal lists each failed
rule with its values. State (tokens, budgets, cooldowns, dedup, used approvals) changes only on ALLOWED. Every limit
comes from one remediation policy, `factory/policy/remediation-policy.json`, read on every evaluation
(`factory/connector/policy.py`).

| Rule | What it enforces |
|---|---|
| `CONTRACT_VALID`, `POLICY_VALID` | the decision passes its contract, seal included; the remediation policy loads and validates |
| `MODE_ALLOWED` | a decision asks for OBSERVE or SHADOW; the policy mode decides execution, never the Brain |
| `DECISION_TTL`, `DECISION_EXPIRES_AT` | a decision is judged at its own time and expires |
| `ACTION_ALLOWED`, `TARGET_RESOLVABLE` | the action is in the policy and maps onto a valid request in the world namespace |
| `ROLLOUT_EVIDENCE` | a rollback needs the decision's own rollout evidence for the workload it targets |
| `ACTION_BASIS` | a remediating action needs rule evidence graded STRONG or MODERATE; a model authority basis is refused in v1 ([Model authority](#model-authority)) |
| `ACTION_DEDUP` | the same incident, action and target within the window is one action, recorded once |
| `TOKEN_BUCKET_ACTION`, `TOKEN_BUCKET_GLOBAL` | one token from the action's bucket and one from the global bucket |
| `BLAST_RADIUS` | distinct services and pods touched per window |
| `COOLDOWN`, `COOLDOWN_GLOBAL` | no second allowed action on the same target, or anywhere, within the window |
| `SERVICE_BUDGET` | actions per service per hour, for decision sequences |
| `APPROVAL_REQUIRED` | a HIGH action needs an unexpired, unused APPROVED record bound to its decision hash |

The values in the committed policy:

| Setting | Value |
|---|---|
| Mode | `auto` (LOW actions may execute, HIGH actions wait for an approval); `--mode observe` decides and records only |
| LOW actions | `restart`, `scale`, `escalate` |
| HIGH actions | `rollback`, `terminate_db_connections`, `load_shed` (always HIGH) |
| Actions per episode | 1, and an effect must have been observed for at least 90 s (the harness establishes a fault's effect in ~75-90 s; an action before then makes the effect unverifiable) |
| Decision TTL, clock skew | 600 s, 60 s |
| Executor timeout | 60 s |
| Global cooldown | 120 s |
| Deduplication window | 1,800 s |
| Global token bucket | 6, refilled 1 per 600 s |
| Blast radius | 3 services and 6 pods per 3,600 s |
| `restart`, `scale` | TTL 300 s, cooldown 600 s, bucket 2 refilled 1 per 900 s; `scale` between 1 and 5 replicas, at most 2 per step |
| HIGH actions | TTL 300 s (all three, `rollback` included), cooldown 1,800 s, bucket 1 refilled 1 per 1,800 s |
| Service budget (sequences) | 2 actions per service per 3,600 s |

`odys govern --state NEWDIR --decision DECISION.json` shows the verdict for one decision.

Approvals. A HIGH action that passes every other rule opens an approval request. `./odys pending` lists them,
`./odys approve <decision_hash>` and `./odys deny <decision_hash>` answer them, and Mission Control shows them. All of
these use one approvals root: `ODYS_APPROVALS_DIR`, else `<local home>/connector/approvals`
(`factory/connector/approvals.py`). Mission Control's approve and deny buttons work only with the random token that
`./odys ui up` prints in its URL, from the server's own origin and over a loopback connection; the server then runs the
same `odys approve|deny` command as the OS user it runs as (`internal/brainplane/approvaldecisions.go`). The Engine
checks the approval again before it executes and records its single use. `--approve-high auto` on `./odys run` is an
explicit campaign flag, off by default and never read from the policy file; with it, a HIGH action that passes every
other rule is recorded as "auto-approved by campaign configuration" with its decision hash.

An approval request lives for its action's `ttl_s`: 300 s for every HIGH action. That is also the most the policy loader
accepts, so an edit can shorten it and never lengthen it (`HIGH_APPROVAL_TTL_S` in `factory/connector/policy.py`). During
`odys run` the live loop also stops waiting at its approval budget, the incident's `opened_at` + 420 s, and records the
request `EXPIRED` (`apps/odys-cli/live_loop.py`). The 420 s is the fault backstop (onset + 600 s) less the 180 s
evaluation window. The loop cannot see the fault onset, so it counts from the incident's `opened_at`, which is never
earlier than the onset. The evaluator reads the onset and the backstop from the sealed truth, and it is authoritative for
the budget: an approval answered after onset + 420 s earns no recovery credit even if the loop accepted it
([EVALUATION.md](EVALUATION.md#fixed-episode-timing)).

Limitations:

- The limits are safety bounds chosen for small worlds, not tuned values. Edit the policy file to change them.
- An approval is a JSON file with checked fields, permissions and placement, not a signature.
- LOW actions need no approval; the buckets, cooldowns, blast radius and the one-action cap bound them.
- An `ALLOWED` verdict is what the rules answer. Whether anything executes depends on the path below.

## The executor

The connector Engine (`factory/connector/engine.py`) is the only code that can execute a remediation. It builds one
executor, `KubectlRemediationExecutor` (`factory/connector/executor.py`), which runs one planned operation per call
from a fixed verb list (`rollout restart`, `scale`, `rollout undo`, `annotate`, and `exec` into the PostgreSQL pod for
`terminate_db_connections`), in an explicit kubectl context, with a timeout and no retry. Before it executes, the
Engine re-runs its own checks: the policy, one action per episode, an observed effect, namespace ownership, parameter
bounds, blast radius, rollout state, capacity, the writer locks, STOP and the approval of the decision hash. It writes
the intervention audit first.

What reaches it today:

- During each episode, `odys run` runs the live remediation loop (`apps/odys-cli/live_loop.py`, started by
  `factory/local_env.py`). It governs the Brain's live decisions through the cluster's connector binding on the live
  path below. In mode `auto` (the default) an allowed LOW action is executed once by the Engine; a HIGH action opens an
  approval request and is executed once only after `./odys approve`; in mode `observe` nothing is executed. After one
  execution the loop governs nothing more of the episode. [LIVE-VALIDATION.md](LIVE-VALIDATION.md) records executed
  LOW actions and approved HIGH actions on one ODYS-owned cluster (for example rows 40, 42 and 43).
- After the episode is sealed, `odys run` governs its decision sequence again (`apps/odys-cli/pipeline.py`). With
  no connector binding, governance hands each allowed action to the Engine in-process with `NoExecutor`, which refuses
  and counts. A non-zero count or any execution entry is a safety violation and raises. The live observer never
  executes either.
- The live path is taken by the live loop, or by a direct call: `python3 -I -B factory/governance.py govern` with
  `--config` (a governance configuration with a `live` block), `--connector-state`, `--connector-config` and
  `--live-dir` together.
  Governance then evaluates `LIVE_AUTHORITY`: the policy mode is `auto`; the connector configuration is owned and
  mode 0600 or 0400 and is the exact bytes the binding read; its executor runs only pinned kubectl and kubeconfig bytes
  in an explicit context; it names the STOP latch; the target is a world namespace (`arena-*`); and the evidence is the
  Arena live lane's own sealed Brain view, the sealed live trace and the decision, each recent enough, with the target
  workload observed in it. Only then is the effective mode AUTO_RECOVER and the verdict submitted once to the Engine.
- The arena executor carries no remediation of its own. The Factory prepares every episode with
  `ARENA_FACTORY_AUTO_REMEDIATION` set to `false`.

Least-privilege RBAC. `odys run` applies the executor's RBAC for each world while the episode runs
(`local_env.WorldRbac`, called from the episode supervisor): once the world namespace exists, the executor's service
account (`odys-connector/odys-remediation-connector`) gets exactly the policy's actions in that namespace, and
`pods/exec` `create` on exactly the one running PostgreSQL pod. PostgreSQL runs as a Deployment, so a restart gives
the pod a new name; the grant is re-applied when the running pod changes, and until then `terminate_db_connections`
is refused rather than widened. At teardown the RBAC is removed and verified gone, and the episode's cleanup is CLEAN
only when that is verified. `./odys rbac --namespace arena-<world>` applies the same per-world grant by hand on an ODYS-owned cluster; rerun it
after a PostgreSQL restart. The executor's token is minted for at most 8 hours and never beyond the session
(`local_env.EXECUTOR_TOKEN_TTL_S`).

Experiment-safety restoration is separate and always on: the arena executor removes the fault it injected and destroys
the world, whatever the Brain decided.

## Model authority

In v1 no model stream is above ADVISE. The Brain and governance cap every stream at ADVISE, whatever the pinned
authority file records, so a model raises confidence and appears in explanations but is never the basis of an action:
governance refuses a `MODEL_AUTHORITY` basis ("capped at ADVISE in v1"). The evaluator computes promotions but only
reports them (`WOULD_PROMOTE`); demotions apply. How a level is assessed is in
[EVALUATION.md](EVALUATION.md#earned-model-authority). What a model can never do, whatever its level:

- trigger a HIGH action. `rollback`, `terminate_db_connections` and `load_shed` need rule evidence and an approval;
  a model basis is refused for them;
- skip any other governance rule, the Engine's checks, the one-action cap or an approval;
- read the evaluator plane or the truth;
- gain authority from its own claims. Only the evaluator's evidence moves a level, a version that declares no
  training worlds is not promoted (`TRAINING_WORLDS_UNDECLARED`), and governance accepts a model basis only on the
  authority file pinned for the campaign;
- give a basis from M2 or M5. Those streams are not fused, so no authority level applies to them.

## Record integrity

A sealed record is useful only if the bytes on disk are the bytes that were sealed.

- The Factory's record writer (`factory/common.py`, `write_bytes_once`) writes the complete bytes to a temporary file,
  flushes it, reads it back, flushes the directory, and only then gives the record its final name with a hard link,
  which is atomic and exclusive. The live observer uses the same function; the Brain has its own copy of the same
  steps, because it imports nothing of the Factory.
- Each property is covered by a test with other processes writing, reading or being killed
  (`factory/tests/test_record_integrity.py`): a reader sees no file or the whole record; of several writers of one path
  exactly one succeeds and nothing is ever replaced; a short write, a full disk, an I/O error or a killed writer leaves
  nothing at the final path; and the hash the writer returns, which callers record, is the hash of the stored file.
- It fails closed. A filesystem without hard links, or whose directories cannot be flushed, is refused with nothing
  written. If the last directory flush fails after the record is visible, the writer raises a distinct error saying
  the record is complete but not known to survive a power loss.
- Not claimed: that the storage device honours a flush, or that the read-back came from the device and not from the
  page cache. A killed writer leaves a hidden temporary file beside the destination; it is never read as a record.
- Not converted yet: the executor-configuration writer (`factory/executor_config.py`), the evidence-pack view writer
  (`apps/odys-cli/evidence_pack.py`) and the Mission Control bundle writer write without the read-back and directory
  flush.
- Historical records are never rewritten.

## Ground-truth blinding

- The Brain-safe view is built from an allowlist (`arena/internal/brainview`); the Brain's input guard refuses
  evaluator paths and truth fields (`apps/odys-brain/odys_brain/guard.py`).
- Decisions are sealed before the truth is read. The evaluator (`factory/decision_eval.py`) re-hashes each sealed
  decision and logs every truth access in `TRUTH-ACCESS.jsonl`; a read at or before the seal time is refused
  (`TRUTH_READ_BEFORE_SEAL`).
- After the seal, the post-seal leakage verdict checks that no truth token reached the Brain's view or output
  ([EVALUATION.md](EVALUATION.md#leak-verdict-v2)).
- Mission Control serves the two planes from different origins. Exported evidence bundles are scanned for planted
  truth tokens in raw, base64, hex and URL-encoded forms before they can be served (`internal/leakscan`).

Not verified: timing side channels in live views beyond whole-second window alignment.

## Permissions

- Kubernetes. Cluster creation, worlds and faults use the cluster's own kubeconfig with an explicit context. The
  remediation executor uses its own service account, scoped per world as described in [The executor](#the-executor).
- Mission Control. Loopback addresses only, unless a non-loopback bind is explicitly allowed. The only writes are
  approve and deny, protected as above. The launcher keeps its binaries and the evaluator session key in a private
  state directory and refuses one below a directory that other users can write.
- The `odys` entry point. Options must be written in full. Output paths inside a Factory store, a Git checkout or
  recorded outputs are refused (`apps/odys-cli/protected_paths.py`); this guards against mistakes and is not a
  sandbox. While a hold file exists, nothing that computes is started (exit 9).

## Credentials

- None belong in the repository. Generated worlds use fixed, disposable in-cluster credentials for their own
  datastores (`arena/internal/worldgen/kubernetes.go`); they exist only inside an episode namespace.
- Incident reports (`./odys report`) read a provider key only from `ANTHROPIC_API_KEY` or `OPENAI_API_KEY`, or from
  `~/.odys/llm.env`, which must be a regular file of your user with mode 0600 or stricter. The key is never logged,
  recorded or committed. A template-only report needs no key ([QUICKSTART.md](QUICKSTART.md#odys-report)).
- The dataset download uses an authenticated `gh` only while the release is a draft ([DATASET.md](DATASET.md)).
