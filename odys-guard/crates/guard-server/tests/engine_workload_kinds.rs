//! StatefulSets and DaemonSets through the real engine on the fake cluster (Phase 2, lane C): the
//! same gates, pins, outcome verification and scale-back as a Deployment, behind
//! `experimental.statefulset_daemonset`.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

mod engine_support;

use engine_support::*;
use guard_audit::{Dur, RecordType};
use guard_core::action::TargetKind;
use guard_core::mutation::Mutation;
use guard_core::reason::{ReasonCode, Status};
use guard_core::resource::{ActionResource, CompensationState, VerdictView};
use guard_kube::fake::{FakeCluster, FakeOp, Fault, HealthChange};
use guard_server::api::GuardApi;
use serde_json::{Value, json};
use std::sync::Arc;
use std::time::Duration;

/// The engine tests' policy with the switch on.
fn on() -> String {
    format!("{POLICY}experimental:\n  statefulset_daemonset: true\n")
}

/// A crash-looping StatefulSet `db` (2 replicas) and DaemonSet `agent` (2 nodes) whose pods were
/// replaced an hour ago, a healthy StatefulSet `cache` (2 replicas), and the usual sick `web`.
fn cluster() -> Arc<FakeCluster> {
    let c = sick_cluster();
    {
        let mut st = c.st();
        st.add_statefulset(NS, "db", 2);
        st.apply_health(NS, "db", HealthChange::CrashLooping);
        st.age_pods_of(NS, "db");
        st.add_daemonset(NS, "agent", 2);
        st.apply_health(NS, "agent", HealthChange::CrashLooping);
        st.age_pods_of(NS, "agent");
        st.add_statefulset(NS, "cache", 2);
    }
    c
}

fn body(h: &H, action: &str, kind: &str, name: &str, params: Value) -> Value {
    let mut b = h.body(&agent(), action, name, params);
    b["target"]["kind"] = json!(kind);
    b
}

async fn submit(h: &H, action: &str, kind: &str, name: &str, params: Value) -> ActionResource {
    let r = h.req(&agent(), body(h, action, kind, name, params));
    h.engine.submit(r, None).await.expect("submit").resource
}

fn kind_samples(h: &H, kind: &str, name: &str) -> u32 {
    h.cluster
        .st()
        .samples
        .get(&format!("{NS}/{kind}/{name}"))
        .copied()
        .unwrap_or(0)
}

/// Let the watcher take `n` more samples of the workload, then end the window.
async fn finish(h: &H, id: &str, kind: &str, name: &str, n: u32) -> ActionResource {
    let start = kind_samples(h, kind, name);
    h.until("samples", Duration::from_secs(3), |h| {
        kind_samples(h, kind, name) >= start + n
    })
    .await;
    h.advance(Dur::secs(31));
    h.engine
        .wait_outcome(id, Duration::from_secs(3))
        .await
        .expect("resource")
}

fn reason_detail(r: &ActionResource, c: ReasonCode) -> Value {
    r.reasons
        .iter()
        .find(|x| x.code == c)
        .and_then(|x| x.detail.clone())
        .unwrap_or_default()
}

fn executed(h: &H) -> Vec<Mutation> {
    h.cluster
        .st()
        .executed
        .iter()
        .map(|x| x.0.clone())
        .collect()
}

#[tokio::test]
async fn the_switch_off_refuses_both_kinds_at_submit() {
    let off = format!("{POLICY}experimental:\n  statefulset_daemonset: false\n");
    let h = H::on(cluster(), &off).await;
    for (action, kind, name, params) in [
        ("restart", "StatefulSet", "db", json!({})),
        ("restart", "DaemonSet", "agent", json!({})),
        ("scale", "StatefulSet", "cache", json!({"replicas": 3})),
    ] {
        let r = submit(&h, action, kind, name, params).await;
        assert_status(&r, Status::Denied);
        assert_eq!(
            detail_reason(&r, ReasonCode::KindNotSupported),
            "not_implemented",
            "{action} {kind}"
        );
    }
    // A pod of a StatefulSet: refused through its owner.
    let pod = h.cluster.st().pods_of(NS, "db")[0].clone();
    let mut b = body(&h, "delete_pod", "Pod", &pod, json!({}));
    b["target"]["kind"] = json!("Pod");
    let r = h
        .engine
        .submit(h.req(&agent(), b), None)
        .await
        .unwrap()
        .resource;
    assert_status(&r, Status::Denied);
    assert!(has(&r, ReasonCode::KindNotSupported), "{:?}", codes(&r));
    assert_eq!(h.executed(), 0);
    // Reads need no switch.
    let s = submit(&h, "status", "StatefulSet", "db", json!({})).await;
    assert_status(&s, Status::Executed);
    h.verify().await;
}

