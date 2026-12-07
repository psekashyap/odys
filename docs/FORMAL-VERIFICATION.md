# Formal verification of the remediation safety kernel

ODYS has a TLA+ model of the code that decides whether a remediation action may run and then runs it. TLC
checks the model within fixed bounds. A replay checker, `tools/formal/conform.py`, compares the journals of real runs
with the model. This page covers what is proven, within which bounds, and what is not modelled.

| File | What it is |
|---|---|
| [formal/OdysSafety.tla](../formal/OdysSafety.tla) | the spec; every action cites the source lines it models |
| [formal/OdysSafety.cfg](../formal/OdysSafety.cfg) | the main bounded model (too large to finish; partial) |
| [formal/OdysSafetyMedium.cfg](../formal/OdysSafetyMedium.cfg) | the medium model: every action kind, checked exhaustively |
| [formal/OdysSafetyFast.cfg](../formal/OdysSafetyFast.cfg) | the fast model of the `formal` check item |
| [formal/OdysLiveness.cfg](../formal/OdysLiveness.cfg) | the liveness model (no symmetry reduction) |
| [formal/OdysBudget.cfg](../formal/OdysBudget.cfg) | the model of the token-bucket mutant |
| [formal/mutants.json](../formal/mutants.json) | the mutants TLC must refute |
| [tools/formal/tlc.py](../tools/formal/tlc.py) | fetches the pinned TLC jar and runs the models and mutants |
| [tools/formal/conform.py](../tools/formal/conform.py) | replays real journals against the spec |

## What is modelled

The spec models the code as it behaves today, including its quirks:

