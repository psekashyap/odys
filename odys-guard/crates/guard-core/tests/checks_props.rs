//! Properties of the checks: limits hold for any input, unknown never allows, free text never decides,
//! and a verdict is never `improved` on samples section 10 calls unknown.

mod checks_support;

use checks_support::*;
use guard_core::action::ActionName;
use guard_core::health::HealthSnapshot;
use guard_core::policy::Policy;
use guard_core::preconditions::{live_checks, live_checks_result, static_checks};
use guard_core::reason::ReasonCode;
use guard_core::request::{EvidenceCheck, Params, SignalType};
use guard_core::snapshot::{
    GitopsOwner, NamespaceState, RolloutState, SnapshotResult, WorkloadFacts,
};
use guard_core::verdict::{Verdict, judge};
use proptest::prelude::*;

fn arb_rollout() -> impl Strategy<Value = RolloutState> {
    prop_oneof![
        Just(RolloutState::Complete),
        Just(RolloutState::Progressing),
        Just(RolloutState::Stalled)
    ]
}

fn arb_gitops() -> impl Strategy<Value = GitopsOwner> {
    prop_oneof![
        Just(GitopsOwner::None),
        Just(GitopsOwner::Argocd),
        Just(GitopsOwner::Flux),
        Just(GitopsOwner::Marker)
    ]
}

prop_compose! {
    fn arb_workload()(
        desired in 0i64..200,
        ready in 0i64..200,
        updated in 0i64..200,
        available in 0i64..200,
        crash in 0i64..5,
        oom in 0i64..3,
        restarted in 0i64..5,
        paused in any::<bool>(),
        hpa in any::<bool>(),
        rollout in arb_rollout(),
        gitops in arb_gitops(),
        lag in 0i64..2,
        settled_ago in 0i64..600_000,
        avail_cond in proptest::option::of(any::<bool>()),
    ) -> WorkloadFacts {
        let mut w = healthy_deploy();
        w.desired = desired;
        w.ready = ready;
        w.updated = updated;
        w.available = available;
        w.problems.crashlooping = crash;
        w.problems.oom_killed_recent = oom;
        w.problems.restarted_recent = restarted;
        w.paused = paused;
        w.hpa = hpa;
        w.rollout = rollout;
        w.gitops = gitops;
        w.observed_generation = Some(w.generation - lag);
        w.rollout_completed_at = Some(guard_core::UnixMillis(NOW.0 - settled_ago));
        w.available_condition = avail_cond;
        w
    }
}

fn arb_action_params() -> impl Strategy<Value = (ActionName, Params)> {
    prop_oneof![
        Just((ActionName::Restart, Params::Restart)),
        (0i64..300).prop_map(|n| (ActionName::Scale, Params::Scale { replicas: n })),
        proptest::option::of(0i64..5)
            .prop_map(|t| (ActionName::Rollback, Params::Rollback { to_revision: t })),
    ]
}

fn arb_policy() -> impl Strategy<Value = Policy> {
    (1i64..60, 1i64..60, 1i64..30, 1i64..300, any::<bool>()).prop_map(
        |(restart_max, rollback_max, max_step, pct, suppress)| {
            let mut p = policy();
            p.actions.restart.max_pods = restart_max;
            p.actions.rollback.max_pods = rollback_max;
            p.actions.scale.bounds.max_step = max_step;
            p.actions.scale.bounds.max_step_percent = pct;
            p.actions.scale.bounds.max_replicas = 10_000;
            p.actions.scale.bounds.min_replicas = 0;
            p.actions.scale.bounds.allow_zero = true;
            p.rollout.suppress = suppress;
            p
        },
    )
}

fn ceil_pct(n: i64, pct: i64) -> i64 {
    (n * pct + 99) / 100
}

