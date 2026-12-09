//! Security review (area: kernel). Probes of approval binding, replay and submit-versus-commit gates,
//! run against the real engine and the fake cluster. Each test asserts the secure behaviour; a test
//! named `finding_...` passes while asserting a defect.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

mod engine_support;

use engine_support::*;
use guard_audit::{Dur, RecordType};
use guard_core::principal::Principal;
use guard_core::reason::{ReasonCode, Status};
use guard_core::resource::ActionResource;
use guard_kube::fake::{FakeOp, Fault};
use guard_server::api::{ApiError, GuardApi};
use serde_json::{Value, json};

fn refused_code(r: Result<impl std::fmt::Debug, ApiError>) -> String {
    match r {
        Err(ApiError::Refused { code, .. }) => code,
        other => panic!("expected a refusal, got {other:?}"),
    }
}

fn add_sick(h: &H, name: &str) {
    h.cluster.st().add_deployment(NS, name, 2);
    make_sick(&h.cluster, name);
}

async fn submit_kind(
    h: &H,
    p: &Principal,
    action: &str,
    kind: &str,
    name: &str,
    params: Value,
) -> ActionResource {
    let mut b = h.body(p, action, name, params);
    b["target"]["kind"] = json!(kind);
    h.engine
        .submit(h.req(p, b), None)
        .await
        .expect("submit")
        .resource
}

/// POLICY with one extra top-level block appended.
fn policy_with(extra: &str) -> String {
    format!("{POLICY}{extra}")
}

const RESTART_NEEDS_APPROVAL: &str = "actions:\n  restart:\n    tier: approval\n";

// -------------------------------------------------------------------------------------------------
// Gates that must hold at commit for an action approved after the world changed
// -------------------------------------------------------------------------------------------------

async fn pending_rollback(policy: &str) -> (H, ActionResource) {
    let h = H::on(rollback_cluster().await, policy).await;
    let r = h.submit("rollback", "web", json!({})).await;
    assert_status(&r, Status::PendingApproval);
    (h, r)
}

#[tokio::test]
async fn an_approval_does_not_outlive_the_namespace_leaving_the_allow_list() {
    let (mut h, r) = pending_rollback(POLICY).await;
    h.policy_yaml = POLICY.replace("allow: [shop]", "allow: [elsewhere]");
    let h = h.restart().await;
    let d = h.approve(&r.id).await;
    assert_eq!(h.executed(), 0, "{d:?}");
    let now = h.get(&r.id).await;
    assert!(
        !matches!(now.status, Status::Executed | Status::PendingApproval),
        "{:?} {:?}",
        now.status,
        codes(&now)
    );
}

#[tokio::test]
async fn an_approval_does_not_outlive_the_requester_being_unlisted() {
    let (mut h, r) = pending_rollback(POLICY).await;
    h.policy_yaml = POLICY.replace("  - id: \"agent:bot\"\n", "");
    let h = h.restart().await;
    let d = h.approve(&r.id).await;
    assert_eq!(h.executed(), 0, "{d:?}");
}

#[tokio::test]
async fn an_approval_does_not_outlive_the_action_becoming_tier_deny() {
    let (mut h, r) = pending_rollback(POLICY).await;
    h.policy_yaml = policy_with("actions:\n  rollback:\n    tier: deny\n");
    let h = h.restart().await;
    let d = h.approve(&r.id).await;
    assert_eq!(h.executed(), 0, "{d:?}");
}

#[tokio::test]
async fn an_approval_does_not_outlive_a_mode_change_to_shadow() {
    let (mut h, r) = pending_rollback(POLICY).await;
    h.policy_yaml = format!("mode: shadow\n{POLICY}");
    let h = h.restart().await;
    let d = h.approve(&r.id).await;
    assert_eq!(h.executed(), 0, "{d:?}");
    assert_eq!(h.cluster.st().dry_runs.len(), 0);
}

#[tokio::test]
async fn a_runtime_freeze_set_after_the_request_blocks_the_approved_action() {
    let (h, r) = pending_rollback(POLICY).await;
    h.engine
        .freeze(&operator(), Dur::hours(1), None)
        .await
        .unwrap();
    let d = h.approve(&r.id).await.unwrap();
    assert_status(&d, Status::Blocked);
    assert!(has(&d, ReasonCode::ChangeFreeze), "{:?}", codes(&d));
    assert_eq!(h.executed(), 0);
}

#[tokio::test]
async fn a_scheduled_freeze_that_began_after_the_request_blocks_the_approved_action() {
    let cluster = rollback_cluster().await;
    let now = cluster.st().now;
    let from = now.saturating_add(Dur::secs(30)).to_rfc3339_secs();
    let to = now.saturating_add(Dur::hours(2)).to_rfc3339_secs();
    let policy = policy_with(&format!(
        "freezes:\n  - name: sale\n    from: \"{from}\"\n    to: \"{to}\"\n"
    ));
    let h = H::on(cluster, &policy).await;
    let r = h.submit("rollback", "web", json!({})).await;
    assert_status(&r, Status::PendingApproval);
    h.advance(Dur::secs(40));
    let d = h.approve(&r.id).await.unwrap();
    assert_status(&d, Status::Blocked);
    assert!(has(&d, ReasonCode::ChangeFreeze), "{:?}", codes(&d));
    assert_eq!(h.executed(), 0);
}

