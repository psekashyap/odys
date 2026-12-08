//! The request lifecycle through the kernel (DESIGN.md section 5): submit, approval, commit, result,
//! outcome, and the replay of every log produced.
#![allow(clippy::unwrap_used, clippy::expect_used)]

mod kernel_support;
use kernel_support::*;

use guard_audit::RecordType;
use guard_core::kernel::{Received, Step};
use guard_core::mutation::ExecResult;
use guard_core::reason::{Decision, Mode, Phase, ReasonCode as C, Status};
use guard_core::resource::{ApprovalState, VerdictView};
use guard_core::snapshot::StopRead;
use guard_core::verdict::Verdict;

#[test]
fn auto_restart_of_an_unhealthy_target_executes() {
    let mut s = Shell::new(policy());
    let id = s.submit(&restart("checkout", T0), &sick("checkout", T0));
    let r = s.resource(&id);
    assert_eq!(r.status, Status::Executed);
    assert_eq!(r.decision, Decision::Allow);
    assert_eq!(r.phase, Phase::Verifying);
    assert_eq!(r.reasons[0].code, C::AutoTier);
    assert_eq!(r.target.as_ref().unwrap()["uid"], "uid-checkout");
    assert_eq!(r.outcome.as_ref().unwrap().verdict, VerdictView::Pending);
    let types: Vec<RecordType> = s.log.iter().map(|r| r.ty).collect();
    assert_eq!(
        &types[2..],
        &[
            RecordType::RequestReceived,
            RecordType::Decision,
            RecordType::ExecutionStarted,
            RecordType::ExecutionResult
        ]
    );
    // Four buckets debited once each.
    let st = s.k.state();
    assert_eq!(st.buckets["action:restart"].level, 2);
    assert_eq!(st.buckets["target:shop/Deployment/checkout"].level, 1);
    assert_eq!(st.buckets["requester:agent:bot"].level, 4);
    assert_eq!(st.buckets["global"].level, 9);
    s.assert_replay_matches();
}

#[test]
fn outcome_closes_the_action_and_frees_the_target() {
    let mut s = Shell::new(policy());
    let id = s.submit(&restart("checkout", T0), &sick("checkout", T0));
    assert!(s.k.guard_view(&deploy_target("checkout").key(), s.now).busy);
    s.advance(180_000);
    let b = s.k.observed(&id, Verdict::Improved, None, None, &[], s.now);
    s.write(b);
    let r = s.resource(&id);
    assert_eq!(r.phase, Phase::Closed);
    assert_eq!(r.outcome.unwrap().verdict, VerdictView::Improved);
    assert!(!s.k.guard_view(&deploy_target("checkout").key(), s.now).busy);
    s.assert_replay_matches();
}

#[test]
fn rollback_waits_for_approval_then_executes() {
    let mut s = Shell::new(policy());
    let id = s.submit(&rollback("checkout", T0), &sick("checkout", T0));
    let r = s.resource(&id);
    assert_eq!(r.status, Status::PendingApproval);
    assert_eq!(r.decision, Decision::RequireApproval);
    assert_eq!(r.reasons[0].code, C::ApprovalRequired);
    let a = r.approval.unwrap();
    assert_eq!(a.state, ApprovalState::Pending);
    assert_eq!(a.how_to_approve, format!("guard approve {id}"));
    // Nothing reserved while it waits.
    assert!(s.k.state().buckets.is_empty());
    s.advance(60_000);
    assert_eq!(
        s.decide(&id, &operator(), true, &sick("checkout", s.now.0)),
        Ok(true)
    );
    let r = s.resource(&id);
    assert_eq!(r.status, Status::Executed);
    assert_eq!(r.reasons[0].code, C::Approved);
    assert_eq!(
        r.approval.unwrap().decided_by.as_deref(),
        Some("operator:alice")
    );
    let e = &s.k.state().actions[&id];
    assert!(e.approval.as_ref().unwrap().consumed);
    s.assert_replay_matches();
}

#[test]
fn denial_closes_the_action() {
    let mut s = Shell::new(policy());
    let id = s.submit(&rollback("checkout", T0), &sick("checkout", T0));
    assert_eq!(
        s.decide(&id, &operator(), false, &sick("checkout", T0)),
        Ok(false)
    );
    let r = s.resource(&id);
    assert_eq!(r.status, Status::Denied);
    assert_eq!(r.reasons[0].code, C::ApprovalDenied);
    assert_eq!(r.approval.unwrap().state, ApprovalState::Denied);
    s.assert_replay_matches();
}

#[test]
fn expiry_by_tick_blocks_and_refuses_a_late_decision() {
    let mut s = Shell::new(policy());
    let id = s.submit(&rollback("checkout", T0), &sick("checkout", T0));
    s.advance(15 * 60_000);
    s.tick();
    let r = s.resource(&id);
    assert_eq!(r.status, Status::Blocked);
    assert_eq!(r.reasons[0].code, C::ApprovalExpired);
    assert_eq!(
        s.decide(&id, &operator(), true, &sick("checkout", s.now.0)),
        Err(guard_core::kernel::DecideRefusal::NotPending)
    );
    s.assert_replay_matches();
}

