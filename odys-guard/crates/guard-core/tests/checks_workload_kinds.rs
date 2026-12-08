//! StatefulSets and DaemonSets (Phase 2, lane C), behind `experimental.statefulset_daemonset`: the
//! live preconditions that differ from a Deployment's (update strategy, partition, OrderedReady), the
//! kind gate on `delete_pod` through the pod's owner, and the mutations built for them.

mod checks_support;

use checks_support::*;
use guard_core::action::{ActionName, TargetKey, TargetKind};
use guard_core::mutation::{FIELD_MANAGER, Mutation};
use guard_core::policy::Policy;
use guard_core::preconditions::{live_checks, plan_compensation, plan_mutation};
use guard_core::reason::ReasonCode;
use guard_core::request::Params;
use guard_core::snapshot::{OwnerKind, PodOwner, Snapshot, WorkloadFacts};

const ID: &str = "act_01JFQ0000000000000000000AA";

fn on() -> Policy {
    let mut p = policy();
    p.experimental.statefulset_daemonset = true;
    p
}

/// A crash-looping StatefulSet `shop/web` (Parallel pod management, RollingUpdate, no partition).
fn sts() -> WorkloadFacts {
    let mut w = crashing_deploy();
    w.kind = TargetKind::StatefulSet;
    w.revision = None;
    w.history = vec![];
    w.current_template_hash = None;
    w.available_condition = None;
    w
}

/// A crash-looping DaemonSet `shop/web` on three nodes.
fn ds() -> WorkloadFacts {
    let mut w = sts();
    w.kind = TargetKind::DaemonSet;
    w
}

fn healthy_sts() -> WorkloadFacts {
    let mut w = healthy_deploy();
    w.kind = TargetKind::StatefulSet;
    w.available_condition = None;
    w.revision = None;
    w.history = vec![];
    w.current_template_hash = None;
    w
}

fn restart(p: &Policy, w: WorkloadFacts) -> guard_core::preconditions::Findings {
    live_checks(p, ActionName::Restart, &Params::Restart, None, &wl(w), NOW).0
}

fn detail_reason(f: &guard_core::preconditions::Findings, code: ReasonCode) -> Option<String> {
    f.deny
        .iter()
        .chain(f.block.iter())
        .find(|r| r.code == code)
        .and_then(|r| r.detail.as_ref())
        .and_then(|d| d.get("reason"))
        .and_then(|v| v.as_str())
        .map(str::to_string)
}

#[test]
fn switch_off_refuses_every_mutation_of_the_two_kinds() {
    for w in [sts(), ds()] {
        let f = restart(&off(), w);
        assert_eq!(deny_codes(&f), vec![ReasonCode::KindNotSupported]);
        assert_eq!(
            detail_reason(&f, ReasonCode::KindNotSupported).as_deref(),
            Some("not_implemented")
        );
    }
    let (f, _) = live_checks(
        &off(),
        ActionName::Scale,
        &Params::Scale { replicas: 4 },
        None,
        &wl(sts()),
        NOW,
    );
    assert_eq!(deny_codes(&f), vec![ReasonCode::KindNotSupported]);
}

#[test]
fn restart_of_a_crash_looping_statefulset_or_daemonset_passes_with_the_switch_on() {
    for w in [sts(), ds()] {
        let kind = w.kind;
        let (f, facts) = live_checks(
            &on(),
            ActionName::Restart,
            &Params::Restart,
            None,
            &wl(w),
            NOW,
        );
        assert!(f.is_clear(), "{kind}: {f:#?}");
        assert_eq!(
            facts.target_key,
            Some(TargetKey(format!("shop/{kind}/web")))
        );
        assert_eq!(facts.pods_affected, 3);
    }
}

#[test]
fn healthy_statefulset_restart_is_blocked() {
    let f = restart(&on(), healthy_sts());
    assert_eq!(block_codes(&f), vec![ReasonCode::TargetHealthy]);
}

#[test]
fn on_delete_rolls_nothing_and_is_refused() {
    for w in [sts(), ds()] {
        let mut w = w;
        w.on_delete = true;
        let f = restart(&on(), w);
        assert_eq!(block_codes(&f), vec![ReasonCode::TargetPaused], "{f:#?}");
        assert_eq!(
            detail_reason(&f, ReasonCode::TargetPaused).as_deref(),
            Some("on_delete")
        );
    }
}

