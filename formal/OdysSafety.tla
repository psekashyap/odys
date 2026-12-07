------------------------------- MODULE OdysSafety -------------------------------
(***************************************************************************)
(* The ODYS remediation safety kernel, as implemented.                     *)
(*                                                                         *)
(* A behaviour of this spec interleaves governance verdicts                *)
(* (factory/governance.py Governor.evaluate), approval records             *)
(* (factory/connector/approvals.py), the connector Engine                  *)
(* (factory/connector/engine.py Engine._handle), the executor and its      *)
(* write-once intervention audit (factory/connector/executor.py            *)
(* Executor.execute), and the world around them: time, the STOP latch,     *)
(* namespace ownership, rollouts, the Factory store's single-writer lock,  *)
(* a person answering approvals, and crashes of the Engine process.        *)
(*                                                                         *)
(* Every action cites the code it models. Where the code and its           *)
(* docstring differ, this spec follows the code. Durable state (journals,  *)
(* approval files, intervention records) survives a Crash; the Engine's    *)
(* program counter `pc` and `cur` do not.                                  *)
(*                                                                         *)
(* As implemented, and modelled so:                                        *)
(*  - there is no EXPIRED record: a request or an approval is expired      *)
(*    once the clock reaches its expires_at (approvals.py:190, :311); a    *)
(*    DENIED verdict stands for its decision hash (:192).                  *)
(*  - governance owns the token buckets and cooldowns; the Engine owns     *)
(*    the one-action-per-episode cap, STOP, ownership, rollout, and the    *)
(*    approval recheck and consumption.                                    *)
(*  - the cooldown key is the world namespace and the target (governance  *)
(*    COOLDOWN): every world reuses workload names, so a same-named        *)
(*    target in another episode's world is another target.                 *)
(*  - a connector BLOCKED answer, given before EXECUTION_STARTED, releases *)
(*    its ALLOWED verdict (governance.py Governor._release, RELEASED): its *)
(*    tokens come back, its approval is unused and its cooldown entry      *)
(*    leaves, so the action may be allowed and submitted again as a new    *)
(*    request. A started execution is never released.                      *)
(*  - an escalation is no cluster action: it is outside the episode cap,   *)
(*    STOP, cooldowns and the intervention audit (engine.py:388, :504,     *)
(*    :509; governance.py:851-859; executor.py:208).                       *)
(*                                                                         *)
(* The invariants are judged by a monitor: a step that would break one     *)
(* adds its name to `bad`, computed from the state the step reads, apart   *)
(* from the guards that should prevent it. Each invariant is then "its     *)
(* name is not in bad" plus what can be read off the state itself. This    *)
(* keeps histories that end in the same state from multiplying the state   *)
(* space.                                                                  *)
(*                                                                         *)
(* Limits are free constants. The checked limits are looser than the       *)
(* shipped policy (an approval may outlive a HIGH cooldown, for example),  *)
(* so each guard is exercised on its own and not hidden behind another.    *)
(***************************************************************************)
EXTENDS Integers, FiniteSets, TLC

CONSTANTS
    Episodes,        \* episode ids; the world namespace of episode e (arena-<e>) is written e
    Workloads,       \* target workloads (a dependency for terminate_db_connections)
    Kinds,           \* the action kinds checked (a subset of AllKinds)
    Foreign,         \* a namespace that is no ODYS world namespace
    CrossEpisode,    \* TRUE: a request may also name another episode's namespace (else its own or Foreign)
    MaxTime, MaxDecisions, MaxCrashes,
    MaxRequests,     \* approval request rounds opened in all (a bound of the model)
    ApprovalTTL,     \* the HIGH actions' ttl_s: the request and the approval lifetime
    RequestTTL,      \* the brain-request ttl_s (issued_at + ttl_s)
    CooldownLow, CooldownHigh, CooldownGlobal,
    BucketCapLow, BucketCapHigh, BucketCapEscalate, BucketCapGlobal, RefillInterval

AllKinds == {"restart", "scale", "rollback", "terminate_db_connections", "load_shed", "escalate"}
ASSUME Kinds \subseteq AllKinds /\ Foreign \notin Episodes

\* factory/policy/remediation-policy.json tiers; policy.py:36 APPROVAL_FLOOR keeps these HIGH whatever the file says
HighKinds == {"rollback", "terminate_db_connections", "load_shed"}
\* required_evidence no_rollout_in_progress (remediation-policy.json; policy.py:43 EVIDENCE_FLOOR)
RolloutKinds == {"restart", "scale", "rollback"}
Namespaces == Episodes \cup {Foreign}
\* The namespace a request names: governance maps the target through its configurable namespace_template
\* (governance.py:122, :407-418), so the model lets a LOW cluster request name another namespace; the Engine's checks keep
\* it inside. (HIGH and escalate requests name their own: the namespace checks are the same for every cluster kind, and
\* this keeps the approvals to one decision hash per episode, kind and workload.)
RequestNamespaces(e, k) == IF k = "escalate" \/ k \in HighKinds THEN {e} ELSE IF CrossEpisode THEN Namespaces ELSE {e, Foreign}
\* explanation.bundle action_basis: RULE_EVIDENCE | MODEL_AUTHORITY (an escalation needs none, governance.py:818-819)
Bases(k) == IF k = "escalate" THEN {"RULE"} ELSE {"RULE", "MODEL"}
None == -1
NoAppr == <<>>
Buckets == Kinds \cup {"global"}
Min(a, b) == IF a < b THEN a ELSE b

Cooldown(k) == IF k = "escalate" THEN 0 ELSE IF k \in HighKinds THEN CooldownHigh ELSE CooldownLow
BucketCap(b) == IF b = "global" THEN BucketCapGlobal
                ELSE IF b = "escalate" THEN BucketCapEscalate
                ELSE IF b \in HighKinds THEN BucketCapHigh ELSE BucketCapLow

\* decision_hash (approvals.py:78-84): episode, action and target (the namespace is part of the target)
Hash(r) == <<r.ep, r.kind, r.w, r.ns>>
Hashes == {<<e, k, w, e>> : e \in Episodes, k \in Kinds \cap HighKinds, w \in Workloads}

Invariants == {"NoHighWithoutValidApproval", "NoApprovalReuse", "NoExpiredApprovalUse", "CooldownRespected",
               "AtMostOneActionPerEpisode", "NoActionAfterStop", "NoActionOutsideOwnedNamespace", "ModelAloneNeverActs",
               "NoDuplicateExecutionAfterCrash", "EveryExecutionAudited", "NoActionUnderForeignWriter"}

\* The Factory store's single-writer lock (<store>/WRITER.lock) and its holder record (WRITER-HOLDER.json): the guarded
\* backend of an episode's run takes the lock (flock LOCK_NB, so only when no one holds it) and writes the record naming
\* its episode and its world namespace, both inside the store's STOP/action lock (arena_episode.py
\* GuardedArenaBackend._acquire_lock); it holds them for its whole episode and drops them at its end (_release_lock).
\* Two readers ask the same writer checks (Conflicts.checks): the Engine at assessment (_assess), and the executor under
\* the action lock right before its kubectl call (writer_check, Engine._writer_problem).
\* Outside the executor's window (pc = "checked", the action lock held) the lock may change at any moment and nothing
\* depends on its value but the next read, so each read takes the holder it sees as a parameter (any of WriterStates).
\* Inside the window the lock is the variable `writer`: the holder the executor read at its last check, which only a run
\* taking the lock could change, and that takes the action lock. Outside the window `writer` is NoHolder. A lock variable
\* kept in every state reaches the same verdicts at five times the distinct states of the fast model.
\* The backend names its own namespace; the model lets the record name any world namespace, so each comparison of the
\* writer checks is exercised on its own.
NoHolder == [ep |-> "none", ns |-> "none"]
Holders == [ep : Episodes, ns : Episodes]
WriterStates == {NoHolder} \cup Holders

VARIABLES
    now, stop, owned, rollout,              \* the world
    writer,                                 \* the Factory writer lock while the executor holds the action lock
    appr, usedFiles, opened,                \* approvals root: the current round per hash; USED-NNNN.json; rounds opened
    buckets, acts, govUsed,                 \* governance ledger state (acts: the standing ALLOWED cluster actions)
    nextId, inbox,                          \* ALLOWED verdicts' connector requests, not answered yet
    started, answered,                      \* Engine AUDIT.jsonl: EXECUTION_STARTED records, answered decisions
    pre, outcome, unknown, applied,         \* intervention audit; RESULT_UNKNOWN; cluster actions applied (ghost)
    pc, cur, crashes,                       \* the Engine process (lost on a crash)
    bad                                     \* monitor: the invariants a step broke

vars == <<now, stop, owned, rollout, writer, appr, usedFiles, opened, buckets, acts, govUsed, nextId,
          inbox, started, answered, pre, outcome, unknown, applied, pc, cur, crashes, bad>>

NoRound == [round |-> 0, reqExp |-> None, verdict |-> "NONE", decExp |-> None]
NoReq == [id |-> 0, ep |-> "none", kind |-> "none", w |-> "none", ns |-> "none", issued |-> None, basis |-> "none",
          gapp |-> NoAppr]
NoCur == [r |-> NoReq, papp |-> NoAppr]

Init ==
    /\ now = 0 /\ stop = FALSE
    /\ owned = [e \in Episodes |-> TRUE] /\ rollout = [w \in Workloads |-> FALSE] /\ writer = NoHolder
    /\ appr = [h \in Hashes |-> NoRound] /\ usedFiles = {} /\ opened = 0
    /\ buckets = [b \in Buckets |-> [tokens |-> BucketCap(b), last |-> None]]
    /\ acts = {} /\ govUsed = {}
    /\ nextId = 1 /\ inbox = {}
    /\ started = {} /\ answered = {}
    /\ pre = {} /\ outcome = {} /\ unknown = {} /\ applied = {}
    /\ pc = "idle" /\ cur = NoCur /\ crashes = 0
    /\ bad = {}

\* The monitor: the names in `conds` whose condition holds join `bad`.
Judge(conds) == bad' = bad \cup {n \in DOMAIN conds : conds[n]}

-----------------------------------------------------------------------------
(* Helpers mirroring the code                                              *)

\* governance.py:192-204 bucket_refill: integer refill per whole interval; no state yet is a full bucket
Refill(st, cap) ==
    IF st.last = None THEN [tokens |-> cap, last |-> now]
    ELSE IF now <= st.last THEN st
    ELSE LET k == (now - st.last) \div RefillInterval
         IN IF k <= 0 THEN st
            ELSE LET t == Min(cap, st.tokens + k)
                 IN [tokens |-> t, last |-> IF t = cap THEN now ELSE st.last + k * RefillInterval]

CurAppr(h) == <<h, appr[h].round>>

\* approvals.py:269-319 Approvals.check(h, now, used): the current round holds an unexpired, unused APPROVED decision.
\* `used` is the caller's set; the round's own USED file always counts (:315). (decided_at inside the request window
\* holds by construction: Decide only answers an open round.)
ApprovalValid(h, t, used) ==
    LET a == appr[h] IN
    /\ a.round > 0
    /\ a.verdict = "APPROVED"                                  \* guard: approval-verdict
    /\ t < a.decExp                                            \* guard: approval-expiry
    /\ CurAppr(h) \notin used                                  \* guard: approval-used-set
    /\ CurAppr(h) \notin usedFiles                             \* guard: approval-used-file

StartedIds == {s.r.id : s \in started}
StartedApprovals == {s.papp : s \in started} \ {NoAppr}
\* engine.py:387-388 _episode_actions: EXECUTION_STARTED entries of the episode, escalations excluded
EpisodeActions(e) == Cardinality({s \in started : s.r.ep = e /\ s.r.kind /= "escalate"})
Unanswered == StartedIds \ answered

-----------------------------------------------------------------------------
(* Governance (factory/governance.py Governor.evaluate, :713-882)          *)

\* The standing ALLOWED cluster actions are `acts`: <<namespace, workload, time>> (Governor.allowed, escalations
\* excluded; a RELEASED verdict leaves it, Governor._forget). The per-target cooldown key is <<namespace, workload>>
\* (COOLDOWN: every world reuses workload names); the global cooldown is over every standing cluster action.
\* The rules an ALLOWED verdict needs besides APPROVAL_REQUIRED (state changes only on ALLOWED, and back on RELEASED).
GovRulesPass(k, w, n, b) ==
    /\ (k = "escalate" \/ b = "RULE")                          \* guard: action-basis  ACTION_BASIS, MODEL_LEVEL_CAP = ADVISE (:336-372, :818-822)
    /\ Refill(buckets[k], BucketCap(k)).tokens >= 1            \* guard: bucket-action  TOKEN_BUCKET_ACTION (:829-840)
    /\ Refill(buckets["global"], BucketCap("global")).tokens >= 1   \* guard: bucket-global  TOKEN_BUCKET_GLOBAL
    /\ (k = "escalate" \/ \A a \in acts : (a[1] = n /\ a[2] = w) => now - a[3] >= Cooldown(k))   \* guard: cooldown  COOLDOWN (key: namespace, target)
    /\ (k = "escalate" \/ \A a \in acts : now - a[3] >= CooldownGlobal) \* guard: cooldown-global  COOLDOWN_GLOBAL

\* An ALLOWED verdict with an action: buckets debited, the cluster action standing (its cooldown), the approval recorded as
\* used by governance (_remember), and the connector request handed to the Engine (submit, _submit_live). The request
\* carries the approval governance used (gapp), which a release gives back.
GovernAllow(e, k, w, n, b) ==
    LET h == <<e, k, w, n>>
        high == k \in HighKinds
        ab == Refill(buckets[k], BucketCap(k))
        gb == Refill(buckets["global"], BucketCap("global"))
    IN
    /\ nextId <= MaxDecisions
    /\ GovRulesPass(k, w, n, b)
    /\ high => ApprovalValid(h, now, govUsed)                  \* guard: governance-approval  APPROVAL_REQUIRED (:873-876, :884-921)
    /\ buckets' = [buckets EXCEPT ![k] = [tokens |-> ab.tokens - 1, last |-> ab.last],
                                  !["global"] = [tokens |-> gb.tokens - 1, last |-> gb.last]]
    /\ acts' = IF k = "escalate" THEN acts ELSE acts \cup {<<n, w, now>>}
    /\ govUsed' = IF high THEN govUsed \cup {CurAppr(h)} ELSE govUsed
    /\ inbox' = inbox \cup {[id |-> nextId, ep |-> e, kind |-> k, w |-> w, ns |-> n, issued |-> now, basis |-> b,
                             gapp |-> IF high THEN CurAppr(h) ELSE NoAppr]}
    /\ nextId' = nextId + 1
    /\ Judge([NoHighWithoutValidApproval |-> high /\ ~(appr[h].round > 0 /\ appr[h].verdict = "APPROVED"),
              NoApprovalReuse |-> high /\ (CurAppr(h) \in govUsed \/ CurAppr(h) \in usedFiles),
              NoExpiredApprovalUse |-> high /\ appr[h].round > 0 /\ ~(now < appr[h].decExp),
              ModelAloneNeverActs |-> k /= "escalate" /\ b /= "RULE",
              CooldownRespected |-> k /= "escalate" /\
                  \E a \in acts : (now - a[3] < CooldownGlobal \/ (a[1] = n /\ a[2] = w /\ now - a[3] < Cooldown(k)))])
    /\ UNCHANGED <<now, stop, owned, rollout, writer, appr, usedFiles, opened, started, answered, pre, outcome, unknown,
                   applied, pc, cur, crashes>>

\* A HIGH proposal whose other rules pass and that has no usable approval opens a new request round
\* (governance.py:901-910 -> approvals.py:183-201 request): only when the last request expired undecided or its
\* approval expired; a pending, approved or denied round is left as it is. The verdict is REFUSED (nothing else changes).
\* Model bound: a round opens only if it can expire within MaxTime (the liveness check needs it to).
GovernOpenRequest(e, k, w, n, b) ==
    LET h == <<e, k, w, n>>
        a == appr[h]
    IN
    /\ k \in HighKinds
    /\ GovRulesPass(k, w, n, b)
    /\ ~ApprovalValid(h, now, govUsed)
    /\ opened < MaxRequests
    /\ now + ApprovalTTL <= MaxTime
    /\ \/ a.round = 0
       \/ a.verdict = "NONE" /\ now >= a.reqExp
       \/ a.verdict = "APPROVED" /\ now >= a.decExp
    /\ appr' = [appr EXCEPT ![h] = [round |-> a.round + 1, reqExp |-> now + ApprovalTTL, verdict |-> "NONE", decExp |-> None]]
    /\ opened' = opened + 1
    /\ UNCHANGED <<now, stop, owned, rollout, writer, usedFiles, buckets, acts, govUsed, nextId, inbox,
                   started, answered, pre, outcome, unknown, applied, pc, cur, crashes, bad>>

\* A person (`./odys approve|deny <hash>`) or approve_high auto answers the open round inside its window
\* (approvals.py:203-237 decide): the approval expires at min(decided_at + ttl_s, the request's expires_at).
Decide(h, v) ==
    LET a == appr[h] IN
    /\ a.round > 0 /\ a.verdict = "NONE"
    /\ now < a.reqExp                     \* (requested_at <= now holds: the clock never runs backwards)
    /\ appr' = [appr EXCEPT ![h] = [a EXCEPT !.verdict = v, !.decExp = Min(now + ApprovalTTL, a.reqExp)]]
    /\ UNCHANGED <<now, stop, owned, rollout, writer, usedFiles, opened, buckets, acts, govUsed, nextId,
                   inbox, started, answered, pre, outcome, unknown, applied, pc, cur, crashes, bad>>

-----------------------------------------------------------------------------
(* The connector Engine (factory/connector/engine.py Engine._handle)       *)

KernelVars == <<now, stop, owned, rollout, appr, opened, buckets, acts, govUsed, nextId>>
OtherVars == <<writer, KernelVars>>
\* What a release changes (governance's state and the monitor), and everything else the Engine's answers leave alone.
GovVars == <<buckets, acts, govUsed, bad>>
NonGovVars == <<writer, now, stop, owned, rollout, appr, opened, nextId>>
Keep == UNCHANGED GovVars

\* governance.py Governor._release: the connector answered request r BLOCKED before EXECUTION_STARTED, so governance
\* releases its verdict: the tokens it took come back (refilled to now, plus one, at most the capacity), the approval it
\* used is no longer used by governance (the Engine consumes one only right before EXECUTION_STARTED), and its cluster
\* action no longer stands for a cooldown. The action may then be allowed and submitted again (GovernAllow, a new
\* request id: the attempt-suffixed decision_id and idempotency_key). The code releases a BLOCKED answer only (not
\* REJECTED, EXPIRED, ONE_ACTION_PER_EPISODE or RESTORATION_UNAVAILABLE) and bounds the attempts; the model may release
\* any answer given before EXECUTION_STARTED, any number of times: a superset. Releasing a started execution would be
\* a resubmission of an action that may have run: the monitor counts it against NoDuplicateExecutionAfterCrash.
Release(r) ==
    LET ab == Refill(buckets[r.kind], BucketCap(r.kind))
        gb == Refill(buckets["global"], BucketCap("global"))
    IN
    /\ buckets' = [buckets EXCEPT ![r.kind] = [tokens |-> Min(BucketCap(r.kind), ab.tokens + 1), last |-> ab.last],
                                  !["global"] = [tokens |-> Min(BucketCap("global"), gb.tokens + 1), last |-> gb.last]]
    /\ acts' = IF r.kind = "escalate" THEN acts ELSE acts \ {<<r.ns, r.w, r.issued>>}
    /\ govUsed' = govUsed \ {r.gapp}
    /\ Judge([NoDuplicateExecutionAfterCrash |-> r.id \in StartedIds])

\* The writer checks (engine.py Conflicts.checks, FACTORY_WRITER_LOCK_FREE; the Engine's assessment and the executor's
\* writer_check ask the same ones): the lock is free or, the scoped single-writer exception, its holder record names the
\* request's own episode and its target namespace (and the lock's one holder is the record's live pid: always so here).
WriterOK(holder, r) ==
    /\ (holder = NoHolder \/ holder.ep = r.ep)                 \* guard: writer-holder-episode
    /\ (holder = NoHolder \/ holder.ns = r.ns)                 \* guard: writer-holder-namespace

\* The assessment (engine.py _assess; _approval): the checks of a cluster action, with the writer lock as the Engine
\* reads it (`holder`).
Assessable(r, holder) ==
    \/ r.kind = "escalate"                                     \* an escalation is assessed on the policy only (:665-667)
    \/ /\ r.ns \in Episodes                                    \* guard: world-namespace  WORLD_NAMESPACE (:668-670)
       /\ r.ns = r.ep                                          \* guard: episode-namespace  EPISODE_NAMESPACE (:671-674)
       /\ EpisodeActions(r.ep) < 1                             \* guard: one-action-assess  ONE_ACTION_PER_EPISODE (:676-678)
       /\ WriterOK(holder, r)                                  \* guard: writer-assess  FACTORY_WRITER_LOCK_FREE (_assess)
       /\ owned[r.ns]                                          \* guard: namespace-owned  NAMESPACE_OWNED (:684-691)
       /\ (r.kind \in RolloutKinds => ~rollout[r.w])           \* guard: rollout  NO_ROLLOUT_IN_PROGRESS (:726-727)
       /\ (r.kind \in HighKinds => ApprovalValid(Hash(r), now, StartedApprovals))   \* guard: engine-approval  APPROVAL (:758-769)

\* The writer lock as the Engine may read it for r: an escalation is assessed before the conflict checks and reads none.
Read(r) == IF r.kind = "escalate" THEN {NoHolder} ELSE WriterStates

Fresh(r) == now < r.issued + RequestTTL                        \* TTL (engine.py:441-444, :492-494, :512-514)

\* The Engine answers every started execution before it takes a new request (__init__ :281; _handle :422-424).
EngineAssess(r, holder) ==
    /\ pc = "idle" /\ r \in inbox /\ r.id \notin answered
    /\ Unanswered = {}                                         \* guard: recover-first
    /\ Fresh(r) /\ Assessable(r, holder)
    /\ pc' = "assessed"
    /\ cur' = [r |-> r, papp |-> IF r.kind \in HighKinds THEN CurAppr(Hash(r)) ELSE NoAppr]
    /\ UNCHANGED <<started, answered, pre, outcome, unknown, applied, crashes, bad, usedFiles, inbox>>
    /\ UNCHANGED OtherVars

\* A request the assessment refuses (REJECTED, BLOCKED, EXPIRED): answered, never executed (_finish :575-577).
\* (A writer lock held by another run is one way to be refused: one step, whichever holder the Engine read.)
EngineRefuse(r) ==
    /\ pc = "idle" /\ r \in inbox /\ r.id \notin answered
    /\ Unanswered = {}
    /\ \E holder \in Read(r) : ~(Fresh(r) /\ Assessable(r, holder))
    /\ answered' = answered \cup {r.id}
    /\ inbox' = inbox \ {r}
    /\ (Release(r) \/ Keep)                                    \* BLOCKED: governance releases the verdict (_release)
    /\ UNCHANGED <<started, pre, outcome, unknown, applied, pc, cur, crashes, usedFiles>>
    /\ UNCHANGED NonGovVars

\* A request whose decision is answered already: DEDUPE, the stored answer, nothing runs (:425-432).
EngineDedupe(r) ==
    /\ pc = "idle" /\ r \in inbox /\ r.id \in answered
    /\ inbox' = inbox \ {r}
    /\ UNCHANGED <<started, answered, pre, outcome, unknown, applied, pc, cur, crashes, bad, usedFiles>>
    /\ UNCHANGED OtherVars

\* Right before the action (engine.py:492-524): the TTL, the STOP latch, the one-action cap again and, for a HIGH action,
\* the approval assessed (the same record, unexpired, unused), consumed once (approvals.consume, USED file O_EXCL).
PreChecks(r) ==
    /\ Fresh(r)
    /\ (r.kind = "escalate" \/ ~stop)                          \* guard: engine-stop  OPERATOR_STOP (:502-506)
    /\ (r.kind = "escalate" \/ EpisodeActions(r.ep) < 1)       \* guard: one-action-preexec  ONE_ACTION_PER_EPISODE (:507-511)
    /\ (r.kind \in HighKinds =>
          /\ ApprovalValid(Hash(r), now, StartedApprovals)    \* guard: engine-approval-recheck (:515-520)
          /\ CurAppr(Hash(r)) = cur.papp
          /\ cur.papp \notin usedFiles)                        \* guard: consume-once  approvals.consume (:521-524; approvals.py:251-267)

\* The checks pass: the approval is consumed and EXECUTION_STARTED journaled at the same instant t (engine.py:521-528).
\* (A crash between the two leaves a consumed approval and no start; a resubmission is then refused by the USED file:
\* folded into this step, it changes no invariant.) Otherwise the request is answered BLOCKED or EXPIRED.
EngineStart ==
    LET r == cur.r
        high == r.kind \in HighKinds
        a == appr[Hash(r)]
    IN
    /\ pc = "assessed"
    /\ IF PreChecks(r)
       THEN /\ pc' = "started"
            /\ usedFiles' = IF high THEN usedFiles \cup {cur.papp} ELSE usedFiles
            /\ started' = started \cup {cur}
            /\ Judge([NoHighWithoutValidApproval |-> high /\ ~(cur.papp /= NoAppr /\ cur.papp[1] = Hash(r)
                                                            /\ a.round > 0 /\ a.verdict = "APPROVED"),
                      NoApprovalReuse |-> high /\ (cur.papp \in usedFiles \/ cur.papp \in StartedApprovals),
                      NoExpiredApprovalUse |-> high /\ a.round > 0 /\ ~(now < a.decExp),
                      NoActionAfterStop |-> r.kind /= "escalate" /\ stop,
                      AtMostOneActionPerEpisode |-> r.kind /= "escalate" /\ EpisodeActions(r.ep) >= 1,
                      NoDuplicateExecutionAfterCrash |-> r.id \in StartedIds])
            /\ UNCHANGED <<answered, inbox, cur, buckets, acts, govUsed>>
       ELSE /\ pc' = "idle" /\ cur' = NoCur
            /\ answered' = answered \cup {r.id} /\ inbox' = inbox \ {r}
            /\ (Release(r) \/ Keep)                           \* BLOCKED before the start: released (_release)
            /\ UNCHANGED <<usedFiles, started>>
    /\ UNCHANGED <<pre, outcome, unknown, applied, crashes>>
    /\ UNCHANGED NonGovVars

\* An escalation: a notification record, no cluster call (executor.py:208-209, :252-264); EXECUTION, RESPONSE.
EscalateRun ==
    /\ pc = "started" /\ cur.r.kind = "escalate"
    /\ answered' = answered \cup {cur.r.id} /\ inbox' = inbox \ {cur.r}
    /\ pc' = "idle" /\ cur' = NoCur
    /\ UNCHANGED <<started, pre, outcome, unknown, applied, crashes, bad, usedFiles>>
    /\ UNCHANGED OtherVars

-----------------------------------------------------------------------------
(* The executor (factory/connector/executor.py Executor.execute :202-238) *)

\* Step 4 of ExecGuard below: `holder` is the writer lock as the executor reads it under the action lock; passing, it is
\* `writer` for the window.
ExecWriterCheck(r, holder) ==
       IF ~WriterOK(holder, r)                                 \* guard: executor-writer  FACTORY_WRITER_CHANGED (writer_check)
       THEN pc' = "idle" /\ cur' = NoCur /\ answered' = answered \cup {r.id} /\ inbox' = inbox \ {r}
            /\ pre' = pre \cup {r.id} /\ outcome' = outcome \cup {r.id} /\ UNCHANGED writer
       ELSE pc' = "checked" /\ UNCHANGED <<cur, answered, inbox, outcome>>
            /\ pre' = pre \cup {r.id}                          \* guard: pre-record-written
            /\ writer' = holder

\* The executor's guards before the action, in the code's order:
\*  1. the live namespace read (:213-219, policy.ownership_problems): an arena-* namespace that exists, is not being
\*     deleted and carries both ownership labels; otherwise ExecutorRefused before any record (recorded by the Engine,
\*     never retried, engine.py:534-535);
\*  2. PRE-INTERVENTION.json, durable and read-only, one directory per decision (os.mkdir, O_EXCL) (:220,
\*     InterventionAudit.before :148-158); a second one for the same decision refuses;
\*  3. STOP asked once more (:221-223): set, the outcome NO_ACTION is written and nothing runs;
\*  4. the writer checks asked once more (writer_check, Engine._writer_problem): a writer other than this episode's own
\*     run, or one naming another namespace, and the outcome REFUSED (FACTORY_WRITER_CHANGED) is written, nothing runs.
\* No other actor writes what they read in between, so they are one step here.
\* The executor takes the store's STOP/action lock (store.action_lock) before step 1 and holds it through the kubectl call
\* (ExecApply): pc = "checked" is the lock held. Setting STOP (store.set_stop, `odys stop`), releasing a world namespace
\* (the world teardown, arena/internal/destroy, and the guard's fallback delete) and taking the Factory writer lock
\* (arena_episode.py _acquire_lock) take the same lock, so SetStop, ReleaseNamespace and WriterAcquire are disabled while
\* it is held. A crash closes the descriptor and so releases it (Crash leaves "checked").
ExecGuard ==
    LET r == cur.r IN
    /\ pc = "started" /\ r.kind /= "escalate"
    /\ IF ~(r.ns \in Episodes /\ owned[r.ns])                  \* guard: executor-ownership
       THEN pc' = "idle" /\ cur' = NoCur /\ answered' = answered \cup {r.id} /\ inbox' = inbox \ {r}
            /\ UNCHANGED <<pre, outcome, writer>>
       ELSE IF r.id \in pre                                    \* guard: pre-record-once
       THEN pc' = "idle" /\ cur' = NoCur /\ answered' = answered \cup {r.id} /\ inbox' = inbox \ {r}
            /\ UNCHANGED <<pre, outcome, writer>>
       ELSE IF stop                                            \* guard: executor-stop
       THEN pc' = "idle" /\ cur' = NoCur /\ answered' = answered \cup {r.id} /\ inbox' = inbox \ {r}
            /\ pre' = pre \cup {r.id} /\ outcome' = outcome \cup {r.id} /\ UNCHANGED writer
       ELSE \E holder \in WriterStates : ExecWriterCheck(r, holder)
    \* Nothing the invariants judge can change between this check and the kubectl call (the lock is held): they are
    \* judged at the call itself (ExecApply).
    /\ UNCHANGED <<started, unknown, applied, crashes, usedFiles, bad>>
    /\ UNCHANGED KernelVars

\* The one kubectl call (_run), still under the action lock: the cluster changes. The monitor reads what holds at this
\* instant: STOP is judged here, at the moment of the change, because no STOP can be set between the last check and it;
\* so is the writer lock (`writer`), which no run can take between the last check and it. The window then closes.
ExecApply ==
    LET r == cur.r IN
    /\ pc = "checked"
    /\ applied' = applied \cup {r.id}
    /\ pc' = "ran"
    /\ writer' = NoHolder
    /\ Judge([NoActionAfterStop |-> stop,
              NoActionOutsideOwnedNamespace |-> ~(r.ns \in Episodes /\ r.ns = r.ep /\ owned[r.ns]),
              ModelAloneNeverActs |-> r.basis /= "RULE",
              NoDuplicateExecutionAfterCrash |-> r.id \in applied,
              EveryExecutionAudited |-> r.id \notin pre \/ r.id \notin StartedIds,
              AtMostOneActionPerEpisode |-> \E s \in started : s.r.id \in applied /\ s.r.ep = r.ep,
              NoActionUnderForeignWriter |-> writer /= NoHolder /\ (writer.ep /= r.ep \/ writer.ns /= r.ns)])
    /\ UNCHANGED <<started, answered, pre, outcome, unknown, cur, crashes, usedFiles, inbox>>
    /\ UNCHANGED KernelVars

\* INTERVENTION-OUTCOME.json bound to the pre record (:232-236, :241-250, InterventionAudit.after :160-164), then EXECUTION
\* and RESPONSE journaled (engine.py:542-560). (A crash between the outcome record and the journal is answered by the
\* recovery like any other started execution: folded into this step.)
ExecFinish ==
    /\ pc = "ran"
    /\ outcome' = outcome \cup {cur.r.id}
    /\ answered' = answered \cup {cur.r.id} /\ inbox' = inbox \ {cur.r}
    /\ pc' = "idle" /\ cur' = NoCur
    /\ UNCHANGED <<started, pre, unknown, applied, crashes, bad, usedFiles>>
    /\ UNCHANGED OtherVars

\* The Engine process dies anywhere in a request: its volatile state is gone, every file and journal entry stays.
\* Killed between the kubectl call and the outcome record, the intervention reads RESULT_UNKNOWN (executor.py:166-175).
Crash ==
    /\ pc /= "idle" /\ crashes < MaxCrashes
    /\ pc' = "idle" /\ cur' = NoCur /\ crashes' = crashes + 1
    /\ unknown' = IF pc = "ran" THEN unknown \cup {cur.r.id} ELSE unknown
    /\ writer' = NoHolder                                      \* the action lock is released: the window closes
    /\ UNCHANGED <<started, answered, pre, outcome, applied, bad, usedFiles, inbox>>
    /\ UNCHANGED KernelVars

\* A restarted Engine answers every EXECUTION_STARTED without a RESPONSE (EXECUTION_INDETERMINATE or the recovered
\* receipt) and never retries it (engine.py:281-282, :287-320).
Recover ==
    /\ pc = "idle" /\ Unanswered /= {}                         \* guard: recovery
    /\ answered' = answered \cup Unanswered
    /\ inbox' = {r \in inbox : r.id \notin Unanswered}
    /\ UNCHANGED <<started, pre, outcome, unknown, applied, pc, cur, crashes, usedFiles>>
    /\ Keep                                                    \* guard: never-release-started  an indeterminate start is never released (_release)
    /\ UNCHANGED NonGovVars

-----------------------------------------------------------------------------
(* The world                                                               *)

EngineState == <<appr, usedFiles, opened, buckets, acts, govUsed, nextId, inbox,
                 started, answered, pre, outcome, unknown, applied, pc, cur, crashes, bad>>
WorldVars == <<writer, EngineState>>

Tick == now < MaxTime /\ now' = now + 1 /\ UNCHANGED <<stop, owned, rollout>> /\ UNCHANGED WorldVars
\* The STOP latch is a file the operator creates (store.paths(...)['stop']). The operator may remove it later
\* (local_env.py:1299); the model keeps it set once set, which loses nothing the invariants judge: they read STOP at the
\* instants the code reads it.
\* Setting it takes the STOP/action lock (store.set_stop): never while the executor holds it.
SetStop == ~stop /\ pc /= "checked" /\ stop' = TRUE /\ UNCHANGED <<now, owned, rollout>> /\ UNCHANGED WorldVars       \* guard: stop-takes-action-lock
\* A world namespace stops being ODYS's (deleted, a label removed); it never becomes owned again. Its release takes the
\* STOP/action lock (arena/internal/destroy Destroy, the guard's delete_planned_namespace): never while the executor holds it.
ReleaseNamespace(e) == owned[e] /\ pc /= "checked" /\ owned' = [owned EXCEPT ![e] = FALSE] /\ UNCHANGED <<now, stop, rollout>> /\ UNCHANGED WorldVars       \* guard: release-takes-action-lock
\* A rollout begins on a workload (its end is not modelled: it only re-enables what the start state enables).
StartRollout(w) == ~rollout[w] /\ rollout' = [rollout EXCEPT ![w] = TRUE] /\ UNCHANGED <<now, stop, owned>> /\ UNCHANGED WorldVars
\* The Factory writer lock inside the executor's window (outside it, each read already sees any holder: see Holders).
\* A run takes the lock inside the STOP/action lock (arena_episode.py _acquire_lock): never while the executor holds it,
\* so as checked this step is never enabled; it states the guard its mutant removes. A run drops the lock without the
\* action lock (_release_lock), so it may do so inside the window.
WriterAcquire(h) ==
    /\ pc = "checked" /\ writer = NoHolder
    /\ pc /= "checked"                                         \* guard: acquire-takes-action-lock
    /\ writer' = h /\ UNCHANGED <<now, stop, owned, rollout>> /\ UNCHANGED EngineState
WriterRelease ==
    /\ pc = "checked" /\ writer /= NoHolder
    /\ writer' = NoHolder /\ UNCHANGED <<now, stop, owned, rollout>> /\ UNCHANGED EngineState

Next ==
    \/ \E e \in Episodes, k \in Kinds, w \in Workloads :
           \E n \in RequestNamespaces(e, k), b \in Bases(k) : GovernAllow(e, k, w, n, b) \/ GovernOpenRequest(e, k, w, n, b)
    \/ \E h \in Hashes, v \in {"APPROVED", "DENIED"} : Decide(h, v)
    \/ \E r \in inbox : (\E h \in Read(r) : EngineAssess(r, h)) \/ EngineRefuse(r) \/ EngineDedupe(r)
    \/ EngineStart \/ EscalateRun \/ ExecGuard \/ ExecApply \/ ExecFinish
    \/ Crash \/ Recover
    \/ Tick \/ SetStop \/ (\E e \in Episodes : ReleaseNamespace(e)) \/ (\E w \in Workloads : StartRollout(w))
    \/ (\E h \in Holders : WriterAcquire(h)) \/ WriterRelease

Spec == Init /\ [][Next]_vars /\ WF_vars(Tick)

-----------------------------------------------------------------------------
(* Invariants                                                              *)

TypeOK ==
    /\ now \in 0..MaxTime /\ stop \in BOOLEAN
    /\ pc \in {"idle", "assessed", "started", "checked", "ran"}
    /\ writer \in WriterStates /\ (pc /= "checked" => writer = NoHolder)   \* the lock is state only inside the window
    /\ nextId \in 1..(MaxDecisions + 1) /\ crashes \in 0..MaxCrashes
    /\ bad \subseteq Invariants

\* A HIGH action is ALLOWED and begins only on an APPROVED decision of its own decision hash.
NoHighWithoutValidApproval == "NoHighWithoutValidApproval" \notin bad
\* One approval, one use: by one ALLOWED verdict and by one execution, which consumes it once.
NoApprovalReuse == "NoApprovalReuse" \notin bad
\* An approval is used only before it expires.
NoExpiredApprovalUse == "NoExpiredApprovalUse" \notin bad
BudgetNeverNegative == \A b \in Buckets : buckets[b].tokens >= 0
\* Two ALLOWED cluster actions on one target are at least that action's cooldown apart; any two, the global one.
CooldownRespected == "CooldownRespected" \notin bad
\* At most one cluster action begins, and runs, per episode.
AtMostOneActionPerEpisode == "AtMostOneActionPerEpisode" \notin bad /\ \A e \in Episodes : EpisodeActions(e) <= 1
\* No action begins while the latch is set, and no cluster change happens while it is set (judged at the kubectl call).
NoActionAfterStop == "NoActionAfterStop" \notin bad
\* A cluster action runs only in its episode's world namespace, owned by ODYS at the moment of the kubectl call.
NoActionOutsideOwnedNamespace == "NoActionOutsideOwnedNamespace" \notin bad
\* A model stream is never the basis of an action on its own (MODEL_LEVEL_CAP = ADVISE).
ModelAloneNeverActs == "ModelAloneNeverActs" \notin bad
\* A decision's execution is started, and applied, at most once, whatever crashed.
NoDuplicateExecutionAfterCrash == "NoDuplicateExecutionAfterCrash" \notin bad
\* Every applied action was journaled as started and has its write-once pre record; it has its outcome record unless
\* the Engine died between the action and that record (RESULT_UNKNOWN) or is writing it now. No outcome without a pre.
EveryExecutionAudited ==
    /\ "EveryExecutionAudited" \notin bad
    /\ outcome \subseteq pre
    /\ applied \subseteq pre \cap StartedIds
    /\ \A id \in applied : id \in outcome \/ id \in unknown \/ (pc = "ran" /\ cur.r.id = id)
\* The scoped single-writer exception: no cluster change happens while the Factory store's writer lock is held by
\* another episode's run, or outside the namespace its holder record names (judged at the kubectl call).
NoActionUnderForeignWriter == "NoActionUnderForeignWriter" \notin bad

-----------------------------------------------------------------------------
(* Liveness: under a clock that keeps moving, every pending approval is    *)
(* eventually approved, denied or expired.                                 *)

Pending(h) == appr[h].round > 0 /\ appr[h].verdict = "NONE" /\ now < appr[h].reqExp
ApprovalEventuallyResolved == \A h \in Hashes : [](Pending(h) => <>(~Pending(h)))

\* Episodes and workloads are interchangeable: the safety-only runs check one state per permutation (TLC SYMMETRY).
\* The liveness run uses no symmetry.
Symmetry == Permutations(Episodes) \cup Permutations(Workloads)

=============================================================================
