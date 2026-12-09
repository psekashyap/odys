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

// ---------------------------------------------------------------------------------------------
// The replica count during the window, and Guard's own scale-up (DESIGN.md section 10).
// ---------------------------------------------------------------------------------------------

/// A workload sample as the Deployment controller reports it: `Available` is true only when every
/// desired replica is ready, the last rollout is complete.
fn sampled(desired: i64, ready: i64, crash: i64, restarts: i64) -> HealthSnapshot {
    HealthSnapshot {
        restarts: Some(restarts),
        ..wl(desired, ready, crash, ready >= desired)
    }
}

/// Two replicas, both crash-looping.
fn sick() -> HealthSnapshot {
    sampled(2, 0, 2, 7)
}

fn steady(restarts: i64) -> Option<HealthSnapshot> {
    Some(sampled(2, 2, 0, restarts))
}

fn said(v: &(Verdict, Option<String>)) -> (Verdict, &str) {
    (v.0, v.1.as_deref().unwrap_or(""))
}

#[test]
fn a_replica_count_changed_by_someone_else_is_unknown() {
    // A restart of `sick`; someone scales it to 4 during the window and all four pods are ready.
    let four = Some(sampled(4, 4, 0, 0));
    let v = judge(&sick(), &[four.clone(), four.clone(), four.clone()], None);
    assert_eq!(said(&v), (Verdict::Unknown, "replicas_changed"));
    // One sample with another count is enough, also when the count is back afterwards.
    let v = judge(
        &sick(),
        &[steady(0), four.clone(), steady(0), steady(0)],
        None,
    );
    assert_eq!(said(&v), (Verdict::Unknown, "replicas_changed"));
    // Guard's own scale to 5: the samples are expected to show 5, not the baseline's 3.
    let five = Some(sampled(5, 5, 0, 0));
    let v = judge(&good(), &[five.clone(), five.clone()], Some(5));
    assert_eq!(v.0, Verdict::Improved, "{v:?}");
    let six = Some(sampled(6, 6, 0, 0));
    let v = judge(&good(), &[five.clone(), six.clone(), six], Some(5));
    assert_eq!(said(&v), (Verdict::Unknown, "replicas_changed"));
    // Someone set the count back to what it was before Guard's scale.
    let v = judge(&good(), &[five, Some(good()), Some(good())], Some(5));
    assert_eq!(said(&v), (Verdict::Unknown, "replicas_changed"));
    // A target that was gone on a sample is still reported as that.
    let v = judge(&sick(), &[four.clone(), None, four], None);
    assert_eq!(said(&v), (Verdict::Unknown, "target_disappeared"));
}

#[test]
fn a_scale_up_by_someone_else_never_reads_as_worsened() {
    // A rollback of a stalled rollout whose old pods still serve: `Available` true, one pod of the
    // new revision crash-looping. The rollback works. Then an autoscaler raises the count from 2 to
    // 4 and the new pods are still starting on the last two samples (`Available` false).
    let mut stalled = sampled(2, 2, 1, 6);
    stalled.available_condition = Some(true);
    stalled.rollout = Some(RolloutState::Stalled);
    let growing = Some(sampled(4, 2, 0, 0));
    let v = judge(
        &stalled,
        &[steady(0), steady(0), growing.clone(), growing],
        None,
    );
    assert_eq!(said(&v), (Verdict::Unknown, "replicas_changed"));
}

#[test]
fn a_target_scaled_to_zero_by_someone_else_is_not_improved() {
    // Nothing desired, nothing ready, nothing crash-looping: a workload that is switched off.
    let off = Some(sampled(0, 0, 0, 0));
    let v = judge(&sick(), &[off.clone(), off.clone(), off], None);
    assert_eq!(said(&v), (Verdict::Unknown, "replicas_changed"));
}

