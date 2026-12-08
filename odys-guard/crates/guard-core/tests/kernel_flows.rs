//! Approvals refused, grants whose anchor failed, start-up recovery, compensation, reads and the views.
#![allow(clippy::unwrap_used, clippy::expect_used)]

mod kernel_support;
use kernel_support::*;

use guard_audit::RecordType;
use guard_core::action::ActionName;
use guard_core::kernel::{Committed, DecideRefusal, Evaluated, Kernel, ListFilter, Received};
use guard_core::mutation::ExecResult;
use guard_core::principal::Principal;
use guard_core::reason::{ReasonCode as C, Status};
use guard_core::request::Params;
use guard_core::resource::{ApprovalState, CompensationState, VerdictView};
use guard_core::snapshot::StopRead;
use guard_core::verdict::Verdict;

fn pending_rollback(s: &mut Shell) -> String {
    let id = s.submit(&rollback("checkout", T0), &sick("checkout", T0));
    assert_eq!(s.status(&id), Some(Status::PendingApproval));
    id
}

// ---- decisions ----

#[test]
fn decisions_that_are_refused_are_recorded_and_change_nothing() {
    let mut s = Shell::new(policy());
    let id = pending_rollback(&mut s);
    let snap = sick("checkout", T0);
    assert_eq!(
        s.decide(&id, &agent(), true, &snap),
        Err(DecideRefusal::NotOperator)
    );
    assert_eq!(
        s.decide_hash(&id, &operator(), true, "sha256:00", &snap),
        Err(DecideRefusal::HashMismatch)
    );
    assert_eq!(
        s.decide("act_nope", &operator(), true, &snap),
        Err(DecideRefusal::NotFound)
    );
    assert_eq!(s.status(&id), Some(Status::PendingApproval));
    let rejected = s
        .log
        .iter()
        .filter(|r| r.ty == RecordType::RequestRejected)
        .count();
    assert_eq!(rejected, 3);
    // Approved once; a second decision (a replay) is refused.
    assert_eq!(s.decide(&id, &operator(), true, &snap), Ok(true));
    assert_eq!(
        s.decide(&id, &Principal::Operator("bob".into()), true, &snap),
        Err(DecideRefusal::NotPending)
    );
    assert_eq!(s.status(&id), Some(Status::Executed));
    s.assert_replay_matches();
}

#[test]
fn the_requester_never_approves_its_own_request() {
    let mut s = Shell::new(policy());
    let mut req = rollback("checkout", T0);
    req.principal = operator();
    let id = s.submit(&req, &sick("checkout", T0));
    assert_eq!(
        s.decide(&id, &operator(), true, &sick("checkout", T0)),
        Err(DecideRefusal::SelfApproval)
    );
}

#[test]
fn a_forged_decision_record_grants_nothing() {
    let mut s = Shell::new(policy());
    let id = pending_rollback(&mut s);
    // A well-formed approval by the requester itself, written past `decide`.
    let mut b =
        s.k.decide(
            &id,
            &operator(),
            true,
            &s.resource(&id).action_hash,
            None,
            s.now,
        )
        .unwrap();
    b.data["by"] = serde_json::json!("agent:bot");
    s.write(b);
    assert_eq!(s.status(&id), Some(Status::PendingApproval));
    s.assert_replay_matches();
}

#[test]
fn a_denial_needs_no_hash() {
    let mut s = Shell::new(policy());
    let id = pending_rollback(&mut s);
    assert_eq!(
        s.decide_hash(&id, &operator(), false, "", &sick("checkout", T0)),
        Ok(false)
    );
    assert_eq!(s.status(&id), Some(Status::Denied));
    assert_eq!(s.codes(&id), vec![C::ApprovalDenied]);
    s.assert_replay_matches();
}

// ---- grants whose anchor failed ----

