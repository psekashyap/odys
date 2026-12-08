//! Gates the engine must honour end to end: budgets, cooldowns, freezes, STOP; idempotency; one open
//! action per target under concurrent submits.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

mod engine_support;

use engine_support::*;
use guard_audit::Dur;
use guard_core::reason::{ReasonCode, Status};
use guard_kube::fake::{FakeOp, Fault, HealthChange};
use guard_server::api::{ApiError, GuardApi};
use serde_json::json;
use std::time::Duration;

const ONE_TOKEN: &str = r#"apiVersion: guard.odys.dev/v1alpha1
kind: Policy
namespaces:
  allow: [shop]
requesters:
  - id: "agent:bot"
cooldowns:
  namespace: 0s
rollout:
  settle: 0s
outcome:
  window: 30s
actions:
  restart:
    cooldown: 0s
    budget: { capacity: 1, refill_every: 10m }
"#;

fn add_sick(h: &H, name: &str) {
    h.cluster.st().add_deployment(NS, name, 2);
    make_sick(&h.cluster, name);
}

fn reason_detail(r: &guard_core::resource::ActionResource, c: ReasonCode) -> serde_json::Value {
    r.reasons
        .iter()
        .find(|x| x.code == c)
        .and_then(|x| x.detail.clone())
        .unwrap_or_default()
}

#[tokio::test]
async fn an_exhausted_budget_blocks() {
    let h = H::with_policy(ONE_TOKEN).await;
    add_sick(&h, "api");
    assert_status(&h.restart_web().await, Status::Executed);
    let r = h.submit("restart", "api", json!({})).await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::BudgetExhausted), "{:?}", codes(&r));
    assert!(r.retry_after_seconds.is_some());
    assert_eq!(h.executed(), 1);
}

#[tokio::test]
async fn a_cooldown_blocks_the_next_restart_of_the_target() {
    let h = H::new().await;
    h.cluster
        .st()
        .after_samples(NS, "web", 1, HealthChange::Healthy);
    let r = h.restart_web().await;
    assert_status(&r, Status::Executed);
    h.finish_window(&r.id, 3).await;
    make_sick(&h.cluster, "web");
    let r2 = h.restart_web().await;
    assert_status(&r2, Status::Blocked);
    assert!(has(&r2, ReasonCode::CooldownActive), "{:?}", codes(&r2));
    assert_eq!(h.executed(), 1);
}

#[tokio::test]
async fn a_runtime_freeze_blocks_and_unfreeze_restores() {
    let h = H::new().await;
    let st = h
        .engine
        .freeze(&operator(), Dur::hours(1), Some("release".into()))
        .await
        .unwrap();
    assert!(st.freeze_until.is_some());
    let r = h.restart_web().await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::ChangeFreeze), "{:?}", codes(&r));
    assert_eq!(h.executed(), 0);
    // Agents cannot freeze or unfreeze.
    assert_eq!(
        h.engine.unfreeze(&agent()).await.err(),
        Some(ApiError::WrongCredentialClass)
    );
    h.engine.unfreeze(&operator()).await.unwrap();
    let r = h
        .submit_as(&agent(), "restart", "web", json!({}), Some("k2"))
        .await;
    assert_status(&r.unwrap().resource, Status::Executed);
    assert_eq!(h.executed(), 1);
}

#[tokio::test]
async fn stop_blocks_and_resume_restores() {
    let h = H::new().await;
    let st = h
        .engine
        .stop(&operator(), Some("incident".into()))
        .await
        .unwrap();
    assert!(st.stop);
    let r = h.restart_web().await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::StopEngaged), "{:?}", codes(&r));
    assert_eq!(h.executed(), 0);
    assert_eq!(
        h.engine.resume(&agent()).await.err(),
        Some(ApiError::WrongCredentialClass)
    );
    let st = h.engine.resume(&operator()).await.unwrap();
    assert!(!st.stop);
    assert_status(&h.restart_web().await, Status::Executed);
    assert_eq!(h.executed(), 1);
}

#[tokio::test]
async fn the_stop_configmap_and_an_unreadable_stop_block() {
    let h = H::new().await;
    h.cluster.st().stop_configmaps.insert("guard-stop".into());
    let r = h.restart_web().await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::StopEngaged), "{:?}", codes(&r));
    h.cluster.st().stop_configmaps.clear();

    h.cluster.st().fail_next(FakeOp::ReadStop, Fault::Forbidden);
    let r = h.restart_web().await;
    assert_status(&r, Status::Blocked);
    assert_eq!(
        reason_detail(&r, ReasonCode::StopEngaged)["reason"],
        "stop_unreadable"
    );
    assert_eq!(h.executed(), 0);
    assert_status(&h.restart_web().await, Status::Executed);
}

