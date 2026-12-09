//! Security review (area: kernel). Kernel-level probes that the engine cannot reach today; they show
//! what the kernel itself accepts (defence in depth).
#![allow(clippy::unwrap_used, clippy::expect_used)]

mod kernel_support;
use kernel_support::*;

use guard_audit::RecordType;
use guard_core::kernel::{Committed, Evaluated, Received};
use guard_core::mutation::ExecResult;
use guard_core::reason::Status;
use guard_core::snapshot::StopRead;

/// Receive and evaluate an automatic restart of `web`, and write `execution_started` without its
/// result: the mutation is "in flight". Returns the action id.
fn in_flight(s: &mut Shell) -> String {
    let id = s.new_id();
    let req = restart("web", T0);
    let snap = sick("web", T0);
    match s.k.receive(&id, &req, None, s.now) {
        Received::Record(b) => {
            s.write(*b);
        }
        _ => panic!("a first request is recorded"),
    }
    match s.k.evaluate(&id, Some(&snap), StopRead::Absent, &s.ctx()) {
        Evaluated::Commit(b) => {
            s.write(*b);
        }
        _ => panic!("an automatic restart is allowed"),
    }
    match s.k.commit(&id, &snap, StopRead::Absent, &s.ctx()) {
        Committed::Start { record, .. } => {
            s.write(*record);
        }
        Committed::Close(_) => panic!("the restart starts"),
    }
    id
}

/// An approval that expired stays expired when the wall clock is set back: the kernel's time is the
/// highest timestamp it has written.
#[test]
fn an_expired_approval_is_not_revived_by_a_clock_set_back() {
    let mut s = Shell::new(policy());
    let snap = sick("checkout", T0);
    let id = s.submit(&rollback("checkout", T0), &snap);
    assert_eq!(s.status(&id), Some(Status::PendingApproval));
    s.advance(7 * 24 * 3600 * 1000);
    assert_eq!(
        s.decide(&id, &operator(), true, &snap),
        Err(guard_core::kernel::DecideRefusal::Expired)
    );
    // The refusal was recorded at the late time; now the clock goes back to just after the request.
    s.now = guard_audit::UnixMillis(T0 + 1_000);
    let again = s.decide(&id, &operator(), true, &snap);
    assert!(again.is_err(), "{again:?}");
    assert_ne!(s.status(&id), Some(Status::Executed));
    s.tick();
    assert_eq!(s.status(&id), Some(Status::Blocked));
    s.assert_replay_matches();
}

/// The secure behaviour: once `execution_started` is written, nothing but the execution's own result
/// (and then its outcome) may close the action. A second `commit` of the same id must not produce a
/// record that the kernel then applies as "blocked", dropping the target hold while the mutation is in
/// flight. No engine path calls `commit` twice today (see the report), so this is a hardening probe.
#[test]
fn a_second_commit_does_not_close_an_action_whose_mutation_is_in_flight() {
    let mut s = Shell::new(policy());
    let id = in_flight(&mut s);
    let snap = sick("web", T0);
    let second = s.k.commit(&id, &snap, StopRead::Absent, &s.ctx());
    let Committed::Close(b) = second else {
        panic!("a second commit must never start a second execution");
    };
    assert_eq!(b.ty, RecordType::Decision);
    // The engine would write and apply this record as it does every `Committed::Close`.
    s.write(*b);
    let status_after_close = s.status(&id);
    // The API server's answer arrives.
    let result = s.k.applied(&id, &ExecResult::Ok { attempts: 1 }, s.now);
    let applied = {
        let r = guard_audit::chain::seal(result, s.log.last()).expect("seal");
        s.k.apply(&r)
    };
    assert!(
        status_after_close != Some(Status::Blocked),
        "the kernel closed an in-flight action as blocked ({status_after_close:?}); applying its \
         execution_result then gave {applied:?} and the status is {:?}",
        s.status(&id)
    );
}