#[test]
fn an_unconfirmed_approval_grants_nothing() {
    let mut s = Shell::new(policy());
    let id = pending_rollback(&mut s);
    s.fail_next_anchor = true;
    assert_eq!(
        s.decide(&id, &operator(), true, &sick("checkout", T0)),
        Ok(false)
    );
    let r = s.resource(&id);
    assert_eq!(r.status, Status::PendingApproval);
    assert_eq!(r.approval.unwrap().state, ApprovalState::Pending);
    // A commit attempt is refused: nothing was granted.
    assert!(!matches!(
        s.k.commit(&id, &sick("checkout", T0), StopRead::Absent, &s.ctx()),
        Committed::Start { .. }
    ));
    s.assert_replay_matches();
    // It can be approved again, and then executes.
    assert_eq!(
        s.decide(&id, &operator(), true, &sick("checkout", T0)),
        Ok(true)
    );
    s.assert_replay_matches();
}

#[test]
fn replay_past_the_anchor_voids_grants_and_honours_restrictions() {
    let mut s = Shell::new(policy());
    let id = pending_rollback(&mut s);
    let anchored = s.log.last().unwrap().seq;
    let hash = s.resource(&id).action_hash;
    let b =
        s.k.decide(&id, &operator(), true, &hash, None, s.now)
            .unwrap();
    s.write(b);
    let b = s.k.stop_set(&operator(), None, s.now);
    s.write(b);
    let k = Kernel::replay(&s.log, Some(anchored)).unwrap();
    // The approval is void; the STOP stands.
    assert!(k.state().stop.is_some());
    let plan = k.recover(s.now);
    assert!(plan.commit_once.is_empty());
    assert!(plan.records.iter().any(|r| r.ty == RecordType::Unconfirmed));
    // With everything anchored, the approved action is committed once.
    let k = Kernel::replay(&s.log, Some(s.log.last().unwrap().seq)).unwrap();
    assert_eq!(k.recover(s.now).commit_once, vec![id]);
}

// ---- recovery ----

#[test]
fn recovery_plans_each_interrupted_step() {
    let mut s = Shell::new(policy());
    // Received, never judged.
    let received = s.new_id();
    let Received::Record(b) = s.k.receive(&received, &restart("a", T0), None, s.now) else {
        panic!()
    };
    s.write(*b);
    // Started, no result.
    let mut p = policy();
    p.cooldowns.namespace = guard_audit::Dur::ZERO;
    s.load(&p);
    let started = s.new_id();
    let Received::Record(b) = s.k.receive(&started, &restart("b", T0), None, s.now) else {
        panic!()
    };
    s.write(*b);
    let snap = sick("b", T0);
    let Evaluated::Commit(b) =
        s.k.evaluate(&started, Some(&snap), StopRead::Absent, &s.ctx())
    else {
        panic!()
    };
    s.write(*b);
    let Committed::Start { record, .. } = s.k.commit(&started, &snap, StopRead::Absent, &s.ctx())
    else {
        panic!()
    };
    s.write(*record);
    // Executed, watching.
    let watching = s.submit(&restart("c", T0), &sick("c", T0));
    let plan = s.k.recover(s.now);
    assert_eq!(plan.indeterminate, vec![started.clone()]);
    assert_eq!(plan.resume_watch, vec![watching.clone()]);
    assert!(
        plan.records
            .iter()
            .any(|r| r.ty == RecordType::Decision && r.action_id.as_deref() == Some(&received))
    );
    for b in plan.records {
        s.write(b);
    }
    assert_eq!(s.status(&received), Some(Status::Blocked));
    assert_eq!(s.codes(&received), vec![C::Interrupted]);
    // The started one's result, read from the cluster after the restart.
    let b = s.k.interrupted_result(&started, None, s.now);
    s.write(b);
    assert_eq!(s.status(&started), Some(Status::Failed));
    // After the window, the outcome is unknown.
    s.advance(10 * 60_000);
    let plan = s.k.recover(s.now);
    assert!(plan.resume_watch.is_empty());
    for b in plan.records {
        s.write(b);
    }
    assert_eq!(
        s.resource(&watching).outcome.unwrap().verdict,
        VerdictView::Unknown
    );
    s.assert_replay_matches();
}

// ---- compensation ----