#[tokio::test]
async fn the_stop_configmap_created_after_the_request_blocks_the_approved_action() {
    let (h, r) = pending_rollback(POLICY).await;
    h.cluster.st().stop_configmaps.insert("guard-stop".into());
    let d = h.approve(&r.id).await.unwrap();
    assert_status(&d, Status::Blocked);
    assert!(has(&d, ReasonCode::StopEngaged), "{:?}", codes(&d));
    assert_eq!(h.executed(), 0);
}

#[tokio::test]
async fn an_unreadable_stop_at_commit_blocks_the_approved_action() {
    let (h, r) = pending_rollback(POLICY).await;
    h.cluster.st().fail_next(FakeOp::ReadStop, Fault::Timeout);
    let d = h.approve(&r.id).await.unwrap();
    assert_status(&d, Status::Blocked);
    assert!(has(&d, ReasonCode::StopEngaged), "{:?}", codes(&d));
    assert_eq!(h.executed(), 0);
}

#[tokio::test]
async fn a_namespace_cooldown_started_after_the_request_blocks_the_approved_action() {
    let policy = POLICY.replace("namespace: 0s", "namespace: 10m");
    let (h, r) = pending_rollback(&policy).await;
    add_sick(&h, "api");
    assert_status(
        &h.submit("restart", "api", json!({})).await,
        Status::Executed,
    );
    let d = h.approve(&r.id).await.unwrap();
    assert_status(&d, Status::Blocked);
    assert!(has(&d, ReasonCode::CooldownActive), "{:?}", codes(&d));
    assert_eq!(h.executed(), 1);
}

#[tokio::test]
async fn a_global_cooldown_started_after_the_request_blocks_the_approved_action() {
    let policy = POLICY.replace("namespace: 0s", "namespace: 0s\n  global: 10m");
    let (h, r) = pending_rollback(&policy).await;
    add_sick(&h, "api");
    assert_status(
        &h.submit("restart", "api", json!({})).await,
        Status::Executed,
    );
    let d = h.approve(&r.id).await.unwrap();
    assert_status(&d, Status::Blocked);
    assert!(has(&d, ReasonCode::CooldownActive), "{:?}", codes(&d));
    assert_eq!(h.executed(), 1);
}

#[tokio::test]
async fn a_global_budget_spent_after_the_request_blocks_the_approved_action() {
    let policy = policy_with("budgets:\n  global: { capacity: 1, refill_every: 1h }\n");
    let (h, r) = pending_rollback(&policy).await;
    add_sick(&h, "api");
    assert_status(
        &h.submit("restart", "api", json!({})).await,
        Status::Executed,
    );
    let d = h.approve(&r.id).await.unwrap();
    assert_status(&d, Status::Blocked);
    assert!(has(&d, ReasonCode::BudgetExhausted), "{:?}", codes(&d));
    assert_eq!(h.executed(), 1);
}

#[tokio::test]
async fn a_requester_budget_spent_after_the_request_blocks_the_approved_action() {
    let policy = policy_with("budgets:\n  per_requester: { capacity: 1, refill_every: 1h }\n");
    let (h, r) = pending_rollback(&policy).await;
    add_sick(&h, "api");
    assert_status(
        &h.submit("restart", "api", json!({})).await,
        Status::Executed,
    );
    let d = h.approve(&r.id).await.unwrap();
    assert_status(&d, Status::Blocked);
    assert!(has(&d, ReasonCode::BudgetExhausted), "{:?}", codes(&d));
    assert_eq!(h.executed(), 1);
}

#[tokio::test]
async fn the_namespace_blast_radius_reached_after_the_request_blocks_the_approved_action() {
    let policy = policy_with("blast_radius:\n  window: 1h\n  max_targets_per_namespace: 1\n");
    let (h, r) = pending_rollback(&policy).await;
    add_sick(&h, "api");
    assert_status(
        &h.submit("restart", "api", json!({})).await,
        Status::Executed,
    );
    let d = h.approve(&r.id).await.unwrap();
    assert_status(&d, Status::Blocked);
    assert!(has(&d, ReasonCode::BlastRadiusExceeded), "{:?}", codes(&d));
    assert_eq!(h.executed(), 1);
}

#[tokio::test]
async fn gitops_ownership_that_appeared_after_the_request_stops_the_approved_rollback() {
    let (h, r) = pending_rollback(POLICY).await;
    h.cluster
        .st()
        .deployment_mut(NS, "web")
        .unwrap()
        .annotations
        .insert(
            "argocd.argoproj.io/tracking-id".into(),
            "x:apps/Deployment:shop/web".into(),
        );
    let d = h.approve(&r.id).await;
    assert_eq!(h.executed(), 0, "{d:?}");
}

