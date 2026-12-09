# The formal model of the Guard kernel

`GuardKernel.tla` is a TLA+ specification of Guard's kernel: the rules for requests, approvals, budgets,
cooldowns, STOP, freezes, the audit log's anchor, crash recovery and compensation. TLC checks it
exhaustively within the bounds of the configurations in this directory. `mutants.json` removes each
guard of the specification in turn, and `check.sh` requires that TLC then finds the invariant the mutant
names violated.

**What this is, and is not.** This is a model check, within stated bounds, of a model. It is not a proof
of the Rust code. The specification was written by reading `crates/guard-core/src/kernel/` and the part
of `crates/guard-server/src/engine.rs` that orders a record, its anchor and its effect, at commit
6ba2f85 of the ODYS repository, where Guard was developed before it became a repository of its own
(subject "review: the findings record, proofs of open findings, docs"; splitting Guard's history out
gives that commit a new id here and keeps its subject), and was then changed by hand for the kernel
changes that followed its first run (listed under "Changes since the first run"). Nothing ties the two
together mechanically. The conformance checker
(`crates/guard-conform`) replays real logs against rules that carry the names of these invariants, which
is a link by name between a log and the invariants, not between the code and this specification. A passing run says that the rules, as modelled here, keep the invariants in every
behaviour of at most the configured size. It says nothing about larger behaviours, about what the model
leaves out (listed below), or about a place where the code differs from the model.

The first run found one behaviour in which the kernel, as implemented then, broke an invariant. The
kernel was changed for it. It is described under "Finding"; its rule is now a guard of the specification
with a mutant, and the configuration that showed it is one that must pass.

## Files

| file | what it is |
|---|---|
| `GuardKernel.tla` | The specification. Every guard is one line with a name (`\* GUARD: <name>`); a rule checked in several places carries the same name on each line. |
| `GuardKernelFast.cfg` | The fast configuration, for every change. |
| `GuardKernelMedium.cfg` | The medium configuration: the fast one with 2 crashes and 2 forged records instead of 1 of each. |
| `GuardKernelBudgetAction.cfg`, `...BudgetTarget.cfg`, `...BudgetRequester.cfg`, `...BudgetGlobal.cfg` | The budget family: in each, one of the four token buckets is the binding limit (capacity 1, the others 2). |
| `GuardKernelCompensation.cfg` | One target, three actions: an action, its compensation, and room for one more. |
| `GuardKernelForgedCompensation.cfg` | The compensation configuration with forged compensation requests: the one in which the first run found the finding. |
| `mutants.json` | One mutant per guard name: the exact text of each tagged line, its replacement, the invariant TLC must then violate and the configuration to use. Also the list of open findings, which is empty. |
| `check.sh` | Runs all of it. |

## How to run

`check.sh` needs bash, java, python3 and coreutils, and the path of `tla2tools.jar` in `TLA2TOOLS_JAR`.
The jar is not in the repository. CI (the job `tlc` of `.github/workflows/ci.yml`) runs `check.sh`
with no argument on every push, with `tla2tools.jar` of the TLA+ tools release v1.7.4 (TLC Version 2.19
of 08 August 2024) on Java 21, and checks the jar against this SHA-256 before it runs:

```
https://github.com/tlaplus/tlaplus/releases/download/v1.7.4/tla2tools.jar
936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88
```

The jar of the rolling `v1.8.0` pre-release is rebuilt from nightly builds, so no digest of it stays
valid; it works as well. TLC 2.19 writes no trace-exploration spec unless asked and does not know
`-noGenerateSpecTE`; later builds write one by default. `check.sh` passes that flag only when the
jar's `-h` lists it.

```
TLA2TOOLS_JAR=/path/to/tla2tools.jar formal/check.sh            # about 4 minutes
TLA2TOOLS_JAR=/path/to/tla2tools.jar formal/check.sh --medium   # the medium configuration alone, 8 to 12 minutes
TLA2TOOLS_JAR=/path/to/tla2tools.jar formal/check.sh --only stop cooldown-target
formal/check.sh --trace                                         # traceability alone, no TLC
```

In order, `check.sh`:

1. runs TLC on the unmodified specification with the fast configuration and with every other
   configuration a mutant names (the budget family and the two compensation configurations), and
   requires that each ends with no error;
2. applies each mutant to a temporary copy of the specification, runs TLC, and requires a violation of
   exactly the invariant the mutant names;
3. runs each open finding of `mutants.json` (a configuration in which the unmodified specification is
   known to violate an invariant) and requires that it still reproduces; there is none at present;
4. checks traceability: every `GUARD:` tag has a mutant of the same name, that mutant edits every line
   that carries the tag and no other, every `old` text occurs exactly once, and every mutant and finding
   names an invariant the specification defines and its configuration checks.

It prints one line per run and exits non-zero on any miss. TLC works on copies in a temporary directory
(`-metadir` included), so nothing is written beside the specification. `TLC_WORKERS` (default 2) is the
worker count of the runs of step 1; a mutant runs with one worker, so the first violation TLC reports is
the same on every run. If TLC itself fails (neither a violation nor a finished search), the run is made
once more and a line says so.