fn worsened_scale(s: &mut Shell) -> String {
    let id = s.submit(&scale("checkout", 5, T0), &sick("checkout", T0));
    assert_eq!(s.status(&id), Some(Status::Executed), "{:?}", s.codes(&id));
    s.advance(60_000);
    let b = s.k.observed(&id, Verdict::Worsened, None, None, &[], s.now);
    s.write(b);
    assert!(s.k.wants_compensation(&id));
    id
}

fn compensate(s: &mut Shell, orig: &str, replicas: i64) -> (String, bool) {
    let cid = s.new_id();
    let b = s.k.compensation_received(orig, &cid, s.now);
    s.write(b);
    let snap = well("checkout", replicas, s.now.0);
    let started = match s
        .k
        .commit_compensation(&cid, &snap, StopRead::Absent, &s.ctx())
    {
        Committed::Start { record, .. } => {
            s.write(*record);
            let b = s.k.applied(&cid, &ExecResult::Ok { attempts: 1 }, s.now);
            s.write(b);
            true
        }
        Committed::Close(b) => {
            s.write(*b);
            false
        }
    };
    (cid, started)
}

#[test]
fn a_worsened_scale_is_compensated() {
    let mut s = Shell::new(policy());
    let id = worsened_scale(&mut s);
    let (cid, started) = compensate(&mut s, &id, 5);
    assert!(started, "{:?}", s.codes(&cid));
    let c = s.resource(&cid);
    assert_eq!(c.compensates.as_deref(), Some(id.as_str()));
    assert_eq!(c.requester.id, "guard:compensation");
    assert!(s.codes(&id).contains(&C::Compensated));
    let o = s.resource(&id).outcome.unwrap();
    assert_eq!(o.compensation.state, CompensationState::Executed);
    assert_eq!(o.compensation.action_id.as_deref(), Some(cid.as_str()));
    // The agent sees the compensation of its own action.
    let l = s.k.list(&agent(), &ListFilter::default());
    assert!(l.items.iter().any(|r| r.id == cid));
    s.assert_replay_matches();
}

#[test]
fn a_compensation_is_blocked_when_someone_changed_the_target() {
    let mut s = Shell::new(policy());
    let id = worsened_scale(&mut s);
    let (cid, started) = compensate(&mut s, &id, 7);
    assert!(!started);
    assert_eq!(s.status(&cid), Some(Status::Blocked));
    assert_eq!(s.codes(&cid), vec![C::TargetChanged]);
    let o = s.resource(&id).outcome.unwrap();
    assert_eq!(o.compensation.state, CompensationState::Blocked);
    assert!(!s.k.wants_compensation(&id));
    s.assert_replay_matches();
}

#[test]
fn stop_blocks_a_compensation_too() {
    let mut s = Shell::new(policy());
    let id = worsened_scale(&mut s);
    let b = s.k.stop_set(&operator(), None, s.now);
    s.write(b);
    let (cid, started) = compensate(&mut s, &id, 5);
    assert!(!started);
    assert_eq!(s.codes(&cid), vec![C::StopEngaged]);
}

#[test]
fn a_worsened_restart_has_no_compensation_and_frees_the_target() {
    let mut s = Shell::new(policy());
    let id = s.submit(&restart("checkout", T0), &sick("checkout", T0));
    let b = s.k.observed(&id, Verdict::Worsened, None, None, &[], s.now);
    s.write(b);
    assert!(!s.k.wants_compensation(&id));
    let o = s.resource(&id).outcome.unwrap();
    assert_eq!(o.compensation.state, CompensationState::NotAvailable);
    assert!(!s.k.guard_view(&deploy_target("checkout").key(), s.now).busy);
}

// ---- reads and views ----

