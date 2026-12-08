//! The exact mutations (DESIGN.md section 8) and the compensations (section 10).

mod checks_support;

use checks_support::*;
use guard_core::action::{ActionName, TargetKind};
use guard_core::mutation::{FIELD_MANAGER, FLUX_FIELD_MANAGER, Mutation};
use guard_core::policy::GitopsTool;
use guard_core::preconditions::{plan_compensation, plan_mutation};
use guard_core::reason::ReasonCode;
use guard_core::request::Params;
use guard_core::snapshot::{GitopsOwner, TargetState};

const ID: &str = "act_01JFQ0000000000000000000AA";

#[test]
fn restart_patch() {
    let m = plan_mutation(
        &policy(),
        ActionName::Restart,
        &Params::Restart,
        &wl(crashing_deploy()),
        NOW,
        ID,
    )
    .unwrap();
    assert_eq!(
        m,
        Mutation::Restart {
            namespace: NS.into(),
            kind: TargetKind::Deployment,
            name: "web".into(),
            uid: "uid-web".into(),
            generation: 7,
            restarted_at: NOW.to_rfc3339_secs(),
            add_annotations_map: false,
            field_manager: FIELD_MANAGER.into(),
        }
    );
}

#[test]
fn restart_adds_the_annotations_map_and_uses_flux_manager() {
    let mut w = crashing_deploy();
    w.template_has_annotations = false;
    w.gitops = GitopsOwner::Flux;
    let m = plan_mutation(
        &policy(),
        ActionName::Restart,
        &Params::Restart,
        &wl(w.clone()),
        NOW,
        ID,
    )
    .unwrap();
    let Mutation::Restart {
        add_annotations_map,
        field_manager,
        ..
    } = m
    else {
        panic!("not a restart")
    };
    assert!(add_annotations_map);
    assert_eq!(field_manager, FLUX_FIELD_MANAGER);

    // Flux not detected by the policy: the ordinary field manager.
    let mut p = policy();
    p.gitops.detect = vec![GitopsTool::Argocd];
    let m = plan_mutation(&p, ActionName::Restart, &Params::Restart, &wl(w), NOW, ID).unwrap();
    let Mutation::Restart { field_manager, .. } = m else {
        panic!("not a restart")
    };
    assert_eq!(field_manager, FIELD_MANAGER);
}

#[test]
fn scale_write() {
    let m = plan_mutation(
        &policy(),
        ActionName::Scale,
        &Params::Scale { replicas: 5 },
        &wl(healthy_deploy()),
        NOW,
        ID,
    )
    .unwrap();
    assert_eq!(
        m,
        Mutation::Scale {
            namespace: NS.into(),
            kind: TargetKind::Deployment,
            name: "web".into(),
            uid: "uid-web".into(),
            from: 3,
            to: 5,
        }
    );
}

#[test]
fn rollback_patch() {
    let m = plan_mutation(
        &policy(),
        ActionName::Rollback,
        &Params::Rollback { to_revision: None },
        &wl(crashing_deploy()),
        NOW,
        ID,
    )
    .unwrap();
    assert_eq!(
        m,
        Mutation::Rollback {
            namespace: NS.into(),
            name: "web".into(),
            uid: "uid-web".into(),
            generation: 7,
            from_revision: 2,
            to_revision: 1,
            to_template_hash: "h1".into(),
            template: template("h1"),
        }
    );
    let mut w = crashing_deploy();
    w.history.push(revision(3, "h3"));
    w.revision = Some(3);
    w.current_template_hash = Some("h3".into());
    let m = plan_mutation(
        &policy(),
        ActionName::Rollback,
        &Params::Rollback { to_revision: None },
        &wl(w.clone()),
        NOW,
        ID,
    )
    .unwrap();
    assert!(matches!(m, Mutation::Rollback { to_revision: 2, .. }));
    let m = plan_mutation(
        &policy(),
        ActionName::Rollback,
        &Params::Rollback {
            to_revision: Some(1),
        },
        &wl(w),
        NOW,
        ID,
    )
    .unwrap();
    assert!(matches!(m, Mutation::Rollback { to_revision: 1, .. }));
}

#[test]
fn eviction() {
    let m = plan_mutation(
        &policy(),
        ActionName::DeletePod,
        &Params::DeletePod {
            grace_period_seconds: Some(30),
        },
        &pod(crashing_pod()),
        NOW,
        ID,
    )
    .unwrap();
    assert_eq!(
        m,
        Mutation::EvictPod {
            namespace: NS.into(),
            name: "web-h2-abcde".into(),
            uid: "uid-pod".into(),
            grace_period_seconds: Some(30),
            evict: true,
        }
    );
    let mut p = policy();
    p.actions.delete_pod.evict = false;
    let m = plan_mutation(
        &p,
        ActionName::DeletePod,
        &Params::DeletePod {
            grace_period_seconds: None,
        },
        &pod(crashing_pod()),
        NOW,
        ID,
    )
    .unwrap();
    assert!(matches!(m, Mutation::EvictPod { evict: false, .. }));
}