proptest! {
    #![proptest_config(ProptestConfig::with_cases(2000))]

    /// Whatever the workload and the policy, a request the live stage does not refuse never touches
    /// more pods than the per-action limit allows.
    #[test]
    fn blast_radius_never_exceeds_the_limit(
        w in arb_workload(),
        p in arb_policy(),
        (action, params) in arb_action_params(),
    ) {
        let (f, facts) = live_checks(&p, action, &params, None, &wl(w.clone()), NOW);
        if f.is_clear() {
            let current = w.desired.max(w.ready).max(w.available).max(w.updated);
            match (action, &params) {
                (ActionName::Restart, _) => {
                    prop_assert!(facts.pods_affected <= p.actions.restart.max_pods);
                    prop_assert!(current <= p.actions.restart.max_pods);
                }
                (ActionName::Rollback, _) => {
                    prop_assert!(facts.pods_affected <= p.actions.rollback.max_pods);
                    prop_assert!(current <= p.actions.rollback.max_pods);
                }
                (ActionName::Scale, Params::Scale { replicas }) => {
                    let step = (replicas - w.desired).abs();
                    prop_assert_eq!(facts.pods_affected, step);
                    prop_assert!(step <= p.actions.scale.bounds.max_step);
                    prop_assert!(step <= ceil_pct(w.desired, p.actions.scale.bounds.max_step_percent));
                }
                _ => unreachable!(),
            }
        }
    }

    /// Near the limit, exactly: restart and rollback are refused with `blast_radius_exceeded` if and
    /// only if the workload's current size exceeds `max_pods`.
    #[test]
    fn max_pods_is_exact(
        limit in 1i64..40,
        d in -2i64..3, r in -2i64..3, u in -2i64..3, a in -2i64..3,
        rollback in any::<bool>(),
    ) {
        let mut p = policy();
        p.actions.restart.max_pods = limit;
        p.actions.rollback.max_pods = limit;
        let mut w = crashing_deploy();
        w.desired = (limit + d).max(0);
        w.ready = (limit + r).max(0).min(w.desired.saturating_sub(1)).max(0);
        w.updated = (limit + u).max(0);
        w.available = (limit + a).max(0);
        let current = w.desired.max(w.ready).max(w.updated).max(w.available);
        let (action, params) = if rollback {
            (ActionName::Rollback, Params::Rollback { to_revision: None })
        } else {
            (ActionName::Restart, Params::Restart)
        };
        let (f, facts) = live_checks(&p, action, &params, None, &wl(w), NOW);
        let refused = f.block.iter().any(|r| r.code == ReasonCode::BlastRadiusExceeded);
        prop_assert_eq!(refused, current > limit);
        if f.is_clear() {
            prop_assert!(facts.pods_affected <= limit);
        }
    }

    /// The scale step is refused if and only if it exceeds the smaller of `max_step` and
    /// `max_step_percent` of the current count, rounded up.
    #[test]
    fn scale_step_is_exact(
        current in 0i64..40,
        to in 0i64..80,
        max_step in 1i64..20,
        pct in 1i64..300,
    ) {
        let mut p = policy();
        p.actions.scale.bounds.max_step = max_step;
        p.actions.scale.bounds.max_step_percent = pct;
        let mut w = healthy_deploy();
        w.desired = current;
        w.ready = current;
        w.updated = current;
        w.available = current;
        let (f, facts) = live_checks(&p, ActionName::Scale, &Params::Scale { replicas: to }, None, &wl(w), NOW);
        let step = (to - current).abs();
        let limit = max_step.min(ceil_pct(current, pct));
        let refused = f.deny.iter().any(|r| r.code == ReasonCode::ParamOutOfBounds);
        prop_assert_eq!(refused, step > limit);
        prop_assert_eq!(facts.pods_affected, step);
    }

    /// An incomplete snapshot, an unread namespace or a snapshot of another object never yields a
    /// clear stage.
    #[test]
    fn unknown_never_allows(
        w in arb_workload(),
        p in arb_policy(),
        (action, params) in arb_action_params(),
        what in "[a-z: 0-9]{0,30}",
        which in 0u8..3,
    ) {
        let target = deploy_target("web");
        let result = match which {
            0 => SnapshotResult::Incomplete { what },
            1 => {
                let mut s = wl(w);
                s.namespace = None;
                SnapshotResult::Complete { snapshot: s }
            }
            _ => {
                let mut w = w;
                w.name = "other".into();
                SnapshotResult::Complete { snapshot: wl(w) }
            }
        };
        let (f, _) = live_checks_result(&p, &target, action, &params, None, &result, NOW);
        prop_assert!(!f.is_clear());
        prop_assert!(f.block.iter().any(|r| r.code == ReasonCode::PreconditionUnknown));
    }

    /// Changing only free-text fields (reason, summary, queries, links, requester labels, decision
    /// reference) never changes a finding.
    #[test]
    fn free_text_never_decides(
        w in arb_workload(),
        (action, params) in arb_action_params(),
        reason in ".{0,64}",
        summary in ".{0,64}",
        query in ".{0,64}",
        link in ".{0,64}",
        agent in ".{0,32}",
        claimed in proptest::option::of(0i64..5),
    ) {
        let p = policy();
        let mut sig = signal(SignalType::PodsCrashlooping, claimed);
        let mut e = evidence(vec![sig.clone()]);
        let mut req = request(action, Some(deploy_target("web")), params.clone());
        req.evidence = EvidenceCheck::Valid { evidence: e.clone() };
        let s = wl(w);
        let a_static = static_checks(&p, &req, GUARD_NS);
        let a_live = live_checks(&p, action, &params, Some(&e), &s, NOW);

        sig.query = Some(query);
        e.signals = vec![sig];
        e.summary = Some(summary);
        e.links = vec![link];
        req.reason = Some(reason);
        req.labels.agent = Some(agent);
        req.decision_ref = Some("ref".into());
        req.evidence = EvidenceCheck::Valid { evidence: e.clone() };
        prop_assert_eq!(static_checks(&p, &req, GUARD_NS), a_static);
        prop_assert_eq!(live_checks(&p, action, &params, Some(&e), &s, NOW), a_live);
    }

    /// A namespace that is missing or terminating always refuses.
    #[test]
    fn gone_namespace_refuses(
        w in arb_workload(),
        (action, params) in arb_action_params(),
        terminating in any::<bool>(),
    ) {
        let mut s = wl(w);
        s.namespace = Some(if terminating { NamespaceState::Terminating } else { NamespaceState::Missing });
        let (f, _) = live_checks(&policy(), action, &params, None, &s, NOW);
        prop_assert!(f.block.iter().any(|r| r.code == ReasonCode::TargetNotFound));
    }
}