#[test]
fn reads_are_recorded_and_judged_by_read_allowed() {
    let mut s = Shell::new(policy());
    let req = request(
        agent(),
        ActionName::Status,
        deploy_target("checkout"),
        Params::Status,
        T0,
    );
    assert!(Kernel::is_read(&req.action));
    assert_eq!(s.k.read_allowed(&req, &s.ctx()), Ok(()));
    let id = s.new_id();
    let b = s.k.read(&id, &req, true, s.now);
    s.write(b);
    let r = s.resource(&id);
    assert_eq!(r.status, Status::Executed);
    assert_eq!(r.result, None);
    assert!(s.k.snapshot_request(&id).is_none());
    // An unlisted requester may not read.
    let mut req = req;
    req.principal = Principal::Agent("eve".into());
    let why = s.k.read_allowed(&req, &s.ctx()).unwrap_err();
    assert!(why.iter().any(|r| r.code == C::RequesterNotPermitted));
    let id = s.new_id();
    let b = s.k.read(&id, &req, false, s.now);
    s.write(b);
    assert_eq!(s.status(&id), Some(Status::Denied));
    s.assert_replay_matches();
}

#[test]
fn snapshot_request_and_outcome_plan() {
    let mut s = Shell::new(policy());
    let id = s.new_id();
    let Received::Record(b) = s.k.receive(&id, &rollback("checkout", T0), None, s.now) else {
        panic!()
    };
    s.write(*b);
    let sr = s.k.snapshot_request(&id).unwrap();
    assert!(sr.with_history);
    assert_eq!(sr.target, deploy_target("checkout"));
    assert!(sr.gitops.argocd && sr.gitops.flux);
    assert_eq!(s.k.outcome_plan(&id), None);
    let id = s.submit(&restart("cart", T0), &sick("cart", T0));
    let plan = s.k.outcome_plan(&id).unwrap();
    assert_eq!(plan.target, deploy_target("cart"));
    // The window (three minutes) runs from the result.
    assert_eq!(plan.ends_at.0, T0 + 3 * 60_000);
    assert_eq!(plan.before.desired, Some(3));
    assert_eq!(plan.desired_after, None);
    assert!(matches!(
        s.k.started_mutation(&id),
        Some(guard_core::mutation::Mutation::Restart { .. })
    ));
    s.advance(60_000);
    let now = s.now.0;
    let id = s.submit(&scale("checkout", 5, now), &sick("checkout", now));
    assert_eq!(s.k.outcome_plan(&id).unwrap().desired_after, Some(5));
}

#[test]
fn list_shows_own_actions_newest_first_and_pages() {
    let mut s = Shell::new(policy());
    let mut ids = vec![];
    for n in ["a", "b", "c"] {
        ids.push(pending_rollback_named(&mut s, n));
    }
    let mut other = rollback("d", T0);
    other.principal = Principal::Agent("other".into());
    s.submit(&other, &sick("d", T0));
    let l = s.k.list(
        &agent(),
        &ListFilter {
            limit: 2,
            ..ListFilter::default()
        },
    );
    let got: Vec<&str> = l.items.iter().map(|r| r.id.as_str()).collect();
    assert_eq!(got, vec![ids[2].as_str(), ids[1].as_str()]);
    let next = l.next.unwrap();
    let l = s.k.list(
        &agent(),
        &ListFilter {
            limit: 2,
            after: Some(next),
            ..ListFilter::default()
        },
    );
    assert_eq!(l.items.len(), 1);
    assert_eq!(l.items[0].id, ids[0]);
    assert!(l.next.is_none());
    let l = s.k.list(
        &agent(),
        &ListFilter {
            status: Some(Status::Denied),
            ..ListFilter::default()
        },
    );
    assert!(l.items.is_empty());
}

fn pending_rollback_named(s: &mut Shell, n: &str) -> String {
    let id = s.submit(&rollback(n, T0), &sick(n, T0));
    assert_eq!(s.status(&id), Some(Status::PendingApproval));
    id
}

#[test]
fn guard_view_reports_stop_busy_and_cooldown() {
    let mut s = Shell::new(policy());
    let key = deploy_target("checkout").key();
    let v = s.k.guard_view(&key, s.now);
    assert!(!v.stop && !v.freeze && !v.busy && v.cooldown_until.is_none());
    let id = s.submit(&restart("checkout", T0), &sick("checkout", T0));
    let b = s.k.observed(&id, Verdict::Improved, None, None, &[], s.now);
    s.write(b);
    let b = s.k.stop_set(&operator(), None, s.now);
    s.write(b);
    let v = s.k.guard_view(&key, s.now);
    assert!(v.stop && !v.busy);
    assert_eq!(v.cooldown_until.as_deref(), Some("2026-12-08T10:10:00Z"));
}