#[test]
fn a_scale_up_whose_new_pods_are_still_starting_is_not_settled() {
    // Guard scales 3 to 5. The same three pods serve, nothing crash-loops, and `Available` is false
    // until the new pods are available: that is not worse than before.
    let starting = Some(sampled(5, 3, 0, 0));
    let v = judge(&good(), &[starting.clone(), starting.clone()], Some(5));
    assert_eq!(said(&v), (Verdict::Unknown, "not_settled"));
    let v = judge(&good(), &vec![starting.clone(); 18], Some(5));
    assert_eq!(said(&v), (Verdict::Unknown, "not_settled"));
    // One of the two new pods is ready, the other is still starting.
    let partly = Some(sampled(5, 4, 0, 0));
    let v = judge(
        &good(),
        &[starting.clone(), partly.clone(), partly],
        Some(5),
    );
    assert_eq!(said(&v), (Verdict::Unknown, "not_settled"));
    // From a baseline that was already unhealthy: no pod lost, no more crash loops than before.
    let same = Some(sampled(5, 1, 2, 0));
    let v = judge(&bad(), &[same.clone(), same], Some(5));
    assert_eq!(said(&v), (Verdict::Unknown, "not_settled"));
    // Slow at first, then every pod ready on two samples: improved.
    let landed = Some(sampled(5, 5, 0, 0));
    let v = judge(
        &good(),
        &[starting.clone(), landed.clone(), landed.clone()],
        Some(5),
    );
    assert_eq!(v.0, Verdict::Improved, "{v:?}");
    // Ready, and then a new pod is not ready any more: a relapse.
    let v = judge(&good(), &[landed.clone(), landed, starting], Some(5));
    assert_eq!(said(&v), (Verdict::Unknown, "relapsed"));
}

#[test]
fn a_scale_up_that_loses_a_serving_pod_or_crash_loops_is_still_worsened() {
    // Fewer ready pods than before the scale.
    let lost = Some(sampled(5, 2, 0, 0));
    let v = judge(&good(), &[lost.clone(), lost.clone()], Some(5));
    assert_eq!(v.0, Verdict::Worsened, "{v:?}");
    // The new pods crash-loop, the old ones serve.
    let crashing = Some(sampled(5, 3, 2, 4));
    let v = judge(&good(), &[crashing.clone(), crashing.clone()], Some(5));
    assert_eq!(v.0, Verdict::Worsened, "{v:?}");
    // A new pod is OOM-killed.
    let mut oom = sampled(5, 3, 0, 1);
    oom.oom_killed = Some(1);
    let v = judge(&good(), &[Some(oom.clone()), Some(oom)], Some(5));
    assert_eq!(v.0, Verdict::Worsened, "{v:?}");
    // The rollout stalled.
    let mut stalled = sampled(5, 3, 0, 0);
    stalled.rollout = Some(RolloutState::Stalled);
    let v = judge(&good(), &[Some(stalled.clone()), Some(stalled)], Some(5));
    assert_eq!(v.0, Verdict::Worsened, "{v:?}");
    // One starting sample and then a lost pod on one sample only: not two worse samples.
    let starting = Some(sampled(5, 3, 0, 0));
    let v = judge(&good(), &[starting.clone(), lost.clone()], Some(5));
    assert_eq!(v.0, Verdict::NoChange, "{v:?}");
    // A lost pod on one sample, then starting again: the end of the window is not settled.
    let v = judge(&good(), &[lost, starting], Some(5));
    assert_eq!(said(&v), (Verdict::Unknown, "not_settled"));
}

#[test]
fn a_scale_down_with_too_few_ready_pods_is_worsened() {
    // The allowance for pods that are still starting is for a scale-up only.
    let short = Some(sampled(2, 1, 0, 0));
    let v = judge(&good(), &[short.clone(), short], Some(2));
    assert_eq!(v.0, Verdict::Worsened, "{v:?}");
}

// ---------------------------------------------------------------------------------------------
// Cases the rule already held against (second review round).
// ---------------------------------------------------------------------------------------------

#[test]
fn one_sample_or_a_single_ready_sample_at_the_end_is_unknown() {
    let v = judge(&sick(), &[steady(0)], None);
    assert_eq!(said(&v), (Verdict::Unknown, "too_few_samples"));
    let v = judge(&sick(), &[Some(sampled(2, 1, 0, 0)), steady(0)], None);
    assert_eq!(said(&v), (Verdict::Unknown, "not_settled"));
}

#[test]
fn a_dip_or_a_moved_restart_count_is_a_relapse() {
    // Ready, then not, then ready again with any count (higher, lower or the same).
    for after in [0, 1, 5] {
        let v = judge(
            &sick(),
            &[
                steady(1),
                Some(sampled(2, 1, 0, 1)),
                steady(after),
                steady(after),
            ],
            None,
        );
        assert_eq!(said(&v), (Verdict::Unknown, "relapsed"), "{after}");
    }
    // A count that moves in either direction while every sample is ready.
    for moved in [0, 2] {
        let v = judge(&sick(), &[steady(1), steady(1), steady(moved)], None);
        assert_eq!(said(&v), (Verdict::Unknown, "relapsed"), "{moved}");
        let v = judge(&sick(), &[steady(1), steady(moved), steady(moved)], None);
        assert_eq!(said(&v), (Verdict::Unknown, "relapsed"), "{moved}");
    }
}

