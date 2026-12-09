//! `apply`: the only state transition. Folds one written record into the state.

use super::buckets::{config_of, refill};
use super::codec::{reasons_from_wire, request_from_record, target_json};
use super::state::{
    ActionEntry, ApprovalEntry, ExecutionEntry, OutcomeEntry, RuntimeFreeze, StartFact, State,
    Step, StopLatch, phase_of,
};
use super::{ApplyError, BucketState};
use crate::action::{ActionName, TargetKey};
use crate::policy::Policy;
use crate::principal::Principal;
use crate::reason::{Decision, Mode, Reason, ReasonCode as C, Status};
use crate::resource::ApprovalState;
use guard_audit::payload as p;
use guard_audit::{Record, RecordType, UnixMillis};
use serde_json::json;
use std::sync::Arc;

fn bad(seq: u64, problem: impl Into<String>) -> ApplyError {
    ApplyError::Bad {
        seq,
        problem: problem.into(),
    }
}

fn payload<T: serde::de::DeserializeOwned>(r: &Record) -> Result<T, ApplyError> {
    r.payload::<T>()
        .map_err(|e| bad(r.seq, format!("{}: unreadable data: {e}", r.ty.as_str())))
}

fn parse_decision(s: &str) -> Option<Decision> {
    serde_json::from_value(json!(s)).ok()
}

/// Whether this decision record may decide a pending approval (the rules of DESIGN.md section 6,
/// judged again at apply so that a forged or replayed decision grants nothing). The hash binds an
/// approval only: a denial may carry no hash (API.md section 11).
fn grantable(e: &ActionEntry, d: &p::ApprovalDecided, at: UnixMillis) -> bool {
    let op_ok = Principal::parse(&d.by).is_ok_and(|op| op.is_operator());
    let pending = e.step == Step::AwaitingApproval
        && e.approval
            .as_ref()
            .is_some_and(|a| a.state == ApprovalState::Pending && at < a.expires_at);
    let hash_ok = !d.approved || d.shown_hash == e.action_hash;
    op_ok && d.by != e.principal && hash_ok && pending
}

