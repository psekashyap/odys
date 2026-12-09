//! AUDIT-4 of docs/SECURITY-REVIEW.md, open in v0.1 (Low). This test passes while the weakness
//! exists and fails once it is closed.
//!
//! Someone who can write the audit volume while Guard is down appends a compensation request and an
//! `execution_started` for it, both naming a real action that is still in its outcome window. The
//! start is void (the anchor does not cover it), so nothing is sent and it is closed at start-up, but
//! replay links the real action to it. When the real action's outcome then is `worsened`, Guard does
//! not send its own compensation.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

mod kernel_support;
use kernel_support::*;

use guard_audit::RecordBody;
use guard_core::kernel::{Committed, Kernel};
use guard_core::reason::Status;
use guard_core::snapshot::StopRead;
use guard_core::verdict::Verdict;

#[test]
fn finding_a_forged_void_start_naming_a_watched_action_suppresses_its_compensation() {
    let mut s = Shell::new(policy());
    let id = s.submit(&scale("checkout", 5, T0), &sick("checkout", T0));
    assert_eq!(s.status(&id), Some(Status::Executed), "{:?}", s.codes(&id));
    let anchor = s.log.last().unwrap().seq;
    let honest = s.log.clone();

    // The forger's own copy of the kernel writes what Guard would write after a worsened outcome.
    let forged_id = s.new_id();
    let b = s.k.observed(&id, Verdict::Worsened, None, None, &[], s.now);
    s.write(b);
    let request: RecordBody = s.k.compensation_received(&id, &forged_id, s.now);
    s.write(request.clone());
    let snap = well("checkout", 5, s.now.0);
    let Committed::Start { record, .. } =
        s.k.commit_compensation(&forged_id, &snap, StopRead::Absent, &s.ctx())
    else {
        panic!("the forger's copy does not start the compensation");
    };

    // Only the request and the start reach the real log, after the anchor; the outcome does not.
    s.log = honest;
    for body in [request, *record] {
        let r = guard_audit::chain::seal(body, s.log.last()).expect("seal");
        s.log.push(r);
    }
    let k = Kernel::replay(&s.log, Some(anchor)).unwrap();
    let plan = k.recover(s.now);
    s.k = k;
    for b in plan.records.clone() {
        s.write(b);
    }
    assert!(
        plan.resume_compensation.is_empty(),
        "nothing forged is sent"
    );
    assert_eq!(
        plan.resume_watch,
        vec![id.clone()],
        "the real window is watched again"
    );

    s.advance(60_000);
    let b = s.k.observed(&id, Verdict::Worsened, None, None, &[], s.now);
    s.write(b);
    assert!(
        !s.k.wants_compensation(&id),
        "the weakness is closed: remove AUDIT-4 from docs/SECURITY-REVIEW.md and turn this test around"
    );
}