#[tokio::test]
async fn restart_of_a_crash_looping_statefulset_and_daemonset_runs_and_is_verified() {
    let h = H::on(cluster(), &on()).await;
    for (kind, name, tk) in [
        ("StatefulSet", "db", TargetKind::StatefulSet),
        ("DaemonSet", "agent", TargetKind::DaemonSet),
    ] {
        h.cluster
            .st()
            .after_samples(NS, name, 0, HealthChange::Healthy);
        let r = submit(&h, "restart", kind, name, json!({})).await;
        assert_status(&r, Status::Executed);
        let m = executed(&h).pop().unwrap();
        assert!(
            matches!(&m, Mutation::Restart { kind: k, name: n, .. } if *k == tk && n == name),
            "{m:?}"
        );
        assert_eq!(
            h.records_of(&r.id)
                .iter()
                .filter(|t| matches!(
                    t,
                    RecordType::ExecutionStarted | RecordType::ExecutionResult
                ))
                .count(),
            2
        );
        let done = finish(&h, &r.id, kind, name, 2).await;
        assert_eq!(verdict(&done), Some(VerdictView::Improved), "{kind}");
        // The workload's cooldown now holds a second restart.
        let again = submit(&h, "restart", kind, name, json!({})).await;
        assert_ne!(again.status, Status::Executed);
    }
    assert_eq!(h.executed(), 2);
    h.verify().await;
}

#[tokio::test]
async fn restarts_that_would_roll_nothing_are_blocked() {
    let c = cluster();
    c.st().statefulset_mut(NS, "db").unwrap().on_delete = true;
    {
        let mut st = c.st();
        let a = st.daemonset_mut(NS, "agent").unwrap();
        a.on_delete = true;
    }
    let h = H::on(c, &on()).await;
    for (kind, name) in [("StatefulSet", "db"), ("DaemonSet", "agent")] {
        let r = submit(&h, "restart", kind, name, json!({})).await;
        assert_status(&r, Status::Blocked);
        assert_eq!(detail_reason(&r, ReasonCode::TargetPaused), "on_delete");
    }
    {
        let mut st = h.cluster.st();
        let db = st.statefulset_mut(NS, "db").unwrap();
        db.on_delete = false;
        db.ordered_ready = true;
    }
    let r = submit(&h, "restart", "StatefulSet", "db", json!({})).await;
    assert_status(&r, Status::Blocked);
    assert_eq!(
        detail_reason(&r, ReasonCode::TargetPaused),
        "ordered_ready_blocked"
    );
    // A healthy StatefulSet is not restarted.
    let r = submit(&h, "restart", "StatefulSet", "cache", json!({})).await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::TargetHealthy));
    assert_eq!(h.executed(), 0);
}

#[tokio::test]
async fn statefulset_scale_down_waits_for_approval_and_scale_up_runs() {
    let h = H::on(cluster(), &on()).await;
    let r = submit(&h, "scale", "StatefulSet", "cache", json!({"replicas": 1})).await;
    assert_status(&r, Status::PendingApproval);
    assert_eq!(h.executed(), 0);
    let done = h.approve(&r.id).await.unwrap();
    assert_status(&done, Status::Executed);
    assert!(matches!(
        executed(&h)[0],
        Mutation::Scale {
            kind: TargetKind::StatefulSet,
            from: 2,
            to: 1,
            ..
        }
    ));
    // A DaemonSet has no scale.
    let r = submit(&h, "scale", "DaemonSet", "agent", json!({"replicas": 3})).await;
    assert_status(&r, Status::Denied);
    assert!(has(&r, ReasonCode::KindNotSupported));
    // Rollback stays Deployment-only.
    let r = submit(&h, "rollback", "StatefulSet", "db", json!({})).await;
    assert_status(&r, Status::Denied);
    assert!(has(&r, ReasonCode::KindNotSupported));
}

