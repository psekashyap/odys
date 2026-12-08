//! cordon and uncordon through the kernel (lane D), and the compensations of DESIGN.md section 10 that
//! the Phase 1 flows do not cover (lane E): uncordon after a worsened cordon, roll forward after a
//! worsened rollback, and the checks at the compensation's commit.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

mod kernel_support;

use guard_audit::UnixMillis;
use guard_core::action::{ActionName, Target, TargetKind};
use guard_core::kernel::Committed;
use guard_core::mutation::{ExecResult, Mutation};
use guard_core::policy::{Policy, Tier};
use guard_core::reason::{Mode, ReasonCode as C, Status};
use guard_core::request::Params;
use guard_core::resource::CompensationState;
use guard_core::snapshot::*;
use guard_core::verdict::Verdict;
use kernel_support::*;

fn node_target(name: &str) -> Target {
    Target {
        namespace: None,
        kind: TargetKind::Node,
        name: name.into(),
    }
}

fn on() -> Policy {
    let mut p = policy();
    p.experimental.cordon = true;
    p
}

fn node_facts(cordoned_by: Option<&str>, unschedulable: bool, rv: &str) -> NodeFacts {
    NodeFacts {
        name: "worker-1".into(),
        uid: "uid-worker-1".into(),
        resource_version: rv.into(),
        unschedulable,
        ready: true,
        pressure: false,
        control_plane: false,
        tainted: false,
        cordoned_by_guard: cordoned_by.map(str::to_string),
        cordoned_nodes: i64::from(unschedulable),
        schedulable_workers: if unschedulable { 2 } else { 3 },
        guard_cordoned_nodes: i64::from(unschedulable && cordoned_by.is_some()),
    }
}

fn node_snap(n: NodeFacts, now: UnixMillis) -> SnapshotResult {
    SnapshotResult::Complete {
        snapshot: Snapshot {
            read_at: now,
            namespace: None,
            target: TargetState::Node(Box::new(n)),
        },
    }
}

fn cordon_req() -> guard_core::request::ValidatedRequest {
    request(
        agent(),
        ActionName::Cordon,
        node_target("worker-1"),
        Params::Cordon,
        T0,
    )
}

/// A cordon of `worker-1`, approved and executed. Returns its id.
fn cordoned(s: &mut Shell) -> String {
    let free = node_snap(node_facts(None, false, "100"), s.now);
    let id = s.submit(&cordon_req(), &free);
    assert_eq!(
        s.status(&id),
        Some(Status::PendingApproval),
        "{:?}",
        s.codes(&id)
    );
    assert!(s.decide(&id, &operator(), true, &free).unwrap());
    assert_eq!(s.status(&id), Some(Status::Executed), "{:?}", s.codes(&id));
    id
}

#[test]
fn an_approved_cordon_patches_the_node_with_its_own_id() {
    let mut s = Shell::new(on());
    let id = cordoned(&mut s);
    assert_eq!(
        s.k.state().actions[&id]
            .target_key
            .as_ref()
            .map(|k| k.0.as_str()),
        Some("Node/worker-1")
    );
    let started = s
        .log
        .iter()
        .find(|r| {
            r.action_id.as_deref() == Some(id.as_str())
                && r.ty == guard_audit::RecordType::ExecutionStarted
        })
        .expect("execution_started");
    let m: Mutation = serde_json::from_value(started.data["mutation"].clone()).expect("mutation");
    assert_eq!(
        m,
        Mutation::SetUnschedulable {
            node: "worker-1".into(),
            uid: "uid-worker-1".into(),
            resource_version: "100".into(),
            unschedulable: true,
            action_id: id.clone(),
            cordoned_by: None,
        }
    );
    s.assert_replay_matches();
}

#[test]
fn an_approval_does_not_carry_over_to_a_node_cordoned_meanwhile() {
    let mut s = Shell::new(on());
    let free = node_snap(node_facts(None, false, "100"), s.now);
    let id = s.submit(&cordon_req(), &free);
    assert_eq!(s.status(&id), Some(Status::PendingApproval));
    let taken = node_snap(node_facts(None, true, "101"), s.now);
    assert!(!s.decide(&id, &operator(), true, &taken).unwrap());
    assert_eq!(s.status(&id), Some(Status::Blocked));
    assert!(
        s.codes(&id).contains(&C::TargetChanged)
            || s.codes(&id).contains(&C::AlreadyInDesiredState),
        "{:?}",
        s.codes(&id)
    );
}

