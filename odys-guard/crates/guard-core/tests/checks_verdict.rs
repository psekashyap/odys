//! The outcome verdict of DESIGN.md section 10.

use guard_core::health::HealthSnapshot;
use guard_core::snapshot::RolloutState;
use guard_core::verdict::{Verdict, badness, judge};

fn wl(desired: i64, ready: i64, crash: i64, available: bool) -> HealthSnapshot {
    HealthSnapshot {
        desired: Some(desired),
        ready: Some(ready),
        available: Some(ready),
        updated: Some(desired),
        crashlooping: Some(crash),
        oom_killed: Some(0),
        restarts: Some(0),
        available_condition: Some(available),
        rollout: Some(RolloutState::Complete),
        revision: Some(2),
        ..HealthSnapshot::default()
    }
}

fn bad() -> HealthSnapshot {
    wl(3, 1, 2, false)
}
fn good() -> HealthSnapshot {
    wl(3, 3, 0, true)
}
fn worse() -> HealthSnapshot {
    wl(3, 0, 3, false)
}

#[test]
fn badness_orders_its_parts() {
    assert_eq!(badness(&good(), None), (0, 0, 0, 0));
    assert_eq!(badness(&bad(), None), (1, 2, 2, 0));
    let mut s = good();
    s.rollout = Some(RolloutState::Stalled);
    assert_eq!(badness(&s, None), (0, 0, 0, 1));
    // The deficit is counted against the desired count after the action.
    assert_eq!(badness(&good(), Some(5)), (0, 0, 2, 0));
    assert_eq!(badness(&good(), Some(1)), (0, 0, 0, 0));
    // Available false outranks any number of crash loops.
    let mut a = good();
    a.available_condition = Some(false);
    let mut b = good();
    b.crashlooping = Some(50);
    assert!(badness(&a, None) > badness(&b, None));
    // OOM kills count with crash loops.
    let mut o = good();
    o.oom_killed = Some(2);
    assert_eq!(badness(&o, None), (0, 2, 0, 0));
}

#[test]
fn badness_of_a_node() {
    let n = HealthSnapshot {
        node_ready: Some(false),
        node_pressure: Some(true),
        unschedulable: Some(true),
        ..HealthSnapshot::default()
    };
    assert_eq!(badness(&n, None), (1, 1, 0, 0));
}

fn j(before: HealthSnapshot, samples: Vec<Option<HealthSnapshot>>) -> Verdict {
    judge(&before, &samples, None).0
}

#[test]
fn verdict_table() {
    use Verdict::*;
    let rows: Vec<(&str, HealthSnapshot, Vec<Option<HealthSnapshot>>, Verdict)> = vec![
        (
            "cleared crash loop",
            bad(),
            vec![Some(bad()), Some(good()), Some(good())],
            Improved,
        ),
        (
            "two samples both better",
            bad(),
            vec![Some(good()), Some(good())],
            Improved,
        ),
        (
            "got worse",
            bad(),
            vec![Some(good()), Some(worse()), Some(worse())],
            Worsened,
        ),
        ("unchanged", bad(), vec![Some(bad()), Some(bad())], NoChange),
        (
            "last two disagree",
            bad(),
            vec![Some(bad()), Some(good())],
            NoChange,
        ),
        (
            "ready, then back to the baseline (a relapse)",
            bad(),
            vec![Some(good()), Some(bad())],
            Unknown,
        ),
        (
            "ready, then worse on one sample (a relapse)",
            bad(),
            vec![Some(good()), Some(worse())],
            Unknown,
        ),
        ("one sample only", bad(), vec![Some(good())], Unknown),
        ("no samples", bad(), vec![], Unknown),
        (
            "target gone at the end",
            bad(),
            vec![Some(good()), None],
            Unknown,
        ),
        (
            "target gone in the middle",
            bad(),
            vec![Some(good()), None, Some(good()), Some(good())],
            Unknown,
        ),
        (
            "rollout still progressing at the end",
            bad(),
            vec![
                Some(good()),
                Some({
                    let mut s = good();
                    s.rollout = Some(RolloutState::Progressing);
                    s
                }),
            ],
            Unknown,
        ),
        (
            "rollout progressing earlier, done at the end",
            bad(),
            vec![
                Some({
                    let mut s = good();
                    s.rollout = Some(RolloutState::Progressing);
                    s
                }),
                Some(good()),
                Some(good()),
            ],
            Improved,
        ),
        (
            "a sample missing the fields a verdict needs",
            bad(),
            vec![
                Some(good()),
                Some(HealthSnapshot {
                    ready: Some(3),
                    ..HealthSnapshot::default()
                }),
            ],
            Unknown,
        ),
        (
            "a sample of another kind of object",
            bad(),
            vec![
                Some(good()),
                Some(HealthSnapshot {
                    node_ready: Some(true),
                    node_pressure: Some(false),
                    ..HealthSnapshot::default()
                }),
            ],
            Unknown,
        ),
        (
            "a baseline without the fields a verdict needs",
            HealthSnapshot::default(),
            vec![Some(good()), Some(good())],
            Unknown,
        ),
        (
            "healthy baseline that stays healthy",
            good(),
            vec![Some(good()), Some(good())],
            NoChange,
        ),
    ];
    for (name, before, samples, want) in rows {
        let (got, why) = judge(&before, &samples, None);
        assert_eq!(got, want, "{name}");
        if got == Unknown {
            assert!(why.is_some(), "{name}: unknown carries a why");
        }
    }
}