#[tokio::test]
async fn a_worsened_statefulset_scale_is_scaled_back_once() {
    let h = H::on(cluster(), &on()).await;
    h.cluster
        .st()
        .after_samples(NS, "cache", 1, HealthChange::Stalled);
    let r = submit(&h, "scale", "StatefulSet", "cache", json!({"replicas": 3})).await;
    assert_status(&r, Status::Executed);
    let r = finish(&h, &r.id, "StatefulSet", "cache", 3).await;
    assert_eq!(verdict(&r), Some(VerdictView::Worsened), "{r:?}");
    h.until("the scale-back executes", Duration::from_secs(3), |h| {
        h.executed() == 2
    })
    .await;
    let m = executed(&h);
    assert!(
        matches!(
            m[1],
            Mutation::Scale {
                kind: TargetKind::StatefulSet,
                from: 3,
                to: 2,
                ..
            }
        ),
        "{:?}",
        m[1]
    );
    let o = h
        .engine
        .wait_outcome(&r.id, Duration::from_secs(3))
        .await
        .unwrap();
    let comp = o.outcome.as_ref().unwrap().compensation.clone();
    assert_eq!(comp.state, CompensationState::Executed);
    let c = h.get(comp.action_id.as_deref().unwrap()).await;
    assert_eq!(c.compensates.as_deref(), Some(r.id.as_str()));
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert_eq!(h.executed(), 2, "the scale-back is never compensated");
    h.verify().await;
}

#[tokio::test]
async fn delete_pod_of_a_statefulset_pod_is_keyed_by_the_statefulset() {
    let h = H::on(cluster(), &on()).await;
    let pod = h.cluster.st().pods_of(NS, "db")[1].clone();
    assert_eq!(pod, "db-1");
    let r = h
        .engine
        .submit(
            h.req(&agent(), body(&h, "delete_pod", "Pod", &pod, json!({}))),
            None,
        )
        .await
        .unwrap()
        .resource;
    assert_status(&r, Status::Executed);
    assert!(matches!(&executed(&h)[0], Mutation::EvictPod { name, .. } if name == "db-1"));
    // The pod's owner is the target: a restart of the StatefulSet now meets its cooldown.
    let again = submit(&h, "restart", "StatefulSet", "db", json!({})).await;
    assert_status(&again, Status::Blocked);
    assert!(
        has(&again, ReasonCode::CooldownActive) || has(&again, ReasonCode::TargetBusy),
        "{:?}",
        codes(&again)
    );
    assert_eq!(h.executed(), 1);
}

#[tokio::test]
async fn status_of_both_kinds_is_typed_health() {
    let h = H::on(cluster(), &on()).await;
    for (kind, name) in [("StatefulSet", "db"), ("DaemonSet", "agent")] {
        let s = submit(&h, "status", kind, name, json!({})).await;
        assert_status(&s, Status::Executed);
        let res = s.result.expect("a status result");
        assert_eq!(res["healthy"], json!(false), "{res}");
        assert_eq!(res["health"]["desired"], json!(2), "{res}");
        assert_eq!(res["health"]["crashlooping"], json!(2), "{res}");
        assert!(res["health"].get("available_condition").is_none(), "{res}");
    }
}