pub(super) fn apply(st: &mut State, r: &Record, dead_marker: bool) -> Result<(), ApplyError> {
    if st.chain_id.is_empty() && r.ty != RecordType::Genesis {
        return Err(bad(r.seq, "the log does not begin with genesis"));
    }
    if r.ty.is_anchored() {
        st.anchored.insert(r.seq, r.ty);
    }
    st.high_ts = st.high_ts.max(r.ts);
    st.head = Some(r.head());
    let ts = r.ts;
    let void = st.is_void(r.seq);

    match r.ty {
        RecordType::Genesis => {
            if !st.chain_id.is_empty() {
                return Err(bad(r.seq, "a second genesis"));
            }
            let g: p::Genesis = payload(r)?;
            st.chain_id = g.chain_id;
            st.cluster_uid = g.cluster_uid;
        }
        RecordType::Startup
        | RecordType::Recovered
        | RecordType::PolicyRejected
        | RecordType::RequestRejected
        | RecordType::Anchor => {}
        RecordType::PolicyLoaded => {
            let pl: p::PolicyLoaded = payload(r)?;
            let policy: Policy = serde_json::from_value(pl.policy)
                .map_err(|e| bad(r.seq, format!("policy_loaded: unreadable policy: {e}")))?;
            // A reload clamps every level to the new capacity and never raises one.
            for (id, b) in st.buckets.iter_mut() {
                if let Some(cfg) = config_of(&policy, id) {
                    b.level = b.level.min(cfg.capacity);
                }
            }
            st.policy_sha256 = pl.sha256;
            st.mode_floor = pl
                .mode_floor
                .as_deref()
                .and_then(Mode::parse)
                .unwrap_or(Mode::Enforce);
            st.policy = Some(Arc::new(policy));
        }
        RecordType::Unconfirmed => {
            let u: p::Unconfirmed = payload(r)?;
            // A marker that names nothing it could void is read and changes nothing.
            let named = st.anchored.get(&u.seq).copied();
            if !dead_marker && super::marker_counts(r.seq, u.seq, named, None) {
                unconfirm(st, u.seq);
            }
        }
        RecordType::StateReset => {
            let sr: p::StateReset = payload(r)?;
            for e in st.actions.values_mut() {
                if let Some(a) = e.approval.as_mut()
                    && !a.consumed
                    && matches!(a.state, ApprovalState::Pending | ApprovalState::Approved)
                    && e.step != Step::Closed
                {
                    a.state = ApprovalState::Voided;
                }
            }
            st.stop = Some(StopLatch {
                by: sr.by,
                since: ts,
            });
        }
        RecordType::StopSet => {
            let s: p::StopSet = payload(r)?;
            // A restriction: honoured whether or not it was confirmed.
            if st.stop.is_none() {
                st.stop = Some(StopLatch {
                    by: s.by,
                    since: ts,
                });
            }
        }
        RecordType::StopCleared => {
            let _: p::StopCleared = payload(r)?;
            if void {
                // What the live path holds after `unconfirmed` reverted this clear.
                if st.stop.is_some() {
                    st.stop_cleared_from = None;
                }
            } else if let Some(l) = st.stop.take() {
                st.stop_cleared_from = Some((r.seq, l));
            }
        }
        RecordType::FreezeSet => {
            let f: p::FreezeSet = payload(r)?;
            // One run-time freeze at a time; a second one can only extend it.
            let until = match &st.runtime_freeze {
                Some(cur) => cur.until.max(f.until),
                None => f.until,
            };
            st.runtime_freeze = Some(RuntimeFreeze { by: f.by, until });
        }
        RecordType::FreezeCleared => {
            let _: p::FreezeCleared = payload(r)?;
            if void {
                if st.runtime_freeze.is_some() {
                    st.freeze_cleared_from = None;
                }
            } else if let Some(f) = st.runtime_freeze.take() {
                st.freeze_cleared_from = Some((r.seq, f));
            }
        }
        RecordType::RequestReceived => apply_received(st, r)?,
        RecordType::Read => apply_read(st, r)?,
        RecordType::Decision
        | RecordType::ApprovalRequested
        | RecordType::ApprovalDecided
        | RecordType::ApprovalExpired
        | RecordType::ExecutionStarted
        | RecordType::ExecutionResult
        | RecordType::Outcome => apply_action(st, r, void)?,
    }
    Ok(())
}

/// Void the grant of record `seq` (an `unconfirmed` record names it). If it was already applied as a
/// grant, undo it.
fn unconfirm(st: &mut State, seq: u64) {
    st.void_seqs.insert(seq);
    st.pending_unconfirmed.remove(&seq);
    for e in st.actions.values_mut() {
        if let Some(a) = e.approval.as_mut()
            && a.decided_seq == Some(seq)
            && a.state == ApprovalState::Approved
            && !a.consumed
        {
            a.state = ApprovalState::Pending;
            a.decided_at = None;
            a.decided_by = None;
            a.decided_seq = None;
            if e.step == Step::Approved {
                e.step = Step::AwaitingApproval;
                e.phase = phase_of(e.step);
            }
        }
        if let Some(x) = e.execution.as_mut()
            && x.started_seq == seq
        {
            x.confirmed = false;
        }
    }
    if let Some((s, l)) = st.stop_cleared_from.take() {
        if s == seq {
            if st.stop.is_none() {
                st.stop = Some(l);
            }
        } else {
            st.stop_cleared_from = Some((s, l));
        }
    }
    if let Some((s, f)) = st.freeze_cleared_from.take() {
        if s == seq {
            if st.runtime_freeze.is_none() {
                st.runtime_freeze = Some(f);
            }
        } else {
            st.freeze_cleared_from = Some((s, f));
        }
    }
}