#[test]
fn a_second_cordon_is_blocked_at_commit_by_max_cordoned() {
    let mut s = Shell::new(on());
    let free = node_snap(node_facts(None, false, "100"), s.now);
    let id = s.submit(&cordon_req(), &free);
    // Between approval and commit Guard cordoned another node: the commit re-reads the counts.
    let mut counts = node_facts(None, false, "100");
    counts.guard_cordoned_nodes = 1;
    counts.cordoned_nodes = 1;
    let after = node_snap(counts, s.now);
    assert!(!s.decide(&id, &operator(), true, &after).unwrap());
    assert_eq!(s.codes(&id), vec![C::BlastRadiusExceeded]);
}

#[test]
fn the_uncordon_of_a_node_guard_cordoned_runs_automatically() {
    let mut s = Shell::new(on());
    let id = cordoned(&mut s);
    // The node stays busy while the cordon's outcome is watched.
    s.advance(130_000);
    let b = s.k.observed(&id, Verdict::NoChange, None, None, &[], s.now);
    s.write(b);
    let req = request(
        agent(),
        ActionName::Uncordon,
        node_target("worker-1"),
        Params::Uncordon,
        s.now.0,
    );
    let snap = node_snap(node_facts(Some(&id), true, "120"), s.now);
    let uid = s.submit(&req, &snap);
    assert_eq!(
        s.status(&uid),
        Some(Status::Executed),
        "{:?}",
        s.codes(&uid)
    );
    s.assert_replay_matches();
}

#[test]
fn cordon_is_refused_while_its_switch_is_off() {
    let mut s = Shell::new(policy());
    let free = node_snap(node_facts(None, false, "100"), s.now);
    let id = s.submit(&cordon_req(), &free);
    assert_eq!(s.status(&id), Some(Status::Denied));
    assert_eq!(s.codes(&id), vec![C::ActionNotPermitted]);
}

// ---- compensation ----

fn worsen(s: &mut Shell, id: &str) {
    s.advance(60_000);
    let b = s.k.observed(id, Verdict::Worsened, None, None, &[], s.now);
    s.write(b);
    assert!(s.k.wants_compensation(id));
}

/// Receive and commit the compensation of `orig` against `snap`. Returns its id and the mutation
/// when one started.
fn compensate(s: &mut Shell, orig: &str, snap: &SnapshotResult) -> (String, Option<Mutation>) {
    let cid = s.new_id();
    let b = s.k.compensation_received(orig, &cid, s.now);
    s.write(b);
    match s
        .k
        .commit_compensation(&cid, snap, StopRead::Absent, &s.ctx())
    {
        Committed::Start { record, mutation } => {
            s.write(*record);
            let b = s.k.applied(&cid, &ExecResult::Ok { attempts: 1 }, s.now);
            s.write(b);
            (cid, Some(*mutation))
        }
        Committed::Close(b) => {
            s.write(*b);
            (cid, None)
        }
    }
}

#[test]
fn a_worsened_cordon_is_compensated_by_an_uncordon() {
    let mut s = Shell::new(on());
    let id = cordoned(&mut s);
    worsen(&mut s, &id);
    let mut n = node_facts(Some(&id), true, "140");
    n.ready = false;
    let snap = node_snap(n, s.now);

    let (cid, m) = compensate(&mut s, &id, &snap);
    let m = m.unwrap_or_else(|| panic!("{:?}", s.codes(&cid)));
    assert_eq!(
        m,
        Mutation::SetUnschedulable {
            node: "worker-1".into(),
            uid: "uid-worker-1".into(),
            resource_version: "140".into(),
            unschedulable: false,
            action_id: cid.clone(),
            cordoned_by: Some(id.clone()),
        }
    );
    let c = s.resource(&cid);
    assert_eq!(c.action, "uncordon");
    assert_eq!(c.compensates.as_deref(), Some(id.as_str()));
    let o = s.resource(&id).outcome.unwrap();
    assert_eq!(o.compensation.state, CompensationState::Executed);
    // The compensation is never compensated.
    s.advance(30_000);
    let b =
        s.k.observed(&cid, Verdict::Worsened, None, None, &[], s.now);
    s.write(b);
    assert!(!s.k.wants_compensation(&cid));
    s.assert_replay_matches();
}