#[test]
fn a_partition_limits_the_pods_a_restart_replaces() {
    let mut w = sts();
    w.partition = 1;
    let (f, facts) = live_checks(
        &on(),
        ActionName::Restart,
        &Params::Restart,
        None,
        &wl(w),
        NOW,
    );
    assert!(f.is_clear(), "{f:#?}");
    assert_eq!(facts.pods_affected, 2);

    // A partition at or above the replica count updates no pod.
    let mut w = sts();
    w.partition = 3;
    let f = restart(&on(), w);
    assert_eq!(block_codes(&f), vec![ReasonCode::TargetPaused]);
    assert_eq!(
        detail_reason(&f, ReasonCode::TargetPaused).as_deref(),
        Some("partitioned")
    );
}

#[test]
fn ordered_ready_with_a_pod_not_ready_does_not_roll() {
    let mut w = sts();
    w.ordered_ready = true;
    let f = restart(&on(), w);
    assert_eq!(block_codes(&f), vec![ReasonCode::TargetPaused], "{f:#?}");
    assert_eq!(
        detail_reason(&f, ReasonCode::TargetPaused).as_deref(),
        Some("ordered_ready_blocked")
    );
    // Every pod ready but one container restarting: still ready, the controller rolls.
    let mut w = sts();
    w.ordered_ready = true;
    w.ready = w.desired;
    w.problems.not_ready_pods = 0;
    let f = restart(&on(), w);
    assert!(f.is_clear(), "{f:#?}");
}

#[test]
fn scale_of_a_statefulset_follows_the_deployment_rules() {
    let p = on();
    let mut h = healthy_sts();
    h.problems = Default::default();
    let up = live_checks(
        &p,
        ActionName::Scale,
        &Params::Scale { replicas: 4 },
        None,
        &wl(h.clone()),
        NOW,
    )
    .0;
    assert!(up.is_clear(), "{up:#?}");
    assert!(approval_whys(&up).iter().all(|w| w == "tier"), "{up:#?}");
    let down = live_checks(
        &p,
        ActionName::Scale,
        &Params::Scale { replicas: 2 },
        None,
        &wl(h),
        NOW,
    )
    .0;
    assert!(
        approval_whys(&down).contains(&"decrease".to_string()),
        "{down:#?}"
    );
}

fn sts_pod() -> Snapshot {
    let mut p = crashing_pod();
    p.name = "web-1".into();
    p.owner = PodOwner::Workload {
        kind: OwnerKind::StatefulSet,
        name: "web".into(),
        uid: "uid-web".into(),
    };
    p.owner_facts = Some(Box::new(sts()));
    pod(p)
}

fn ds_pod() -> Snapshot {
    let mut p = crashing_pod();
    p.name = "web-x7k2p".into();
    p.owner = PodOwner::Workload {
        kind: OwnerKind::DaemonSet,
        name: "web".into(),
        uid: "uid-web".into(),
    };
    p.owner_facts = Some(Box::new(ds()));
    pod(p)
}

const DEL: Params = Params::DeletePod {
    grace_period_seconds: None,
};

#[test]
fn delete_pod_of_a_statefulset_or_daemonset_pod_follows_the_switch() {
    for (s, kind) in [(sts_pod(), "StatefulSet"), (ds_pod(), "DaemonSet")] {
        let (f, _) = live_checks(&off(), ActionName::DeletePod, &DEL, None, &s, NOW);
        assert_eq!(deny_codes(&f), vec![ReasonCode::KindNotSupported], "{f:#?}");
        assert_eq!(
            detail_reason(&f, ReasonCode::KindNotSupported).as_deref(),
            Some("not_implemented")
        );
        let e = plan_mutation(&off(), ActionName::DeletePod, &DEL, &s, NOW, ID).unwrap_err();
        assert_eq!(e.code, ReasonCode::KindNotSupported);

        let (f, facts) = live_checks(&on(), ActionName::DeletePod, &DEL, None, &s, NOW);
        assert!(f.is_clear(), "{kind}: {f:#?}");
        assert_eq!(
            facts.target_key,
            Some(TargetKey(format!("shop/{kind}/web")))
        );
        assert_eq!(facts.owner_replicas, Some(3));
        assert!(plan_mutation(&on(), ActionName::DeletePod, &DEL, &s, NOW, ID).is_ok());
    }
}