#[test]
fn failed_execution_keeps_the_debit_and_the_cooldown() {
    let mut s = Shell::new(policy());
    let id = s.submit_with(
        &restart("checkout", T0),
        None,
        &sick("checkout", T0),
        StopRead::Absent,
        ExecResult::Error {
            reason: "conflict".into(),
            http_status: Some(422),
            status_reason: None,
            causes: vec![],
            attempts: 1,
        },
    );
    let r = s.resource(&id);
    assert_eq!(r.status, Status::Failed);
    assert_eq!(r.reasons[0].code, C::ExecutionError);
    assert_eq!(r.phase, Phase::Closed);
    assert!(r.outcome.is_none());
    assert_eq!(s.k.state().buckets["action:restart"].level, 2);
    // The cooldown stands: a second restart is blocked.
    s.advance(1000);
    let id2 = s.submit(&restart("checkout", s.now.0), &sick("checkout", s.now.0));
    assert_eq!(s.status(&id2), Some(Status::Blocked));
    assert!(s.codes(&id2).contains(&C::CooldownActive));
    s.assert_replay_matches();
}

#[test]
fn timeout_is_failed_and_watched() {
    let mut s = Shell::new(policy());
    let id = s.submit_with(
        &restart("checkout", T0),
        None,
        &sick("checkout", T0),
        StopRead::Absent,
        ExecResult::Timeout { attempts: 1 },
    );
    let r = s.resource(&id);
    assert_eq!(r.status, Status::Failed);
    assert_eq!(r.phase, Phase::Verifying);
    assert_eq!(r.outcome.unwrap().verdict, VerdictView::Pending);
    assert!(s.k.outcome_plan(&id).is_some());
}

#[test]
fn shadow_mode_records_what_would_happen() {
    let mut p = policy();
    p.mode = Mode::Shadow;
    let mut s = Shell::new(p);
    let id = s.submit(&restart("checkout", T0), &sick("checkout", T0));
    let r = s.resource(&id);
    assert_eq!(r.status, Status::Blocked);
    assert_eq!(r.decision, Decision::Allow);
    assert_eq!(r.mode, Mode::Shadow);
    assert_eq!(r.reasons[0].code, C::ShadowMode);
    assert!(s.k.state().buckets.is_empty());
    s.assert_replay_matches();
}

#[test]
fn mode_floor_makes_enforce_stricter() {
    let mut s = Shell::new(policy());
    s.mode_floor = Mode::Shadow;
    let id = s.submit(&restart("checkout", T0), &sick("checkout", T0));
    assert_eq!(s.codes(&id), vec![C::ShadowMode, C::AutoTier]);
}

#[test]
fn dry_run_request_sends_nothing_and_closes_blocked() {
    let mut s = Shell::new(policy());
    let mut req = restart("checkout", T0);
    req.dry_run = true;
    let id = s.submit(&req, &sick("checkout", T0));
    let r = s.resource(&id);
    assert_eq!(r.status, Status::Blocked);
    assert_eq!(r.mode, Mode::DryRun);
    assert_eq!(r.reasons[0].code, C::DryRun);
    assert!(s.k.state().starts.is_empty());
    s.assert_replay_matches();
}

#[test]
fn idempotency_replay_conflict_and_duplicate_pending() {
    let mut s = Shell::new(policy());
    let snap = sick("checkout", T0);
    let a = s.submit_with(
        &restart("checkout", T0),
        Some("key-1"),
        &snap,
        StopRead::Absent,
        ExecResult::Ok { attempts: 1 },
    );
    let before = s.log.len();
    let b = s.submit_with(
        &restart("checkout", T0),
        Some("key-1"),
        &snap,
        StopRead::Absent,
        ExecResult::Ok { attempts: 1 },
    );
    assert_eq!(a, b);
    assert_eq!(s.log.len(), before, "a replay writes nothing");
    let c = s.submit_with(
        &scale("checkout", 4, T0),
        Some("key-1"),
        &snap,
        StopRead::Absent,
        ExecResult::Ok { attempts: 1 },
    );
    assert_eq!(c, "conflict");
    // An identical pending action is returned whatever the key.
    s.advance(10 * 60_000);
    let p1 = s.submit(&rollback("cart", s.now.0), &sick("cart", s.now.0));
    assert_eq!(s.status(&p1), Some(Status::PendingApproval));
    let id = s.new_id();
    match s
        .k
        .receive(&id, &rollback("cart", T0), Some("other"), s.now)
    {
        Received::DuplicatePending { action_id } => assert_eq!(action_id, p1),
        other => panic!("{other:?}"),
    }
    // After 24 hours the key is forgotten.
    s.advance(24 * 3_600_000);
    let id = s.new_id();
    assert!(matches!(
        s.k.receive(&id, &restart("checkout", s.now.0), Some("key-1"), s.now),
        Received::Record(_)
    ));
}

#[test]
fn time_never_runs_backwards() {
    let mut s = Shell::new(policy());
    let id = s.submit(&rollback("checkout", T0), &sick("checkout", T0));
    s.advance(16 * 60_000);
    s.tick();
    // A clock stepped back cannot revive the expired approval.
    s.now = guard_audit::UnixMillis(T0);
    assert!(
        s.k.decide(&id, &operator(), true, "x", None, s.now)
            .is_err()
    );
    let b = s.k.stop_set(&operator(), None, s.now);
    assert!(b.ts.0 >= T0 + 16 * 60_000);
}

#[test]
fn received_without_status_is_not_shown_and_steps_are_tracked() {
    let mut s = Shell::new(policy());
    let id = s.new_id();
    match s.k.receive(&id, &restart("checkout", T0), None, s.now) {
        Received::Record(b) => {
            s.write(*b);
        }
        other => panic!("{other:?}"),
    }
    assert!(s.k.resource(&id).is_none());
    assert_eq!(s.k.state().actions[&id].step, Step::Received);
}