To run one configuration by hand:

```
java -XX:+UseParallelGC -cp /path/to/tla2tools.jar tlc2.TLC -deadlock -workers 2 \
  -metadir /tmp/guard-tlc -config GuardKernelFast.cfg GuardKernel.tla
```

`-deadlock` turns TLC's deadlock check off: a behaviour that has used up its bounds has no next step,
which is not an error.

The numbers below were measured with TLC2 Version 2026.12.06.053005 (rev: ee917f6) on OpenJDK 21.0.13,
four cores, two workers. SHA-256 of the `tla2tools.jar` used:

```
28db9aefb82351b746c3d87cfab58a9c82ae704ebcc9ee7544b79e68462d6f1b
```

With TLC 2.19 (release v1.7.4, the jar CI uses; OpenJDK 21.0.13) every configuration below but `Medium`,
which was not run with it, gives the same numbers of states generated, distinct states and depth, and
each of the 42 mutants violates the same invariant.

## What is modelled

A behaviour interleaves these steps, in any order the guards allow:

- **Requests and the decision at submit** (`Submit`; `steps.rs` receive and evaluate, `gates.rs` judge):
  a requester submits an action of some kind on a target. The gates decide deny, block, require approval
  or allow.
- **Approvals** (`Approve`, `Deny`, `Expire`; `steps.rs` decide, `apply.rs` grantable): only an operator,
  never the requester, only while the action waits for an approval, before the expiry, and bound to the
  action hash (a boolean: the hash shown is the action's or is not). An approval is a grant, so it counts
  only once the anchor names it.
- **Commit** (`Commit`, `CommitRefuse`; `steps.rs` commit): every gate is judged again, and the approval
  is checked in the step that consumes it. The start record carries the debit, the cooldown and the use
  of the approval.
- **Token buckets** (`Refill`, `Take`; `buckets.rs`): four buckets (action kind, target, requester,
  global), refilled one token per whole interval up to capacity, debited at the start and never
  refunded.
- **Cooldowns**: per target and global, from the time of the last start.
- **STOP and one run-time freeze**, set and cleared by an operator (`SetStop`, `ClearStop`, `SetFreeze`,
  `ClearFreeze`). Setting is a restriction and holds at once; clearing is a grant. STOP is checked at
  submit and again at commit, and the monitor judges it once more at the mutation; `SetStop` waits for
  the commit critical section, as `engine.rs` stop does by taking the action lock.
- **The audit log and its anchor.** The model does not keep the log. It keeps `k`, the kernel state
  that replaying the log against the anchor yields, and moves it with one operator, `Apply`, whether a
  record is written by Guard or found at start-up. A grant or a start is first pending (written, its
  anchor write in flight); it takes effect when the anchor write succeeds and never if it fails
  (`AnchorOkGrant`, `AnchorFailGrant`, `AnchorOkStart`, `AnchorFailStart`). A record of an anchored type
  that sits after the anchored sequence number is void.
- **The executor's one call** (`Send`, `ExecFail`, `Finish`): sent only after the start is anchored,
  under the action lock.
- **Crash and restart** (`Crash`, `Recover`; `kernel/mod.rs` replay, `recover.rs`): the process can die
  at any step, including between a record and its anchor write, between the anchor write and the call,
  and between the call and its result. Its memory is lost; the log and the anchor stay. Recovery closes
  what was only received or allowed, expires what is past its expiry, closes a start the anchor did
  not confirm (`not_anchored`), and finds a confirmed start indeterminate, never retrying it.
- **The `unconfirmed` marker** (`vg`, `buried`): a void grant that no `unconfirmed` record names would
  count once the anchor moves past it. Guard writes the marker when an anchor write fails and at
  recovery; the model tracks void grants that have no marker so that a mutant which omits it is caught.
- **An attacker who appends records while Guard is down** (`Forge`): well formed, with valid hashes,
  after the anchor. The types are a forged approval (by an operator who is not the requester, for the
  right hash), `stop_cleared`, `freeze_cleared`, `execution_started`, an `execution_result` that claims
  the change was made, an `outcome` that claims it made things worse, and, in
  `GuardKernelForgedCompensation.cfg` only, a `request_received` that names an action as the original
  it compensates. Time may pass while Guard is down, which is the forger's choice of timestamp.
- **Outcome and compensation** (`Observe`, `Rejudge`, `Compensate`, `CommitComp`, `CommitCompRefuse`,
  `CompExpire`; `engine.rs` finish_watch, rejudge_worsened, `steps.rs` wants_compensation,
  commit_compensation): a verdict of worsened for a confirmed start of a kind that has a compensating
  action leaves the action waiting for its compensation. The compensation is a new action with its own
  anchored start, without budget, cooldown, freeze or approval, blocked by STOP. After a restart Guard
  compensates only on a verdict it computes again.
- **The rules for a void start** (a start after the anchored sequence number): nothing after it
  counts, so its `execution_result` and `outcome` are ignored, it is not watched and no compensation is
  started for it; it still debits, one token per bucket, never below zero and with no refill, and still
  begins its cooldown, while nothing is sent; and one that names an action which already has its
  execution, or is closed, leaves that action as it is.
- **The link between an original and its compensation request** (`ApplyCompRequest`; `apply.rs`
  apply_received): set only while the original waits for its compensation and names none.

## Invariants

All are checked in every configuration. Most are judged by a monitor, as in ODYS's `OdysSafety.tla`
(not in this repository): a step that would break one adds its name to the variable `bad`, computed
from the state the step reads and from ghost state the guards never read.

| invariant | meaning in the model |
|---|---|
| `TypeOK` | The state is well formed. |
| `NoDeniedActionExecutes` | No start without an allowing decision: never of a closed action, of a tier-deny action, or of one whose approval was denied or expired. |
| `NoApprovalTierWithoutApproval` | An approval-tier action starts only on an approved decision whose shown hash is its action hash. |
| `NoApprovalReuse` | An approval that a start has consumed authorises no second start. |
| `NoExpiredApprovalUse` | No start at or after the approval's expiry, judged in the step that consumes it. |
| `NoSelfApproval` | The approver is an operator and never the requester. |
| `BudgetNeverNegative` | No bucket level is below zero, and no start is written on an empty bucket. |
| `BudgetWindowRespected` | The starts Guard wrote that debit a bucket never exceed its capacity plus one per whole refill interval passed, counted from the records and not from the bucket's stored level. |
| `CooldownRespected` | Two starts Guard wrote on one target are at least the target cooldown apart, and any two the global cooldown, whether or not the anchor confirmed the earlier one. Compensations excepted. |
| `OneOpenActionPerTarget` | No start on a target another open action holds, and while Guard runs no two actions hold one target, apart from an action and its own compensation. |
| `NoActionAfterStop` | No start and no cluster change while STOP is set, judged at the start and at the change. |
| `NoActionDuringFreeze` | No start while the freeze is in force, compensations excepted. |
| `NoDuplicateExecutionAfterCrash` | An action starts, and its mutation is sent, at most once, whatever crashed. |
| `EveryExecutionAudited` | A mutation implies a start record for the same action; and once Guard runs outside a commit, no action is left executing: every start has a result, is found indeterminate, or is closed as never sent. |
| `CompensationBounded` | A compensation starts only for a verdict of worsened that Guard itself computed, only for a kind that has a compensating action, at most once per action, and never for a compensation. |
| `NoEffectWithoutAnchoredGrant` | No start on an approval the anchor did not confirm, and no start or change while STOP or the freeze has been cleared only by a record the anchor did not confirm. |
| `VoidStartCausesNothing` | A start the anchor did not confirm causes no mutation and no compensation, and no action has its outcome watched or waits for a compensation on such a start. |

`BudgetWindowRespected` and `VoidStartCausesNothing` are there for the two rules for a void start.
`RolloutSuppressionRespected` and the liveness property `ApprovalEventuallyResolved`, which DESIGN.md
section 12.1 names as planned, are not modelled (see "Not done").

### The invariants and the rules of `guard-conform`

`crates/guard-conform/src/rule.rs` has 21 rule ids. Thirteen are names of
invariants here: `NoDeniedActionExecutes`, `NoDuplicateExecutionAfterCrash`,
`NoApprovalTierWithoutApproval`, `NoSelfApproval`, `NoExpiredApprovalUse`, `NoApprovalReuse`,
`NoActionAfterStop`, `NoActionDuringFreeze`, `BudgetNeverNegative`, `CooldownRespected`,
`EveryExecutionAudited`, `CompensationBounded` and `NoEffectWithoutAnchoredGrant`. The same name does
not mean the same condition: a conformance rule judges the records of one log, an invariant every step
of every behaviour of the model. Where they are known to differ:

| name | in `guard-conform` (from its `describe`) | here |
|---|---|---|
| `NoEffectWithoutAnchoredGrant` | No start uses a void approval, and no compensation starts for an action whose own start is void. | Approvals, and also a `stop_cleared` or `freeze_cleared` the anchor did not confirm. The compensation of a void start is under `VoidStartCausesNothing`. |
| `NoActionAfterStop` | No start between a `stop_set` and the next confirmed `stop_cleared`. | The same for a confirmed clear; a start after a void clear violates `NoEffectWithoutAnchoredGrant`. Also judged at the mutation. |
| `NoDuplicateExecutionAfterCrash` | At most one start per action, void starts included. | At most one start and one mutation that Guard itself makes; a forged void start for an action that already started is a behaviour of the model, not a violation. |
| `EveryExecutionAudited` | One result after a start, one outcome after a watched result. | A mutation implies a start record, and no action is left executing. One result and one outcome per start follow from `result-step` and `outcome-step`. |
| `CompensationBounded` | The original started, is no compensation, has an outcome of worsened and no other compensation start. | The same, with the verdict required to be one Guard computed itself, and the kind to have a compensating action. |

Only here: `TypeOK`, `OneOpenActionPerTarget`, `BudgetWindowRespected`, `VoidStartCausesNothing`. Only
in `guard-conform`: `HashChain`, `SeqContiguous`, `TimestampsMonotonic`, `AnchorContained`,
`ActionRecorded`, `StartRequiresAllow`, `EveryStartDebited`, `BudgetRefillOnly`; the first four are
about the chain, which the model does not have, and the model has no counterpart by name of the other
four (`StartRequiresAllow` is close to `NoDeniedActionExecutes` here, `EveryStartDebited` and
`BudgetRefillOnly` to `BudgetWindowRespected`). The guard names of the specification are not rule ids
of `guard-conform`, which names its rules after invariants; nothing ties a guard name to a rule id
(DESIGN.md section 12.1 lists that as not built).

## Configurations and results

Every limit is a free constant, looser than a shipped policy, so that each guard is exercised on its
own. In the fast and medium configurations `x1` is both a requester and the one operator, which Guard's
principal classes exclude, so that the self-approval rule is not hidden behind the operator-only rule.

| configuration | constants | states generated | distinct states | depth | time |
|---|---|---|---|---|---|
| `Fast` | Requesters {a1, x1}, Operators {x1}, Targets {t1, t2}; kinds: restart (auto), scale (approval, has a compensation), delete_pod (deny); MaxActions 2, MaxTime 3, MaxCrashes 1, MaxForged 1 of any type but a compensation request; ApprovalTTL 2, CooldownTarget 2, CooldownGlobal 1; every capacity 2, RefillInterval 2 | 6,755,212 | 2,637,030 | 27 | 87 s |
| `Medium` | as `Fast`, with MaxCrashes 2 and MaxForged 2 | 47,313,333 | 16,749,037 | 31 | 11 min 21 s, while other jobs loaded the machine |
| `BudgetAction` | Requesters {a1, a2}, no operator, Targets {t1, t2}; kinds: restart and scale, both auto, no compensation; MaxActions 2, MaxTime 1, MaxCrashes 1, MaxForged 1 (`execution_started`); no cooldown; CapAction 1, the other capacities 2; RefillInterval 2, so no refill inside the bounds | 561,509 | 230,316 | 19 | 9 s |
| `BudgetTarget` | the same with CapTarget 1 and the others 2 | 593,197 | 241,572 | 19 | 10 s |
| `BudgetRequester` | the same with CapRequester 1 and the others 2 | 561,509 | 230,316 | 19 | 9 s |
| `BudgetGlobal` | the same with CapGlobal 1 and the others 2 | 319,917 | 131,268 | 16 | 6 s |
| `Compensation` | Requesters {a1}, no operator, Targets {t1}; one kind, scale (auto, has a compensation); MaxActions 3, MaxTime 1, MaxCrashes 1, MaxForged 3 (`execution_started`, `execution_result`, `outcome`); no cooldown; every capacity 3, RefillInterval 2 | 1,003,721 | 362,285 | 30 | 16 s |
| `ForgedCompensation` | as `Compensation`, with MaxForged 2 and a fourth forged type, a compensation request | 958,056 | 351,082 | 29 | 15 s |

Every run ended with "Model checking completed. No error has been found." The numbers are those of the
specification as it stands (after "Changes since the first run"). At the first run, against the kernel
at commit 6ba2f85 of the ODYS repository (see the top of this file), `Fast` had 2,043,219 distinct
states and `Compensation` 523,986, and the configuration with one forged compensation request violated
`CompensationBounded` after 80,963 states.

`Targets` are declared symmetric in every configuration with more than one. Times are wall-clock with
two workers on a machine shared with other jobs, so they vary by some seconds from run to run.

## Guards and mutants

The specification has 42 guard names on 57 lines. Each has one mutant in `mutants.json`, which removes
or weakens the guard on every line that carries its name. In the run recorded here TLC caught all 42:
each mutant violated the invariant named, and no other first. "Lines" is the number of tagged lines the
mutant edits.

| guard | rule, and where the code has it | lines | its mutant violates | configuration |
|---|---|---|---|---|
| `tier-deny` | A tier-deny action is refused. (`gates.rs` judge, at submit and at commit) | 1 | `NoDeniedActionExecutes` | fast |
| `approval-tier` | An approval-tier action waits for an approval, and commit refuses one that was allowed without it. (`steps.rs` evaluate; commit (`approval_now_required`)) | 2 | `NoApprovalTierWithoutApproval` | fast |
| `commit-step` | Commit accepts only an action that is allowed or approved and has not started. (`steps.rs` commit) | 1 | `NoDeniedActionExecutes` | fast |
| `approval-expiry` | An approval is decided, and used, only before its expiry. (`steps.rs` decide, commit; `apply.rs` grantable) | 2 | `NoExpiredApprovalUse` | fast |
| `approval-hash` | An approval counts only if the hash shown is the action's. (`steps.rs` decide; `apply.rs` grantable) | 1 | `NoApprovalTierWithoutApproval` | fast |
| `approver-is-operator` | Only an operator decides an approval. (`steps.rs` decide, commit (`by_ok`); `apply.rs` grantable) | 2 | `NoSelfApproval` | fast |
| `no-self-approval` | The requester never decides its own request. (`steps.rs` decide, commit (`by_ok`); `apply.rs` grantable) | 2 | `NoSelfApproval` | fast |
| `stop` | Nothing is allowed or started while STOP is set. (`gates.rs` judge, at submit and at commit) | 1 | `NoActionAfterStop` | fast |
| `comp-stop` | STOP blocks a compensation. (`steps.rs` commit_compensation) | 1 | `NoActionAfterStop` | compensation |
| `stop-takes-action-lock` | STOP is never set between a commit's last check and its mutation. (`engine.rs` stop (the action lock)) | 1 | `NoActionAfterStop` | fast |
| `freeze` | Nothing is allowed or started while the freeze is in force. (`gates.rs` judge, at submit and at commit) | 1 | `NoActionDuringFreeze` | fast |
| `one-open-action` | No start on a target that another open action holds. (`gates.rs` judge, at submit and at commit) | 1 | `OneOpenActionPerTarget` | fast |
| `cooldown-target` | The target cooldown has passed since the last start on the target. (`gates.rs` judge, at submit and at commit) | 1 | `CooldownRespected` | fast |
| `cooldown-global` | The global cooldown has passed since the last start anywhere. (`gates.rs` judge, at submit and at commit) | 1 | `CooldownRespected` | fast |
| `bucket-action` | A start needs a token in the bucket of its action kind. (`gates.rs` judge, at submit and at commit) | 1 | `BudgetNeverNegative` | budget (action) |
| `bucket-target` | A start needs a token in the bucket of its target. (`gates.rs` judge, at submit and at commit) | 1 | `BudgetNeverNegative` | budget (target) |
| `bucket-requester` | A start needs a token in the bucket of its requester. (`gates.rs` judge, at submit and at commit) | 1 | `BudgetNeverNegative` | budget (requester) |
| `bucket-global` | A start needs a token in the global bucket. (`gates.rs` judge, at submit and at commit) | 1 | `BudgetNeverNegative` | budget (global) |
| `void-start-debits` | A void start still debits its buckets. (`apply.rs` apply_started) | 1 | `BudgetWindowRespected` | budget (global) |
| `void-debit-clamp` | The debit of a void start never takes a level below zero. (`apply.rs` apply_started) | 1 | `BudgetNeverNegative` | budget (global) |
| `void-start-cooldown` | A void start still begins its cooldown. (`apply.rs` apply_started) | 1 | `CooldownRespected` | fast |
| `unanchored-approval-void` | An approval after the anchored sequence number grants nothing at replay. (`kernel/mod.rs` replay; `apply.rs`) | 1 | `NoEffectWithoutAnchoredGrant` | fast |
| `unanchored-resume-void` | A `stop_cleared` after the anchored sequence number leaves STOP set. (`kernel/mod.rs` replay; `apply.rs`) | 1 | `NoEffectWithoutAnchoredGrant` | fast |
| `unanchored-unfreeze-void` | A `freeze_cleared` after the anchored sequence number leaves the freeze. (`kernel/mod.rs` replay; `apply.rs`) | 1 | `NoEffectWithoutAnchoredGrant` | fast |
| `unanchored-start-void` | A start after the anchored sequence number is recorded as not confirmed. (`apply.rs` apply_started (`confirmed: !void`)) | 1 | `VoidStartCausesNothing` | compensation |
| `void-start-counts-nothing` | Nothing after a void start counts: its result and outcome are not applied, it is not watched or re-judged, and no compensation is submitted or committed for it. (`apply.rs` (execution_result, outcome); `operator.rs` outcome_plan; `steps.rs` wants_compensation, commit_compensation) | 6 | `VoidStartCausesNothing` | compensation |
| `grant-needs-anchor` | A grant whose anchor write failed grants nothing. (`engine.rs` write_locked) | 1 | `NoEffectWithoutAnchoredGrant` | fast |
| `unconfirmed-marker` | An `unconfirmed` record is written for every void grant, when its anchor write fails and at recovery, so that it stays void once the anchor moves past it. (`engine.rs` write_locked; `recover.rs`) | 2 | `NoEffectWithoutAnchoredGrant` | fast |
| `write-ahead-start` | `execution_started` is recorded before the mutation is sent. (`engine.rs` start_or_close) | 1 | `EveryExecutionAudited` | fast |
| `anchor-before-effect` | Nothing is sent when the start's anchor write failed. (`engine.rs` start_or_close) | 1 | `VoidStartCausesNothing` | fast |
| `recover-indeterminate` | Recovery gives an interrupted confirmed start its result: indeterminate. (`recover.rs`; `engine.rs` recovery) | 1 | `EveryExecutionAudited` | fast |
| `never-retry` | Recovery never sends the mutation of an interrupted execution again. (`engine.rs` recovery) | 1 | `NoDuplicateExecutionAfterCrash` | fast |
| `comp-once` | At most one compensation is submitted and committed for one action. (`steps.rs` wants_compensation, commit_compensation) | 2 | `CompensationBounded` | compensation |
| `comp-link-once` | A compensation request is linked to its original only while the original waits for its compensation and names none. (`apply.rs` apply_received) | 1 | `CompensationBounded` | forged compensation |
| `comp-live-verdict` | A compensation is submitted and committed only on a verdict of worsened that this Guard process computed. (`engine.rs` finish_watch, rejudge_worsened) | 2 | `CompensationBounded` | compensation |
| `comp-not-of-compensation` | A compensation is never compensated. (`steps.rs` commit_compensation (`compensate: false`), wants_compensation; `apply.rs` outcome) | 3 | `CompensationBounded` | compensation |
| `comp-inverse-kind` | Only an action of a kind that has a compensating action is compensated. (`steps.rs` commit (`compensate` in the start record); `apply.rs` outcome) | 2 | `CompensationBounded` | fast |
| `decide-pending` | A decision is accepted only while the action waits for one. (`steps.rs` decide; `apply.rs` grantable) | 1 | `OneOpenActionPerTarget` | fast |
| `result-step` | An `execution_result` is applied only to an action that is executing. (`apply.rs`) | 1 | `VoidStartCausesNothing` | compensation |
| `outcome-step` | An `outcome` is applied only to an action that is being verified. (`apply.rs`) | 1 | `VoidStartCausesNothing` | compensation |
| `recover-not-anchored` | Recovery closes an action left executing on a start the anchor did not confirm. (`recover.rs`) | 1 | `EveryExecutionAudited` | fast |
| `comp-commit-step` | A compensation commits only while it is received and not started. (`steps.rs` commit_compensation) | 1 | `NoDuplicateExecutionAfterCrash` | compensation |

## Checks that carry no guard name

A line of the specification that restates a rule the code checks, but whose removal TLC does not notice,
has no tag and no mutant. Each was removed alone in an experiment and TLC finished with no violation,
so these are redundant in the model behind the guard named. They are listed so that nobody reads the
untagged lines as covered.

| check, and where the code has it | removed alone | why nothing fails |
|---|---|---|
| the approval is not consumed, at commit (`steps.rs` commit, `!a.consumed`) | survives (fast) | An action whose approval was consumed has started, so `commit-step` refuses it. |
| the approval's state is approved, at commit | survives (fast) | The step is `Approved` only on an approved decision. |
| commit is not for a compensation (`steps.rs` commit, `compensates`) | survives (compensation) | A compensation is never `Allowed` or `Approved`: `commit-step`. |
| the original still waits for its compensation (`commit_compensation`, `orig.step`) | survives (compensation) | In the model, whenever the other checks of `commit_compensation` hold, the original is still in that step. |
| the verdict is worsened, when the outcome is applied (`apply.rs` outcome) | survives (compensation) | `comp-live-verdict`: nothing is compensated without a verdict Guard computed itself. |
| the action waits for a compensation (`wants_compensation`, `step`) | survives (compensation) | `comp-live-verdict`: a verdict is kept only for an action in that step. |
| the watcher acts only on an action that is being verified (`operator.rs` outcome_plan) | survives (compensation) | `outcome-step`: the outcome record is applied only in that step. |
| the re-judgement acts only while the compensation has not started (`operator.rs` outcome_plan) | survives (compensation) | `comp-once` and `comp-commit-step`. |
| the wait for a compensation ends only if none was submitted (`CompExpire`) | survives (compensation) | Closing the original early starts nothing. |
| recovery closes what was received or allowed and not started (`recover.rs`) | survives (fast) | Such an action would be committed later with every gate judged again. The rule that an auto-tier action is never committed at recovery has no invariant here. |
| a void start leaves an action that has its execution, or is closed, as it is (`apply.rs` apply_started; `inert` in the specification) | survives (compensation, forged compensation) | Without it the void start replaces the execution entry and recovery closes the action as `not_anchored`: nothing is sent, so no invariant fails. What is lost is the verification or the compensation of a real change, which no invariant here states. |
| the original waits for its compensation, in `comp-link-once` (the `step` half of the line) | survives (forged compensation) | A request linked to an original in another step is never committed: `commit_compensation` needs a verdict Guard computed for an original that waits. What the half stops in the code is a forged request that keeps Guard's own compensation from being submitted later, which no invariant here states. The `compId` half alone, removed, violates `CompensationBounded`. |

**`NoApprovalReuse` has no single-guard mutant.** Reuse of an approval is blocked three times over: a
decision is accepted only while the action waits for one (`decide-pending`), commit accepts only an
action that has not started (`commit-step`), and commit tests the consumed flag (untagged, first row
above). Removing any one of them leaves the invariant intact, in the model as in the code. Removing
`decide-pending` and the consumed test together violates `NoApprovalReuse` (one target, one action, no
cooldown, no crash: a trace of 9 states), which is how the invariant was shown not to be vacuous; that
experiment is not part of `check.sh`, because a mutant there removes one guard. This is why there is no
"allow approval reuse" mutant.

## Finding: a forged compensation request started a second compensation (fixed)

The first run of this model, against the kernel at commit 6ba2f85 of the ODYS repository (see the
top of this file), found one behaviour in which the
kernel broke an invariant. With one forged record of a type the other configurations left out, a
`request_received` with `compensates` appended after the anchor while Guard is down, TLC violated
`CompensationBounded` on the unmodified specification with a trace of 15 states:

1. `Submit`, `Commit`, `AnchorOkStart`, `Send`, `Finish`: action 1, a scale, is executed.
2. `Observe(1, worsened)`: Guard itself finds it worsened; the action waits for its compensation.
3. `Compensate(1)`, `CommitComp(2)`, `AnchorOkStart`: compensation 2 is received and committed, and its
   start is anchored.
4. `Crash`, before the call is sent.
5. `Forge`: a `request_received` for a new action 3 that names action 1 as its original.
6. `Recover`: compensation 2 has a confirmed start, so it is found indeterminate and never retried.
   Action 3 is a compensation that was received and not started, and action 1 names it, so recovery
   resumes it.
7. `Rejudge(1, still worsened)`, `CommitComp(3)`: a second compensation starts for action 1.

The kernel did the same: `apply_received` set the original's `compensation_id` to the new action
whatever it held before, `recover` listed the pair under `resume_compensation`, `rejudge_worsened`
committed it if two live samples still said worsened, and `commit_compensation` accepted it. The pins on
what Guard left behind (`left_as_guard_left_it`), which the model does not have, stood in the way only
when the first compensation's call had landed.

The kernel now links an original to a compensation request only while the original waits for its
compensation and names none (`apply.rs` `apply_received`). A request that names an original in any other
state stays unlinked: recovery closes it and `commit_compensation` refuses it. The regression tests are
in `crates/guard-core/tests/kernel_forged_compensation.rs`; the first follows the trace above and failed
before the change. In the specification the rule is the guard `comp-link-once` of `ApplyCompRequest`.
`GuardKernelForgedCompensation.cfg`, now with two forged records of four types (`execution_started`,
`execution_result`, `outcome` and a compensation request), passes on the unmodified specification, and
the mutant that removes the guard violates `CompensationBounded` there.

## Changes since the first run

The specification was written against the kernel at commit 6ba2f85 of the ODYS repository (see the
top of this file). These kernel changes followed, and
the specification was changed by hand for each:

| kernel change | in the specification |
|---|---|
| A compensation request is linked to its original only while the original waits for its compensation and names none (the finding above). | `ApplyCompRequest`, guard `comp-link-once`. |
| A void start refills nothing: a bucket with a level loses one token, never below zero, and its refill clock starts again at the record; a bucket never debited stands at the policy's capacity less one. Before, the bucket was refilled first with the policy's interval, and a forged `policy_loaded` could choose that interval. | `Take`. The model has no policy records, so the attack itself is not in the model; the change keeps `Take` equal to the code. |
| A void start that names an action which already has its execution, or is closed, changes nothing but its debit and its cooldown. Before, it replaced the execution entry and recovery closed the action as `not_anchored`. | `ApplyStarted` (`inert`), untagged: see "Checks that carry no guard name". |
| An `unconfirmed` record counts only if it names an earlier record of an anchored type, and never takes back a start the anchor covers. | Not modelled: the forger writes no `unconfirmed` records here. |
| A compensation whose own start the anchor did not confirm is closed at recovery with an alert for its original. | The close is `recover-not-anchored`; alerts are not modelled. |

## Not modelled

- The Kubernetes API: the objects, the dry run, what a mutation does, optimistic concurrency. The call
  is one step that either was sent or was not.
- Live state and everything judged from it: evidence and its freshness, the preconditions, the health
  judgement behind a verdict (a verdict is a free boolean), the pins on what Guard left behind at a
  compensation's commit, and rollout suppression.
- HTTP, MCP, authentication, the rate limit, idempotency keys and deduplication, the pending limits,
  the blast-radius limit.
- Namespaces: the allow-list, the system namespaces, the namespace cooldown. There is one namespace.
- Modes (shadow, dry-run, enforce): everything is enforce.
- Real time. The clock is an integer that only moves forward by one; there is no clock skew, no clock
  that steps back, and no start-up clock check. A forged timestamp is modelled only as time that passed
  while Guard was down.
- The hash chain. Its cryptography and its verification are not modelled; a forged record is assumed
  to verify. Not modelled either: a tail that is cut off, a log restored from an older copy, an anchor
  put back to an older value, recovery mode, `state_reset` and `guard audit accept-loss`.
- Forged records of other types: `request_received`, `decision` and `approval_requested` for an
  ordinary request (the case SECURITY.md says an operator must stop), `stop_set`, `freeze_set`, a
  denial, `unconfirmed`, `approval_expired`, `policy_loaded`, and a forged start that names an approval
  it does not have.
- Policy: reloads, policy-file freezes, a freeze's `until` and scope, per-kind cooldowns and budgets
  (one value for every kind), the STOP ConfigMap (STOP is the recorded latch only).
- Liveness. Only safety is checked: the model says nothing about whether anything ever happens.
- Concurrency inside Guard beyond the commit critical section: the steps of the model are atomic.

## Where the model, the code and the documents differ

1. **Tags.** The plan for this model wrote the tag as `\* guard: <name>`; the specification writes
   `\* GUARD: <name>`, and DESIGN.md section 12.1 now does too.
2. **A start whose anchor write failed.** The live `apply` sets `confirmed: !void`, which is true,
   since the record is not void when it is applied in memory, and `engine.rs` writes no `unconfirmed`
   record for an `execution_started` (only for grants); DESIGN.md section 4.1 says the same since this
   review. The flag is never read, because the failed result closes the
   action in the same critical section; `AnchorFailStart` models exactly that. After a restart the
   record is void if the anchor has not moved past it and confirmed if it has; either way the failed
   result closes the action, and `result-step` keeps a forged result from reopening it.
3. **`resume` and `unfreeze` take only the writer lock**, while `stop` and `freeze` take the action
   lock. In the model all four wait for the commit critical section to end, so a clear that lands
   during a commit is not explored. It commutes with the commit: the gates were judged before it.
4. **A forged void start for an action that has not started.** A void start appended for an action
   that is only received, allowed or awaiting approval still moves it to executing on an unconfirmed
   start, and recovery closes it as `not_anchored`. Nothing is sent. (At the first run a void start
   also replaced the execution of an action that was being verified or waited for its compensation;
   the kernel and the model no longer allow that: "Changes since the first run".)
5. **A forged `unconfirmed` record.** The kernel ignores one that names a later record or a record of a
   type the anchor does not cover, and one after the anchor that names a start the anchor covers. One
   that names an approval or a clear takes the grant back, which is the restricting direction. None of
   this is modelled.
6. **The marker for a void start.** The model tracks missing `unconfirmed` markers for grants only. A
   void start is closed at recovery, and whether its marker exists changes nothing in the model.
7. **Approximations that add behaviours.** An allowed or approved action may wait any length of time
   before its commit. `ApplyBuried` applies a void grant that has no marker at the crash, not at its
   place in the log. `Compensate` is one step, where the code checks `wants_compensation` and writes the
   request in two; two concurrent calls for one original are not explored (by reading, the second
   request would win and the first compensation's commit would close both).
8. **Approximations that remove behaviours.** Steps that take only the writer lock (submit, decide,
   resume, unfreeze, the watcher) are not interleaved with the Kubernetes call. The clock does not move
   inside the commit critical section.
9. **Verdicts.** A verdict is worsened or not. The ticker's `outcome: unknown` for a window that passed
   is the second case. An execution has one outcome in the model because the record is applied only
   while the action is being verified (`outcome-step`); the race between the watcher and the ticker
   that the engine now closes ("one execution, one outcome") is between two tasks of the shell and is
   not modelled.

## Weaker than the code

Places where the specification is known to check less than the code does, so that a passing run says
less than it may seem to:

- Approvals carry one boolean for the hash. A change of the request between approval and commit, which
  the action hash is for, cannot happen in the model: an action's kind, target and requester never
  change.
- One freeze, one STOP latch, one cooldown value and one capacity per bucket class. Scopes, windows and
  per-kind values are not there, so no guard about choosing the right one is exercised.
- The bounds are small: at most 2 actions (3 in the compensation configuration), 2 targets, time 0..3,
  1 or 2 crashes, and 1 to 3 forged records. A violation that needs three actions on two targets, a
  third crash, or a refill followed by a second exhaustion of a bucket is outside every configuration.
- The compensation configurations have no approval tier and no operator, and the fast and medium
  configurations have room for one action and its compensation only. Compensation together with
  approvals is therefore explored only with two action ids.
- The forger appends well-formed records of seven types (list under "Not modelled" for the others) and
  never a record the kernel would refuse (`replay_failed`).
- The pins at a compensation's commit, the evidence gate and the live preconditions are absent, so the
  model cannot show that they hold, only (as in the finding of the first run) what happens without them.
- `NoApprovalReuse` is not shown non-vacuous by `check.sh` (see above), and the untagged checks listed
  above are redundant in the model, which means the model would not notice the removal of one of them
  from the code either.

## Not done

Of DESIGN.md section 12.1, this directory has the specification, the invariants above, the fast,
medium, budget and compensation configurations, the mutants and the traceability script. It does not
have:

- `RolloutSuppressionRespected` and the rollout check, the namespace cooldown and the namespace
  allow-list, and their mutants;
- the `Liveness` configuration and `ApprovalEventuallyResolved`;
- the "allow approval reuse" mutant (see above);
- the half of the traceability rule that ties each guard name to a conformance rule id and a reason
  code: the rule ids of `guard-conform` are invariant names (table above), and `check.sh` does not read
  it;
- graph-walk conformance;
- a CI job for the medium configuration: the job `tlc` runs `check.sh` with no argument, which leaves
  `Medium` out, and no job runs `check.sh --medium`.