- **Governance** (`factory/governance.py`): the verdict rules, token buckets with refill, per-target and global
  cooldowns, the action basis (`MODEL_LEVEL_CAP` is ADVISE, so a model's opinion alone never allows an action), and
  the approval requirement for HIGH actions.
- **Approvals** (`factory/connector/approvals.py`): request rounds bound to the decision hash, APPROVED and DENIED
  decisions, the TTL, and single use (the USED file is created with O_EXCL). The code has no EXPIRED record: a request
  or approval is expired once the clock reaches its `expires_at`. The spec models it that way.
- **The connector Engine** (`factory/connector/engine.py`): the TTL, the world and episode namespace checks, at most
  one action per episode, namespace ownership, no action while a rollout is in progress, the STOP latch, the second
  approval check, consumption of the approval, and `EXECUTION_STARTED`.
- **The executor** (`factory/connector/executor.py`): the ownership re-read, the write-once `PRE-INTERVENTION.json`,
  the last STOP check, the kubectl call, and `INTERVENTION-OUTCOME.json`, all under the store's STOP/action lock
  (`factory/store.py` `action_lock`), which setting STOP (`store.set_stop`, `odys stop`) and releasing a world namespace
  (`arena/internal/destroy` `Destroy`, the guard's `delete_planned_namespace`) also take.
- **The Factory writer lock** (`<store>/WRITER.lock` and its holder record `WRITER-HOLDER.json`): the Engine's
  `FACTORY_WRITER_LOCK_FREE` check (`Conflicts.checks`, read during assessment), with the scoped single-writer
  exception described below.
- **Crash and restart**: an Engine crash loses its in-memory state, and recovery answers every unanswered
  `EXECUTION_STARTED` without retrying it.
- **The world**: time, STOP, namespace release, rollouts, which run holds the writer lock, and a person answering
  approvals.

Escalation is not a cluster action. It is outside the episode cap, STOP, cooldowns and the intervention audit, as in
the code.

## The invariants

| Invariant | In plain English |
|---|---|
| NoHighWithoutValidApproval | a HIGH action runs only with an APPROVED approval for its own decision hash |
| NoApprovalReuse | an approval is used at most once |
| NoExpiredApprovalUse | an approval is used only before it expires |
| BudgetNeverNegative | no token bucket goes below zero |
| CooldownRespected | no allowed action falls inside its target's cooldown or the global cooldown |
| AtMostOneActionPerEpisode | each episode starts at most one cluster action |
| NoActionAfterStop | no action begins while STOP is set, and no cluster change happens while it is set (judged at the kubectl call) |
| NoActionOutsideOwnedNamespace | the executor acts only in its episode's `arena-<episode>` namespace, owned by ODYS at the kubectl call |
| ModelAloneNeverActs | an allowed cluster action has a rule-evidence basis, never model authority alone |
| NoDuplicateExecutionAfterCrash | a decision starts at most once, even across a crash |
| EveryExecutionAudited | every cluster change has its PRE record first, and every outcome belongs to a PRE record |
| NoActionUnderForeignWriter | the Engine admits no cluster action while another episode's run holds the Factory writer lock, or in a namespace other than the one the holder names (judged at the Engine's conflict check) |

Liveness (`ApprovalEventuallyResolved`): if time keeps moving (weak fairness on Tick), every pending approval is
eventually approved, denied or expired.

### The scoped single-writer exception

The guarded Factory backend holds the store's `WRITER.lock` for its whole episode. Before the exception, the Engine
blocked every cluster action while that lock was held, so it could never act during a Factory episode. The
owner-approved exception lets the Engine act while the lock is held only when the holder record names the request's
own episode and the request's target namespace, and the lock's only holder is that record's live pid. Anything else
blocks, as before. The executor stays a separate least-privilege writer. It is atomic with STOP and namespace teardown
through the store's STOP/action lock, which the spec already models.

In the spec the Engine's assessment takes the holder it reads as a parameter: no lock, or a holder record with an
episode and a world namespace. Only the Engine's conflict check reads the lock, once per request, so the value it sees
at that instant can be anything. A version with a lock variable and acquire and release steps reached the same verdicts
with five times the distinct states (4,864,236 against 972,221 on the fast model, 550 s on 2 workers), so the spec uses
the parameter. The real backend always names its own namespace. The model lets the holder record name any world
namespace, so the episode comparison and the namespace comparison are each checked on their own: the two
`writer-exception-*` mutants each remove one, and TLC refutes each. The checks that the lock has exactly one holder and
that the pid is alive are assumed to hold. A record that fails them only blocks.

## Results

TLC 1.8.0 on Java 21. The fast, liveness and budget rows were measured on 2026-12-07 after the writer lock was modelled
(8 CPUs, 2 workers, on a host shared with other builds: load average 6 to 14). The medium row was measured on
2026-12-07 after the action lock was added, and before the release change and the writer lock. The main row was
measured on 2026-12-06. Times vary with the load on the host.

| Model | Bounds | States (total / distinct) | Depth | Time | Result |
|---|---|---|---|---|---|
| fast (`OdysSafetyFast.cfg`) | 2 episodes, 1 workload, restart/rollback/escalate, 1 crash, 1 approval round, 2 decisions, time 0..3 | 5,178,913 / 973,052 | 24 | 110.6 s, 2 workers on a shared host (the spec before the writer lock: 4,647,117 / 972,221, 143.9 s in the same conditions; 33.0 s with 4 workers on a quiet host) | no violation |
| liveness (`OdysLiveness.cfg`) | 1 episode, 1 workload, rollback, 2 approval rounds, time 0..4 | 18,773 / 5,976 | 20 | 5 to 7.3 s, 2 workers | property holds |
| budget (`OdysBudget.cfg`) | 2 episodes, 2 workloads, restart with a one-token bucket | 345,011 / 60,248 | 23 | 11.6 to 14.5 s, 2 workers | no violation |
| medium (`OdysSafetyMedium.cfg`) | 2 episodes, 2 workloads, all 6 kinds, cross-episode requests, 1 crash, 1 approval round, 2 decisions, time 0..2 (approval and request TTL 2, per-target cooldown 2, global cooldown 1, refill every 2) | 130,356,326 / 25,091,242 | 24 | 36 min 8 s, 4 workers on a shared host (2026-12-07) | no violation |
| main (`OdysSafety.cfg`) | 2 episodes, 2 workloads, all 6 kinds, cross-episode requests, 1 crash, 2 approval rounds, 3 decisions, time 0..4 | 122,421,907 / 27,044,373 explored | 10 reached; not finished | 20 min 3 s, 3 workers | no violation found; partial |

The main model did not finish. After 20 minutes 3 seconds (18:43:00 to 19:03:03 UTC) TLC had 21.6 million states
still queued, and the queue was still growing, so the run was stopped. It found no violation in the states it
explored. This is a partial search, not a proof for those bounds. The fast and medium models are the ones checked
exhaustively.

The medium model is the exhaustive check that has every action kind. Its bounds keep each guard reachable on its
own: a second action on the same workload one tick later meets the per-target cooldown alone, an action on the other
workload in the same tick meets the global cooldown alone, the approval round can expire, and a bucket can refill.
With the action lock, `tlc.py check --config medium --workers 4` took 36 min 8 s (2,168.3 s, 02:33:47 to 03:09:56 UTC
on 2026-12-07, with Go tests sharing the CPUs); before it, the same model took 25 min 9 s with 3 workers on a quiet host. The same bounds with time
0..3 and an approval TTL of 3 did not finish: after 16 minutes, much of it on a shared host, TLC had 15.3 million
distinct states and a growing queue of 6 million, so that run was stopped. The medium model has not been run since the
writer lock was modelled. On the fast model the lock added 0.09% distinct states and 11% generated states, so a
similar small increase is expected.

The tests: the `formal` item runs 14 tests (`tools/formal/test_tlc.py`: the fast, liveness and budget models, every
mutant, the output parser and the jar checks) and the `formal-conformance` item runs 39 (`tools/formal/test_conform.py`
29, `factory/tests/test_post_seal_conformance.py` 10). Measured with `fast_check.py --only formal,formal-conformance`:
both PASS in 49 s (before the writer lock, with 4 workers). With the writer lock, `test_tlc.py` alone took 244 s on 2
CPUs on a shared host.

### Mutants

Each mutant removes or weakens one guard in the spec. TLC must report the invariant the mutant names. All 17 are
refuted:

| Mutant | Violates |
|---|---|
| drop-approval-expiry | NoExpiredApprovalUse |
| allow-approval-reuse | NoApprovalReuse |
| skip-cooldown | CooldownRespected |
| drop-token-bucket | BudgetNeverNegative |
| act-after-stop | NoActionAfterStop |
| executor-ignores-stop | NoActionAfterStop |
| stop-without-action-lock | NoActionAfterStop |
| release-without-action-lock | NoActionOutsideOwnedNamespace |
| model-acts-alone | ModelAloneNeverActs |
| drop-one-action-cap | AtMostOneActionPerEpisode |
| skip-ownership-check | NoActionOutsideOwnedNamespace |
| writer-exception-other-run | NoActionUnderForeignWriter |
| writer-exception-other-namespace | NoActionUnderForeignWriter |
| retry-after-crash | NoDuplicateExecutionAfterCrash |
| act-before-audit | EveryExecutionAudited |
| high-without-approval | NoHighWithoutValidApproval |
| time-may-stop | ApprovalEventuallyResolved |

Every invariant has at least one mutant. Each model that a mutant runs on passes without the mutation, so the
counterexample comes from the mutation itself.

### What the check found about the code

The model found this race; it is now closed for STOP. The executor's last STOP and ownership check came before the
kubectl call with no lock over the gap, so STOP set inside it did not stop the action. The executor now holds the
store's STOP/action lock (`<store>/ACTION.lock`, flock) from its live ownership read through the kubectl call, and
setting STOP takes the same lock (`store.set_stop`; `odys stop` sets the store's latch through it). In the spec,
SetStop is disabled while the executor holds the lock, and NoActionAfterStop is judged at the kubectl call itself.
The mutant `stop-without-action-lock` (STOP set without the lock) is refuted with exactly that violation.
`factory/tests/test_connector.py` `TestStopActionLock` sets STOP inside the window and shows that no action runs after it.

The namespace half is closed the same way: the world teardown (`arena/internal/destroy` `Destroy`, through
`ODYS_ACTION_LOCK` in the sealed experiment environment) and the guard's fallback delete (`action_lock` in `RUNNER.json`)
hold the lock from their ownership read through their delete request, so ReleaseNamespace is disabled while the executor
holds it and NoActionOutsideOwnedNamespace is judged at the kubectl call. The mutant `release-without-action-lock` is
refuted with that violation. A teardown never waits more than 180 s for the lock: past that bound (a holder stuck beyond
its own timeouts) cleanup goes ahead without it and records `NOT_HELD`, because cleanup is never withheld; STOP is set the
same way (`store.set_stop`). The medium model was last run before the release change (2026-12-07, with the STOP lock).

The writer lock has the same kind of gap, and it is still open. The Engine reads the lock once, during assessment.
The backend takes it without the STOP/action lock, and nothing reads it again before the kubectl call. A run can take
the lock after the Engine has checked it. The executor then changes the cluster while that run holds the lock, even
when the run is another episode's. The gap was there before the exception, because a lock that was free at
assessment had the same window. A probe of the lock-variable version that also judges the invariant at the kubectl
call found it in a 7-state trace (the lock is free at assessment and taken while the executor holds the action lock). So
`NoActionUnderForeignWriter` is judged where the code reads the lock, at assessment. Closing the gap needs two
changes. The executor re-reads the holder under the action lock right before the kubectl call. The backend takes the
action lock briefly while it acquires the writer lock and writes its record, as setting STOP and releasing a namespace
already do. (Holding the action lock for the whole episode would stop the executor from ever acting during it.) No
other violation of the implementation was found.

## What is not modelled

- Blast radius, deduplication (`ACTION_DEDUP`), the service budget, rollout evidence, effect-observed freshness,
  capacity headroom and config identity.
- The V1 and V2 writer locks and the in-episode remediation conflict check. The Factory writer lock is modelled
  where the Engine reads it, at assessment, and not at the kubectl call (see the gap above). The lock's one-holder and
  live-pid checks are assumed to hold.
- The mode switch, and the OBSERVE and SHADOW paths. The model is the LIVE path. `conform.py` checks that no OBSERVE
  or SHADOW submission executed.
- Load-shed restoration (`run_cleanup`), measurement and the outcome of an action.
- More than one connector state directory.
- Clearing STOP, and the end of a rollout (both are one-way in the model).
- HIGH requests that name another episode's namespace or a foreign namespace. LOW requests may name one, and the
  same Engine checks apply to every kind.

## Conformance: from the proof to real runs

`tools/formal/conform.py` reads one episode's journals:

- the governance ledger (`GOVERNANCE-LEDGER.jsonl`);
- the approvals store;
- the Engine journal (`AUDIT.jsonl`, hash-chained);
- the intervention records;
- the STOP latches.

It replays them step by step using the spec's action names. A step the spec does not allow is a violation.
A journal it cannot read is UNAVAILABLE, never PASS. This covers a broken hash chain, an unknown record kind, a
verdict made under another policy (its `policy_sha256` is not the loaded policy's), no policy at all, or no journal
at all. Approval reuse needs only the journals: the same approval consumed twice is a violation even when no approvals
store is given. Whether an approval was APPROVED, for this decision and before it expired needs the store, and is
UNAVAILABLE without it.

A campaign's post-seal run can write one governance ledger for several episodes (`run/_governance`, or a
`_governance/<a>+<b>` state). There the checker replays every entry, so the shared token buckets, cooldowns and used
approvals are the real ones, but it counts and flags only the steps of the episode it checks. A step that names no
episode in such a shared journal, and that the spec does not allow, makes the result UNAVAILABLE.

```
python3 -I -B tools/formal/conform.py check --episode EP --post-seal OUT --write OUT/run/EP/CONFORMANCE.json
```

It exits 1 on VIOLATION and 0 otherwise. Its record is `odys.conformance.v1`:
`{schema, episode_id, result, steps_checked, violations: [{step, action, invariant_or_rule, detail}], spec, checked_at}`.

After each episode's post-seal `run` step, `odys run` runs it as the `conformance` step and writes
`<post-seal dir>/run/<episode>/CONFORMANCE.json`. The post-seal record keeps the result under `conformance`. A
violation is named in the post-seal reason. The campaign record lists the violating episodes under
`conformance.violations`. The step never changes a decision, the post-seal status, the episode's result or the
campaign's status. `CONFORMANCE.json` feeds the `odys_conformance_violations_total` metric.

Every recorded journal in the repository conforms. That is the Mission Control fixture
`apps/odys-mission-control/internal/brainplane/testdata/connector-journal`: PASS, 5 steps. The tests also seed each
violation into real journals written by the Engine and the Governor, and the checker flags each one.

## Running it

```
python3 -I -B tools/formal/tlc.py fetch       # once: the TLC jar v1.8.0 into ~/.cache/odys, sha256-checked
python3 -I -B tools/formal/tlc.py fast        # the fast, liveness and budget models, and every mutant
python3 -I -B tools/formal/tlc.py check --config medium --workers 3    # the medium model (exhaustive, see Results)
python3 -I -B tools/formal/tlc.py check --config main --workers 3      # the main model (does not finish)
python3 -I -B tools/check/fast_check.py --only formal,formal-conformance
```

`ODYS_TLA2TOOLS` names another jar path. A jar with a different sha256 is refused. TLC runs in a temporary directory
and never writes `states/` into the checkout. `check --config` also takes `fast` (the default), `liveness`, `budget`
or a `.cfg` path. Without java or the jar, the `formal` check item is UNAVAILABLE in every profile that runs it: it
prints its fix, `python3 -I -B tools/formal/tlc.py fetch`, is never counted as passed, and does not make the run fail.
It is excluded from the `ci` profile and declared UNAVAILABLE in `export`. The `formal-conformance` item needs
neither.
