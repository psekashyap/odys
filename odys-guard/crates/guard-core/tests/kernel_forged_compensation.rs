//! A `request_received` that names an original it `compensates` is not an anchored record: someone who
//! can write the audit volume can append one after the anchor while Guard is down. Replay links an
//! original to a compensation only where Guard itself would have written one: the original is waiting
//! for its compensation and names none yet. (Found by the TLA+ model, formal/README.md.)
#![allow(clippy::unwrap_used, clippy::expect_used)]

mod kernel_support;
use kernel_support::*;

use guard_core::kernel::{Committed, Kernel};
use guard_core::reason::Status;
use guard_core::snapshot::StopRead;
use guard_core::verdict::Verdict;

#[test]
fn a_forged_second_compensation_request_does_not_start_a_second_compensation() {
    let mut s = Shell::new(policy());
    let id = s.submit(&scale("checkout", 5, T0), &sick("checkout", T0));
    assert_eq!(s.status(&id), Some(Status::Executed), "{:?}", s.codes(&id));
    s.advance(60_000);
    let b = s.k.observed(&id, Verdict::Worsened, None, None, &[], s.now);
    s.write(b);
    assert!(s.k.wants_compensation(&id));

    // Guard's own compensation c1: received, committed, its start written and anchored.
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

    // Guard is down; a second compensation request for the same original is appended after the anchor.
    let c2 = s.new_id();
    let forged = s.k.compensation_received(&id, &c2, s.now);
    s.write(forged);

    let k = Kernel::replay(&s.log, Some(anchor)).unwrap();
    let plan = k.recover(s.now);
    s.k = k;
    for b in plan.records.clone() {
        s.write(b);
    }
    assert_eq!(plan.indeterminate, vec![c1.clone()]);
    assert!(
        plan.resume_compensation.is_empty(),
        "the forged request is not resumed: {:?}",
        plan.resume_compensation
    );
    assert_eq!(
        s.status(&c2),
        Some(Status::Blocked),
        "the forged request is closed at recovery"
    );

    let snap = well("checkout", 5, s.now.0);
    assert!(
        !matches!(
            s.k.commit_compensation(&c2, &snap, StopRead::Absent, &s.ctx()),
            Committed::Start { .. }
        ),
        "a second compensation of one original must not start"
    );
}

#[test]
fn a_forged_compensation_request_for_an_action_still_being_watched_does_not_suppress_its_compensation()
 {
    let mut s = Shell::new(policy());
    let id = s.submit(&scale("checkout", 5, T0), &sick("checkout", T0));
    assert_eq!(s.status(&id), Some(Status::Executed), "{:?}", s.codes(&id));
    let anchor = s.log.last().unwrap().seq;

    // Guard is down while the action is still in its window; a compensation request naming it is
    // appended. Guard writes one only after a worsened outcome.
    let forged_id = s.new_id();
    let forged = s.k.compensation_received(&id, &forged_id, s.now);
    s.write(forged);

    let k = Kernel::replay(&s.log, Some(anchor)).unwrap();
    let plan = k.recover(s.now);
    s.k = k;
    for b in plan.records.clone() {
        s.write(b);
    }
    assert_eq!(plan.resume_watch, vec![id.clone()]);

    s.advance(60_000);
    let b = s.k.observed(&id, Verdict::Worsened, None, None, &[], s.now);
    s.write(b);
    assert!(
        s.k.wants_compensation(&id),
        "the worsened outcome still calls for Guard's own compensation"
    );
}
