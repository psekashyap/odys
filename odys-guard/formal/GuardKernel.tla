------------------------------ MODULE GuardKernel ------------------------------
(***************************************************************************)
(* The ODYS Guard kernel (crates/guard-core/src/kernel/), as implemented,  *)
(* with the part of the shell that orders a record, its anchor and its     *)
(* effect (crates/guard-server/src/engine.rs). A port of ODYS's OdysSafety *)
(* specification, which is not part of this repository (DESIGN.md          *)
(* section 12.1).                                                          *)
(*                                                                         *)
(* A behaviour interleaves requests, operator decisions, commits, the      *)
(* executor's one Kubernetes call, outcome verdicts and compensations with *)
(* the world around them: time, STOP and freezes, a failing anchor write,  *)
(* crashes of the Guard process at every step, and someone who appends     *)
(* forged records to the log while Guard is down.                          *)
(*                                                                         *)
(* How the audit log and its anchor are modelled. Guard's state is a       *)
(* function of the log and of the sequence number the in-cluster anchor    *)
(* names: replay is `apply` over every record, and a record of an anchored *)
(* type after the anchored sequence number is void (kernel/mod.rs replay). *)
(* The model does not keep the log. It keeps `k`, the kernel state that    *)
(* replaying the log against the anchor yields, and moves it with the same *)
(* operator, Apply, whether a record is written by Guard or found at       *)
(* start-up:                                                               *)
(*  - a record of a type that is not anchored takes effect when written;   *)
(*  - a grant or a start is first `pend` (written and fsynced, the anchor  *)
(*    write in flight, pc = "anchoring"); it takes effect when the anchor  *)
(*    write succeeds (AnchorOk...), and never if it fails (AnchorFail...); *)
(*  - a Crash while it is pending leaves it after the anchor: it is        *)
(*    applied as void;                                                     *)
(*  - a record forged while Guard is down sits after the anchor too:       *)
(*    Forge applies it at once, void if its type is anchored, exactly as   *)
(*    the next replay will. Time may pass while Guard is down, which is    *)
(*    the forger's choice of timestamp.                                    *)
(* Applying a tail record when it is appended and applying it at Recover   *)
(* give the same state, because replay applies the tail in order. It keeps *)
(* histories that end in the same state from multiplying the state space.  *)
(*                                                                         *)
(* Every guard is one line with a name (`\* GUARD: <name>`); a rule that   *)
(* the code checks in several places carries the same name on each line.   *)
(* mutants.json removes each guard in turn and names the invariant TLC     *)
(* must then violate; check.sh runs them. A check of the code that has no  *)
(* tag here is one whose removal alone TLC does not notice, because a      *)
(* named guard stands behind it; README.md lists them.                     *)
(*                                                                         *)
(* The invariants are judged by a monitor, as in OdysSafety: a step that   *)
(* would break one adds its name to `bad`, computed from the state the     *)
(* step reads and from ghost state the guards never read (the fields and   *)
(* variables whose names begin with g, `vw`, `sent`). Each invariant is    *)
(* "its name is not in bad" plus what can be read off the state.           *)
(*                                                                         *)
(* Limits are free constants, looser than a shipped policy, so that each   *)
(* guard is exercised on its own. One principal may be both a requester    *)
(* and an operator in a checked configuration, which Guard's principal     *)
(* classes exclude, so that the self-approval rule is not hidden behind    *)
(* the operator-only rule.                                                 *)
(***************************************************************************)
EXTENDS Integers, FiniteSets, TLC

CONSTANTS
    Requesters,      \* principals that may submit requests (agent:, sa:)
    Operators,       \* principals that may decide approvals (operator:)
    Targets,         \* target keys (one namespace: namespaces are not modelled)
    AutoKinds,       \* action kinds of tier auto
    ApprovalKinds,   \* action kinds of tier approval
    DenyKinds,       \* action kinds of tier deny
    InverseKinds,    \* kinds with a compensating action and `compensate: auto` (scale, rollback, cordon in Guard)
    MaxActions,      \* action ids 1..MaxActions; a compensation is an action and takes an id
    MaxTime,         \* the clock runs 0..MaxTime
    MaxCrashes,      \* crashes of the Guard process in one behaviour
    MaxForged,       \* forged records in one behaviour
    ForgeKinds,      \* the record types the forger appends (a subset of AllForgeKinds)
    ApprovalTTL,     \* approvals.ttl
    CooldownTarget,  \* actions.<name>.cooldown (one value for every kind)
    CooldownGlobal,  \* cooldowns.global
    CapAction, CapTarget, CapRequester, CapGlobal,   \* bucket capacities
    RefillInterval   \* one token per whole interval (one value for every bucket)

AllForgeKinds == {"approval", "stop_cleared", "freeze_cleared", "started", "result", "outcome", "comp_request"}
Kinds == AutoKinds \cup ApprovalKinds \cup DenyKinds
ASSUME /\ AutoKinds \cap ApprovalKinds = {} /\ AutoKinds \cap DenyKinds = {} /\ ApprovalKinds \cap DenyKinds = {}
       /\ InverseKinds \subseteq Kinds /\ ForgeKinds \subseteq AllForgeKinds

Principals == Requesters \cup Operators
Ids == 1..MaxActions
None == -1
Nobody == "nobody"
\* policy.tier(action) (kernel/gates.rs stage2)
Tier(kd) == IF kd \in DenyKinds THEN "deny" ELSE IF kd \in ApprovalKinds THEN "approval" ELSE "auto"
Min(a, b) == IF a < b THEN a ELSE b
Max(a, b) == IF a > b THEN a ELSE b

Invariants == {"NoApprovalTierWithoutApproval", "NoApprovalReuse", "NoExpiredApprovalUse", "NoDeniedActionExecutes",
               "BudgetNeverNegative", "BudgetWindowRespected", "CooldownRespected", "OneOpenActionPerTarget",
               "NoActionAfterStop", "NoActionDuringFreeze", "NoDuplicateExecutionAfterCrash", "EveryExecutionAudited",
               "CompensationBounded", "NoEffectWithoutAnchoredGrant", "VoidStartCausesNothing"}

VARIABLES
    now,             \* the clock (the kernel uses max(now, highest timestamp applied): it never runs backwards)
    k,               \* the kernel state that replaying the log against the anchor yields (kernel/state.rs State)
    pc,              \* the Guard process: idle | anchoring | sending | sent | down
    cur,             \* the action whose commit critical section is open (0: none)
    pend,            \* the anchored record written whose anchor write is in flight
    judged,          \* actions this Guard process itself found worsened (lost on a crash)
    sent,            \* ghost: actions whose Kubernetes mutation was sent
    gstart,          \* ghost: per target, the time of the last execution_started Guard itself wrote
    gdeb,            \* ghost: per bucket, how many execution_started records Guard itself wrote that debit it
    vg,              \* void grants after the anchor that no `unconfirmed` record names yet
    buried,          \* void grants no `unconfirmed` record names that the anchor has moved past
    crashes, forged, \* bounds of the model
    bad              \* monitor: the invariants a step broke

vars == <<now, k, pc, cur, pend, judged, sent, gstart, gdeb, vg, buried, crashes, forged, bad>>

\* An approval (state.rs ApprovalEntry). `anch` is ghost: the anchor confirmed the decision record.
NoAppr == [state |-> "none", exp |-> None, by |-> Nobody, hashOK |-> FALSE, consumed |-> FALSE, anch |-> FALSE]
\* An execution (state.rs ExecutionEntry). `ganch` is ghost: the anchor confirmed the start record before any effect.
NoExec == [has |-> FALSE, confirmed |-> FALSE, compensate |-> FALSE, ganch |-> FALSE]
\* An action (state.rs ActionEntry). compId, compOf: compensation_id, compensates. `vw` is ghost: Guard itself
\* computed a `worsened` verdict for it (the watcher, or the re-judgement after a restart).
NoEntry == [step |-> "None", req |-> Nobody, kind |-> "none", tgt |-> "none", appr |-> NoAppr, exec |-> NoExec,
            compId |-> 0, compOf |-> 0, vw |-> FALSE]
\* A bucket never debited is full (kernel/buckets.rs level_at).
NoBucket == [level |-> 0, last |-> None]
\* One shape for every record: a, the action; by and ok, what the type needs (below); orig, the action compensated.
NoRec == [type |-> "none", a |-> 0, by |-> Nobody, ok |-> FALSE, orig |-> 0]
Rec(ty, a) == [NoRec EXCEPT !.type = ty, !.a = a]
GrantTypes == {"decided", "stop_cleared", "freeze_cleared"}
\* guard_audit RecordType::is_anchored, for the record types of the model (stop_set, freeze_set and a denial are
\* anchored too, but they are restrictions: honoured whether or not the anchor confirms them, so they never pend)
AnchoredTypes == GrantTypes \cup {"started"}

Init ==
    /\ now = 0
    /\ k = [stop |-> FALSE, gstop |-> FALSE, freeze |-> FALSE, gfreeze |-> FALSE,
            bk |-> [action |-> [kd \in Kinds |-> NoBucket], target |-> [t \in Targets |-> NoBucket],
                    requester |-> [p \in Requesters |-> NoBucket], global |-> NoBucket],
            lastStart |-> [t \in Targets |-> None],
            n |-> 0, acts |-> [i \in Ids |-> NoEntry]]
    /\ pc = "idle" /\ cur = 0 /\ pend = NoRec /\ judged = {}
    /\ sent = {} /\ gstart = [t \in Targets |-> None]
    /\ gdeb = [action |-> [kd \in Kinds |-> 0], target |-> [t \in Targets |-> 0],
               requester |-> [p \in Requesters |-> 0], global |-> 0]
    /\ vg = {} /\ buried = {} /\ crashes = 0 /\ forged = 0
    /\ bad = {}

\* The monitor: the names in `conds` whose condition holds join `bad`.
Judge(conds) == bad' = bad \cup {n \in DOMAIN conds : conds[n]}

-----------------------------------------------------------------------------
(* Token buckets (kernel/buckets.rs)                                       *)

\* refill: n = floor((now - last) / refill_every) whole intervals; `last` moves by n intervals, or to now when full.
Refill(b, cap) ==
    IF b.last = None THEN [level |-> cap, last |-> now]
    ELSE LET n == IF now > b.last THEN (now - b.last) \div RefillInterval ELSE 0
             lv == Min(cap, b.level + n)
         IN [level |-> lv, last |-> IF lv >= cap THEN now ELSE b.last + n * RefillInterval]

\* One token leaves a bucket (apply.rs apply_started). A void start is not trusted for the level it names, and it
\* refills nothing: a bucket with a level loses one token, never below zero, and its refill clock starts again at
\* the record; a bucket never debited stands at the policy's capacity less one.
Take(b, cap, void) ==
    IF ~void THEN LET r == Refill(b, cap) IN [level |-> r.level - 1, last |-> r.last]
    ELSE IF b.last = None THEN [level |-> cap - 1, last |-> now]
    ELSE [level |-> Max(0, b.level - 1), last |-> Max(b.last, now)]                  \* GUARD: void-debit-clamp

\* buckets_for: action:<name>, target:<key>, requester:<principal>, global
DebitAll(bk, e, void) ==
    [action |-> [bk.action EXCEPT ![e.kind] = Take(@, CapAction, void)],
     target |-> [bk.target EXCEPT ![e.tgt] = Take(@, CapTarget, void)],
     requester |-> IF e.req \in Requesters THEN [bk.requester EXCEPT ![e.req] = Take(@, CapRequester, void)]
                   ELSE bk.requester,
     global |-> Take(bk.global, CapGlobal, void)]

\* ghost: tokens a bucket can have held by now, whatever its stored state says
Ever(cap) == cap + (now \div RefillInterval)

-----------------------------------------------------------------------------
(* apply: the only state transition (kernel/apply.rs)                      *)

\* close: an action that closes; a compensation that closes also closes its original (apply.rs close)
CloseAct(st, i) ==
    LET o == st.acts[i].compOf IN
    [st EXCEPT !.acts = [j \in Ids |->
        IF j = i \/ (o /= 0 /\ j = o /\ st.acts[j].step = "Compensating")
        THEN [st.acts[j] EXCEPT !.step = "Closed"] ELSE st.acts[j]]]

\* The rules of an operator's decision (steps.rs decide), judged again when the record is applied (apply.rs grantable).
Grantable(e, by, approve, hashOK) ==
    /\ by \in Operators                                        \* GUARD: approver-is-operator (decide, grantable)
    /\ by /= e.req                                             \* GUARD: no-self-approval (decide, grantable)
    /\ e.step = "AwaitingApproval" /\ e.appr.state = "pending" \* GUARD: decide-pending (decide, grantable)
    /\ now < e.appr.exp                                       \* GUARD: approval-expiry (decide, grantable)
    /\ (approve => hashOK)                                     \* GUARD: approval-hash (decide, grantable)

\* approval_decided, approved (r.by, r.ok: the hash shown is the action hash). A void grant grants nothing.
ApplyDecided(st, r, void, g) ==
    LET e == st.acts[r.a] IN
    IF ~Grantable(e, r.by, TRUE, r.ok) THEN st
    ELSE IF void THEN st                                       \* GUARD: unanchored-approval-void
    ELSE [st EXCEPT !.acts[r.a] = [e EXCEPT !.step = "Approved",
              !.appr = [@ EXCEPT !.state = "approved", !.by = r.by, !.hashOK = r.ok, !.anch = g]]]

\* stop_cleared. A void one leaves STOP set.
ApplyStopCleared(st, void, g) ==
    IF void THEN st                                            \* GUARD: unanchored-resume-void
    ELSE [st EXCEPT !.stop = FALSE, !.gstop = IF g THEN FALSE ELSE @]

\* freeze_cleared. A void one leaves the freeze.
ApplyFreezeCleared(st, void, g) ==
    IF void THEN st                                            \* GUARD: unanchored-unfreeze-void
    ELSE [st EXCEPT !.freeze = FALSE, !.gfreeze = IF g THEN FALSE ELSE @]

\* execution_started (apply_started). The debits and the cooldown stand whatever happens next, also when the start
\* is void; the approval is consumed in this record; a void start is recorded as not confirmed: nothing was sent.
\* A compensation's start debits nothing and begins no cooldown. A void start for an action that already has its
\* execution, or is closed, is not Guard's: its debit and its cooldown stand and the action is left as it is
\* (`inert`; no tag: removed alone, no invariant fails, README.md "Checks that carry no guard name").
ApplyStarted(st, r, void, g) ==
    LET e == st.acts[r.a]
        isComp == e.compOf /= 0
        inert == void /\ (e.exec.has \/ e.step = "Closed")
        bk1 == IF isComp THEN st.bk ELSE DebitAll(st.bk, e, void)                        \* GUARD: void-start-debits
        ls1 == IF isComp THEN st.lastStart ELSE [st.lastStart EXCEPT ![e.tgt] = now]     \* GUARD: void-start-cooldown
        e1 == [e EXCEPT !.step = "Executing",
                        !.appr.consumed = IF e.appr.state = "approved" THEN TRUE ELSE @,
                        !.exec = [has |-> TRUE,
                                  confirmed |-> ~void,                                   \* GUARD: unanchored-start-void
                                  compensate |-> /\ e.kind \in InverseKinds              \* GUARD: comp-inverse-kind (execution_started: compensate)
                                                 /\ ~isComp,                             \* GUARD: comp-not-of-compensation (commit_compensation: compensate false)
                                  ganch |-> g]]
    IN [st EXCEPT !.bk = bk1, !.lastStart = ls1,
                  !.acts = IF inert THEN st.acts
                           ELSE [j \in Ids |-> IF j = r.a THEN e1
                                               ELSE IF isComp /\ j = e.compOf THEN [st.acts[j] EXCEPT !.compId = r.a]
                                               ELSE st.acts[j]]]

\* execution_result (r.ok: executed, timeout or indeterminate, so the outcome is watched; otherwise failed).
\* Nothing was sent for a void start: a result that claims more is not applied.
ApplyResult(st, r) ==
    LET e == st.acts[r.a] IN
    IF e.step /= "Executing" THEN st                           \* GUARD: result-step (apply.rs execution_result)
    ELSE IF r.ok /\ ~e.exec.confirmed THEN st                 \* GUARD: void-start-counts-nothing (apply.rs execution_result)
    ELSE IF r.ok THEN [st EXCEPT !.acts[r.a].step = "Verifying"]
    ELSE CloseAct(st, r.a)

\* outcome (r.ok: the verdict is worsened). An outcome belongs to a change that was sent, never to a void start.
ApplyOutcome(st, r, g) ==
    LET e == st.acts[r.a]
        compensate == /\ r.ok                                  \* the verdict is worsened (no tag: behind comp-live-verdict)
                      /\ e.compOf = 0                          \* GUARD: comp-not-of-compensation (apply.rs outcome)
                      /\ e.exec.compensate                     \* GUARD: comp-inverse-kind (apply.rs outcome)
    IN
    IF e.step /= "Verifying" THEN st                           \* GUARD: outcome-step (apply.rs outcome)
    ELSE IF ~e.exec.confirmed THEN st                         \* GUARD: void-start-counts-nothing (apply.rs outcome)
    ELSE IF compensate THEN [st EXCEPT !.acts[r.a].step = "Compensating", !.acts[r.a].vw = g /\ r.ok]
    ELSE CloseAct(st, r.a)

\* request_received with `compensates` (apply_received): a new action r.a for the compensation of r.orig. The
\* original is linked to it only where Guard itself writes such a request: it waits for its compensation and names
\* none yet. Any other request that names an original (a forged one) stays unlinked: recovery closes it and
\* commit_compensation refuses it. Without the rule a forged request starts a second compensation for one
\* original (README.md, "Finding").
ApplyCompRequest(st, r) ==
    LET o == st.acts[r.orig] IN
    [st EXCEPT !.n = r.a,
               !.acts = [j \in Ids |->
                   IF j = r.a THEN [NoEntry EXCEPT !.step = "Received", !.req = "guard:compensation", !.kind = o.kind,
                                                   !.tgt = o.tgt, !.compOf = r.orig]
                   ELSE IF j = r.orig /\ o.step = "Compensating" /\ o.compId = 0 THEN [o EXCEPT !.compId = r.a]   \* GUARD: comp-link-once
                   ELSE st.acts[j]]]

\* g is ghost: the record is Guard's own and, for an anchored type, the anchor confirmed it before it took effect.
Apply(st, r, void, g) ==
    CASE r.type = "decided" -> ApplyDecided(st, r, void, g)
      [] r.type = "stop_cleared" -> ApplyStopCleared(st, void, g)
      [] r.type = "freeze_cleared" -> ApplyFreezeCleared(st, void, g)
      [] r.type = "started" -> ApplyStarted(st, r, void, g)
      [] r.type = "result" -> ApplyResult(st, r)
      [] r.type = "outcome" -> ApplyOutcome(st, r, g)
      [] r.type = "comp_request" -> ApplyCompRequest(st, r)
      [] OTHER -> st

\* `judged` only matters for an action that waits for its compensation.
Norm(st, S) == {a \in S : st.acts[a].step = "Compensating"}

-----------------------------------------------------------------------------
(* The gates (kernel/gates.rs judge: stages 2 and 3), used at submit and   *)
(* again at commit                                                         *)

\* holds_target (state.rs): the action holds its target for the one-open-action rule
Holds(e) == e.step \in {"AwaitingApproval", "Approved", "Executing", "Verifying", "Compensating"}
Busy(st, i) == \E j \in Ids : j /= i /\ st.acts[j].tgt = st.acts[i].tgt /\ Holds(st.acts[j])

Gates(st, i) ==
    LET e == st.acts[i] IN
    /\ Tier(e.kind) /= "deny"                                                             \* GUARD: tier-deny
    /\ ~st.stop                                                                           \* GUARD: stop
    /\ ~st.freeze                                                                         \* GUARD: freeze
    /\ ~Busy(st, i)                                                                       \* GUARD: one-open-action
    /\ (st.lastStart[e.tgt] = None \/ now - st.lastStart[e.tgt] >= CooldownTarget)        \* GUARD: cooldown-target
    /\ (\A t \in Targets : st.lastStart[t] = None \/ now - st.lastStart[t] >= CooldownGlobal)   \* GUARD: cooldown-global
    /\ Refill(st.bk.action[e.kind], CapAction).level >= 1                                 \* GUARD: bucket-action
    /\ Refill(st.bk.target[e.tgt], CapTarget).level >= 1                                  \* GUARD: bucket-target
    /\ Refill(st.bk.requester[e.req], CapRequester).level >= 1                            \* GUARD: bucket-requester
    /\ Refill(st.bk.global, CapGlobal).level >= 1                                         \* GUARD: bucket-global

-----------------------------------------------------------------------------
(* Requests and approvals (kernel/steps.rs receive, evaluate, decide, tick)*)

\* Most steps wait for the commit critical section to end. The code lets the ones that only take the writer lock
\* (submit, decide, resume, unfreeze, the watcher) run during the Kubernetes call; they commute with it.
Idle == pc = "idle"
Rest == <<now, pc, cur, pend, sent, gstart, gdeb, vg, buried, crashes, forged, bad>>

\* request_received and the decision at submit, in one step: deny or block closes the action; an approval tier
\* opens an approval (expires_at = t + ttl); tier auto is allowed and commits next.
Submit(p, kd, t) ==
    LET i == k.n + 1
        e0 == [NoEntry EXCEPT !.step = "Received", !.req = p, !.kind = kd, !.tgt = t]
        st1 == [k EXCEPT !.n = i, !.acts[i] = e0]
        e1 == IF ~Gates(st1, i) THEN [e0 EXCEPT !.step = "Closed"]
              ELSE IF Tier(kd) = "approval"                    \* GUARD: approval-tier (evaluate)
              THEN [e0 EXCEPT !.step = "AwaitingApproval",
                              !.appr = [NoAppr EXCEPT !.state = "pending", !.exp = now + ApprovalTTL]]
              ELSE [e0 EXCEPT !.step = "Allowed"]
    IN
    /\ Idle /\ k.n < MaxActions
    /\ k' = [st1 EXCEPT !.acts[i] = e1]
    /\ UNCHANGED judged /\ UNCHANGED Rest

\* An operator approves: approval_decided is a grant, so it is written and then anchored before it counts.
Approve(by, a, hashOK) ==
    /\ Idle /\ Grantable(k.acts[a], by, TRUE, hashOK)
    /\ pend' = [Rec("decided", a) EXCEPT !.by = by, !.ok = hashOK]
    /\ pc' = "anchoring"
    /\ UNCHANGED <<now, k, cur, judged, sent, gstart, gdeb, vg, buried, crashes, forged, bad>>

\* An operator denies: a restriction, honoured whether or not its anchor write succeeds.
Deny(by, a) ==
    /\ Idle /\ Grantable(k.acts[a], by, FALSE, FALSE)
    /\ k' = CloseAct([k EXCEPT !.acts[a].appr.state = "denied"], a)
    /\ UNCHANGED judged /\ UNCHANGED Rest

\* approval_expired (tick): t >= expires_at and not consumed
Expire(a) ==
    LET e == k.acts[a] IN
    /\ Idle /\ e.step \in {"AwaitingApproval", "Approved"} /\ ~e.appr.consumed /\ now >= e.appr.exp
    /\ k' = CloseAct([k EXCEPT !.acts[a].appr.state = "expired"], a)
    /\ UNCHANGED judged /\ UNCHANGED Rest

-----------------------------------------------------------------------------
(* Commit (steps.rs commit; engine.rs commit_path, start_or_close)         *)

\* Everything is decided again at commit, and only this evaluation authorises a change. The approval is checked
\* here, in the step that consumes it: present, unexpired, unused, given by an operator who is not the requester.
CommitOK(st, a) ==
    LET e == st.acts[a]
        approved == e.step = "Approved"
    IN
    /\ e.step \in {"Allowed", "Approved"}                      \* GUARD: commit-step
    /\ e.compOf = 0                                            \* a compensation commits on its own path (no tag: behind commit-step)
    /\ Gates(st, a)
    /\ (approved => /\ now < e.appr.exp                        \* GUARD: approval-expiry (commit)
                    /\ e.appr.state = "approved" /\ ~e.appr.consumed   \* unused (no tag: behind commit-step)
                    /\ e.appr.by \in Operators                 \* GUARD: approver-is-operator (commit by_ok)
                    /\ e.appr.by /= e.req)                     \* GUARD: no-self-approval (commit by_ok)
    /\ (~approved => Tier(e.kind) /= "approval")               \* GUARD: approval-tier (commit approval_now_required)

BumpDeb(e) ==
    [action |-> [gdeb.action EXCEPT ![e.kind] = @ + 1], target |-> [gdeb.target EXCEPT ![e.tgt] = @ + 1],
     requester |-> IF e.req \in Requesters THEN [gdeb.requester EXCEPT ![e.req] = @ + 1] ELSE gdeb.requester,
     global |-> gdeb.global + 1]

\* Every gate passes: execution_started is written (debits, cooldown and approval use in this one record) and its
\* anchor write begins. The action lock is held from here until the result is recorded.
Commit(a) ==
    LET e == k.acts[a] IN
    /\ Idle /\ e.step /= "None"
    /\ CommitOK(k, a)
    /\ pend' = Rec("started", a) /\ pc' = "anchoring" /\ cur' = a
    /\ gstart' = [gstart EXCEPT ![e.tgt] = now]
    /\ gdeb' = BumpDeb(e)
    /\ Judge([NoApprovalTierWithoutApproval |-> Tier(e.kind) = "approval" /\ ~(e.appr.state = "approved" /\ e.appr.hashOK),
              NoApprovalReuse |-> e.appr.consumed,
              NoExpiredApprovalUse |-> e.appr.state = "approved" /\ ~(now < e.appr.exp),
              NoDeniedActionExecutes |-> e.step = "Closed" \/ Tier(e.kind) = "deny" \/ e.appr.state \in {"denied", "expired"},
              BudgetNeverNegative |-> \/ Refill(k.bk.action[e.kind], CapAction).level < 1
                                      \/ Refill(k.bk.target[e.tgt], CapTarget).level < 1
                                      \/ Refill(k.bk.requester[e.req], CapRequester).level < 1
                                      \/ Refill(k.bk.global, CapGlobal).level < 1,
              BudgetWindowRespected |-> \/ gdeb.action[e.kind] >= Ever(CapAction)
                                        \/ gdeb.target[e.tgt] >= Ever(CapTarget)
                                        \/ gdeb.requester[e.req] >= Ever(CapRequester)
                                        \/ gdeb.global >= Ever(CapGlobal),
              CooldownRespected |-> \/ (gstart[e.tgt] /= None /\ now - gstart[e.tgt] < CooldownTarget)
                                    \/ (\E t \in Targets : gstart[t] /= None /\ now - gstart[t] < CooldownGlobal),
              OneOpenActionPerTarget |-> Busy(k, a),
              NoActionAfterStop |-> k.stop,
              NoActionDuringFreeze |-> k.freeze,
              NoDuplicateExecutionAfterCrash |-> e.exec.has,
              NoEffectWithoutAnchoredGrant |-> \/ (e.appr.state = "approved" /\ ~e.appr.anch)
                                               \/ (~k.stop /\ k.gstop)
                                               \/ (~k.freeze /\ k.gfreeze)])
    /\ UNCHANGED <<now, k, judged, sent, vg, buried, crashes, forged>>

\* A gate fails at commit: a closing decision. An approved action closed this way cannot use its approval again.
CommitRefuse(a) ==
    LET e == k.acts[a] IN
    /\ Idle /\ e.step \in {"Allowed", "Approved"} /\ e.compOf = 0
    /\ ~CommitOK(k, a)
    /\ k' = CloseAct(k, a)
    /\ UNCHANGED judged /\ UNCHANGED Rest

-----------------------------------------------------------------------------
(* The anchor write (engine.rs write_locked, start_or_close; DESIGN.md 7)  *)

\* A grant whose anchor write succeeded takes effect. The anchor now names it, and so confirms every earlier
\* record: a void grant that no `unconfirmed` record names counts from the next replay on (`buried`).
AnchorOkGrant ==
    /\ pc = "anchoring" /\ pend.type \in GrantTypes
    /\ k' = Apply(k, pend, FALSE, TRUE)
    /\ pc' = "idle" /\ pend' = NoRec
    /\ buried' = buried \cup vg /\ vg' = {}
    /\ UNCHANGED <<now, cur, judged, sent, gstart, gdeb, crashes, forged, bad>>

\* A grant whose anchor write failed grants nothing, and Guard writes `unconfirmed` for it before anything else,
\* so that it stays void after the anchor moves past it.
AnchorFailGrant ==
    /\ pc = "anchoring" /\ pend.type \in GrantTypes
    /\ k' = k                                                  \* GUARD: grant-needs-anchor
    /\ vg' = vg                                                \* GUARD: unconfirmed-marker (write_locked)
    /\ pc' = "idle" /\ pend' = NoRec
    /\ UNCHANGED <<now, cur, judged, sent, gstart, gdeb, buried, crashes, forged, bad>>

\* The start is anchored: only now may the mutation be sent.
AnchorOkStart ==
    /\ pc = "anchoring" /\ pend.type = "started"
    /\ k' = Apply(k, pend, FALSE, TRUE)                        \* GUARD: write-ahead-start
    /\ pc' = "sending" /\ pend' = NoRec
    /\ buried' = buried \cup vg /\ vg' = {}
    /\ UNCHANGED <<now, cur, judged, sent, gstart, gdeb, crashes, forged, bad>>

\* The start's anchor write failed: nothing is sent, the action ends failed (anchor_unavailable), and the debit,
\* the cooldown and the approval use stand. (In memory the kernel holds this execution as confirmed, since the
\* live apply is not void; the action is closed in the same critical section, so the flag is never read.)
AnchorFailStart ==
    /\ pc = "anchoring" /\ pend.type = "started"
    /\ k' = CloseAct(Apply(k, pend, FALSE, FALSE), pend.a)
    /\ pc' = "idle" /\ cur' = 0                                \* GUARD: anchor-before-effect
    /\ pend' = NoRec
    /\ judged' = Norm(k', judged)
    /\ UNCHANGED <<now, sent, gstart, gdeb, vg, buried, crashes, forged, bad>>

-----------------------------------------------------------------------------
(* The executor's one call and its result (engine.rs start_or_close)       *)

\* The Kubernetes mutation, under the action lock. The monitor reads what holds at this instant: STOP is judged
\* here too, at the change, because SetStop waits for the same lock.
Send ==
    LET e == k.acts[cur] IN
    /\ pc = "sending"
    /\ sent' = sent \cup {cur}
    /\ pc' = "sent"
    /\ Judge([NoActionAfterStop |-> k.stop,
              NoDuplicateExecutionAfterCrash |-> cur \in sent,
              EveryExecutionAudited |-> ~e.exec.has,
              VoidStartCausesNothing |-> e.exec.has /\ ~e.exec.ganch,
              NoEffectWithoutAnchoredGrant |-> ~k.stop /\ k.gstop])
    /\ UNCHANGED <<now, k, cur, pend, judged, gstart, gdeb, vg, buried, crashes, forged>>

\* The API server refused the call or could not be reached before any change: execution_result failed. The action
\* closes; the debit and the cooldown stand.
ExecFail ==
    /\ pc = "sending"
    /\ k' = Apply(k, Rec("result", cur), FALSE, TRUE)
    /\ pc' = "idle" /\ cur' = 0
    /\ judged' = Norm(k', judged)
    /\ UNCHANGED <<now, pend, sent, gstart, gdeb, vg, buried, crashes, forged, bad>>

\* execution_result after the call (executed, timeout or indeterminate): the outcome window opens.
Finish ==
    /\ pc = "sent"
    /\ k' = Apply(k, [Rec("result", cur) EXCEPT !.ok = TRUE], FALSE, TRUE)
    /\ pc' = "idle" /\ cur' = 0
    /\ UNCHANGED <<now, pend, judged, sent, gstart, gdeb, vg, buried, crashes, forged, bad>>

-----------------------------------------------------------------------------
(* Outcome and compensation (engine.rs watch, finish_watch, compensate,    *)
(* rejudge_worsened; steps.rs wants_compensation, commit_compensation)     *)

\* The watcher's verdict at the end of the window (w: worsened). It watches only a change that was sent. (That it
\* watches an action that is being verified is which task acts, the watcher here and the re-judgement below, not
\* a rule: the outcome record itself is applied only to an action that is being verified, `outcome-step`.)
Observe(a, w) ==
    LET e == k.acts[a]
        s1 == Apply(k, [Rec("outcome", a) EXCEPT !.ok = w], FALSE, TRUE)
    IN
    /\ Idle /\ e.step = "Verifying"
    /\ e.exec.confirmed                                        \* GUARD: void-start-counts-nothing (operator.rs outcome_plan, watch)
    /\ k' = IF w /\ s1.acts[a].step = "Compensating" THEN [s1 EXCEPT !.acts[a].vw = TRUE] ELSE s1
    /\ judged' = Norm(k', IF w THEN judged \cup {a} ELSE judged)
    /\ UNCHANGED Rest

\* After a restart Guard compensates only on a verdict it computes again from live state (w: still worsened).
\* Otherwise a compensation that was received and not started is closed, and its original with it.
Rejudge(a, w) ==
    LET e == k.acts[a] IN
    /\ Idle /\ e.step = "Compensating" /\ a \notin judged
    /\ (IF e.compId = 0 THEN TRUE ELSE k.acts[e.compId].step = "Received")
    /\ e.exec.confirmed                                        \* GUARD: void-start-counts-nothing (operator.rs outcome_plan, rejudge)
    /\ k' = IF w THEN [k EXCEPT !.acts[a].vw = TRUE]
            ELSE IF e.compId /= 0 THEN CloseAct(k, e.compId) ELSE k
    /\ judged' = Norm(k', IF w THEN judged \cup {a} ELSE judged)
    /\ UNCHANGED Rest

\* The compensation is submitted: a new action with requester guard:compensation (compensation_received).
Compensate(a) ==
    LET e == k.acts[a] IN
    /\ Idle /\ k.n < MaxActions
    /\ e.step = "Compensating"
    /\ e.compId = 0                                            \* GUARD: comp-once (wants_compensation)
    /\ e.compOf = 0                                            \* GUARD: comp-not-of-compensation (wants_compensation)
    /\ e.exec.confirmed                                        \* GUARD: void-start-counts-nothing (wants_compensation)
    /\ a \in judged                                            \* GUARD: comp-live-verdict (finish_watch, rejudge_worsened)
    /\ k' = Apply(k, [Rec("comp_request", k.n + 1) EXCEPT !.orig = a], FALSE, TRUE)
    /\ UNCHANGED judged /\ UNCHANGED Rest

\* commit_compensation, apart from the verdict: the compensation is the one its original names, the original still
\* waits for it, its own change was sent, and STOP is clear. No budget, cooldown, freeze or approval. (The pins on
\* what Guard left behind, the mode, the tier and the namespace are not modelled.)
CompGates(st, c) ==
    LET e == st.acts[c]
        o == e.compOf
    IN
    /\ o /= 0
    /\ e.step = "Received"                                     \* GUARD: comp-commit-step
    /\ st.acts[o].step = "Compensating"                        \* (no tag: implied by the other checks here)
    /\ st.acts[o].compId = c                                   \* GUARD: comp-once (commit_compensation)
    /\ st.acts[o].exec.confirmed                               \* GUARD: void-start-counts-nothing (commit_compensation)
    /\ ~st.stop                                                \* GUARD: comp-stop

\* The compensation starts: its own anchored execution_started.
CommitComp(c) ==
    LET e == k.acts[c]
        o == e.compOf
        oe == k.acts[o]
    IN
    /\ Idle /\ CompGates(k, c)
    /\ o \in judged                                            \* GUARD: comp-live-verdict (commit_compensation_path)
    /\ pend' = Rec("started", c) /\ pc' = "anchoring" /\ cur' = c
    /\ Judge([CompensationBounded |-> \/ ~oe.vw
                                      \/ oe.kind \notin InverseKinds
                                      \/ oe.compOf /= 0
                                      \/ \E j \in Ids : j /= c /\ k.acts[j].compOf = o /\ k.acts[j].exec.has,
              VoidStartCausesNothing |-> ~oe.exec.ganch,
              NoActionAfterStop |-> k.stop,
              NoDuplicateExecutionAfterCrash |-> e.exec.has,
              NoEffectWithoutAnchoredGrant |-> ~k.stop /\ k.gstop])
    /\ UNCHANGED <<now, k, judged, sent, gstart, gdeb, vg, buried, crashes, forged>>

\* A compensation refused at its commit is closed, and its original with it (compensation_blocked: a human looks).
CommitCompRefuse(c) ==
    LET e == k.acts[c] IN
    /\ Idle /\ e.compOf /= 0 /\ e.step = "Received"
    /\ ~CompGates(k, c)
    /\ k' = CloseAct(k, c)
    /\ judged' = Norm(k', judged)
    /\ UNCHANGED Rest