fn apply_received(st: &mut State, r: &Record) -> Result<(), ApplyError> {
    let id = r
        .action_id
        .clone()
        .ok_or_else(|| bad(r.seq, "request_received without an action id"))?;
    if st.actions.contains_key(&id) {
        return Err(bad(r.seq, format!("action {id} received twice")));
    }
    let rr: p::RequestReceived = payload(r)?;
    let req = request_from_record(&rr)
        .ok_or_else(|| bad(r.seq, "request_received cannot be read as a request"))?;
    let mode = Mode::parse(&rr.mode).ok_or_else(|| bad(r.seq, "unknown mode"))?;
    if let Some(d) = &rr.idem_digest {
        st.idempotency
            .insert(d.clone(), (id.clone(), rr.action_hash.clone()));
    }
    // An original is linked to a compensation only where Guard itself writes one: it is waiting for its
    // compensation and names none yet. Any other request that claims to compensate it (a record
    // appended by hand) stays an unlinked request, which recovery closes and the commit refuses.
    if let Some(orig) = &rr.compensates
        && let Some(o) = st.actions.get_mut(orig)
        && o.step == Step::Compensating
        && o.compensation_id.is_none()
    {
        o.compensation_id = Some(id.clone());
    }
    let entry = ActionEntry {
        id: id.clone(),
        principal: rr.principal.clone(),
        action: rr.action.clone(),
        target: target_json(rr.target.as_ref()),
        params: rr.params.clone(),
        decision_ref: rr.decision_ref.clone(),
        action_hash: rr.action_hash.clone(),
        mode,
        dry_run: rr.dry_run,
        received_at: r.ts,
        updated_at: r.ts,
        decision: None,
        status: None,
        phase: phase_of(Step::Received),
        step: Step::Received,
        reasons: vec![],
        retry_after_seconds: None,
        target_key: None,
        approval: None,
        execution: None,
        outcome: None,
        compensation_id: None,
        compensates: rr.compensates.clone(),
        compensation_deadline: None,
        request: r.data.clone(),
        req: Some(req),
        audit_ref: Some(r.head()),
        result: None,
        read: false,
    };
    st.actions.insert(id, entry);
    Ok(())
}

fn apply_read(st: &mut State, r: &Record) -> Result<(), ApplyError> {
    let id = r
        .action_id
        .clone()
        .ok_or_else(|| bad(r.seq, "read without an action id"))?;
    if st.actions.contains_key(&id) {
        return Err(bad(r.seq, format!("action {id} recorded twice")));
    }
    let rd: p::Read = payload(r)?;
    let executed = rd.status == "executed";
    let target = target_json(rd.target.as_ref());
    let principal =
        Principal::parse(&rd.principal).map_err(|_| bad(r.seq, "read: unreadable principal"))?;
    let params = json!({});
    let hash = crate::request::action_hash(
        &st.cluster_uid,
        &rd.action,
        target.as_ref(),
        &params,
        &principal,
    );
    let reasons = if executed {
        vec![Reason::new(C::AutoTier, format!("{} is a read", rd.action))]
    } else {
        let mut rs = reasons_from_wire(&rd.reasons).unwrap_or_default();
        if rs.is_empty() {
            rs.push(Reason::new(C::ActionNotPermitted, "the read was refused"));
        }
        rs
    };
    let entry = ActionEntry {
        id: id.clone(),
        principal: rd.principal.clone(),
        action: rd.action.clone(),
        target,
        params,
        decision_ref: None,
        action_hash: hash,
        mode: Mode::Enforce,
        dry_run: false,
        received_at: r.ts,
        updated_at: r.ts,
        decision: Some(if executed {
            Decision::Allow
        } else {
            Decision::Deny
        }),
        status: Some(if executed {
            Status::Executed
        } else {
            Status::Denied
        }),
        phase: phase_of(Step::Closed),
        step: Step::Closed,
        reasons,
        retry_after_seconds: None,
        target_key: None,
        approval: None,
        execution: None,
        outcome: None,
        compensation_id: None,
        compensates: None,
        compensation_deadline: None,
        request: r.data.clone(),
        req: None,
        audit_ref: Some(r.head()),
        result: None,
        read: true,
    };
    st.actions.insert(id, entry);
    Ok(())
}

/// Close an action; a compensation that closes also closes its original.
fn close(st: &mut State, id: &str, status: Option<Status>) {
    let comp_of = if let Some(e) = st.actions.get_mut(id) {
        e.step = Step::Closed;
        e.phase = phase_of(Step::Closed);
        if status.is_some() {
            e.status = status;
        }
        e.compensates.clone()
    } else {
        None
    };
    if let Some(orig) = comp_of
        && let Some(o) = st.actions.get_mut(&orig)
        && o.step == Step::Compensating
    {
        o.step = Step::Closed;
        o.phase = phase_of(Step::Closed);
    }
}