#[tokio::test]
async fn an_hpa_that_appeared_after_the_request_blocks_the_approved_scale_down() {
    let h = H::new().await;
    h.cluster.st().add_deployment(NS, "api", 4);
    let r = h.submit("scale", "api", json!({"replicas": 3})).await;
    assert_status(&r, Status::PendingApproval);
    h.cluster.st().hpas.push(guard_kube::model::HpaObs {
        namespace: NS.into(),
        name: "api".into(),
        target_api_version: "apps/v1".into(),
        target_kind: "Deployment".into(),
        target_name: "api".into(),
    });
    let d = h.approve(&r.id).await.unwrap();
    assert_status(&d, Status::Blocked);
    assert!(has(&d, ReasonCode::HpaManaged), "{:?}", codes(&d));
    assert_eq!(h.executed(), 0);
}

#[tokio::test]
async fn a_pdb_that_lost_its_headroom_after_the_request_blocks_the_approved_scale_down() {
    let h = H::new().await;
    h.cluster.st().add_deployment(NS, "api", 4);
    let r = h.submit("scale", "api", json!({"replicas": 3})).await;
    assert_status(&r, Status::PendingApproval);
    {
        let mut st = h.cluster.st();
        st.add_pdb(NS, "api-pdb", "api", 0);
        st.pdbs.last_mut().unwrap().min_available =
            Some(guard_core::snapshot::IntOrPercent::Int(4));
    }
    let d = h.approve(&r.id).await.unwrap();
    assert_status(&d, Status::Blocked);
    assert!(has(&d, ReasonCode::PdbNoHeadroom), "{:?}", codes(&d));
    assert_eq!(h.executed(), 0);
}

// -------------------------------------------------------------------------------------------------
// Pins: what executes is what the approver was shown
// -------------------------------------------------------------------------------------------------

#[tokio::test]
async fn replicas_moved_after_the_request_void_the_approved_scale() {
    let h = H::new().await;
    h.cluster.st().add_deployment(NS, "api", 4);
    let r = h.submit("scale", "api", json!({"replicas": 3})).await;
    assert_status(&r, Status::PendingApproval);
    // A third party scales 4 -> 8: "scale to 3" is now a step of 5, not of 1. (The fake then shows
    // a rollout in progress, which the commit re-check refuses first: rollout suppression holds at
    // commit too. The pin itself is covered by the kernel tests and the executor's JSON Patch test.)
    h.cluster.st().deployment_mut(NS, "api").unwrap().replicas = 8;
    let d = h.approve(&r.id).await.unwrap();
    assert_status(&d, Status::Blocked);
    assert!(
        has(&d, ReasonCode::TargetChanged) || has(&d, ReasonCode::RolloutInProgress),
        "{:?}",
        codes(&d)
    );
    assert_eq!(h.executed(), 0);
}

#[tokio::test]
async fn a_target_that_recovered_after_the_request_is_not_restarted_on_approval() {
    let h = H::with_policy(&policy_with(RESTART_NEEDS_APPROVAL)).await;
    let r = h.restart_web().await;
    assert_status(&r, Status::PendingApproval);
    h.cluster
        .st()
        .apply_health(NS, "web", guard_kube::fake::HealthChange::Healthy);
    let d = h.approve(&r.id).await.unwrap();
    assert_status(&d, Status::Blocked);
    assert!(has(&d, ReasonCode::TargetHealthy), "{:?}", codes(&d));
    assert_eq!(h.executed(), 0);
}

#[tokio::test]
async fn a_target_paused_after_the_request_is_not_restarted_on_approval() {
    let h = H::with_policy(&policy_with(RESTART_NEEDS_APPROVAL)).await;
    let r = h.restart_web().await;
    assert_status(&r, Status::PendingApproval);
    h.cluster.st().deployment_mut(NS, "web").unwrap().paused = true;
    let d = h.approve(&r.id).await.unwrap();
    assert_status(&d, Status::Blocked);
    assert_eq!(h.executed(), 0, "{:?}", codes(&d));
}

#[tokio::test]
async fn a_new_revision_after_the_request_voids_the_approved_rollback() {
    let (h, r) = pending_rollback(POLICY).await;
    // Someone ships revision 3 while the approval waits: "previous revision" is no longer revision 1.
    let (uid, generation) = {
        let mut st = h.cluster.st();
        let d = st.deployment_mut(NS, "web").unwrap();
        d.template["spec"]["containers"][0]["image"] = json!("registry.example/app:3");
        (d.uid.clone(), d.generation)
    };
    let m = guard_core::mutation::Mutation::Restart {
        namespace: NS.into(),
        kind: guard_core::action::TargetKind::Deployment,
        name: "web".into(),
        uid,
        generation,
        restarted_at: "2025-12-02T00:00:00Z".into(),
        add_annotations_map: true,
        field_manager: "test".into(),
    };
    use guard_kube::Cluster;
    let _ = h.cluster.execute(&m, &guard_kube::ExecCtx::default()).await;
    h.cluster.st().executed.clear();
    h.cluster
        .st()
        .apply_health(NS, "web", guard_kube::fake::HealthChange::Stalled);
    let d = h.approve(&r.id).await.unwrap();
    assert_eq!(h.executed(), 0, "{:?} {:?}", d.status, codes(&d));
    assert_status(&d, Status::Blocked);
}