\* A worsened action waits one more outcome window for its compensation; then its target is free.
CompExpire(a) ==
    LET e == k.acts[a] IN
    /\ Idle /\ e.step = "Compensating" /\ e.compId = 0
    /\ k' = CloseAct(k, a)
    /\ judged' = Norm(k', judged)
    /\ UNCHANGED Rest

-----------------------------------------------------------------------------
(* Operator controls (engine.rs stop, resume, freeze, unfreeze)            *)

\* stop_set: a restriction, in force at once. It takes the action lock, so it either precedes a commit's last
\* check or follows the recorded result. A later stop_set overrides an earlier void stop_cleared.
SetStop ==
    /\ pc = "idle"                                             \* GUARD: stop-takes-action-lock
    /\ pc /= "down" /\ ~k.stop
    /\ k' = [k EXCEPT !.stop = TRUE, !.gstop = TRUE]
    /\ vg' = {r \in vg : r.type /= "stop_cleared"} /\ buried' = {r \in buried : r.type /= "stop_cleared"}
    /\ UNCHANGED <<now, pc, cur, pend, judged, sent, gstart, gdeb, crashes, forged, bad>>

\* stop_cleared: a grant.
ClearStop ==
    /\ Idle /\ k.stop
    /\ pend' = Rec("stop_cleared", 0) /\ pc' = "anchoring"
    /\ UNCHANGED <<now, k, cur, judged, sent, gstart, gdeb, vg, buried, crashes, forged, bad>>