#[test]
fn the_uncordon_compensation_is_blocked_when_the_annotation_is_not_guards() {
    let mut s = Shell::new(on());
    let id = cordoned(&mut s);
    worsen(&mut s, &id);
    // Someone uncordoned and cordoned the node again by hand: Guard's annotation is gone.
    let snap = node_snap(node_facts(None, true, "150"), s.now);

    let (cid, m) = compensate(&mut s, &id, &snap);
    assert!(m.is_none());
    assert_eq!(s.codes(&cid), vec![C::TargetChanged]);
    let o = s.resource(&id).outcome.unwrap();
    assert_eq!(o.compensation.state, CompensationState::Blocked);
}

#[test]
fn the_uncordon_compensation_runs_after_the_switch_was_turned_off() {
    let mut s = Shell::new(on());
    let id = cordoned(&mut s);
    worsen(&mut s, &id);
    s.load(&policy());
    let snap = node_snap(node_facts(Some(&id), true, "160"), s.now);

    let (cid, m) = compensate(&mut s, &id, &snap);
    assert!(m.is_some(), "{:?}", s.codes(&cid));
}

#[test]
fn the_uncordon_compensation_is_blocked_when_uncordon_is_tier_deny() {
    let mut s = Shell::new(on());
    let id = cordoned(&mut s);
    worsen(&mut s, &id);
    let mut p = on();
    p.actions.uncordon.tier = Tier::Deny;
    s.load(&p);
    let snap = node_snap(node_facts(Some(&id), true, "170"), s.now);

    let (cid, m) = compensate(&mut s, &id, &snap);
    assert!(m.is_none());
    assert_eq!(s.codes(&cid), vec![C::ActionNotPermitted]);
}

#[test]
fn a_worsened_rollback_is_rolled_forward() {
    let mut s = Shell::new(policy());
    let id = s.submit(&rollback("checkout", T0), &sick("checkout", T0));
    assert_eq!(s.status(&id), Some(Status::PendingApproval));
    assert!(
        s.decide(&id, &operator(), true, &sick("checkout", T0))
            .unwrap()
    );
    worsen(&mut s, &id);
    // After the rollback the Deployment runs revision 4 (the template of revision 2).
    let mut w = workload("checkout", 3, false);
    w.revision = Some(4);
    w.current_template_hash = Some("hash2".into());
    w.history = vec![
        RevisionInfo {
            revision: 3,
            replicaset: "checkout-3".into(),
            replicaset_uid: "rs-3".into(),
            template_hash: "hash3".into(),
            template: serde_json::json!({"metadata": {}, "spec": {"v": 3}}),
        },
        RevisionInfo {
            revision: 4,
            replicaset: "checkout-2".into(),
            replicaset_uid: "rs-2".into(),
            template_hash: "hash2".into(),
            template: serde_json::json!({"metadata": {}, "spec": {"v": 2}}),
        },
    ];
    let snap = snap_of(w.clone(), s.now.0);

    let (cid, m) = compensate(&mut s, &id, &snap);
    let m = m.unwrap_or_else(|| panic!("{:?}", s.codes(&cid)));
    match m {
        Mutation::Rollback {
            from_revision,
            to_revision,
            to_template_hash,
            ..
        } => {
            assert_eq!((from_revision, to_revision), (4, 3));
            assert_eq!(to_template_hash, "hash3");
        }
        other => panic!("{other:?}"),
    }
    assert_eq!(s.resource(&cid).action, "rollback");
    s.assert_replay_matches();
}

#[test]
fn a_third_party_rollout_after_the_rollback_blocks_the_roll_forward() {
    let mut s = Shell::new(policy());
    let id = s.submit(&rollback("checkout", T0), &sick("checkout", T0));
    assert!(
        s.decide(&id, &operator(), true, &sick("checkout", T0))
            .unwrap()
    );
    worsen(&mut s, &id);
    let mut w = workload("checkout", 3, false);
    w.revision = Some(5);
    w.current_template_hash = Some("hash5".into());
    let snap = snap_of(w, s.now.0);

    let (cid, m) = compensate(&mut s, &id, &snap);
    assert!(m.is_none());
    assert_eq!(s.codes(&cid), vec![C::TargetChanged]);
}