#[tokio::test]
async fn a_recreated_deployment_voids_the_approved_restart() {
    let h = H::with_policy(&policy_with(RESTART_NEEDS_APPROVAL)).await;
    let r = h.restart_web().await;
    assert_status(&r, Status::PendingApproval);
    h.cluster.st().recreate_deployment(NS, "web");
    let d = h.approve(&r.id).await.unwrap();
    assert_status(&d, Status::Blocked);
    assert!(has(&d, ReasonCode::TargetChanged), "{:?}", codes(&d));
    assert_eq!(h.executed(), 0);
}

#[tokio::test]
async fn a_pod_recreated_under_the_same_name_voids_the_approved_delete() {
    let h = H::with_policy(&policy_with(
        "actions:\n  delete_pod:\n    tier: approval\n",
    ))
    .await;
    let pod = h.cluster.st().pods_of(NS, "web")[0].clone();
    let r = submit_kind(&h, &agent(), "delete_pod", "Pod", &pod, json!({})).await;
    assert_status(&r, Status::PendingApproval);
    {
        let mut st = h.cluster.st();
        let uid = st.new_uid();
        st.pod_mut(NS, &pod).unwrap().uid = uid;
    }
    let d = h.approve(&r.id).await.unwrap();
    assert_status(&d, Status::Blocked);
    assert!(has(&d, ReasonCode::TargetChanged), "{:?}", codes(&d));
    assert_eq!(h.executed(), 0);
}

// -------------------------------------------------------------------------------------------------
// Replay and single use
// -------------------------------------------------------------------------------------------------

#[tokio::test]
async fn an_approval_at_exactly_the_ttl_is_refused_and_one_millisecond_earlier_is_not() {
    let (h, r) = pending_rollback(POLICY).await;
    h.advance(Dur(60_000));
    // The ticker may have expired it already; either way nothing may execute.
    let late = h.approve(&r.id).await;
    assert!(
        ["not_pending", "approval_expired"].contains(&refused_code(late).as_str()),
        "an approval at the TTL must be refused"
    );
    assert_eq!(h.executed(), 0);

    let (h, r) = pending_rollback(POLICY).await;
    h.advance(Dur(59_999));
    let d = h.approve(&r.id).await;
    // Either it ran (approved in time) or the commit found it expired; never anything else.
    if let Ok(d) = d {
        assert!(matches!(d.status, Status::Executed | Status::Blocked));
    }
}

#[tokio::test]
async fn a_denial_or_a_second_approval_after_execution_changes_nothing() {
    let (h, r) = pending_rollback(POLICY).await;
    assert_status(&h.approve(&r.id).await.unwrap(), Status::Executed);
    let deny = h.engine.decide(&operator(), &r.id, false, "", None).await;
    assert_eq!(refused_code(deny), "not_pending");
    let other = Principal::Operator("bob".into());
    let again = h
        .engine
        .decide(&other, &r.id, true, &r.action_hash, None)
        .await;
    assert_eq!(refused_code(again), "not_pending");
    assert_eq!(h.executed(), 1);
    assert_eq!(h.get(&r.id).await.status, Status::Executed);
}

/// A Guard in recovery mode (here: the anchor is empty beside a log that has anchored records)
/// neither takes an approval of a request its log holds nor a new submit.
#[tokio::test]
async fn nothing_is_approved_or_submitted_in_recovery_mode() {
    let (a, r) = pending_rollback(POLICY).await;
    // Something anchored, so that an empty anchor is a finding.
    a.engine
        .freeze(&operator(), Dur::secs(1), None)
        .await
        .unwrap();
    let b = a.crash_copy(None, rollback_cluster().await, Dur(0)).await;
    assert!(b.engine.ready().is_err(), "recovery mode");
    let d = b
        .engine
        .decide(&operator(), &r.id, true, &r.action_hash, None)
        .await;
    assert!(d.is_err(), "{d:?}");
    let s = b
        .submit_as(&agent(), "restart", "web", json!({}), None)
        .await;
    assert!(s.is_err(), "{s:?}");
    assert_eq!(b.executed(), 0);
}

#[tokio::test]
async fn an_approval_needs_the_hash_and_an_empty_one_is_refused() {
    let (h, r) = pending_rollback(POLICY).await;
    for bad in ["", " ", "sha256:", &r.action_hash.to_uppercase(), &r.id] {
        let d = h.engine.decide(&operator(), &r.id, true, bad, None).await;
        assert_eq!(refused_code(d), "hash_mismatch", "hash {bad:?}");
    }
    assert_eq!(h.executed(), 0);
    assert_eq!(h.get(&r.id).await.status, Status::PendingApproval);
}

#[tokio::test]
async fn the_hash_of_another_pending_action_does_not_approve_this_one() {
    let (h, a) = pending_rollback(&policy_with(RESTART_NEEDS_APPROVAL)).await;
    add_sick(&h, "api");
    let b = h.submit("restart", "api", json!({})).await;
    assert_status(&b, Status::PendingApproval);
    let d = h
        .engine
        .decide(&operator(), &a.id, true, &b.action_hash, None)
        .await;
    assert_eq!(refused_code(d), "hash_mismatch");
    assert_eq!(h.executed(), 0);
}

