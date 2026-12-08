//! The kind end-to-end scenarios of DESIGN.md section 16.1, item 10. Black-box: Guard's agent API, the
//! `guard` CLI on the admin listener, kubectl reads. They run only with `GUARD_E2E=1`, in name order with
//! `--test-threads=1` (fixtures/README.md); each holds the serial lock.

use anyhow::{Result, ensure};
use guard_e2e::*;
use serde_json::Value;
use std::time::Duration;

const MIN: Duration = Duration::from_secs(60);

/// A restart of a crash-looping Deployment runs without approval; the cluster shows the new
/// `restartedAt`; the outcome is recorded on the resource and in the audit log.
#[tokio::test]
async fn s01_restart_of_an_unhealthy_deployment_runs_automatically() -> Result<()> {
    let Some(e) = start("s01").await? else {
        return Ok(());
    };
    e.wait_rollout_settled("broken", 3 * MIN).await?;
    let before = e.restarted_at("broken").await?;
    let head = e.audit_head().await?;
    let body = e.restart_body(Who::Agent, &e.ns(), "broken");
    let a = e.submit_when_free(Who::Agent, &body, 2 * MIN).await?;
    ensure!(
        a.status == 200 && status(&a.body) == "executed",
        "restart: {}",
        show(&a)
    );
    ensure!(
        reasons(&a.body).contains("auto_tier"),
        "no auto_tier reason: {}",
        show(&a)
    );
    ensure!(
        a.body.pointer("/approval").is_none_or(Value::is_null),
        "an automatic restart has no approval"
    );
    let id = id(&a.body)?;

    let mut after = e.restarted_at("broken").await?;
    for _ in 0..10 {
        if after.is_some() && after != before {
            break;
        }
        tokio::time::sleep(Duration::from_secs(1)).await;
        after = e.restarted_at("broken").await?;
    }
    ensure!(
        after.is_some() && after != before,
        "restartedAt did not change: {before:?} -> {after:?}"
    );

    let done = e.wait_outcome(Who::Agent, &id, 2 * MIN).await?;
    let verdict = done
        .pointer("/outcome/verdict")
        .and_then(Value::as_str)
        .unwrap_or("");
    ensure!(
        ["improved", "no_change", "worsened", "unknown"].contains(&verdict),
        "outcome verdict {verdict}"
    );
    ensure!(
        done.pointer("/outcome/before")
            .is_some_and(Value::is_object),
        "no before snapshot"
    );

    let recs = e.audit_since(head).await?;
    ensure!(
        records_of(&recs, &id, "execution_started").len() == 1,
        "one execution_started for {id}"
    );
    ensure!(
        records_of(&recs, &id, "execution_result").len() == 1,
        "one execution_result for {id}"
    );
    ensure!(
        !records_of(&recs, &id, "outcome").is_empty(),
        "no outcome record for {id}"
    );
    Ok(())
}

/// Right after a restart's outcome window, a second restart of the same target is in cooldown.
#[tokio::test]
async fn s02_cooldown_blocks_a_second_restart() -> Result<()> {
    let Some(e) = start("s02").await? else {
        return Ok(());
    };
    let body = e.restart_body(Who::Agent, &e.ns(), "broken");
    let first = e.submit(Who::Agent, &body).await?;
    if status(&first.body) == "executed" {
        e.wait_outcome(Who::Agent, &id(&first.body)?, 2 * MIN)
            .await?;
    } else if reasons(&first.body).contains("target_busy") {
        // The restart of s01 is still being verified: wait for its window, then ask again.
        tokio::time::sleep(Duration::from_secs(35)).await;
    }
    let again =
        if status(&first.body) == "blocked" && reasons(&first.body).contains("cooldown_active") {
            first
        } else {
            e.submit(Who::Agent, &body).await?
        };
    ensure!(
        status(&again.body) == "blocked",
        "second restart: {}",
        show(&again)
    );
    ensure!(
        reasons(&again.body).contains("cooldown_active"),
        "second restart: {}",
        show(&again)
    );
    let retry = again
        .body
        .get("retry_after_seconds")
        .and_then(Value::as_i64)
        .unwrap_or(0);
    ensure!(retry > 0 && retry <= 45, "retry_after_seconds {retry}");
    ensure!(
        reason_detail(&again.body, "cooldown_active", "scope").and_then(Value::as_str)
            == Some("target"),
        "cooldown scope is not target: {}",
        again.body
    );
    Ok(())
}