#[test]
fn a_compensation_is_not_sent_in_shadow_mode() {
    let mut s = Shell::new(policy());
    let id = s.submit(&scale("checkout", 5, T0), &sick("checkout", T0));
    worsen(&mut s, &id);
    let mut p = policy();
    p.mode = Mode::Shadow;
    s.load(&p);
    let snap = well("checkout", 5, s.now.0);

    let (cid, m) = compensate(&mut s, &id, &snap);
    assert!(m.is_none());
    assert_eq!(s.codes(&cid), vec![C::ShadowMode]);
    let o = s.resource(&id).outcome.unwrap();
    assert_eq!(o.compensation.state, CompensationState::Blocked);
}

#[test]
fn a_compensation_is_blocked_when_the_namespace_left_the_allow_list() {
    let mut s = Shell::new(policy());
    let id = s.submit(&scale("checkout", 5, T0), &sick("checkout", T0));
    worsen(&mut s, &id);
    let mut p = policy();
    p.namespaces.allow = vec!["elsewhere".into()];
    s.load(&p);
    let snap = well("checkout", 5, s.now.0);

    let (cid, m) = compensate(&mut s, &id, &snap);
    assert!(m.is_none());
    assert_eq!(s.codes(&cid), vec![C::NamespaceNotAllowed]);
}

#[test]
fn a_statefulset_scale_is_scaled_back() {
    let mut p = policy();
    p.experimental.statefulset_daemonset = true;
    let mut s = Shell::new(p);
    let mut w = workload("db", 3, false);
    w.kind = TargetKind::StatefulSet;
    w.revision = None;
    w.history = vec![];
    w.current_template_hash = None;
    w.available_condition = None;
    let target = Target {
        namespace: Some("shop".into()),
        kind: TargetKind::StatefulSet,
        name: "db".into(),
    };
    let req = request(
        agent(),
        ActionName::Scale,
        target,
        Params::Scale { replicas: 5 },
        T0,
    );
    let id = s.submit(&req, &snap_of(w.clone(), T0));
    assert_eq!(s.status(&id), Some(Status::Executed), "{:?}", s.codes(&id));
    worsen(&mut s, &id);
    w.desired = 5;
    let snap = snap_of(w, s.now.0);

    let (cid, m) = compensate(&mut s, &id, &snap);
    match m.unwrap_or_else(|| panic!("{:?}", s.codes(&cid))) {
        Mutation::Scale { kind, from, to, .. } => {
            assert_eq!(kind, TargetKind::StatefulSet);
            assert_eq!((from, to), (5, 3));
        }
        other => panic!("{other:?}"),
    }
}

/// A Node is cluster-scoped: a requester whose `namespaces` is not `["*"]` may not ask for a node
/// action, whatever its `actions` list says (POLICY.md section 5).
#[test]
fn a_requester_scoped_to_namespaces_may_not_act_on_nodes() {
    use guard_core::policy::{Requester, Selector};
    use guard_core::principal::Principal;
    let mut p = on();
    p.requesters.push(Requester {
        id: "agent:team-a".into(),
        actions: Selector::all(),
        namespaces: Selector(vec!["checkout".into()]),
        always_require_approval: false,
        budget: None,
    });
    let mut s = Shell::new(p);
    let mut req = cordon_req();
    req.principal = Principal::Agent("team-a".into());
    let id = s.submit(&req, &node_snap(node_facts(None, false, "100"), s.now));
    assert_eq!(s.status(&id), Some(Status::Denied), "{:?}", s.codes(&id));
    assert_eq!(s.codes(&id), vec![C::RequesterNotPermitted]);

    let mut req = request(
        agent(),
        ActionName::Uncordon,
        node_target("worker-1"),
        Params::Uncordon,
        s.now.0,
    );
    req.principal = Principal::Agent("team-a".into());
    let id = s.submit(
        &req,
        &node_snap(
            node_facts(Some("act_01JABCDEFGHJKMNPQRSTVWXYZ0"), true, "100"),
            s.now,
        ),
    );
    assert_eq!(s.status(&id), Some(Status::Denied), "{:?}", s.codes(&id));
    assert_eq!(s.codes(&id), vec![C::RequesterNotPermitted]);
}