#[test]
fn mutations_carry_the_kind() {
    let m = plan_mutation(
        &on(),
        ActionName::Restart,
        &Params::Restart,
        &wl(ds()),
        NOW,
        ID,
    )
    .unwrap();
    assert_eq!(
        m,
        Mutation::Restart {
            namespace: NS.into(),
            kind: TargetKind::DaemonSet,
            name: "web".into(),
            uid: "uid-web".into(),
            generation: 7,
            restarted_at: NOW.to_rfc3339_secs(),
            add_annotations_map: false,
            field_manager: FIELD_MANAGER.into(),
        }
    );
    let m = plan_mutation(
        &on(),
        ActionName::Scale,
        &Params::Scale { replicas: 5 },
        &wl(healthy_sts()),
        NOW,
        ID,
    )
    .unwrap();
    assert!(matches!(
        m,
        Mutation::Scale {
            kind: TargetKind::StatefulSet,
            from: 3,
            to: 5,
            ..
        }
    ));
    // The scale-back of a worsened StatefulSet scale needs no switch: it undoes Guard's own change.
    let mut after = healthy_sts();
    after.desired = 5;
    let back = plan_compensation(&m, &wl(after), NOW, ID).unwrap();
    assert!(matches!(
        back,
        Mutation::Scale {
            kind: TargetKind::StatefulSet,
            from: 5,
            to: 3,
            ..
        }
    ));
}

/// A staged canary: partition 2 of 3 with an update pending leaves `updatedReplicas` at 1 by design.
/// Every pod is ready, so the StatefulSet is healthy and a restart meets `when_healthy` like a
/// Deployment would; `status` says healthy.
#[test]
fn a_healthy_partitioned_statefulset_with_an_update_pending_is_healthy() {
    let mut w = healthy_sts();
    w.partition = 2;
    w.updated = 1;
    assert!(guard_core::health::workload_healthy(&w));
    let f = restart(&on(), w.clone());
    assert_eq!(block_codes(&f), vec![ReasonCode::TargetHealthy], "{f:#?}");
    // Fewer updated pods than the partition leaves: not healthy (the rollout is not done).
    w.updated = 0;
    assert!(!guard_core::health::workload_healthy(&w));
    // A partition says nothing about a Deployment's updated count.
    let mut d = healthy_deploy();
    d.partition = 2;
    d.updated = 1;
    assert!(!guard_core::health::workload_healthy(&d));
}

/// A StatefulSet or DaemonSet whose update stalled on a crash-looping pod waits for that pod without
/// limit, and rollback is Deployment-only: delete_pod of a pod that is not healthy is the remedy
/// (`ordered_ready_blocked` names it), so the stalled owner does not hold it. A healthy pod of a stalled
/// owner, and any pod of a stalled Deployment, stay held.
#[test]
fn delete_pod_of_an_unhealthy_pod_of_a_stalled_statefulset_or_daemonset_runs() {
    use guard_core::snapshot::RolloutState;
    let stalled = |s: Snapshot| -> Snapshot {
        let mut s = s;
        if let guard_core::snapshot::TargetState::Pod(p) = &mut s.target {
            p.owner_facts.as_mut().unwrap().rollout = RolloutState::Stalled;
            p.owner_facts.as_mut().unwrap().rollout_completed_at = None;
        }
        s
    };
    for s in [stalled(sts_pod()), stalled(ds_pod())] {
        let (f, _) = live_checks(&on(), ActionName::DeletePod, &DEL, None, &s, NOW);
        assert!(f.is_clear(), "{f:#?}");
        let mut healthy = s.clone();
        if let guard_core::snapshot::TargetState::Pod(p) = &mut healthy.target {
            p.ready = true;
            p.problems = Default::default();
        }
        let (f, _) = live_checks(&on(), ActionName::DeletePod, &DEL, None, &healthy, NOW);
        assert!(
            block_codes(&f).contains(&ReasonCode::RolloutInProgress),
            "{f:#?}"
        );
    }
    let mut p = crashing_pod();
    p.owner_facts.as_mut().unwrap().rollout = RolloutState::Stalled;
    let (f, _) = live_checks(&on(), ActionName::DeletePod, &DEL, None, &pod(p), NOW);
    assert_eq!(
        block_codes(&f),
        vec![ReasonCode::RolloutInProgress],
        "{f:#?}"
    );
}

/// The default policy with `experimental.statefulset_daemonset` turned off.
fn off() -> Policy {
    let mut p = policy();
    p.experimental.statefulset_daemonset = false;
    p
}