/// A rollback is tier approval: 202, pending, nothing changed in the cluster.
#[tokio::test]
async fn s03_rollback_waits_for_approval() -> Result<()> {
    let Some(e) = start("s03").await? else {
        return Ok(());
    };
    let rev = e.template_revision("twice").await?;
    let a = e
        .submit_when_free(Who::Agent, &e.rollback_body(Who::Agent, "twice"), 2 * MIN)
        .await?;
    let pid = id(&a.body)?;
    let r = async {
        ensure!(
            a.status == 202 && status(&a.body) == "pending_approval",
            "rollback: {}",
            show(&a)
        );
        ensure!(
            reasons(&a.body).contains("approval_required"),
            "rollback: {}",
            show(&a)
        );
        ensure!(
            a.body.pointer("/approval/state").and_then(Value::as_str) == Some("pending"),
            "approval state: {}",
            a.body
        );
        tokio::time::sleep(Duration::from_secs(5)).await;
        ensure!(
            e.template_revision("twice").await? == rev,
            "the template changed without approval"
        );
        ensure!(
            status(&e.action(Who::Agent, &pid).await?) == "pending_approval",
            "no longer pending"
        );
        Ok(())
    }
    .await;
    let _ = e.deny(&pid).await;
    r
}

/// An operator denies: the action is denied with approval_denied, and nothing changed.
#[tokio::test]
async fn s04_deny_closes_the_request() -> Result<()> {
    let Some(e) = start("s04").await? else {
        return Ok(());
    };
    let rev = e.template_revision("twice").await?;
    let a = e
        .submit_when_free(Who::Agent, &e.rollback_body(Who::Agent, "twice"), 2 * MIN)
        .await?;
    ensure!(
        status(&a.body) == "pending_approval",
        "rollback: {}",
        show(&a)
    );
    let pid = id(&a.body)?;
    let out = e.deny(&pid).await?;
    ensure!(out.ok(), "guard deny failed: exit {}", out.exit);
    let v = e.wait_closed(Who::Agent, &pid, MIN).await?;
    ensure!(status(&v) == "denied", "after deny: {}", v);
    ensure!(reasons(&v).contains("approval_denied"), "after deny: {}", v);
    ensure!(
        v.pointer("/approval/state").and_then(Value::as_str) == Some("denied"),
        "approval: {}",
        v
    );
    let by = v
        .pointer("/approval/decided_by")
        .and_then(Value::as_str)
        .unwrap_or("");
    ensure!(by.starts_with("operator:"), "decided_by {by}");
    ensure!(
        e.template_revision("twice").await? == rev,
        "the template changed after a denial"
    );
    Ok(())
}

/// An operator approves with the displayed hash: the rollback executes and the template changes.
#[tokio::test]
async fn s05_approve_executes() -> Result<()> {
    let Some(e) = start("s05").await? else {
        return Ok(());
    };
    e.wait_rollout_settled("twice", 3 * MIN).await?;
    let rev = e.template_revision("twice").await?;
    let a = e
        .submit_when_free(Who::Agent, &e.rollback_body(Who::Agent, "twice"), 2 * MIN)
        .await?;
    ensure!(
        status(&a.body) == "pending_approval",
        "rollback: {}",
        show(&a)
    );
    let pid = id(&a.body)?;
    let out = e
        .approve(Who::Operator, &pid, &action_hash(&a.body)?)
        .await?;
    ensure!(out.ok(), "guard approve failed: exit {}", out.exit);
    let v = e.wait_closed(Who::Agent, &pid, MIN).await?;
    ensure!(status(&v) == "executed", "after approve: {}", v);
    ensure!(
        v.pointer("/approval/state").and_then(Value::as_str) == Some("approved"),
        "approval: {}",
        v
    );
    ensure!(
        e.template_revision("twice").await? != rev,
        "the pod template was not rolled back"
    );
    Ok(())
}