#[tokio::test]
async fn a_replaced_statefulset_is_not_the_one_approved() {
    let h = H::on(cluster(), &on()).await;
    let r = submit(&h, "scale", "StatefulSet", "cache", json!({"replicas": 1})).await;
    assert_status(&r, Status::PendingApproval);
    // Deleted and re-created under the same name between the request and the approval.
    h.cluster
        .st()
        .statefulset_mut(NS, "cache")
        .unwrap()
        .meta
        .uid = "new-uid".into();
    let done = h.approve(&r.id).await.unwrap();
    assert_status(&done, Status::Blocked);
    assert!(has(&done, ReasonCode::TargetChanged), "{:?}", codes(&done));
    assert_eq!(h.executed(), 0);
}

#[tokio::test]
async fn an_interrupted_statefulset_restart_is_observed_not_retried() {
    let a = H::on(cluster(), &on()).await;
    a.cluster
        .st()
        .fail_next(FakeOp::Execute, Fault::Slow(Duration::from_secs(1)));
    let engine = a.engine.clone();
    let req = a.req(
        &agent(),
        body(&a, "restart", "StatefulSet", "db", json!({})),
    );
    let _inflight = tokio::spawn(async move { engine.submit(req, None).await });
    let started = wait_record(&a, RecordType::ExecutionStarted).await;
    let id = started.action_id.clone().unwrap();

    let b = a.crash_copy(a.head(), cluster(), Dur(0)).await;
    assert_eq!(b.engine.ready(), Ok(()));
    let r = b.get(&id).await;
    assert_status(&r, Status::Failed);
    assert!(
        has(&r, ReasonCode::ExecutionIndeterminate),
        "{:?}",
        codes(&r)
    );
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert_eq!(b.executed(), 0, "never retried");
    // The StatefulSet stays held.
    let again = submit(&b, "restart", "StatefulSet", "db", json!({})).await;
    assert_ne!(again.status, Status::Executed);
    assert_eq!(b.executed(), 0);
    b.verify().await;
}

/// Mark pod `pod` as on an older revision than the update (`older`) or not, crash-looping or healthy.
fn set_pod(h: &H, pod: &str, label: &str, revision: &str, crashing: bool) {
    let mut st = h.cluster.st();
    let p = st.pod_mut(NS, pod).unwrap();
    p.labels.insert(label.to_string(), revision.to_string());
    p.ready = !crashing;
    p.problems.crashlooping = i64::from(crashing);
    p.problems.restarted_recent = i64::from(crashing);
}

/// A DaemonSet update in progress with one old-revision pod crash-looping: its controller replaces that
/// pod, so the rollout is progressing and a restart (which would write a new template mid-rollout) is
/// held, as for a Deployment. A crash-looping pod on the update revision stalls it.
#[tokio::test]
async fn an_old_revision_pod_crash_looping_does_not_stall_an_update() {
    let h = H::on(cluster(), &on()).await;
    let gen_label = guard_kube::model::TEMPLATE_GENERATION_LABEL;
    let current = {
        let mut st = h.cluster.st();
        let d = st.daemonset_mut(NS, "agent").unwrap();
        d.updated = 1;
        d.ready = 1;
        d.available = 1;
        d.meta.annotations[guard_kube::model::TEMPLATE_GENERATION_ANNOTATION].clone()
    };
    set_pod(&h, "agent-n0", gen_label, "1", true);
    set_pod(&h, "agent-n1", gen_label, &current, false);
    let r = submit(&h, "restart", "DaemonSet", "agent", json!({})).await;
    assert_status(&r, Status::Blocked);
    assert_eq!(
        r.reasons
            .iter()
            .find(|x| x.code == ReasonCode::RolloutInProgress)
            .and_then(|x| x.detail.as_ref())
            .map(|d| d["rollout"].clone()),
        Some(json!("progressing")),
        "{:?}",
        codes(&r)
    );
    set_pod(&h, "agent-n0", gen_label, "1", false);
    set_pod(&h, "agent-n1", gen_label, &current, true);
    let s = submit(&h, "status", "DaemonSet", "agent", json!({})).await;
    assert_eq!(s.result.unwrap()["health"]["rollout"], json!("stalled"));
    assert_eq!(h.executed(), 0);
}