\* freeze_set: a restriction. (One run-time freeze that lasts until it is cleared: `until` is not modelled.)
SetFreeze ==
    /\ Idle /\ ~k.freeze
    /\ k' = [k EXCEPT !.freeze = TRUE, !.gfreeze = TRUE]
    /\ vg' = {r \in vg : r.type /= "freeze_cleared"} /\ buried' = {r \in buried : r.type /= "freeze_cleared"}
    /\ UNCHANGED <<now, pc, cur, pend, judged, sent, gstart, gdeb, crashes, forged, bad>>

\* freeze_cleared: a grant.
ClearFreeze ==
    /\ Idle /\ k.freeze
    /\ pend' = Rec("freeze_cleared", 0) /\ pc' = "anchoring"
    /\ UNCHANGED <<now, k, cur, judged, sent, gstart, gdeb, vg, buried, crashes, forged, bad>>

-----------------------------------------------------------------------------
(* Crash, forged records, recovery (kernel/mod.rs replay, recover.rs;      *)
(* DESIGN.md sections 7 and 11; SECURITY.md section 5.6)                   *)

\* What the next replay makes of void grants that no `unconfirmed` record names and that the anchor has moved
\* past: they count. (An approximation of the replay: such a record is applied at the crash, not at its place in
\* the log; a later stop_set or freeze_set has already removed the clear it overrides.)
ApplyBuried(st, B) ==
    LET s1 == IF \E r \in B : r.type = "stop_cleared" THEN ApplyStopCleared(st, FALSE, FALSE) ELSE st
        s2 == IF \E r \in B : r.type = "freeze_cleared" THEN ApplyFreezeCleared(s1, FALSE, FALSE) ELSE s1
    IN [s2 EXCEPT !.acts = [i \in Ids |->
            IF \E r \in B : r.type = "decided" /\ r.a = i
            THEN ApplyDecided(s2, CHOOSE r \in B : r.type = "decided" /\ r.a = i, FALSE, FALSE).acts[i]
            ELSE s2.acts[i]]]