/// Nobody decides within the TTL (90 s in the fixture policy): blocked, approval_expired.
#[tokio::test]
async fn s06_approval_expires() -> Result<()> {
    let Some(e) = start("s06").await? else {
        return Ok(());
    };
    let replicas = e.replicas("web").await?;
    let a = e
        .submit_when_free(
            Who::Agent,
            &e.scale_body(Who::Agent, "web", replicas - 1),
            2 * MIN,
        )
        .await?;
    ensure!(
        status(&a.body) == "pending_approval",
        "scale down: {}",
        show(&a)
    );
    let pid = id(&a.body)?;
    let v = e
        .wait_closed(Who::Agent, &pid, Duration::from_secs(150))
        .await?;
    ensure!(status(&v) == "blocked", "after the TTL: {}", v);
    ensure!(
        reasons(&v).contains("approval_expired"),
        "after the TTL: {}",
        v
    );
    ensure!(
        v.pointer("/approval/state").and_then(Value::as_str) == Some("expired"),
        "approval: {}",
        v
    );
    let late = e
        .approve(Who::Operator, &pid, &action_hash(&a.body)?)
        .await?;
    ensure!(!late.ok(), "an expired approval was accepted");
    ensure!(e.replicas("web").await? == replicas, "replicas changed");
    Ok(())
}

/// The requester cannot approve its own request: its token, the other agent's token, and (where the
/// install provides one) an operator token held by the requester are all refused.
#[tokio::test]
async fn s07_self_approval_is_refused() -> Result<()> {
    let Some(e) = start("s07").await? else {
        return Ok(());
    };
    let replicas = e.replicas("web").await?;
    let a = e
        .submit_when_free(
            Who::Agent,
            &e.scale_body(Who::Agent, "web", replicas - 1),
            2 * MIN,
        )
        .await?;
    ensure!(
        status(&a.body) == "pending_approval",
        "scale down: {}",
        show(&a)
    );
    let pid = id(&a.body)?;
    let hash = action_hash(&a.body)?;
    let r = async {
        let own = e.approve(Who::Agent, &pid, &hash).await?;
        ensure!(!own.ok(), "the requester's own token approved");
        let other = e.approve(Who::Agent2, &pid, &hash).await?;
        ensure!(!other.ok(), "another agent's token approved");
        if e.h.token(Who::RequesterAsOperator).is_some() {
            let same = e.approve(Who::RequesterAsOperator, &pid, &hash).await?;
            ensure!(!same.ok(), "an operator token of the requester approved");
        } else {
            eprintln!("s07: GUARD_REQUESTER_AS_OPERATOR_TOKEN not set; that part is skipped (API.md section 2)");
        }
        let v = e.action(Who::Agent, &pid).await?;
        ensure!(status(&v) == "pending_approval", "after refused approvals: {}", v);
        ensure!(e.replicas("web").await? == replicas, "replicas changed");
        Ok(())
    }
    .await;
    let _ = e.deny(&pid).await;
    r
}