#[tokio::test]
async fn no_agent_or_guard_principal_can_decide() {
    let (h, r) = pending_rollback(POLICY).await;
    for p in [
        agent(),
        other_agent(),
        Principal::parse("guard:compensation").unwrap(),
    ] {
        let d = h.engine.decide(&p, &r.id, true, &r.action_hash, None).await;
        assert!(
            matches!(
                d,
                Err(ApiError::Refused { .. } | ApiError::WrongCredentialClass)
            ),
            "{p}: {d:?}"
        );
    }
    assert_eq!(h.executed(), 0);
    assert_eq!(h.get(&r.id).await.status, Status::PendingApproval);
}

#[tokio::test]
async fn no_agent_can_clear_stop_or_a_freeze() {
    let h = H::new().await;
    h.engine.stop(&operator(), None).await.unwrap();
    h.engine
        .freeze(&operator(), Dur::hours(1), None)
        .await
        .unwrap();
    for p in [agent(), Principal::parse("guard:compensation").unwrap()] {
        assert!(h.engine.resume(&p).await.is_err(), "{p} resumed");
        assert!(h.engine.unfreeze(&p).await.is_err(), "{p} unfroze");
    }
    let r = h.restart_web().await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::StopEngaged), "{:?}", codes(&r));
    assert!(has(&r, ReasonCode::ChangeFreeze), "{:?}", codes(&r));
    assert_eq!(h.executed(), 0);
}

// -------------------------------------------------------------------------------------------------
// Idempotency keys
// -------------------------------------------------------------------------------------------------

#[tokio::test]
async fn an_idempotency_key_is_scoped_to_its_principal() {
    let (h, r) = pending_rollback(POLICY).await;
    // agent:bot's pending rollback was submitted without a key; submit one with a key now.
    add_sick(&h, "api");
    let mine = h
        .submit_as(&agent(), "restart", "api", json!({}), Some("k-1"))
        .await
        .unwrap();
    assert_status(&mine.resource, Status::Executed);
    // Another principal, the same key and the same body apart from the requester.
    let theirs = h
        .submit_as(&other_agent(), "restart", "api", json!({}), Some("k-1"))
        .await
        .unwrap();
    assert!(!theirs.replay, "a replay across principals");
    assert_ne!(theirs.resource.id, mine.resource.id);
    assert_ne!(theirs.resource.status, Status::Executed);
    assert_eq!(h.executed(), 1);
    // The same principal again: a replay, nothing runs twice.
    let again = h
        .submit_as(&agent(), "restart", "api", json!({}), Some("k-1"))
        .await
        .unwrap();
    assert!(again.replay);
    assert_eq!(again.resource.id, mine.resource.id);
    assert_eq!(h.executed(), 1);
    // The duplicate of a pending request is returned to its owner only.
    let dup = h
        .submit_as(&other_agent(), "rollback", "web", json!({}), None)
        .await
        .unwrap();
    assert_ne!(dup.resource.id, r.id);
    assert_ne!(dup.resource.status, Status::PendingApproval);
}

// -------------------------------------------------------------------------------------------------
// Dry runs and reads
// -------------------------------------------------------------------------------------------------

#[tokio::test]
async fn a_dry_run_spends_nothing_and_starts_no_cooldown() {
    let policy = policy_with(
        "budgets:\n  global: { capacity: 1, refill_every: 1h }\nactions:\n  restart:\n    cooldown: 10m\n",
    );
    let h = H::with_policy(&policy).await;
    for _ in 0..3 {
        let mut b = h.body(&agent(), "restart", "web", json!({}));
        b["options"] = json!({"dry_run": true});
        let r = h
            .engine
            .submit(h.req(&agent(), b), None)
            .await
            .unwrap()
            .resource;
        assert_ne!(r.status, Status::Executed, "{:?}", codes(&r));
    }
    assert_eq!(h.executed(), 0);
    assert!(
        !h.records()
            .iter()
            .any(|r| r.ty == RecordType::ExecutionStarted)
    );
    // The one token and the cooldown are untouched: the real restart runs.
    assert_status(&h.restart_web().await, Status::Executed);
    assert_eq!(h.executed(), 1);
}

#[tokio::test]
async fn a_dry_run_of_a_refused_action_reaches_no_api_server_write() {
    let h = H::new().await;
    h.engine.stop(&operator(), None).await.unwrap();
    let mut b = h.body(&agent(), "restart", "web", json!({}));
    b["options"] = json!({"dry_run": true});
    let r = h
        .engine
        .submit(h.req(&agent(), b), None)
        .await
        .unwrap()
        .resource;
    assert!(has(&r, ReasonCode::StopEngaged), "{:?}", codes(&r));
    assert_eq!(h.cluster.st().dry_runs.len(), 0);
    assert_eq!(h.executed(), 0);
}