fn set_step(e: &mut ActionEntry, step: Step) {
    e.step = step;
    e.phase = phase_of(step);
}

fn apply_action(st: &mut State, r: &Record, void: bool) -> Result<(), ApplyError> {
    let id = r
        .action_id
        .clone()
        .ok_or_else(|| bad(r.seq, format!("{} without an action id", r.ty.as_str())))?;
    if !st.actions.contains_key(&id) {
        return Err(bad(
            r.seq,
            format!("{}: unknown action {id}", r.ty.as_str()),
        ));
    }
    let ts = r.ts;
    // Bookkeeping common to every record about an action.
    if let Some(e) = st.actions.get_mut(&id) {
        e.audit_ref = Some(r.head());
        e.updated_at = e.updated_at.max(ts);
    }
    match r.ty {
        RecordType::Decision => {
            let d: p::Decision = payload(r)?;
            let reasons = reasons_from_wire(&d.reasons)
                .ok_or_else(|| bad(r.seq, "decision: unknown reason code"))?;
            let decision = parse_decision(&d.decision)
                .ok_or_else(|| bad(r.seq, "decision: unknown decision"))?;
            let mode = Mode::parse(&d.mode).ok_or_else(|| bad(r.seq, "decision: unknown mode"))?;
            let closes = match d.closes_as.as_deref() {
                None => None,
                Some("denied") => Some(Status::Denied),
                Some("blocked") => Some(Status::Blocked),
                Some(other) => return Err(bad(r.seq, format!("decision: closes as {other}"))),
            };
            let Some(e) = st.actions.get_mut(&id) else {
                return Ok(());
            };
            if e.step == Step::Closed {
                return Ok(());
            }
            // Once a confirmed `execution_started` is written, only the execution's own result
            // closes the action: a closing decision must not drop the hold on a target whose
            // mutation is on the wire. (A void start sent nothing; start-up closes it this way.)
            if closes.is_some()
                && e.step == Step::Executing
                && e.execution.as_ref().is_some_and(|x| x.confirmed)
            {
                return Ok(());
            }
            if d.stage == "submit" {
                e.decision = Some(decision);
                e.mode = mode;
                e.target_key = d.target_key.clone().map(TargetKey);
            } else if e.target_key.is_none() {
                e.target_key = d.target_key.clone().map(TargetKey);
            }
            e.reasons = reasons;
            e.retry_after_seconds = d.retry_after_seconds;
            match closes {
                Some(status) => close(st, &id, Some(status)),
                None if d.stage == "submit"
                    && decision == Decision::Allow
                    && mode == Mode::Enforce =>
                {
                    set_step(e, Step::Allowed)
                }
                None => {}
            }
        }
        RecordType::ApprovalRequested => {
            let a: p::ApprovalRequested = payload(r)?;
            let Some(e) = st.actions.get_mut(&id) else {
                return Ok(());
            };
            if e.step != Step::Received {
                return Ok(());
            }
            e.target_key = Some(TargetKey(a.target_key.clone()));
            e.approval = Some(ApprovalEntry {
                requested_at: a.requested_at,
                expires_at: a.expires_at,
                pins: a.pins,
                why: a.why,
                state: ApprovalState::Pending,
                decided_at: None,
                decided_by: None,
                decided_seq: None,
                consumed: false,
            });
            e.status = Some(Status::PendingApproval);
            set_step(e, Step::AwaitingApproval);
        }
        RecordType::ApprovalDecided => {
            let d: p::ApprovalDecided = payload(r)?;
            let Some(e) = st.actions.get_mut(&id) else {
                return Ok(());
            };
            if !grantable(e, &d, ts) {
                // A forged, replayed, late or self-given decision grants nothing. A denial by anyone
                // other than an operator is ignored too: only an operator decides.
                return Ok(());
            }
            if d.approved {
                if void {
                    return Ok(());
                }
                if let Some(a) = e.approval.as_mut() {
                    a.state = ApprovalState::Approved;
                    a.decided_at = Some(ts);
                    a.decided_by = Some(d.by.clone());
                    a.decided_seq = Some(r.seq);
                }
                set_step(e, Step::Approved);
            } else {
                if let Some(a) = e.approval.as_mut() {
                    a.state = ApprovalState::Denied;
                    a.decided_at = Some(ts);
                    a.decided_by = Some(d.by.clone());
                    a.decided_seq = Some(r.seq);
                }
                e.reasons = vec![
                    Reason::new(C::ApprovalDenied, format!("{} denied the request", d.by))
                        .detail(json!({"by": d.by})),
                ];
                close(st, &id, Some(Status::Denied));
            }
        }
        RecordType::ApprovalExpired => {
            let x: p::ApprovalExpired = payload(r)?;
            let Some(e) = st.actions.get_mut(&id) else {
                return Ok(());
            };
            let expirable = matches!(e.step, Step::AwaitingApproval | Step::Approved)
                && e.approval.as_ref().is_some_and(|a| !a.consumed);
            if !expirable {
                return Ok(());
            }
            if let Some(a) = e.approval.as_mut() {
                a.state = ApprovalState::Expired;
            }
            e.reasons = vec![
                Reason::new(
                    C::ApprovalExpired,
                    "nobody decided before the approval expired",
                )
                .detail(json!({"expires_at": x.expires_at.to_rfc3339_secs()})),
            ];
            close(st, &id, Some(Status::Blocked));
        }
        RecordType::ExecutionStarted => apply_started(st, r, &id, void)?,
        RecordType::ExecutionResult => {
            let x: p::ExecutionResult = payload(r)?;
            let Some(e) = st.actions.get_mut(&id) else {
                return Ok(());
            };
            if e.step != Step::Executing {
                return Ok(());
            }
            let watched = x.status == "executed"
                || matches!(
                    x.code.as_deref(),
                    Some("execution_timeout") | Some("execution_indeterminate")
                );
            // Nothing was sent for a void start, so it has no result that could be watched: the
            // only one Guard writes for it is the failure that says its anchor write failed. A
            // record that claims more (appended to the volume, or left by an anchor that was put
            // back) is not applied; start-up closes the action as never sent.
            if watched && e.execution.as_ref().is_none_or(|ex| !ex.confirmed) {
                return Ok(());
            }
            let status = if x.status == "executed" {
                Status::Executed
            } else {
                Status::Failed
            };
            if status == Status::Failed {
                let code = x
                    .code
                    .as_deref()
                    .and_then(|c| serde_json::from_value::<C>(json!(c)).ok())
                    .unwrap_or(C::ExecutionIndeterminate);
                let mut reason = Reason::new(code, "the execution did not complete");
                if let Some(d) = &x.detail {
                    reason = reason.detail(d.clone());
                }
                e.reasons = vec![reason];
            }
            e.status = Some(status);
            if let Some(ex) = e.execution.as_mut() {
                ex.window_ends_at = ts.saturating_add(ex.outcome_window);
                ex.result = Some(x);
            }
            if watched {
                set_step(e, Step::Verifying);
            } else {
                close(st, &id, None);
            }
        }
        RecordType::Outcome => {
            let o: p::Outcome = payload(r)?;
            let Some(e) = st.actions.get_mut(&id) else {
                return Ok(());
            };
            if e.step != Step::Verifying {
                return Ok(());
            }
            // An outcome belongs to a change that was sent: never to a void start.
            if e.execution.as_ref().is_none_or(|ex| !ex.confirmed) {
                return Ok(());
            }
            e.outcome = Some(OutcomeEntry {
                verdict: o.verdict.clone(),
                after: o.after.clone(),
                at: ts,
            });
            let compensate = o.verdict == "worsened"
                && e.compensates.is_none()
                && e.execution.as_ref().is_some_and(|x| x.compensate)
                && ActionName::parse(&e.action).is_some_and(|a| a.compensation().is_some());
            if compensate {
                let window = e
                    .execution
                    .as_ref()
                    .map(|x| x.outcome_window)
                    .unwrap_or_default();
                e.compensation_deadline = Some(ts.saturating_add(window));
                set_step(e, Step::Compensating);
            } else {
                close(st, &id, None);
            }
        }
        _ => {}
    }
    Ok(())
}