#[test]
fn plans_refuse_what_they_cannot_build() {
    let mut p = policy();
    p.experimental.statefulset_daemonset = false;
    let missing = snap(TargetState::Missing);
    let e =
        plan_mutation(&p, ActionName::Restart, &Params::Restart, &missing, NOW, ID).unwrap_err();
    assert_eq!(e.code, ReasonCode::TargetNotFound);
    let e = plan_mutation(
        &p,
        ActionName::Restart,
        &Params::Restart,
        &pod(crashing_pod()),
        NOW,
        ID,
    )
    .unwrap_err();
    assert_eq!(e.code, ReasonCode::PreconditionUnknown);
    let e = plan_mutation(
        &p,
        ActionName::Restart,
        &Params::Scale { replicas: 2 },
        &wl(crashing_deploy()),
        NOW,
        ID,
    )
    .unwrap_err();
    assert_eq!(e.code, ReasonCode::InvalidParams);
    let mut w = crashing_deploy();
    w.history.retain(|h| h.revision == 2);
    let e = plan_mutation(
        &p,
        ActionName::Rollback,
        &Params::Rollback { to_revision: None },
        &wl(w),
        NOW,
        ID,
    )
    .unwrap_err();
    assert_eq!(e.code, ReasonCode::NoPreviousRevision);
    let e = plan_mutation(
        &p,
        ActionName::Cordon,
        &Params::Cordon,
        &wl(crashing_deploy()),
        NOW,
        ID,
    )
    .unwrap_err();
    assert_eq!(e.code, ReasonCode::ActionNotPermitted);
    let mut w = crashing_deploy();
    w.kind = TargetKind::DaemonSet;
    let e = plan_mutation(&p, ActionName::Restart, &Params::Restart, &wl(w), NOW, ID).unwrap_err();
    assert_eq!(e.code, ReasonCode::KindNotSupported);
}

// ---- compensation ----

fn scaled() -> Mutation {
    Mutation::Scale {
        namespace: NS.into(),
        kind: TargetKind::Deployment,
        name: "web".into(),
        uid: "uid-web".into(),
        from: 3,
        to: 5,
    }
}

#[test]
fn scale_back() {
    let mut w = healthy_deploy();
    w.desired = 5;
    let m = plan_compensation(&scaled(), &wl(w.clone()), NOW, ID).unwrap();
    assert_eq!(
        m,
        Mutation::Scale {
            namespace: NS.into(),
            kind: TargetKind::Deployment,
            name: "web".into(),
            uid: "uid-web".into(),
            from: 5,
            to: 3,
        }
    );
    // A third party changed the count during the window.
    w.desired = 4;
    let e = plan_compensation(&scaled(), &wl(w.clone()), NOW, ID).unwrap_err();
    assert_eq!(e.code, ReasonCode::TargetChanged);
    // Another object with the same name.
    w.desired = 5;
    w.uid = "uid-new".into();
    let e = plan_compensation(&scaled(), &wl(w), NOW, ID).unwrap_err();
    assert_eq!(e.code, ReasonCode::TargetChanged);
    let e = plan_compensation(&scaled(), &snap(TargetState::Missing), NOW, ID).unwrap_err();
    assert_eq!(e.code, ReasonCode::TargetNotFound);
}

fn rolled_back() -> Mutation {
    Mutation::Rollback {
        namespace: NS.into(),
        name: "web".into(),
        uid: "uid-web".into(),
        generation: 7,
        from_revision: 2,
        to_revision: 1,
        to_template_hash: "h1".into(),
        template: template("h1"),
    }
}

/// The Deployment after the rollback: the destination ReplicaSet was renumbered to revision 3.
fn after_rollback() -> guard_core::snapshot::WorkloadFacts {
    let mut w = crashing_deploy();
    w.generation = 8;
    w.observed_generation = Some(8);
    w.revision = Some(3);
    w.current_template_hash = Some("h1".into());
    w.history = vec![revision(2, "h2"), revision(3, "h1")];
    w
}

#[test]
fn roll_forward() {
    let m = plan_compensation(&rolled_back(), &wl(after_rollback()), NOW, ID).unwrap();
    assert_eq!(
        m,
        Mutation::Rollback {
            namespace: NS.into(),
            name: "web".into(),
            uid: "uid-web".into(),
            generation: 8,
            from_revision: 3,
            to_revision: 2,
            to_template_hash: "h2".into(),
            template: template("h2"),
        }
    );
    // Someone rolled out something else meanwhile.
    let mut w = after_rollback();
    w.current_template_hash = Some("h9".into());
    let e = plan_compensation(&rolled_back(), &wl(w), NOW, ID).unwrap_err();
    assert_eq!(e.code, ReasonCode::TargetChanged);
    // The revision it left is gone.
    let mut w = after_rollback();
    w.history.retain(|h| h.revision != 2);
    let e = plan_compensation(&rolled_back(), &wl(w), NOW, ID).unwrap_err();
    assert_eq!(e.code, ReasonCode::TargetChanged);
}

#[test]
fn no_compensation_for_restart_or_eviction() {
    let restart = plan_mutation(
        &policy(),
        ActionName::Restart,
        &Params::Restart,
        &wl(crashing_deploy()),
        NOW,
        ID,
    )
    .unwrap();
    assert!(plan_compensation(&restart, &wl(crashing_deploy()), NOW, ID).is_err());
    assert!(!guard_core::preconditions::has_compensation(&restart));
    assert!(guard_core::preconditions::has_compensation(&scaled()));
    assert!(guard_core::preconditions::has_compensation(&rolled_back()));
}