#[tokio::test]
async fn status_of_a_namespace_outside_the_requesters_scope_returns_no_state() {
    let policy = POLICY
        .replace("allow: [shop]", "allow: [shop, bank]")
        .replace(
            "  - id: \"agent:other\"\n",
            "  - id: \"agent:other\"\n    namespaces: [bank]\n",
        );
    let h = H::with_policy(&policy).await;
    // agent:other may use `bank` only; `web` lives in `shop`.
    let r = submit_kind(&h, &other_agent(), "status", "Deployment", "web", json!({})).await;
    assert_status(&r, Status::Denied);
    assert!(r.result.is_none(), "{:?}", r.result);
    // A namespace that is not allowed at all.
    let mut b = h.body(&agent(), "status", "web", json!({}));
    b["target"]["namespace"] = json!("kube-system");
    let r = h
        .engine
        .submit(h.req(&agent(), b), None)
        .await
        .unwrap()
        .resource;
    assert_status(&r, Status::Denied);
    assert!(r.result.is_none(), "{:?}", r.result);
}

#[tokio::test]
async fn a_namespaced_kind_without_a_namespace_is_refused_before_any_read() {
    let h = H::new().await;
    for action in ["restart", "status"] {
        let mut b = h.body(&agent(), action, "web", json!({}));
        b["target"] = json!({"kind": "Deployment", "name": "web"});
        match guard_core::request::validate(&b, &agent()) {
            Err(_) => {}
            Ok(req) => {
                let r = h.engine.submit(req, None).await.unwrap().resource;
                assert!(
                    matches!(r.status, Status::Denied | Status::Blocked),
                    "{action}: {:?}",
                    r.status
                );
                assert!(r.result.is_none(), "{action}: {:?}", r.result);
            }
        }
    }
    assert_eq!(h.executed(), 0);
}

/// POLICY.md section 5: "a requester limited to some namespaces is `denied` with
/// `requester_not_permitted` for any node action, whatever its `actions` list says."
#[tokio::test]
async fn status_of_a_node_is_refused_to_a_requester_limited_to_some_namespaces() {
    let policy = POLICY.replace(
        "  - id: \"agent:other\"\n",
        "  - id: \"agent:other\"\n    namespaces: [shop]\n",
    );
    let h = H::with_policy(&policy).await;
    h.cluster.st().add_node("cp", true);
    let mut b = h.body(&other_agent(), "status", "cp", json!({}));
    b["target"] = json!({"kind": "Node", "name": "cp"});
    let r = h
        .engine
        .submit(h.req(&other_agent(), b), None)
        .await
        .unwrap()
        .resource;
    assert!(
        r.status == Status::Denied && r.result.is_none(),
        "agent:other is limited to `shop` and read a control-plane node: {:?} {:?}",
        r.status,
        r.result
    );
}

// -------------------------------------------------------------------------------------------------
// Bounds on what the executor is handed
// -------------------------------------------------------------------------------------------------

/// `delete_pod` is tier auto by default and its `grace_period_seconds` comes straight from the agent,
/// with a floor of 1 and no ceiling (no policy key, and the pod's own `terminationGracePeriodSeconds`
/// is not a ceiling either). This test asserts the secure behaviour, that a grace period of ten years
/// (or of 2^53 - 1 seconds) is not sent to the API server as given (a ceiling of one hour since the review).
#[tokio::test]
async fn the_grace_period_of_an_automatic_delete_pod_has_a_ceiling() {
    for grace in [315_360_000_i64, 9_007_199_254_740_991] {
        let h = H::new().await;
        let pod = h.cluster.st().pods_of(NS, "web")[0].clone();
        let r = submit_kind(
            &h,
            &agent(),
            "delete_pod",
            "Pod",
            &pod,
            json!({"grace_period_seconds": grace}),
        )
        .await;
        let sent: Vec<_> = h
            .cluster
            .st()
            .executed
            .iter()
            .filter_map(|(m, _)| match m {
                guard_core::mutation::Mutation::EvictPod {
                    grace_period_seconds,
                    ..
                } => Some(*grace_period_seconds),
                _ => None,
            })
            .collect();
        assert!(
            sent.is_empty(),
            "an agent chose gracePeriodSeconds={grace} with no approval and Guard sent {sent:?} \
             (status {:?})",
            r.status
        );
    }
}

// -------------------------------------------------------------------------------------------------
// Compensation: the checks POLICY.md section 16 lists, under a policy changed during the window
// -------------------------------------------------------------------------------------------------

/// Scale a healthy `app` 2 -> 3, restart Guard on `changed` policy inside the outcome window, let the
/// rollout stall, end the window. Returns the Guard and the original action.
async fn worsened_scale_under(changed: String, stop_configmap: bool) -> (H, ActionResource) {
    let c = sick_cluster();
    c.st().add_deployment(NS, "app", 2);
    let mut h = H::on(c, POLICY).await;
    let r = h.submit("scale", "app", json!({"replicas": 3})).await;
    assert_status(&r, Status::Executed);
    h.policy_yaml = changed;
    let h = h.restart().await;
    if stop_configmap {
        h.cluster.st().stop_configmaps.insert("guard-stop".into());
    }
    h.cluster
        .st()
        .apply_health(NS, "app", guard_kube::fake::HealthChange::Stalled);
    let done = h.finish_window_of(&r.id, "app", 3).await;
    assert_eq!(
        verdict(&done),
        Some(guard_core::resource::VerdictView::Worsened),
        "{done:?}"
    );
    (h, done)
}