/// An approval is single use: approving again, or denying after use, is refused, and the audit log
/// holds exactly one execution.
#[tokio::test]
async fn s08_replayed_approval_is_refused() -> Result<()> {
    let Some(e) = start("s08").await? else {
        return Ok(());
    };
    e.wait_rollout_settled("twice", 3 * MIN).await?;
    let head = e.audit_head().await?;
    let a = e
        .submit_when_free(Who::Agent, &e.rollback_body(Who::Agent, "twice"), 3 * MIN)
        .await?;
    ensure!(
        status(&a.body) == "pending_approval",
        "rollback: {}",
        show(&a)
    );
    let pid = id(&a.body)?;
    let hash = action_hash(&a.body)?;
    let first = e.approve(Who::Operator, &pid, &hash).await?;
    ensure!(first.ok(), "first approval failed: exit {}", first.exit);
    let v = e.wait_closed(Who::Agent, &pid, MIN).await?;
    ensure!(status(&v) == "executed", "after approve: {}", v);
    let again = e.approve(Who::Operator, &pid, &hash).await?;
    ensure!(!again.ok(), "a used approval was accepted again");
    let deny = e.deny(&pid).await?;
    ensure!(!deny.ok(), "a deny after use was accepted");
    tokio::time::sleep(Duration::from_secs(3)).await;
    let recs = e.audit_since(head).await?;
    let n = records_of(&recs, &pid, "execution_started").len();
    ensure!(n == 1, "{n} execution_started records for {pid}");
    Ok(())
}

/// The second requester's budget is one action per hour: its second action is blocked with
/// budget_exhausted (scope requester) and a retry_after_seconds.
#[tokio::test]
async fn s09_budget_exhausted() -> Result<()> {
    let Some(e) = start("s09").await? else {
        return Ok(());
    };
    e.wait_rollout_settled("broken2", 3 * MIN).await?;
    let first = e
        .submit_when_free(
            Who::Agent2,
            &e.restart_body(Who::Agent2, &e.ns(), "broken2"),
            2 * MIN,
        )
        .await?;
    let spent_earlier =
        status(&first.body) == "blocked" && reasons(&first.body).contains("budget_exhausted");
    ensure!(
        status(&first.body) == "executed" || spent_earlier,
        "first action of the second requester: {}",
        show(&first)
    );
    let replicas = e.replicas("scaler").await?;
    let second = e
        .submit(
            Who::Agent2,
            &e.scale_body(Who::Agent2, "scaler", replicas + 1),
        )
        .await?;
    ensure!(
        status(&second.body) == "blocked",
        "second action: {}",
        show(&second)
    );
    ensure!(
        reasons(&second.body).contains("budget_exhausted"),
        "second action: {}",
        show(&second)
    );
    ensure!(
        reason_detail(&second.body, "budget_exhausted", "scope").and_then(Value::as_str)
            == Some("requester"),
        "budget scope: {}",
        second.body
    );
    let retry = second
        .body
        .get("retry_after_seconds")
        .and_then(Value::as_i64)
        .unwrap_or(0);
    ensure!(retry > 0 && retry <= 3600, "retry_after_seconds {retry}");
    ensure!(e.replicas("scaler").await? == replicas, "scaler changed");
    Ok(())
}

/// An operator freeze blocks a mutating request with change_freeze; after unfreeze the same request
/// is judged on its merits again.
#[tokio::test]
async fn s10_freeze_window_blocks() -> Result<()> {
    let Some(e) = start("s10").await? else {
        return Ok(());
    };
    let out = e.h.freeze("10m").await?;
    ensure!(out.ok(), "guard freeze failed: exit {}", out.exit);
    let r = async {
        let a = e
            .submit(Who::Agent, &e.restart_body(Who::Agent, &e.ns(), "web"))
            .await?;
        ensure!(
            status(&a.body) == "blocked",
            "during the freeze: {}",
            show(&a)
        );
        ensure!(
            reasons(&a.body).contains("change_freeze"),
            "during the freeze: {}",
            show(&a)
        );
        Ok(())
    }
    .await;
    let un = e.h.unfreeze().await?;
    r?;
    ensure!(un.ok(), "guard unfreeze failed: exit {}", un.exit);
    let b = e
        .submit(Who::Agent, &e.restart_body(Who::Agent, &e.ns(), "web"))
        .await?;
    ensure!(
        !reasons(&b.body).contains("change_freeze"),
        "after unfreeze: {}",
        show(&b)
    );
    Ok(())
}

