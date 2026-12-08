//! The `state_reset` record of `guard audit accept-loss` (DESIGN.md section 7) and the records written
//! before it.
#![allow(clippy::unwrap_used, clippy::expect_used)]

mod kernel_support;
use kernel_support::*;

use guard_audit::{RecordType, payload as p};
use guard_core::kernel::Kernel;
use guard_core::reason::{ReasonCode as C, Status};
use guard_core::resource::ApprovalState;

fn loss() -> p::StateReset {
    p::StateReset {
        by: String::new(),
        finding: "anchor_missing".into(),
        missing_anchor: None,
        first_bad_seq: Some(9),
        anchor_at_recovery: Some(4),
        moved_aside: vec!["audit-000001.jsonl.lost-1".into()],
    }
}

#[test]
fn state_reset_names_the_loss_and_the_operator() {
    let s = Shell::new(policy());
    let b = s.k.state_reset(&operator(), loss(), s.now);
    assert_eq!(b.ty, RecordType::StateReset);
    let data: p::StateReset = serde_json::from_value(b.data.clone()).unwrap();
    assert_eq!(data.by, "operator:alice");
    assert_eq!(data.finding, "anchor_missing");
    assert_eq!(data.first_bad_seq, Some(9));
    assert_eq!(data.anchor_at_recovery, Some(4));
    assert_eq!(data.moved_aside.len(), 1);
}

#[test]
fn state_reset_voids_pending_approvals_and_sets_stop() {
    let mut s = Shell::new(policy());
    let id = s.submit(&rollback("checkout", T0), &sick("checkout", T0));
    assert_eq!(s.status(&id), Some(Status::PendingApproval));
    let b = s.k.state_reset(&operator(), loss(), s.now);
    s.write(b);
    assert!(s.k.state().stop.is_some());
    assert_eq!(
        s.resource(&id).approval.unwrap().state,
        ApprovalState::Voided
    );
    let plan = s.k.recover(s.now);
    let closing = plan
        .records
        .into_iter()
        .find(|r| r.action_id.as_deref() == Some(id.as_str()))
        .expect("the voided action is closed");
    s.write(closing);
    assert_eq!(s.status(&id), Some(Status::Blocked));
    assert_eq!(s.codes(&id), vec![C::Interrupted]);
    s.assert_replay_matches();
}

/// Where the anchor named no record of the kept prefix, accept-loss voids every `freeze_cleared` in it:
/// the freeze stays set until its own end.
#[test]
fn a_voided_freeze_clear_leaves_the_freeze_set_after_replay() {
    let mut s = Shell::new(policy());
    let until = guard_audit::UnixMillis(T0 + 3_600_000);
    let b = s.k.freeze_set(&operator(), until, None, s.now);
    s.write(b);
    let b = s.k.freeze_cleared(&operator(), s.now);
    let cleared = s.write(b).seq;
    assert!(s.k.state().runtime_freeze.is_none());
    let b = s.k.unconfirmed(cleared, "anchor_missing_at_reset", s.now);
    s.write(b);
    let b = s.k.state_reset(&operator(), loss(), s.now);
    let reset = s.write(b).seq;
    let k = Kernel::replay(&s.log, Some(reset)).unwrap();
    assert_eq!(
        k.state().runtime_freeze.as_ref().map(|f| f.until),
        Some(until)
    );
    assert!(k.state().stop.is_some());
}