/// An OrderedReady StatefulSet stuck on a crash-looping pod (the documented case for delete_pod in
/// `ordered_ready_blocked`): restart is refused, and delete_pod of that pod runs although the update is
/// stalled. A healthy pod of the same StatefulSet stays held by the stalled rollout.
#[tokio::test]
async fn delete_pod_unsticks_an_ordered_ready_statefulset() {
    let h = H::on(cluster(), &on()).await;
    let rev_label = guard_kube::model::REVISION_HASH_LABEL;
    let update = {
        let mut st = h.cluster.st();
        let s = st.statefulset_mut(NS, "db").unwrap();
        s.ordered_ready = true;
        s.updated = 1;
        s.ready = 1;
        s.available = 1;
        s.update_revision.clone().unwrap()
    };
    set_pod(&h, "db-0", rev_label, "db-older", false);
    set_pod(&h, "db-1", rev_label, &update, true);
    let r = submit(&h, "restart", "StatefulSet", "db", json!({})).await;
    assert_status(&r, Status::Blocked);
    assert_eq!(
        detail_reason(&r, ReasonCode::TargetPaused),
        "ordered_ready_blocked"
    );
    let r = submit(&h, "delete_pod", "Pod", "db-0", json!({})).await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::RolloutInProgress), "{:?}", codes(&r));
    let r = submit(&h, "delete_pod", "Pod", "db-1", json!({})).await;
    assert_status(&r, Status::Executed);
    assert!(matches!(&executed(&h)[0], Mutation::EvictPod { name, .. } if name == "db-1"));
}

/// The StatefulSet's spec changes after Guard read it and before its write lands: the generation pin
/// (a JSON Patch `test`) fails, the action ends `failed`, and nothing is retried.
#[tokio::test]
async fn a_statefulset_generation_bump_before_the_write_fails_the_restart() {
    let h = H::on(cluster(), &on()).await;
    h.cluster
        .st()
        .fail_next(FakeOp::Execute, Fault::Slow(Duration::from_millis(300)));
    let engine = h.engine.clone();
    let req = h.req(
        &agent(),
        body(&h, "restart", "StatefulSet", "db", json!({})),
    );
    let inflight = tokio::spawn(async move { engine.submit(req, None).await });
    wait_record(&h, RecordType::ExecutionStarted).await;
    let generation = {
        let mut st = h.cluster.st();
        let s = st.statefulset_mut(NS, "db").unwrap();
        s.meta.generation += 1;
        s.meta.generation
    };
    let r = inflight.await.unwrap().unwrap().resource;
    assert_status(&r, Status::Failed);
    assert_eq!(
        codes(&r),
        vec![ReasonCode::ExecutionError],
        "{:?}",
        r.reasons
    );
    assert_eq!(
        reason_detail(&r, ReasonCode::ExecutionError)["reason"],
        "conflict"
    );
    let s = h.cluster.st().statefulset_mut(NS, "db").unwrap().clone();
    assert_eq!(s.meta.generation, generation, "the write did not land");
    assert!(s.meta.template_annotations().is_none());
    assert_eq!(h.executed(), 1);
    h.verify().await;
}

/// The other StatefulSet gates a Deployment has: an autoscaler on the StatefulSet blocks a scale
/// (`hpa_managed`), an absolute `minAvailable` above the new count blocks a scale down, and two
/// budgets on a pod make delete_pod `precondition_unknown` (`multiple_pdbs`).
#[tokio::test]
async fn hpa_and_budgets_gate_statefulsets_like_deployments() {
    let h = H::on(cluster(), &on()).await;
    h.cluster.st().hpas.push(guard_kube::model::HpaObs {
        namespace: NS.into(),
        name: "cache".into(),
        target_api_version: "apps/v1".into(),
        target_kind: "StatefulSet".into(),
        target_name: "cache".into(),
    });
    let r = submit(&h, "scale", "StatefulSet", "cache", json!({"replicas": 3})).await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::HpaManaged), "{:?}", codes(&r));
    h.cluster.st().hpas.clear();

    {
        let mut st = h.cluster.st();
        st.add_pdb(NS, "cache-pdb", "cache", 0);
        st.pdbs.last_mut().unwrap().min_available =
            Some(guard_core::snapshot::IntOrPercent::Int(2));
    }
    let r = submit(&h, "scale", "StatefulSet", "cache", json!({"replicas": 1})).await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::PdbNoHeadroom), "{:?}", codes(&r));

    {
        let mut st = h.cluster.st();
        st.add_pdb(NS, "db-a", "db", 1);
        st.add_pdb(NS, "db-b", "db", 1);
    }
    let r = submit(&h, "delete_pod", "Pod", "db-0", json!({})).await;
    assert_status(&r, Status::Blocked);
    assert_eq!(
        reason_detail(&r, ReasonCode::PreconditionUnknown)["reason"],
        "multiple_pdbs"
    );
    assert_eq!(h.executed(), 0);
}