\* The Guard process dies, at any step. Its memory is gone; the log and the anchor stay. A record written whose
\* anchor write had not succeeded is after the anchor: the next replay finds it void.
Crash ==
    /\ pc /= "down" /\ crashes < MaxCrashes
    /\ k' = ApplyBuried(IF pc = "anchoring" THEN Apply(k, pend, TRUE, FALSE) ELSE k, buried)
    /\ vg' = IF pc = "anchoring" /\ pend.type \in GrantTypes THEN vg \cup {pend} ELSE vg
    /\ buried' = {}
    /\ pc' = "down" /\ cur' = 0 /\ pend' = NoRec /\ judged' = {}
    /\ crashes' = crashes + 1
    /\ UNCHANGED <<now, sent, gstart, gdeb, forged, bad>>

\* The records someone who can write the volume appends while Guard is down: well formed, with valid hashes, and
\* after the anchor. A forged approval names an operator who is not the requester and the right hash; a forged
\* start is the one Guard would write for that action; a forged result claims the change was made; a forged
\* outcome claims it made things worse; a forged compensation request names an action as its original.
ForgedRecs ==
    LET used == {a \in Ids : k.acts[a].step /= "None"} IN
    (IF "approval" \in ForgeKinds
     THEN {[Rec("decided", a) EXCEPT !.by = CHOOSE o \in Operators : o /= k.acts[a].req, !.ok = TRUE] :
               a \in {b \in used : \E o \in Operators : o /= k.acts[b].req}}
     ELSE {})
    \cup (IF "stop_cleared" \in ForgeKinds THEN {Rec("stop_cleared", 0)} ELSE {})
    \cup (IF "freeze_cleared" \in ForgeKinds THEN {Rec("freeze_cleared", 0)} ELSE {})
    \cup (IF "started" \in ForgeKinds THEN {Rec("started", a) : a \in used} ELSE {})
    \cup (IF "result" \in ForgeKinds THEN {[Rec("result", a) EXCEPT !.ok = TRUE] : a \in used} ELSE {})
    \cup (IF "outcome" \in ForgeKinds THEN {[Rec("outcome", a) EXCEPT !.ok = TRUE] : a \in used} ELSE {})
    \cup (IF "comp_request" \in ForgeKinds /\ k.n < MaxActions
          THEN {[Rec("comp_request", k.n + 1) EXCEPT !.orig = a] : a \in {b \in used : k.acts[b].compOf = 0}}
          ELSE {})