fn apply_started(st: &mut State, r: &Record, id: &str, void: bool) -> Result<(), ApplyError> {
    let x: p::ExecutionStarted = payload(r)?;
    let ts = r.ts;
    // Consumption is final: the debits and the cooldown stand whatever happens next (also when the
    // start is void: then nothing was sent, but the debit was taken).
    //
    // A void start is not trusted for more than that. Its record may have been appended to the
    // volume, so the capacity, the interval and the level it names are not used: each bucket it
    // names that the policy knows loses one token against the policy's own numbers, and no level
    // is ever raised by it.
    if void {
        let policy = st.policy.clone();
        for d in &x.debits {
            // No refill here: the interval would be the policy's, and `policy_loaded` is not a
            // type the anchor covers. A bucket with a level loses one token and its refill clock
            // starts again at this record; one never debited stands at capacity less one.
            let (level, last) = match st.buckets.get(&d.bucket) {
                Some(b) => (b.level, b.last.max(ts)),
                None => match policy.as_deref().and_then(|p| config_of(p, &d.bucket)) {
                    Some(cfg) => (cfg.capacity.max(0), ts),
                    None => continue,
                },
            };
            st.buckets.insert(
                d.bucket.clone(),
                BucketState {
                    level: level.saturating_sub(1).max(0),
                    last,
                },
            );
        }
    }
    for d in x.debits.iter().filter(|_| !void) {
        let cur = st.buckets.get(&d.bucket).copied().unwrap_or(BucketState {
            level: d.capacity,
            last: ts,
        });
        let b = refill(cur, d.capacity, d.refill_every, ts);
        if b.level != d.level_before {
            return Err(bad(
                r.seq,
                format!(
                    "debit of {}: level {} recorded, {} computed",
                    d.bucket, d.level_before, b.level
                ),
            ));
        }
        if b.level < 1 {
            return Err(bad(r.seq, format!("debit of an empty bucket {}", d.bucket)));
        }
        st.buckets.insert(
            d.bucket.clone(),
            BucketState {
                level: b.level - 1,
                last: b.last,
            },
        );
    }
    let compensation = x.compensates.is_some();
    st.starts.push(StartFact {
        at: ts,
        action_id: id.to_string(),
        action: x.action.clone(),
        target_key: TargetKey(x.target_key.clone()),
        namespace: x.namespace.clone(),
        target_cooldown: x
            .cooldown
            .as_ref()
            .map(|c| c.target_cooldown)
            .unwrap_or_default(),
        pods_affected: x.pods_affected,
        compensation,
    });
    let Some(e) = st.actions.get_mut(id) else {
        return Ok(());
    };
    // A void start for an action that already has its execution, or is closed, is not Guard's:
    // its restriction side stands (above) and the action is left as it is.
    if void && (e.execution.is_some() || e.step == Step::Closed) {
        return Ok(());
    }
    if let Some(use_) = &x.approval
        && let Some(a) = e.approval.as_mut()
        && a.decided_seq == Some(use_.decided_seq)
    {
        a.consumed = true;
    }
    e.target_key = Some(TargetKey(x.target_key.clone()));
    e.execution = Some(ExecutionEntry {
        started_seq: r.seq,
        started_at: ts,
        mutation: x.mutation.clone(),
        pins: x.pins.clone(),
        before: x.before.clone(),
        outcome_window: x.outcome_window,
        window_ends_at: ts.saturating_add(x.outcome_window),
        compensate: x.compensate,
        confirmed: !void,
        result: None,
    });
    if let Some(use_) = &x.approval {
        e.reasons = vec![
            Reason::new(C::Approved, format!("approved by {}", use_.by))
                .detail(json!({"by": use_.by})),
        ];
    } else if compensation {
        e.reasons = vec![Reason::new(
            C::AutoTier,
            "a compensation, authorised with the action it undoes",
        )];
    } else {
        e.reasons = vec![Reason::new(
            C::AutoTier,
            format!("{} is tier auto", x.action),
        )];
    }
    set_step(e, Step::Executing);
    if let Some(orig) = &x.compensates
        && let Some(o) = st.actions.get_mut(orig)
    {
        // Nothing was sent for a void start: the original is linked to it and not called compensated.
        if !void && !o.reasons.iter().any(|r| r.code == C::Compensated) {
            o.reasons.push(
                Reason::new(
                    C::Compensated,
                    "the outcome was worsened and the compensation ran",
                )
                .detail(json!({"action_id": id})),
            );
        }
        o.compensation_id = Some(id.to_string());
    }
    Ok(())
}