#[test]
fn scale_up_into_a_broken_image_is_worsened() {
    // Before: 3 of 3 ready. Scale to 5; the two new pods crash-loop.
    let before = good();
    let after = HealthSnapshot {
        desired: Some(5),
        ready: Some(3),
        crashlooping: Some(2),
        available_condition: Some(true),
        ..good()
    };
    assert_eq!(
        judge(&before, &[Some(after.clone()), Some(after)], Some(5)).0,
        Verdict::Worsened
    );
}

#[test]
fn scale_up_that_lands_is_improved() {
    let before = good();
    let after = HealthSnapshot {
        desired: Some(5),
        ready: Some(5),
        ..good()
    };
    assert_eq!(
        judge(&before, &[Some(after.clone()), Some(after)], Some(5)).0,
        Verdict::Improved
    );
}

#[test]
fn node_verdicts() {
    let n = |ready: bool| HealthSnapshot {
        node_ready: Some(ready),
        node_pressure: Some(false),
        unschedulable: Some(true),
        ..HealthSnapshot::default()
    };
    assert_eq!(
        j(n(false), vec![Some(n(true)), Some(n(true))]),
        Verdict::Improved
    );
    assert_eq!(
        j(n(true), vec![Some(n(false)), Some(n(false))]),
        Verdict::Worsened
    );
}

/// A database sample: `connections` against `ceil(max * percent / 100)` (DESIGN.md section 10).
fn db(connections: i64, max: i64, threshold: i64) -> HealthSnapshot {
    HealthSnapshot {
        db_connections: Some(connections),
        db_max_connections: Some(max),
        db_threshold: Some(threshold),
        ..HealthSnapshot::default()
    }
}

#[test]
fn a_database_is_judged_by_its_connection_count_against_the_threshold() {
    // Below the threshold, the count itself does not matter; at or above it, the database is bad.
    assert_eq!(badness(&db(30, 100, 80), None), (0, 0, 0, 0));
    assert_eq!(badness(&db(79, 100, 80), None), (0, 0, 0, 0));
    assert_eq!(badness(&db(80, 100, 80), None), (1, 0, 0, 0));
    assert_eq!(badness(&db(99, 100, 80), None), (1, 0, 0, 0));
    // Purged from 99 to 97 and 96: still saturated, so nothing improved.
    assert_eq!(
        j(
            db(99, 100, 80),
            vec![Some(db(97, 100, 80)), Some(db(96, 100, 80))]
        ),
        Verdict::NoChange
    );
    // Purged below the threshold on the last two samples: improved.
    assert_eq!(
        j(
            db(99, 100, 80),
            vec![Some(db(60, 100, 80)), Some(db(62, 100, 80))]
        ),
        Verdict::Improved
    );
    // Only the last sample below: no change (the two must agree).
    assert_eq!(
        j(
            db(99, 100, 80),
            vec![Some(db(85, 100, 80)), Some(db(62, 100, 80))]
        ),
        Verdict::NoChange
    );
    // Far below the threshold, a pool that reconnects past the baseline is not worse.
    assert_eq!(
        j(
            db(40, 100, 80),
            vec![Some(db(41, 100, 80)), Some(db(41, 100, 80))]
        ),
        Verdict::NoChange
    );
    // Crossing the threshold upwards is worse.
    assert_eq!(
        j(
            db(40, 100, 80),
            vec![Some(db(81, 100, 80)), Some(db(90, 100, 80))]
        ),
        Verdict::Worsened
    );
}

#[test]
fn a_database_sample_without_its_threshold_is_unknown() {
    let mut old = db(99, 100, 80);
    old.db_threshold = None;
    let (v, why) = judge(&old, &[Some(db(10, 100, 80)), Some(db(10, 100, 80))], None);
    assert_eq!(
        (v, why.as_deref()),
        (Verdict::Unknown, Some("baseline_incomplete"))
    );
    let (v, why) = judge(&db(99, 100, 80), &[Some(db(10, 100, 80)), Some(old)], None);
    assert_eq!(
        (v, why.as_deref()),
        (Verdict::Unknown, Some("sample_inconsistent"))
    );
}