\* One forged record. A record of an anchored type after the anchor is void; any other is taken as written.
\* (A forged grant that would change nothing even if it counted, and any other record that changes nothing, is
\* left out: it is no record at all to the kernel.)
Forge(r) ==
    LET void == r.type \in AnchoredTypes IN
    /\ pc = "down" /\ forged < MaxForged
    /\ k' = Apply(k, r, void, FALSE)
    /\ IF r.type \in GrantTypes
       THEN Apply(k, r, FALSE, FALSE) /= k /\ r \notin vg /\ vg' = vg \cup {r}
       ELSE k' /= k /\ vg' = vg
    /\ forged' = forged + 1
    /\ UNCHANGED <<now, pc, cur, pend, judged, sent, gstart, gdeb, buried, crashes, bad>>

\* recover (recover.rs): what start-up does with each action replay leaves open.
\*  - Received or Allowed: closed as interrupted (an auto-tier action is never committed at recovery), unless it
\*    is a compensation its original still waits for: that one is re-judged (Rejudge);
\*  - awaiting approval or approved, past its expiry: approval_expired; approved, confirmed and unexpired: the
\*    commit is attempted (Commit, CommitRefuse);
\*  - Executing with a start the anchor did not confirm: closed as interrupted (not_anchored), nothing was sent;
\*  - Executing with a confirmed start: execution_result indeterminate, never retried; the outcome is watched.
Interrupted(st) == {i \in Ids : st.acts[i].step = "Executing" /\ st.acts[i].exec.confirmed}
RecoverPlan(st) ==
    LET resumable(i) == LET o == st.acts[i].compOf IN
                        o /= 0 /\ st.acts[o].step = "Compensating" /\ st.acts[o].compId = i
        expired(i) == st.acts[i].step \in {"AwaitingApproval", "Approved"} /\ ~st.acts[i].appr.consumed
                      /\ now >= st.acts[i].appr.exp
        closes == {i \in Ids : \/ (st.acts[i].step \in {"Received", "Allowed"} /\ ~resumable(i))
                               \/ expired(i)
                               \/ (st.acts[i].step = "Executing" /\ ~st.acts[i].exec.confirmed)}   \* GUARD: recover-not-anchored
        cascade == {o \in Ids : st.acts[o].step = "Compensating" /\ \E c \in closes : st.acts[c].compOf = o}
    IN [st EXCEPT !.acts = [i \in Ids |->
            IF i \in closes \cup cascade
            THEN [st.acts[i] EXCEPT !.step = "Closed", !.appr.state = IF expired(i) THEN "expired" ELSE @]
            ELSE IF i \in Interrupted(st) THEN [st.acts[i] EXCEPT !.step = "Verifying"]   \* GUARD: recover-indeterminate
            ELSE st.acts[i]]]

