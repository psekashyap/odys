//! The finding of formal/README.md against the real kernel: a `request_received` with `compensates`, appended
//! after the anchor while Guard is down, leads to a second compensation start for one original.
//!
//! This file is not part of any crate. To run it, copy it to `crates/guard-core/tests/` (it uses that
//! directory's `kernel_support` module) and run
//! `cargo test -p guard-core --test finding_forged_compensation -- --nocapture`.
//! It PASSES while the kernel has the behaviour: the last assertion counts two compensation starts. Against
//! the kernel at commit 6ba2f85 it passed. Once the kernel refuses the second compensation, the test panics
//! at "c2 does not start", and should be turned round into a regression test.
#![allow(clippy::unwrap_used, clippy::expect_used)]

mod kernel_support;
use kernel_support::*;

use guard_audit::RecordType;
use guard_core::kernel::{Committed, Kernel};
use guard_core::reason::Status;
use guard_core::snapshot::StopRead;
use guard_core::verdict::Verdict;

#[test]
fn a_forged_compensation_request_starts_a_second_compensation() {
    let mut s = Shell::new(policy());
    // An executed scale, found worsened by Guard itself.
    let id = s.submit(&scale("checkout", 5, T0), &sick("checkout", T0));
    assert_eq!(s.status(&id), Some(Status::Executed), "{:?}", s.codes(&id));
    s.advance(60_000);
    let b = s.k.observed(&id, Verdict::Worsened, None, None, &[], s.now);
    s.write(b);
    assert!(s.k.wants_compensation(&id));

    // Guard's own compensation c1: received, committed, its execution_started written and anchored.
    let c1 = s.new_id();
    let b = s.k.compensation_received(&id, &c1, s.now);
    s.write(b);
    let snap = well("checkout", 5, s.now.0);
    let Committed::Start { record, .. } =
        s.k.commit_compensation(&c1, &snap, StopRead::Absent, &s.ctx())
    else {
        panic!("c1 does not start");
    };
    let anchor = s.write(*record).seq;
    assert!(!s.k.wants_compensation(&id), "Guard itself asks for no second one");

    // Guard dies here, before the call is sent (or the call is lost): the target is still as the original
    // left it. While Guard is down, someone who can write the volume appends a second compensation request
    // for the same original, after the anchor: the record Guard itself would write. request_received is not
    // an anchored type, so replay takes it as written.
    let c2 = s.new_id();
    let forged = s.k.compensation_received(&id, &c2, s.now);
    s.write(forged);

    // Restart: replay against the anchor, then the recovery plan.
    let k = Kernel::replay(&s.log, Some(anchor)).unwrap();
    let plan = k.recover(s.now);
    s.k = k;
    for b in plan.records.clone() {
        s.write(b);
    }
    // c1 has a confirmed start: it is found indeterminate and never retried (engine.rs, plan.indeterminate).
    assert_eq!(plan.indeterminate, vec![c1.clone()]);
    let b = s.k.interrupted_result(&c1, None, s.now);
    s.write(b);
    // c2 is resumed: the original is still Compensating and now names c2.
    assert_eq!(plan.resume_compensation, vec![(id.clone(), c2.clone())]);
    assert!(s.k.outcome_plan(&id).is_some(), "the original is re-judged");

    // Re-judged as still worsened (engine.rs rejudge_worsened): the forged compensation commits.
    let snap = well("checkout", 5, s.now.0);
    let Committed::Start { record, .. } =
        s.k.commit_compensation(&c2, &snap, StopRead::Absent, &s.ctx())
    else {
        panic!("c2 does not start: the kernel refused the second compensation");
    };
    s.write(*record);

    let starts: Vec<&str> = s
        .log
        .iter()
        .filter(|r| {
            r.ty == RecordType::ExecutionStarted
                && r.data.get("compensates").and_then(|v| v.as_str()) == Some(id.as_str())
        })
        .filter_map(|r| r.action_id.as_deref())
        .collect();
    println!("compensation starts for {id}: {starts:?}");
    assert_eq!(starts.len(), 2, "two execution_started records compensate one original");
}