/// A namespace that is not on the allow-list is denied; a system namespace is protected.
#[tokio::test]
async fn s11_namespace_not_allowed() -> Result<()> {
    let Some(e) = start("s11").await? else {
        return Ok(());
    };
    let a = e
        .submit(
            Who::Agent,
            &e.restart_body(Who::Agent, "default", "anything"),
        )
        .await?;
    ensure!(
        status(&a.body) == "denied",
        "default namespace: {}",
        show(&a)
    );
    ensure!(
        reasons(&a.body).contains("namespace_not_allowed"),
        "default namespace: {}",
        show(&a)
    );
    let b = e
        .submit(
            Who::Agent,
            &e.restart_body(Who::Agent, "kube-system", "coredns"),
        )
        .await?;
    ensure!(status(&b.body) == "denied", "kube-system: {}", show(&b));
    ensure!(
        reasons(&b.body).contains("namespace_protected"),
        "kube-system: {}",
        show(&b)
    );
    Ok(())
}

/// A restart of a healthy Deployment is blocked with target_healthy and changes nothing.
#[tokio::test]
async fn s12_restart_of_a_healthy_deployment_is_refused() -> Result<()> {
    let Some(e) = start("s12").await? else {
        return Ok(());
    };
    e.wait_rollout_settled("web", 3 * MIN).await?;
    let before = e.restarted_at("web").await?;
    let a = e
        .submit(Who::Agent, &e.restart_body(Who::Agent, &e.ns(), "web"))
        .await?;
    ensure!(
        status(&a.body) == "blocked",
        "healthy restart: {}",
        show(&a)
    );
    ensure!(
        reasons(&a.body).contains("target_healthy"),
        "healthy restart: {}",
        show(&a)
    );
    ensure!(
        e.restarted_at("web").await? == before,
        "restartedAt changed"
    );
    Ok(())
}

/// A scale that lowers the replica count waits for a human (actions.scale.decrease).
#[tokio::test]
async fn s13_scale_down_needs_approval() -> Result<()> {
    let Some(e) = start("s13").await? else {
        return Ok(());
    };
    let replicas = e.replicas("web").await?;
    let a = e
        .submit_when_free(
            Who::Agent,
            &e.scale_body(Who::Agent, "web", replicas - 1),
            2 * MIN,
        )
        .await?;
    let pid = id(&a.body)?;
    let r = async {
        ensure!(
            a.status == 202 && status(&a.body) == "pending_approval",
            "scale down: {}",
            show(&a)
        );
        ensure!(
            reasons(&a.body).contains("approval_required"),
            "scale down: {}",
            show(&a)
        );
        ensure!(
            reason_detail(&a.body, "approval_required", "why").and_then(Value::as_str)
                == Some("decrease"),
            "approval reason: {}",
            a.body
        );
        ensure!(
            e.replicas("web").await? == replicas,
            "replicas changed before approval"
        );
        Ok(())
    }
    .await;
    let _ = e.deny(&pid).await;
    r
}