\* Guard starts: the log verifies, the anchor is read, the log is replayed (already in k), an `unconfirmed`
\* record is written for every void grant, and the open actions are closed or resumed.
Recover ==
    /\ pc = "down"
    /\ k' = RecoverPlan(k)
    /\ vg' = {}                                                \* GUARD: unconfirmed-marker (recover)
    /\ pc' = "idle" /\ cur' = 0                                \* GUARD: never-retry
    /\ UNCHANGED <<now, pend, judged, sent, gstart, gdeb, buried, crashes, forged, bad>>

-----------------------------------------------------------------------------
(* Time                                                                    *)

\* The clock moves, also while Guard is down. (Not inside the commit critical section: the lock is held for a
\* bounded time, and nothing the invariants judge reads the clock there.)
Tick ==
    /\ pc \in {"idle", "down"} /\ now < MaxTime
    /\ now' = now + 1
    /\ UNCHANGED <<k, pc, cur, pend, judged, sent, gstart, gdeb, vg, buried, crashes, forged, bad>>

Next ==
    \/ \E p \in Requesters, kd \in Kinds, t \in Targets : Submit(p, kd, t)
    \/ \E by \in Principals, a \in Ids : (\E h \in BOOLEAN : Approve(by, a, h)) \/ Deny(by, a)
    \/ \E a \in Ids : Expire(a) \/ Commit(a) \/ CommitRefuse(a)
    \/ AnchorOkGrant \/ AnchorFailGrant \/ AnchorOkStart \/ AnchorFailStart
    \/ Send \/ ExecFail \/ Finish
    \/ \E a \in Ids : (\E w \in BOOLEAN : Observe(a, w) \/ Rejudge(a, w)) \/ Compensate(a) \/ CompExpire(a)
    \/ \E c \in Ids : CommitComp(c) \/ CommitCompRefuse(c)
    \/ SetStop \/ ClearStop \/ SetFreeze \/ ClearFreeze
    \/ Crash \/ Recover \/ (pc = "down" /\ \E r \in ForgedRecs : Forge(r))
    \/ Tick