/// A StatefulSet action waiting for approval survives a Guard restart (the log is replayed), executes
/// once when approved, and is not repeated by a second restart.
#[tokio::test]
async fn a_statefulset_approval_is_replayed_across_restarts() {
    let h = H::on(cluster(), &on()).await;
    let r = submit(&h, "scale", "StatefulSet", "cache", json!({"replicas": 1})).await;
    assert_status(&r, Status::PendingApproval);
    let h = h.restart().await;
    assert_eq!(h.engine.ready(), Ok(()));
    let again = h.get(&r.id).await;
    assert_status(&again, Status::PendingApproval);
    assert_eq!(again.action_hash, r.action_hash);
    let done = h.approve(&r.id).await.unwrap();
    assert_status(&done, Status::Executed);
    assert_eq!(h.executed(), 1);
    let h = h.restart().await;
    assert_status(&h.get(&r.id).await, Status::Executed);
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert_eq!(h.executed(), 1);
    h.verify().await;
}

/// A restart interrupted after its write landed: the Guard that comes back observes the StatefulSet
/// carrying the very `restartedAt` it wrote, records that, and still never retries.
#[tokio::test]
async fn an_interrupted_statefulset_restart_that_landed_is_observed() {
    let a = H::on(cluster(), &on()).await;
    a.cluster
        .st()
        .fail_next(FakeOp::Execute, Fault::Slow(Duration::from_secs(1)));
    let engine = a.engine.clone();
    let req = a.req(
        &agent(),
        body(&a, "restart", "StatefulSet", "db", json!({})),
    );
    let _inflight = tokio::spawn(async move { engine.submit(req, None).await });
    let started = wait_record(&a, RecordType::ExecutionStarted).await;
    let id = started.action_id.clone().unwrap();
    let written = a.now().to_rfc3339_secs();

    // The cluster as it is after the write: same StatefulSet, the new annotation, a newer generation.
    let landed = cluster();
    {
        let uid = a
            .cluster
            .st()
            .statefulset_mut(NS, "db")
            .unwrap()
            .meta
            .uid
            .clone();
        let mut st = landed.st();
        let s = st.statefulset_mut(NS, "db").unwrap();
        s.meta.uid = uid;
        s.meta.generation += 1;
        s.meta.template["metadata"]["annotations"] =
            json!({ guard_core::mutation::RESTARTED_AT: written });
    }
    let b = a.crash_copy(a.head(), landed, Dur(0)).await;
    assert_eq!(b.engine.ready(), Ok(()));
    let r = b.get(&id).await;
    assert_status(&r, Status::Failed);
    assert!(
        has(&r, ReasonCode::ExecutionIndeterminate),
        "{:?}",
        codes(&r)
    );
    let result = b
        .records()
        .into_iter()
        .rev()
        .find(|x| x.ty == RecordType::ExecutionResult && x.action_id.as_deref() == Some(&id))
        .unwrap();
    let seen = &result.data["observed"];
    assert_eq!(seen["uid_matches"], json!(true), "{seen}");
    assert_eq!(seen["restarted_at_matches"], json!(true), "{seen}");
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert_eq!(b.executed(), 0, "never retried");
    b.verify().await;
}