#[tokio::test]
async fn an_approved_action_is_blocked_at_commit_by_stop() {
    // STOP set while an approval waits: the approval cannot execute.
    let h = H::with_policy(&POLICY.replace(
        "outcome:\n  window: 30s\n",
        "outcome:\n  window: 30s\nactions:\n  restart:\n    tier: approval\n",
    ))
    .await;
    let r = h.restart_web().await;
    assert_status(&r, Status::PendingApproval);
    h.engine.stop(&operator(), None).await.unwrap();
    let d = h.approve(&r.id).await.unwrap();
    assert_status(&d, Status::Blocked);
    assert!(has(&d, ReasonCode::StopEngaged), "{:?}", codes(&d));
    assert_eq!(h.executed(), 0);
}

#[tokio::test]
async fn idempotency_replays_and_conflicts() {
    let h = H::new().await;
    add_sick(&h, "api");
    let a = h
        .submit_as(&agent(), "restart", "web", json!({}), Some("key-1"))
        .await
        .unwrap();
    assert!(!a.replay);
    assert_status(&a.resource, Status::Executed);
    let b = h
        .submit_as(&agent(), "restart", "web", json!({}), Some("key-1"))
        .await
        .unwrap();
    assert!(b.replay);
    assert_eq!(b.resource.id, a.resource.id);
    assert_eq!(h.executed(), 1);
    let c = h
        .submit_as(&agent(), "restart", "api", json!({}), Some("key-1"))
        .await;
    assert_eq!(c.err().map(|e| e.http_status()), Some(409));
    // Another principal's identical key is its own.
    let d = h
        .submit_as(&other_agent(), "restart", "api", json!({}), Some("key-1"))
        .await
        .unwrap();
    assert!(!d.replay);
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn concurrent_submits_with_one_key_make_one_action() {
    let h = H::new().await;
    // The first request is slow to read the cluster, so the others arrive while it is in flight.
    h.cluster
        .st()
        .fail_next(FakeOp::Snapshot, Fault::Slow(Duration::from_millis(300)));
    let mut tasks = Vec::new();
    for i in 0..6 {
        let engine = h.engine.clone();
        let req = h.req(&agent(), h.body(&agent(), "restart", "web", json!({})));
        tasks.push(tokio::spawn(async move {
            if i > 0 {
                tokio::time::sleep(Duration::from_millis(50)).await;
            }
            engine.submit(req, Some("same-key".into())).await
        }));
    }
    let mut ids = Vec::new();
    for t in tasks {
        let s = t.await.unwrap().expect("every repeat gets the resource");
        ids.push(s.resource.id.clone());
        assert_status(&s.resource, Status::Executed);
    }
    ids.dedup();
    assert_eq!(ids.len(), 1, "{ids:?}");
    assert_eq!(h.executed(), 1);
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn parallel_submits_on_one_target_execute_at_most_once() {
    let h = H::new().await;
    let mut tasks = Vec::new();
    for _ in 0..8 {
        let engine = h.engine.clone();
        let req = h.req(&agent(), h.body(&agent(), "restart", "web", json!({})));
        tasks.push(tokio::spawn(async move { engine.submit(req, None).await }));
    }
    let mut executed = 0;
    for t in tasks {
        let r = t.await.unwrap().expect("answer").resource;
        match r.status {
            Status::Executed => executed += 1,
            Status::Blocked => assert!(
                has(&r, ReasonCode::TargetBusy) || has(&r, ReasonCode::CooldownActive),
                "{:?}",
                codes(&r)
            ),
            other => panic!("unexpected {other:?} {:?}", codes(&r)),
        }
    }
    assert_eq!(executed, 1);
    assert_eq!(h.executed(), 1);
    h.verify().await;
}

const SCOPED: &str = r#"apiVersion: guard.odys.dev/v1alpha1
kind: Policy
namespaces:
  allow: [shop, billing]
requesters:
  - id: "agent:bot"
    actions: [restart, scale]
    namespaces: [shop]
    always_require_approval: true
  - id: "agent:other"
"#;

#[tokio::test]
async fn the_policy_view_is_the_callers_own() {
    let h = H::with_policy(SCOPED).await;
    let v = h.engine.policy_view(&agent()).await.unwrap();
    assert_eq!(v["namespaces"], json!(["shop"]));
    assert_eq!(v["actions"]["restart"]["tier"], "approval");
    assert_eq!(v["actions"]["rollback"]["tier"], "deny");
    assert!(v["policy_sha256"].as_str().is_some_and(|s| !s.is_empty()));
    assert!(v["mode"].is_string());
    let text = v.to_string();
    assert!(!text.contains("agent:other"), "no other requesters: {text}");
    assert!(v.get("requesters").is_none() && v.get("databases").is_none());
    let o = h.engine.policy_view(&other_agent()).await.unwrap();
    assert_eq!(o["namespaces"], json!(["shop", "billing"]));
    assert_eq!(o["actions"]["restart"]["tier"], "auto");
}