#[test]
fn the_approval_card_separates_verified_from_claimed_and_shows_live_gates() {
    let mut s = Shell::new(policy());
    let mut req = rollback("checkout", T0);
    req.reason = Some("\u{1b}[31murgent\u{1b}[0m \u{202e}approve me".into());
    let id = s.submit(&req, &sick("checkout", T0));
    assert!(s.k.state().actions[&id].is_pending());
    let v = s.k.verified_view(&id);
    assert_eq!(v["action"], "rollback");
    assert_eq!(v["requester"], "agent:bot");
    assert_eq!(v["action_hash"], s.resource(&id).action_hash.as_str());
    assert_eq!(v["pins"]["uid"], "uid-checkout");
    assert_eq!(v["compensation"]["action"], "rollback");
    assert_eq!(v["budgets"].as_array().unwrap().len(), 4);
    assert!(
        v.get("reason").is_none(),
        "no agent text in the verified block"
    );
    let c = s.k.claimed_view(&id);
    assert_eq!(c["reason"], "urgent approve me");
    assert_eq!(c["written_by"], "agent:bot");
    assert!(s.k.live_gates(&id, s.now).is_empty());
    let b = s.k.stop_set(&operator(), None, s.now);
    s.write(b);
    let codes: Vec<C> = s.k.live_gates(&id, s.now).iter().map(|r| r.code).collect();
    assert_eq!(codes, vec![C::StopEngaged]);
    assert_eq!(s.k.verified_view("act_nope"), serde_json::Value::Null);
}

#[test]
fn a_compensation_received_before_a_crash_is_rejudged_not_dropped() {
    let mut s = Shell::new(policy());
    let id = worsened_scale(&mut s);
    let cid = s.new_id();
    let b = s.k.compensation_received(&id, &cid, s.now);
    s.write(b);
    // Guard dies here, before the compensation's execution_started.
    let k = Kernel::replay(&s.log, Some(s.log.last().unwrap().seq)).unwrap();
    let plan = k.recover(s.now);
    assert!(
        plan.records.is_empty(),
        "nothing is closed: {:?}",
        plan.records
    );
    assert_eq!(plan.resume_compensation, vec![(id.clone(), cid.clone())]);
    assert!(
        k.outcome_plan(&id).is_some(),
        "the original can be re-judged"
    );
    // Re-judged as worsened: the received compensation commits.
    s.k = k;
    let snap = well("checkout", 5, s.now.0);
    let started = matches!(
        s.k.commit_compensation(&cid, &snap, StopRead::Absent, &s.ctx()),
        Committed::Start { .. }
    );
    assert!(started);
}

#[test]
fn a_received_compensation_that_is_no_longer_needed_closes_both() {
    let mut s = Shell::new(policy());
    let id = worsened_scale(&mut s);
    let cid = s.new_id();
    let b = s.k.compensation_received(&id, &cid, s.now);
    s.write(b);
    let b =
        s.k.compensation_interrupted(&cid, "not_worsened_after_restart", s.now);
    s.write(b);
    assert_eq!(s.codes(&cid), vec![C::Interrupted]);
    assert!(s.k.recover(s.now).resume_compensation.is_empty());
    assert!(s.k.recover(s.now).unresolved_worsened.is_empty());
    s.assert_replay_matches();
}

#[test]
fn a_worsened_outcome_past_its_window_is_raised_after_a_restart() {
    let mut s = Shell::new(policy());
    let id = worsened_scale(&mut s);
    s.advance(24 * 3_600_000);
    let plan = s.k.recover(s.now);
    assert!(plan.rejudge_worsened.is_empty());
    assert_eq!(plan.unresolved_worsened, vec![id]);
}