Spec == Init /\ [][Next]_vars

-----------------------------------------------------------------------------
(* Invariants                                                              *)

ApprStates == {"none", "pending", "approved", "denied", "expired"}
Steps == {"None", "Received", "Allowed", "AwaitingApproval", "Approved", "Executing", "Verifying", "Compensating",
          "Closed"}
RecOK(r) == /\ r.type \in AllForgeKinds \cup {"decided", "none"}
            /\ r.a \in 0..MaxActions /\ r.orig \in 0..MaxActions
            /\ r.by \in Principals \cup {Nobody} /\ r.ok \in BOOLEAN
EntryOK(e) ==
    /\ e.step \in Steps
    /\ e.req \in Requesters \cup {Nobody, "guard:compensation"}
    /\ e.kind \in Kinds \cup {"none"} /\ e.tgt \in Targets \cup {"none"}
    /\ e.appr.state \in ApprStates /\ e.appr.exp \in {None} \cup (0..(MaxTime + ApprovalTTL))
    /\ e.appr.by \in Principals \cup {Nobody}
    /\ e.appr.hashOK \in BOOLEAN /\ e.appr.consumed \in BOOLEAN /\ e.appr.anch \in BOOLEAN
    /\ e.exec.has \in BOOLEAN /\ e.exec.confirmed \in BOOLEAN /\ e.exec.compensate \in BOOLEAN
    /\ e.exec.ganch \in BOOLEAN
    /\ e.compId \in 0..MaxActions /\ e.compOf \in 0..MaxActions /\ e.vw \in BOOLEAN