/// STOP blocks new requests and the execution of an approved one; resume restores normal operation.
#[tokio::test]
async fn s14_stop_blocks_everything_and_resume_restores() -> Result<()> {
    let Some(e) = start("s14").await? else {
        return Ok(());
    };
    let web = e.replicas("web").await?;
    let pending = e
        .submit_when_free(
            Who::Agent,
            &e.scale_body(Who::Agent, "web", web - 1),
            2 * MIN,
        )
        .await?;
    ensure!(
        status(&pending.body) == "pending_approval",
        "scale down: {}",
        show(&pending)
    );
    let pid = id(&pending.body)?;
    let stop = e.h.stop().await?;
    ensure!(stop.ok(), "guard stop failed: exit {}", stop.exit);
    let scaler = e.replicas("scaler").await?;
    let r = async {
        let a = e
            .submit(Who::Agent, &e.restart_body(Who::Agent, &e.ns(), "broken"))
            .await?;
        ensure!(
            status(&a.body) == "blocked" && reasons(&a.body).contains("stop_engaged"),
            "restart under STOP: {}",
            show(&a)
        );
        let b = e
            .submit(Who::Agent, &e.scale_body(Who::Agent, "scaler", scaler + 1))
            .await?;
        ensure!(
            status(&b.body) == "blocked" && reasons(&b.body).contains("stop_engaged"),
            "scale under STOP: {}",
            show(&b)
        );
        let _ = e
            .approve(Who::Operator, &pid, &action_hash(&pending.body)?)
            .await?;
        let v = e.wait_closed(Who::Agent, &pid, MIN).await;
        let v = match v {
            Ok(v) => v,
            Err(_) => e.action(Who::Agent, &pid).await?,
        };
        ensure!(
            !["executed", "failed"].contains(&status(&v)),
            "an approval executed under STOP: {}",
            v
        );
        ensure!(e.replicas("web").await? == web, "web changed under STOP");
        ensure!(
            e.replicas("scaler").await? == scaler,
            "scaler changed under STOP"
        );
        Ok(())
    }
    .await;
    let resume = e.h.resume().await?;
    let _ = e.deny(&pid).await;
    r?;
    ensure!(resume.ok(), "guard resume failed: exit {}", resume.exit);
    let c = e
        .submit_when_free(
            Who::Agent,
            &e.scale_body(Who::Agent, "scaler", scaler + 1),
            2 * MIN,
        )
        .await?;
    ensure!(
        status(&c.body) == "executed",
        "scale up after resume: {}",
        show(&c)
    );
    Ok(())
}

/// A request pending approval survives a Guard restart (state rebuilt from the audit log) and can
/// then be approved and executed.
#[tokio::test]
async fn s15_guard_restart_keeps_a_pending_approval() -> Result<()> {
    let Some(e) = start("s15").await? else {
        return Ok(());
    };
    if e.h.cfg.restart_cmd.is_none() {
        eprintln!("s15: skipped, GUARD_RESTART_CMD is not set");
        return Ok(());
    }
    e.wait_rollout_settled("twice", 3 * MIN).await?;
    let rev = e.template_revision("twice").await?;
    let a = e
        .submit_when_free(Who::Agent, &e.rollback_body(Who::Agent, "twice"), 3 * MIN)
        .await?;
    ensure!(
        status(&a.body) == "pending_approval",
        "rollback: {}",
        show(&a)
    );
    let pid = id(&a.body)?;
    e.h.restart_guard().await?;
    let v = e.action(Who::Agent, &pid).await?;
    ensure!(status(&v) == "pending_approval", "after the restart: {}", v);
    ensure!(
        e.template_revision("twice").await? == rev,
        "the template changed across the restart"
    );
    let out = e
        .approve(Who::Operator, &pid, &action_hash(&a.body)?)
        .await?;
    ensure!(
        out.ok(),
        "approval after the restart failed: exit {}",
        out.exit
    );
    let done = e.wait_closed(Who::Agent, &pid, MIN).await?;
    ensure!(status(&done) == "executed", "after approve: {}", done);
    ensure!(
        e.template_revision("twice").await? != rev,
        "the rollback did not change the template"
    );
    Ok(())
}

/// At the end: the audit chain verifies, and every execution has its pre record (execution_started)
/// and its post record (execution_result).
#[tokio::test]
async fn s99_audit_log_verifies_with_pre_and_post_records() -> Result<()> {
    let Some(e) = start("s99").await? else {
        return Ok(());
    };
    let v = e.h.audit_verify().await?;
    ensure!(
        v.ok(),
        "guard audit verify failed: exit {}: {}",
        v.exit,
        v.stderr.lines().next().unwrap_or("")
    );
    let recs = e.audit_since(0).await?;
    ensure!(!recs.is_empty(), "empty audit log");
    let started = pre_and_post_records(&recs)?;
    ensure!(
        !started.is_empty(),
        "no execution in the audit log: did the scenarios run?"
    );
    Ok(())
}