#[test]
fn gone_targets_blind_samples_and_oom_kills_are_never_improved() {
    let v = judge(&sick(), &[steady(0), None, steady(0), steady(0)], None);
    assert_eq!(said(&v), (Verdict::Unknown, "target_disappeared"));

    let mut blind = sampled(2, 2, 0, 0);
    blind.restarts = None;
    let v = judge(
        &sick(),
        &[Some(blind.clone()), Some(blind), steady(0)],
        None,
    );
    assert_ne!(v.0, Verdict::Improved, "{v:?}");

    let mut oom = sampled(2, 2, 0, 0);
    oom.oom_killed = Some(1);
    let v = judge(&sick(), &[steady(0), Some(oom.clone()), Some(oom)], None);
    assert_ne!(v.0, Verdict::Improved, "{v:?}");
}

#[test]
fn a_rollout_still_moving_at_the_end_is_unknown_even_from_a_healthy_baseline() {
    let healthy = sampled(4, 4, 0, 3);
    let mut moving = sampled(4, 3, 0, 0);
    moving.rollout = Some(RolloutState::Progressing);
    moving.updated = Some(2);
    let v = judge(&healthy, &[Some(moving.clone()), Some(moving)], None);
    assert_eq!(said(&v), (Verdict::Unknown, "rollout_progressing"));
}

// ---------------------------------------------------------------------------------------------
// The pod set: a replaced pod can hide in the summed restart count (DESIGN.md section 10).
// ---------------------------------------------------------------------------------------------

/// A steady sample of two pods with the given restart sum and pod set.
fn pods(restarts: i64, pod_set: Option<i64>) -> Option<HealthSnapshot> {
    Some(HealthSnapshot {
        pod_set,
        ..sampled(2, 2, 0, restarts)
    })
}

#[test]
fn a_pod_set_that_changes_after_the_target_was_ready_is_a_relapse() {
    // Every pod replaced by a fresh one between two samples: 0 restarts before, 0 after.
    let v = judge(
        &sick(),
        &[pods(0, Some(11)), pods(0, Some(11)), pods(0, Some(42))],
        None,
    );
    assert_eq!(said(&v), (Verdict::Unknown, "relapsed"));
    // One pod with a restart replaced (its count leaves) while another container restarts once:
    // the sum stays at 1.
    let v = judge(
        &sick(),
        &[pods(1, Some(11)), pods(1, Some(42)), pods(1, Some(42))],
        None,
    );
    assert_eq!(said(&v), (Verdict::Unknown, "relapsed"));
    // The same pods from the first ready sample to the end: improved.
    let v = judge(
        &sick(),
        &[pods(1, Some(11)), pods(1, Some(11)), pods(1, Some(11))],
        None,
    );
    assert_eq!(v.0, Verdict::Improved, "{v:?}");
}

#[test]
fn pods_replaced_before_the_target_was_ready_do_not_count() {
    // A rolling restart replaces every pod; the set is compared from the first steady sample on.
    let mut rolling = sampled(2, 1, 0, 0);
    rolling.pod_set = Some(7);
    rolling.rollout = Some(RolloutState::Progressing);
    let v = judge(
        &sick(),
        &[Some(rolling), pods(0, Some(11)), pods(0, Some(11))],
        None,
    );
    assert_eq!(v.0, Verdict::Improved, "{v:?}");
}

#[test]
fn a_sample_without_a_pod_set_is_compared_by_its_restart_count_alone() {
    // A sample recorded by a Guard that did not carry the pod set.
    let v = judge(
        &sick(),
        &[pods(0, None), pods(0, Some(11)), pods(0, Some(11))],
        None,
    );
    assert_eq!(v.0, Verdict::Improved, "{v:?}");
    let v = judge(&sick(), &[pods(0, Some(11)), pods(0, None)], None);
    assert_eq!(v.0, Verdict::Improved, "{v:?}");
    let v = judge(&sick(), &[pods(0, None), pods(1, None)], None);
    assert_eq!(said(&v), (Verdict::Unknown, "relapsed"));
}