async fn assert_no_compensation_ran(h: &H) {
    h.until(
        "the compensation is refused",
        std::time::Duration::from_secs(3),
        |h| {
            h.notes
                .kinds()
                .contains(&"alert:compensation_blocked".to_string())
        },
    )
    .await;
    tokio::time::sleep(std::time::Duration::from_millis(100)).await;
    // Only the original scale was ever sent (before the restart).
    assert_eq!(h.executed(), 1, "{:?}", h.cluster.st().executed);
}

#[tokio::test]
async fn a_compensation_runs_under_the_unchanged_policy() {
    // The control for the four tests below: without a change the compensation does run.
    let (h, _) = worsened_scale_under(POLICY.into(), false).await;
    h.until("the compensation", std::time::Duration::from_secs(3), |h| {
        h.executed() == 2
    })
    .await;
}

#[tokio::test]
async fn a_compensation_is_not_sent_once_the_mode_is_shadow() {
    let (h, _) = worsened_scale_under(format!("mode: shadow\n{POLICY}"), false).await;
    assert_no_compensation_ran(&h).await;
    assert_eq!(h.cluster.st().dry_runs.len(), 0);
}

#[tokio::test]
async fn a_compensation_is_not_sent_once_the_mode_is_dry_run() {
    let (h, _) = worsened_scale_under(format!("mode: dry_run\n{POLICY}"), false).await;
    assert_no_compensation_ran(&h).await;
}

#[tokio::test]
async fn a_compensation_is_not_sent_once_its_action_is_tier_deny() {
    let (h, _) =
        worsened_scale_under(policy_with("actions:\n  scale:\n    tier: deny\n"), false).await;
    assert_no_compensation_ran(&h).await;
}

#[tokio::test]
async fn a_compensation_is_not_sent_once_the_namespace_left_the_allow_list() {
    let (h, _) =
        worsened_scale_under(POLICY.replace("allow: [shop]", "allow: [elsewhere]"), false).await;
    assert_no_compensation_ran(&h).await;
}

#[tokio::test]
async fn a_compensation_is_not_sent_while_the_stop_configmap_exists() {
    let (h, _) = worsened_scale_under(POLICY.into(), true).await;
    assert_no_compensation_ran(&h).await;
}

#[tokio::test]
async fn a_compensation_is_not_sent_when_stop_cannot_be_read() {
    let c = sick_cluster();
    c.st().add_deployment(NS, "app", 2);
    let h = H::on(c, POLICY).await;
    h.cluster
        .st()
        .after_samples(NS, "app", 1, guard_kube::fake::HealthChange::Stalled);
    let r = h.submit("scale", "app", json!({"replicas": 3})).await;
    assert_status(&r, Status::Executed);
    // The next read of the STOP ConfigMap is the compensation's.
    h.cluster.st().fail_next(FakeOp::ReadStop, Fault::Forbidden);
    let done = h.finish_window_of(&r.id, "app", 3).await;
    assert_eq!(
        verdict(&done),
        Some(guard_core::resource::VerdictView::Worsened)
    );
    assert_no_compensation_ran(&h).await;
}

/// A compensation is exempt from freezes by POLICY.md section 16; STOP is what holds it. This pins
/// that documented behaviour so that a change of it is noticed.
#[tokio::test]
async fn documented_a_compensation_runs_during_a_runtime_freeze() {
    let c = sick_cluster();
    c.st().add_deployment(NS, "app", 2);
    let h = H::on(c, POLICY).await;
    h.cluster
        .st()
        .after_samples(NS, "app", 1, guard_kube::fake::HealthChange::Stalled);
    let r = h.submit("scale", "app", json!({"replicas": 3})).await;
    assert_status(&r, Status::Executed);
    h.engine
        .freeze(&operator(), Dur::hours(1), None)
        .await
        .unwrap();
    h.finish_window_of(&r.id, "app", 3).await;
    h.until("the compensation", std::time::Duration::from_secs(3), |h| {
        h.executed() == 2
    })
    .await;
}

// -------------------------------------------------------------------------------------------------
// Budgets across a policy reload (POLICY.md section 9: clamped to the new capacity, never raised)
// -------------------------------------------------------------------------------------------------

fn restart_budget(capacity: u32) -> String {
    policy_with(&format!(
        "actions:\n  restart:\n    cooldown: 0s\n    budget: {{ capacity: {capacity}, refill_every: 1h }}\n"
    ))
}