fn arb_snapshot() -> impl Strategy<Value = HealthSnapshot> {
    (
        0i64..6,
        0i64..6,
        0i64..4,
        0i64..3,
        proptest::option::of(any::<bool>()),
        arb_rollout(),
    )
        .prop_map(
            |(desired, ready, crash, oom, avail, rollout)| HealthSnapshot {
                desired: Some(desired),
                ready: Some(ready),
                available: Some(ready),
                updated: Some(desired),
                crashlooping: Some(crash),
                oom_killed: Some(oom),
                available_condition: avail,
                rollout: Some(rollout),
                revision: Some(1),
                ..HealthSnapshot::default()
            },
        )
}

proptest! {
    #![proptest_config(ProptestConfig::with_cases(2000))]

    /// Any missing sample, fewer than two samples, or a rollout still progressing at the end is
    /// `unknown`; never `improved`.
    #[test]
    fn judge_never_improves_on_unknown_samples(
        before in arb_snapshot(),
        mut samples in proptest::collection::vec(proptest::option::of(arb_snapshot()), 0..8),
        hole in any::<proptest::sample::Index>(),
        desired_after in proptest::option::of(0i64..8),
        progressing_end in any::<bool>(),
    ) {
        let mut must_be_unknown = samples.len() < 2 || samples.iter().any(Option::is_none);
        if !samples.is_empty() && !must_be_unknown && progressing_end {
            let last = samples.len() - 1;
            if let Some(s) = samples[last].as_mut() {
                s.rollout = Some(RolloutState::Progressing);
            }
            must_be_unknown = true;
        }
        if !samples.is_empty() && !must_be_unknown && hole.index(3) == 0 {
            let i = hole.index(samples.len());
            samples[i] = None;
            must_be_unknown = true;
        }
        let (v, why) = judge(&before, &samples, desired_after);
        if must_be_unknown {
            prop_assert_eq!(v, Verdict::Unknown);
            prop_assert!(why.is_some());
        }
        prop_assert!(v != Verdict::Improved || samples.len() >= 2);
    }

    /// Improved and worsened both need the last two samples to agree.
    #[test]
    fn judge_needs_two_agreeing_samples(
        before in arb_snapshot(),
        samples in proptest::collection::vec(arb_snapshot().prop_map(Some), 2..6),
    ) {
        let (v, _) = judge(&before, &samples, None);
        let b = guard_core::verdict::badness(&before, None);
        let n = samples.len();
        let last: Vec<_> = samples[n - 2..]
            .iter()
            .map(|s| guard_core::verdict::badness(s.as_ref().unwrap(), None))
            .collect();
        match v {
            Verdict::Improved => prop_assert!(last.iter().all(|x| *x < b)),
            Verdict::Worsened => prop_assert!(last.iter().all(|x| *x > b)),
            _ => {}
        }
    }
}