TypeOK ==
    /\ now \in 0..MaxTime
    /\ pc \in {"idle", "anchoring", "sending", "sent", "down"}
    /\ cur \in 0..MaxActions /\ RecOK(pend)
    /\ (pc = "anchoring") = (pend /= NoRec) /\ (pend /= NoRec => pend.type \in AnchoredTypes)
    /\ (pc \in {"sending", "sent"} => cur \in Ids)
    /\ k.stop \in BOOLEAN /\ k.gstop \in BOOLEAN /\ k.freeze \in BOOLEAN /\ k.gfreeze \in BOOLEAN
    /\ k.n \in 0..MaxActions
    /\ \A i \in Ids : EntryOK(k.acts[i]) /\ ((k.acts[i].step = "None") = (i > k.n))
    /\ \A t \in Targets : k.lastStart[t] \in {None} \cup (0..MaxTime) /\ gstart[t] \in {None} \cup (0..MaxTime)
    /\ \A kd \in Kinds : k.bk.action[kd].last \in {None} \cup (0..MaxTime) /\ k.bk.action[kd].level <= CapAction
    /\ \A t \in Targets : k.bk.target[t].last \in {None} \cup (0..MaxTime) /\ k.bk.target[t].level <= CapTarget
    /\ \A p \in Requesters : k.bk.requester[p].last \in {None} \cup (0..MaxTime)
                             /\ k.bk.requester[p].level <= CapRequester
    /\ k.bk.global.last \in {None} \cup (0..MaxTime) /\ k.bk.global.level <= CapGlobal
    /\ judged \subseteq Ids /\ sent \subseteq Ids
    /\ \A r \in vg \cup buried : RecOK(r) /\ r.type \in GrantTypes
    /\ crashes \in 0..MaxCrashes /\ forged \in 0..MaxForged
    /\ bad \subseteq Invariants

\* An approval-tier action starts only on an approved decision whose shown hash is its own action hash.
NoApprovalTierWithoutApproval == "NoApprovalTierWithoutApproval" \notin bad
\* One approval authorises one start.
NoApprovalReuse == "NoApprovalReuse" \notin bad
\* No start after the approval's expiry, judged in the step that consumes the approval.
NoExpiredApprovalUse == "NoExpiredApprovalUse" \notin bad
\* The approver is an operator principal and never the requester.
NoSelfApproval ==
    \A i \in Ids : k.acts[i].appr.state = "approved" =>
        (k.acts[i].appr.by \in Operators /\ k.acts[i].appr.by /= k.acts[i].req)
\* No start without an allowing decision: never of a closed action, a tier-deny action, or one whose approval was
\* denied or expired.
NoDeniedActionExecutes == "NoDeniedActionExecutes" \notin bad
\* No bucket goes below zero, and no start is written on an empty bucket.
BudgetNeverNegative ==
    /\ "BudgetNeverNegative" \notin bad
    /\ \A kd \in Kinds : k.bk.action[kd].level >= 0
    /\ \A t \in Targets : k.bk.target[t].level >= 0
    /\ \A p \in Requesters : k.bk.requester[p].level >= 0
    /\ k.bk.global.level >= 0
\* The starts Guard wrote that debit a bucket never exceed its capacity plus one per whole refill interval passed
\* (with RefillInterval > MaxTime: never exceed its capacity). Counted from the records, not from the bucket.
BudgetWindowRespected ==
    /\ "BudgetWindowRespected" \notin bad
    /\ \A kd \in Kinds : gdeb.action[kd] <= Ever(CapAction)
    /\ \A t \in Targets : gdeb.target[t] <= Ever(CapTarget)
    /\ \A p \in Requesters : gdeb.requester[p] <= Ever(CapRequester)
    /\ gdeb.global <= Ever(CapGlobal)
\* Two starts Guard wrote on one target are at least the target cooldown apart, any two the global cooldown,
\* whether or not the anchor confirmed the earlier one; compensations excepted.
CooldownRespected == "CooldownRespected" \notin bad
\* No start on a target another open action holds; and, while Guard runs, no two actions hold one target, apart
\* from an action and its own compensation.
OneOpenActionPerTarget ==
    /\ "OneOpenActionPerTarget" \notin bad
    /\ (pc /= "down" =>
          \A i, j \in Ids : (i < j /\ Holds(k.acts[i]) /\ Holds(k.acts[j]) /\ k.acts[i].tgt = k.acts[j].tgt)
                            => (k.acts[i].compOf = j \/ k.acts[j].compOf = i))
\* No start and no cluster change while STOP is set, as recorded, judged at the start and at the change.
NoActionAfterStop == "NoActionAfterStop" \notin bad
\* No start while a freeze is in force, compensations excepted.
NoActionDuringFreeze == "NoActionDuringFreeze" \notin bad
\* An action starts, and its mutation is sent, at most once, whatever crashed.
NoDuplicateExecutionAfterCrash == "NoDuplicateExecutionAfterCrash" \notin bad
\* Audit before effect: a mutation implies a start record for the same action. And every start has a result or is
\* found indeterminate: no action is left executing once Guard runs outside a commit.
EveryExecutionAudited ==
    /\ "EveryExecutionAudited" \notin bad
    /\ \A a \in sent : k.acts[a].exec.has
    /\ (pc = "idle" => \A i \in Ids : k.acts[i].step /= "Executing")
\* A compensation starts only for a verdict of worsened that Guard itself computed, only for a kind that has a
\* compensating action, at most once per action, and never for a compensation.
CompensationBounded == "CompensationBounded" \notin bad
\* No effect without an anchored grant: no start on an approval the anchor did not confirm, and none while STOP
\* or a freeze has been cleared only by a record the anchor did not confirm.
NoEffectWithoutAnchoredGrant == "NoEffectWithoutAnchoredGrant" \notin bad
\* A start the anchor did not confirm causes no mutation and no compensation, and nothing after it counts: no
\* action has its outcome watched, or waits for a compensation, on a start the anchor did not confirm.
VoidStartCausesNothing ==
    /\ "VoidStartCausesNothing" \notin bad
    /\ \A i \in Ids : k.acts[i].step \in {"Verifying", "Compensating"} => k.acts[i].exec.ganch

\* Targets are interchangeable (TLC SYMMETRY).
Symmetry == Permutations(Targets)

=============================================================================