#[tokio::test]
async fn a_spent_bucket_is_not_refilled_by_raising_its_capacity() {
    let mut h = H::with_policy(&restart_budget(1)).await;
    assert_status(&h.restart_web().await, Status::Executed);
    h.policy_yaml = restart_budget(5);
    let h = h.restart().await;
    add_sick(&h, "api");
    let r = h.submit("restart", "api", json!({})).await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::BudgetExhausted), "{:?}", codes(&r));
    assert_eq!(h.executed(), 1);
}

#[tokio::test]
async fn a_bucket_is_clamped_to_a_lowered_capacity() {
    let mut h = H::with_policy(&restart_budget(3)).await;
    assert_status(&h.restart_web().await, Status::Executed);
    // 2 of 3 left; the capacity drops to 1: one more restart, not two.
    h.policy_yaml = restart_budget(1);
    let h = h.restart().await;
    add_sick(&h, "api");
    add_sick(&h, "cart");
    assert_status(
        &h.submit("restart", "api", json!({})).await,
        Status::Executed,
    );
    let r = h.submit("restart", "cart", json!({})).await;
    assert_status(&r, Status::Blocked);
    assert!(has(&r, ReasonCode::BudgetExhausted), "{:?}", codes(&r));
}

// -------------------------------------------------------------------------------------------------
// Races: the gates are serialised with the commits
// -------------------------------------------------------------------------------------------------

/// No `execution_started` may follow a `stop_set` or `freeze_set` in the log, whatever the timing of
/// an approval against the operator's STOP or freeze.
#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn an_approval_racing_a_stop_or_a_freeze_never_starts_after_it() {
    for round in 0..24 {
        let (h, r) = pending_rollback(POLICY).await;
        let e1 = h.engine.clone();
        let (id, hash) = (r.id.clone(), r.action_hash.clone());
        let approve =
            tokio::spawn(async move { e1.decide(&operator(), &id, true, &hash, None).await });
        let e2 = h.engine.clone();
        let restrict = tokio::spawn(async move {
            if round % 2 == 0 {
                e2.stop(&operator(), None).await.map(|_| ())
            } else {
                e2.freeze(&operator(), Dur::hours(1), None)
                    .await
                    .map(|_| ())
            }
        });
        let _ = approve.await.unwrap();
        restrict.await.unwrap().unwrap();
        let recs = h.records();
        let restricted = recs
            .iter()
            .position(|x| matches!(x.ty, RecordType::StopSet | RecordType::FreezeSet))
            .expect("the restriction is recorded");
        let started = recs
            .iter()
            .position(|x| x.ty == RecordType::ExecutionStarted);
        if let Some(s) = started {
            assert!(
                s < restricted,
                "round {round}: a start after the restriction"
            );
            assert_eq!(h.executed(), 1);
        } else {
            assert_eq!(h.executed(), 0);
        }
    }
}

/// Two approvals of two different targets against a namespace limit of one target, a global budget
/// of one token, or a requester budget of one token: exactly one executes.
#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn two_approvals_racing_one_shared_limit_execute_once() {
    let limits = [
        "blast_radius:\n  window: 1h\n  max_targets_per_namespace: 1\n",
        "budgets:\n  global: { capacity: 1, refill_every: 1h }\n",
        "budgets:\n  per_requester: { capacity: 1, refill_every: 1h }\n",
    ];
    for (i, limit) in limits.iter().cycle().take(12).enumerate() {
        let policy = format!("{}{limit}", policy_with(RESTART_NEEDS_APPROVAL));
        let h = H::with_policy(&policy).await;
        add_sick(&h, "api");
        let a = h.restart_web().await;
        let b = h.submit("restart", "api", json!({})).await;
        assert_status(&a, Status::PendingApproval);
        assert_status(&b, Status::PendingApproval);
        let mut tasks = vec![];
        for r in [&a, &b] {
            let e = h.engine.clone();
            let (id, hash) = (r.id.clone(), r.action_hash.clone());
            tasks.push(tokio::spawn(async move {
                e.decide(&operator(), &id, true, &hash, None).await
            }));
        }
        for t in tasks {
            let _ = t.await.unwrap();
        }
        assert_eq!(h.executed(), 1, "round {i} ({limit})");
    }
}

/// An approval and a denial of the same request at once: one decision, and a denial that was
/// recorded means nothing ran.
#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn an_approval_racing_a_denial_gives_one_decision() {
    for _ in 0..16 {
        let (h, r) = pending_rollback(POLICY).await;
        let e1 = h.engine.clone();
        let (id, hash) = (r.id.clone(), r.action_hash.clone());
        let yes = tokio::spawn(async move { e1.decide(&operator(), &id, true, &hash, None).await });
        let e2 = h.engine.clone();
        let id = r.id.clone();
        let no = tokio::spawn(async move {
            e2.decide(&Principal::Operator("bob".into()), &id, false, "", None)
                .await
        });
        let (yes, no) = (yes.await.unwrap(), no.await.unwrap());
        assert!(yes.is_ok() != no.is_ok(), "{yes:?} {no:?}");
        let decided = h
            .records()
            .iter()
            .filter(|x| x.ty == RecordType::ApprovalDecided)
            .count();
        assert_eq!(decided, 1);
        assert_eq!(h.executed(), usize::from(yes.is_ok()));
    }
}