// ---------------------------------------------------------------------------------------------
// `improved` needs the target's pods Ready, with no new restart, from the first sample that shows
// them ready to the end of the window (DESIGN.md section 10).
// ---------------------------------------------------------------------------------------------

fn restarted(n: i64) -> HealthSnapshot {
    HealthSnapshot {
        restarts: Some(n),
        ..good()
    }
}

fn why(before: HealthSnapshot, samples: Vec<Option<HealthSnapshot>>) -> (Verdict, Option<String>) {
    judge(&before, &samples, None)
}

#[test]
fn a_rollout_that_completes_and_then_restarts_is_not_improved() {
    // Every sample shows 3 of 3 ready and no crash loop: the containers crashed and came back
    // between the samples. Only the restart count shows it.
    let (v, w) = why(
        bad(),
        vec![Some(restarted(0)), Some(restarted(0)), Some(restarted(3))],
    );
    assert_eq!(v, Verdict::Unknown);
    assert_eq!(w.as_deref(), Some("relapsed"));
}

#[test]
fn a_restart_between_the_last_two_ready_samples_is_not_improved() {
    let (v, w) = why(bad(), vec![Some(restarted(0)), Some(restarted(1))]);
    assert_eq!(v, Verdict::Unknown);
    assert_eq!(w.as_deref(), Some("relapsed"));
}

#[test]
fn ready_then_crashing_then_ready_again_is_not_improved() {
    // The last two samples are both better than the baseline; the dip before them is the relapse.
    let (v, w) = why(
        bad(),
        vec![
            Some(restarted(0)),
            Some(bad()),
            Some(restarted(2)),
            Some(restarted(2)),
        ],
    );
    assert_eq!(v, Verdict::Unknown);
    assert_eq!(w.as_deref(), Some("relapsed"));
}

#[test]
fn a_rollout_that_completes_and_then_crash_loops_is_worsened_or_unknown() {
    // Back to the baseline at the end: not `no_change`, the target was ready in between.
    let (v, w) = why(bad(), vec![Some(good()), Some(bad()), Some(bad())]);
    assert_eq!(v, Verdict::Unknown);
    assert_eq!(w.as_deref(), Some("relapsed"));
    // Worse than the baseline on the last two samples: worsened, as before.
    let (v, _) = why(bad(), vec![Some(good()), Some(worse()), Some(worse())]);
    assert_eq!(v, Verdict::Worsened);
    // One bad sample at the very end is a relapse too.
    let (v, w) = why(bad(), vec![Some(good()), Some(good()), Some(worse())]);
    assert_eq!(v, Verdict::Unknown);
    assert_eq!(w.as_deref(), Some("relapsed"));
}

#[test]
fn restarts_before_the_target_was_ready_do_not_count() {
    // A new pod that restarted while it came up, and has been ready with the same count since.
    let (v, _) = why(
        bad(),
        vec![Some(bad()), Some(restarted(1)), Some(restarted(1))],
    );
    assert_eq!(v, Verdict::Improved);
}

#[test]
fn better_but_never_fully_ready_is_not_improved() {
    // 1 of 3 ready and two crash loops before; 2 of 3 ready and one crash loop after.
    let partly = wl(3, 2, 1, true);
    let (v, w) = why(bad(), vec![Some(partly.clone()), Some(partly)]);
    assert_eq!(v, Verdict::Unknown);
    assert_eq!(w.as_deref(), Some("not_settled"));
}

#[test]
fn ready_only_at_the_last_sample_is_not_improved() {
    // One better-but-not-ready sample, then one ready sample: nothing shows it stays ready.
    let partly = wl(3, 2, 1, true);
    let (v, w) = why(bad(), vec![Some(partly), Some(good())]);
    assert_eq!(v, Verdict::Unknown);
    assert_eq!(w.as_deref(), Some("not_settled"));
}

#[test]
fn a_sample_without_a_restart_count_cannot_be_improved() {
    let blind = HealthSnapshot {
        restarts: None,
        ..good()
    };
    let (v, w) = why(bad(), vec![Some(blind.clone()), Some(blind)]);
    assert_eq!(v, Verdict::Unknown);
    assert_eq!(w.as_deref(), Some("not_settled"));
}

#[test]
fn a_scale_up_whose_new_pods_restart_after_becoming_ready_is_not_improved() {
    let before = good();
    let at = |restarts: i64| HealthSnapshot {
        desired: Some(5),
        ready: Some(5),
        restarts: Some(restarts),
        ..good()
    };
    let (v, w) = judge(&before, &[Some(at(0)), Some(at(0)), Some(at(2))], Some(5));
    assert_eq!(v, Verdict::Unknown);
    assert_eq!(w.as_deref(), Some("relapsed"));
    let (v, _) = judge(&before, &[Some(at(0)), Some(at(0)), Some(at(0))], Some(5));
    assert_eq!(v, Verdict::Improved);
}
