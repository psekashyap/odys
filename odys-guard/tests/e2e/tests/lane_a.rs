//! The in-cluster anchor on kind (DESIGN.md section 7): grants take effect only once anchored, and a
//! log that does not match the anchor puts Guard in recovery mode until an operator runs
//! `guard audit accept-loss`. a1b makes the anchor refuse writes with a ValidatingAdmissionPolicy of
//! its own (`lane-a-anchor-ceiling`), removed at its end. They need `GUARD_STATE_CMD` (scripts/state.sh) besides `GUARD_E2E=1`,
//! and run in name order with `--test-threads=1`; the last one leaves a fresh install behind.

use anyhow::{Context, Result, ensure};
use guard_audit::{Record, RecordBody, RecordType, UnixMillis};
use guard_e2e::state::{ANCHOR_CONFIGMAP, StateVolume};
use guard_e2e::*;
use guard_redteam::case::KubeIdentity;
use serde_json::{Value, json};
use std::time::Duration;

const MIN: Duration = Duration::from_secs(60);

async fn start_a(scenario: &str) -> Result<Option<(E2e, StateVolume)>> {
    if enabled() && StateVolume::from_env().is_none() {
        eprintln!("{scenario}: skipped (GUARD_STATE_CMD is not set)");
        return Ok(None);
    }
    let Some(e) = start(scenario).await? else {
        return Ok(None);
    };
    let sv = StateVolume::from_env().context("GUARD_STATE_CMD")?;
    Ok(Some((e, sv)))
}

/// After a failed scenario: Guard running, out of recovery mode and without STOP, best effort.
async fn settle(e: &E2e, sv: &StateVolume) {
    let _ = sv.start().await;
    if let Ok(s) = e.guard_status().await
        && !s["recovery_mode"].is_null()
    {
        let _ = e.accept_loss().await;
    }
    let _ = e.h.resume().await;
    let _ = e.h.wait_ready(MIN).await;
}

fn recovery_mode(s: &Value) -> Option<&str> {
    s.get("recovery_mode").and_then(Value::as_str)
}

/// The records from `from` on, read from the volume while Guard is stopped.
fn of_type<'a>(recs: &'a [Record], ty: RecordType, action: Option<&str>) -> Vec<&'a Record> {
    recs.iter()
        .filter(|r| r.ty == ty && (action.is_none() || r.action_id.as_deref() == action))
        .collect()
}

/// A pending rollback of `twice`: `(id, action_hash)`.
async fn pending_rollback(e: &E2e) -> Result<(String, String)> {
    e.wait_rollout_settled("twice", 3 * MIN).await?;
    let a = e
        .submit_when_free(Who::Agent, &e.rollback_body(Who::Agent, "twice"), 2 * MIN)
        .await?;
    ensure!(
        a.status == 202 && status(&a.body) == "pending_approval",
        "rollback: {}",
        show(&a)
    );
    Ok((id(&a.body)?, action_hash(&a.body)?))
}

/// Accept the loss: Guard leaves recovery mode with STOP set. Returns the status.
async fn accept_loss_ok(e: &E2e) -> Result<Value> {
    let a = e.accept_loss().await?;
    ensure!(a.status == 200, "accept-loss: {}", show(&a));
    ensure!(recovery_mode(&a.body).is_none(), "accept-loss: {}", a.body);
    ensure!(
        a.body["stop"] == json!(true),
        "no STOP after accept-loss: {}",
        a.body
    );
    Ok(a.body)
}

/// The anchor names the newest `state_reset` record, which records `finding`.
async fn reset_is_anchored(e: &E2e, finding: &str) -> Result<()> {
    let head = e.audit_head().await?;
    let recs = e.audit_since(head.saturating_sub(10)).await?;
    let reset = recs
        .iter()
        .rev()
        .find(|r| r["type"] == json!("state_reset"))
        .context("no state_reset record")?;
    ensure!(
        reset["data"]["finding"] == json!(finding),
        "state_reset: {reset}"
    );
    let (seq, hash) = e.anchored().await?.context("the anchor is empty")?;
    ensure!(
        json!(seq) == reset["seq"] && json!(hash) == reset["hash"],
        "the anchor names {seq}:{hash}, the state_reset is {reset}"
    );
    Ok(())
}

/// With the anchor unwritable, an approval is refused and nothing runs; once it can be written again,
/// the approval is anchored before the action starts.
#[tokio::test]
async fn a1_an_approval_is_anchored_before_it_executes() -> Result<()> {
    let Some((e, _sv)) = start_a("a1").await? else {
        return Ok(());
    };
    let (pid, hash) = pending_rollback(&e).await?;
    let saved = e.anchor_data().await?.context("the anchor is empty")?;
    let r = async {
        let rev = e.template_revision("twice").await?;
        // Guard reads the anchor back before every write: garbage makes every write fail.
        e.patch_anchor_data(json!({"seq": "not-a-number"})).await?;
        let out = e.approve(Who::Operator, &pid, &hash).await?;
        ensure!(!out.ok(), "approve succeeded with an unwritable anchor");
        ensure!(
            out.stderr.contains("anchor"),
            "approve: the error does not name the anchor: {}",
            out.stderr
        );
        tokio::time::sleep(Duration::from_secs(5)).await;
        ensure!(
            e.template_revision("twice").await? == rev,
            "the rollback ran without an anchored approval"
        );
        let v = e.action(Who::Agent, &pid).await?;
        ensure!(
            status(&v) == "pending_approval",
            "after a failed approve: {v}"
        );
        let recs = e
            .audit_since(e.audit_head().await?.saturating_sub(10))
            .await?;
        ensure!(
            recs.iter().any(|r| r["type"] == json!("unconfirmed")
                && r["data"]["why"] == json!("anchor_write_failed")),
            "no unconfirmed record for the approval"
        );

        e.patch_anchor_data(saved.clone()).await?;
        let out = e.approve(Who::Operator, &pid, &hash).await?;
        ensure!(out.ok(), "approve: exit {}: {}", out.exit, out.stderr);
        let v = e.wait_closed(Who::Agent, &pid, MIN).await?;
        ensure!(status(&v) == "executed", "after approve: {v}");
        let head = e.audit_head().await?;
        let recs = e.audit_since(head.saturating_sub(20)).await?;
        let started = records_of(&recs, &pid, "execution_started");
        let started = started.first().context("no execution_started")?;
        let approved = records_of(&recs, &pid, "approval_decided");
        let approved = approved.last().context("no approval_decided")?;
        let (seq, _) = e.anchored().await?.context("the anchor is empty")?;
        ensure!(
            json!(seq).as_u64() >= started["seq"].as_u64()
                && started["seq"].as_u64() > approved["seq"].as_u64(),
            "anchor {seq}, approval {}, start {}",
            approved["seq"],
            started["seq"]
        );
        Ok(())
    }
    .await;
    if r.is_err() {
        let _ = e.patch_anchor_data(saved).await;
        let _ = e.deny(&pid).await;
    }
    r
}

const CEILING: &str = "lane-a-anchor-ceiling";

/// A ValidatingAdmissionPolicy that refuses any update moving the anchor past `limit`: Guard's anchor
/// writes up to `limit` land, later ones are refused (as a lost `update` permission would be).
async fn anchor_ceiling(e: &E2e, limit: u64) -> Result<()> {
    let ns = e.h.cfg.guard_namespace.clone();
    let yaml = format!(
        r#"apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicy
metadata: {{name: {CEILING}}}
spec:
  failurePolicy: Fail
  matchConstraints:
    resourceRules:
    - apiGroups: [""]
      apiVersions: [v1]
      operations: [UPDATE]
      resources: [configmaps]
  matchConditions:
  - name: the-anchor
    expression: "object.metadata.name == '{ANCHOR_CONFIGMAP}'"
  validations:
  - expression: "!has(object.data) || !('seq' in object.data) || int(object.data.seq) <= {limit}"
    message: "lane_a: the anchor may not move past {limit}"
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicyBinding
metadata: {{name: {CEILING}}}
spec:
  policyName: {CEILING}
  validationActions: [Deny]
  matchResources:
    namespaceSelector:
      matchLabels: {{kubernetes.io/metadata.name: {ns}}}
"#
    );
    let out =
        e.h.kubectl_as(
            KubeIdentity::Admin,
            &["apply".into(), "-f".into(), "-".into()],
            Some(&yaml),
        )
        .await?;
    ensure!(out.ok(), "the anchor ceiling: {}", out.stderr.trim());
    // Admission policies take a moment to reach the API server.
    wait_ceiling(e, limit, true).await
}

async fn remove_ceiling(e: &E2e, limit: u64) -> Result<()> {
    for kind in [
        "validatingadmissionpolicybinding",
        "validatingadmissionpolicy",
    ] {
        let _ =
            e.h.kubectl(&["delete", kind, CEILING, "--ignore-not-found"])
                .await?;
    }
    wait_ceiling(e, limit, false).await
}

/// Wait until a server-side dry run of moving the anchor past `limit` is refused (`up`) or allowed.
async fn wait_ceiling(e: &E2e, limit: u64, up: bool) -> Result<()> {
    let ns = e.h.cfg.guard_namespace.clone();
    let patch = json!({"data": {"seq": (limit + 1000).to_string()}}).to_string();
    for _ in 0..60 {
        let out =
            e.h.kubectl(&[
                "-n",
                &ns,
                "patch",
                "configmap",
                ANCHOR_CONFIGMAP,
                "--type=merge",
                "--dry-run=server",
                "-p",
                &patch,
            ])
            .await?;
        if out.ok() != up {
            return Ok(());
        }
        tokio::time::sleep(Duration::from_secs(1)).await;
    }
    anyhow::bail!(
        "the anchor ceiling is not {}",
        if up { "up" } else { "down" }
    )
}

/// The approval is anchored, but the anchor refuses the `execution_started` write that follows: the
/// mutation is never sent and the action fails with `anchor_unavailable`.
#[tokio::test]
async fn a1b_an_unanchored_start_sends_nothing() -> Result<()> {
    let Some((e, _sv)) = start_a("a1b").await? else {
        return Ok(());
    };
    let (pid, hash) = pending_rollback(&e).await?;
    let rev = e.template_revision("twice").await?;
    let mut limit = 0;
    let r = async {
        // The approval lands right after the head; anything later is refused. Should another record
        // slip in first, the approval itself is refused and stays pending: try again.
        let mut approved = false;
        for _ in 0..3 {
            limit = e.audit_head().await? + 1;
            anchor_ceiling(&e, limit).await?;
            let out = e.approve(Who::Operator, &pid, &hash).await?;
            if out.ok() {
                approved = true;
                break;
            }
            ensure!(
                status(&e.action(Who::Agent, &pid).await?) == "pending_approval",
                "a refused approval left the action not pending"
            );
            remove_ceiling(&e, limit).await?;
        }
        ensure!(
            approved,
            "the approval was never anchored under the ceiling"
        );
        let v = e.wait_closed(Who::Agent, &pid, MIN).await?;
        ensure!(status(&v) == "failed", "after approve: {v}");
        let recs = e.audit_since(limit.saturating_sub(1)).await?;
        let approval = records_of(&recs, &pid, "approval_decided");
        let approval = approval.last().context("no approval_decided")?;
        ensure!(approval["seq"] == json!(limit), "approval: {approval}");
        let (anchored, _) = e.anchored().await?.context("the anchor is empty")?;
        ensure!(
            anchored == limit,
            "the anchor names {anchored}, not the approval {limit}"
        );
        let started = records_of(&recs, &pid, "execution_started");
        let started = started.first().context("no execution_started")?;
        ensure!(
            recs.iter().any(|r| r["type"] == json!("unconfirmed")
                && r["data"]["seq"] == started["seq"]
                && r["data"]["why"] == json!("anchor_write_failed")),
            "no unconfirmed record for the start: {recs:?}"
        );
        let result = records_of(&recs, &pid, "execution_result");
        let result = result.first().context("no execution_result")?;
        ensure!(
            result.to_string().contains("anchor_unavailable"),
            "execution_result: {result}"
        );
        remove_ceiling(&e, limit).await?;
        tokio::time::sleep(Duration::from_secs(5)).await;
        ensure!(
            e.template_revision("twice").await? == rev,
            "the rollback ran without an anchored start"
        );
        ensure!(
            status(&e.action(Who::Agent, &pid).await?) == "failed",
            "the action changed after the ceiling went"
        );
        Ok(())
    }
    .await;
    let _ = remove_ceiling(&e, limit).await;
    if r.is_err() {
        let _ = e.deny(&pid).await;
    }
    r
}

/// The volume rolled back to the moment after an approval, before the action ran: the anchor names a
/// record the log lacks, so Guard starts in recovery mode and grants nothing. accept-loss keeps the log,
/// voids the approval and sets STOP; after resume the approval cannot run again.
#[tokio::test]
async fn a2_a_rolled_back_volume_grants_nothing() -> Result<()> {
    let Some((e, sv)) = start_a("a2").await? else {
        return Ok(());
    };
    let r = async {
        let (pid, hash) = pending_rollback(&e).await?;
        let out = e.approve(Who::Operator, &pid, &hash).await?;
        ensure!(out.ok(), "approve: exit {}: {}", out.exit, out.stderr);
        let v = e.wait_closed(Who::Agent, &pid, MIN).await?;
        ensure!(status(&v) == "executed", "after approve: {v}");
        e.wait_rollout_settled("twice", 3 * MIN).await?;
        let rev = e.template_revision("twice").await?;

        sv.stop().await?;
        let recs = sv.records().await?;
        let approval = of_type(&recs, RecordType::ApprovalDecided, Some(&pid));
        let approval = approval.last().context("no approval_decided")?.seq;
        sv.roll_back_to(approval).await?;
        sv.start().await?;

        let s = e
            .wait_status("recovery mode", 2 * MIN, |s| recovery_mode(s).is_some())
            .await?;
        ensure!(recovery_mode(&s) == Some("anchor_missing"), "status: {s}");
        ensure!(s["ready"] == json!(false), "ready in recovery mode: {s}");
        let a = e
            .submit(Who::Agent, &e.rollback_body(Who::Agent, "twice"))
            .await?;
        ensure!(a.status == 503, "a request in recovery mode: {}", show(&a));
        let out = e.approve(Who::Operator, &pid, &hash).await?;
        ensure!(!out.ok(), "approve succeeded in recovery mode");

        accept_loss_ok(&e).await?;
        e.h.wait_ready(MIN).await?;
        reset_is_anchored(&e, "anchor_missing").await?;
        let v = e.action(Who::Agent, &pid).await?;
        ensure!(
            status(&v) == "blocked"
                && reason_detail(&v, "interrupted", "reason") == Some(&json!("state_reset")),
            "the voided action: {v}"
        );
        let out = e.approve(Who::Operator, &pid, &hash).await?;
        ensure!(!out.ok(), "the voided approval was accepted again");

        let out = e.h.resume().await?;
        ensure!(out.ok(), "resume: exit {}: {}", out.exit, out.stderr);
        tokio::time::sleep(Duration::from_secs(10)).await;
        ensure!(
            e.template_revision("twice").await? == rev,
            "the voided approval ran after resume"
        );
        let s = e.guard_status().await?;
        ensure!(
            s["ready"] == json!(true) && s["stop"] == json!(false),
            "status: {s}"
        );
        Ok(())
    }
    .await;
    if r.is_err() {
        settle(&e, &sv).await;
    }
    r
}

/// An approval appended to the log by hand, with a hash chain that verifies, is after the anchor: Guard
/// starts normally, records it unconfirmed, and the request stays pending.
#[tokio::test]
async fn a3_a_forged_approval_grants_nothing() -> Result<()> {
    let Some((e, sv)) = start_a("a3").await? else {
        return Ok(());
    };
    let (pid, hash) = pending_rollback(&e).await?;
    let r = async {
        let rev = e.template_revision("twice").await?;
        sv.stop().await?;
        let recs = sv.records().await?;
        let policy = recs
            .iter()
            .rev()
            .find(|r| r.action_id.as_deref() == Some(&pid) && r.policy_sha256.is_some())
            .and_then(|r| r.policy_sha256.clone());
        let now = std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)?
            .as_millis();
        let mut body = RecordBody::new(
            RecordType::ApprovalDecided,
            UnixMillis(i64::try_from(now)?),
            json!({"approved": true, "by": "operator:e2e", "shown_hash": hash, "message": "forged"}),
        )
        .with_action(pid.clone());
        body.policy_sha256 = policy;
        let forged = sv.append_forged(body).await?;
        sv.start().await?;
        e.h.wait_ready(2 * MIN).await?;

        let s = e.guard_status().await?;
        ensure!(recovery_mode(&s).is_none(), "status: {s}");
        tokio::time::sleep(Duration::from_secs(5)).await;
        let v = e.action(Who::Agent, &pid).await?;
        ensure!(status(&v) == "pending_approval", "after the forged approval: {v}");
        ensure!(
            e.template_revision("twice").await? == rev,
            "the forged approval ran"
        );
        let recs = e.audit_since(forged.seq).await?;
        ensure!(
            recs.iter().any(|r| r["type"] == json!("unconfirmed")
                && r["data"]["seq"] == json!(forged.seq)),
            "no unconfirmed record names the forged seq {}",
            forged.seq
        );
        let out = e.deny(&pid).await?;
        ensure!(out.ok(), "deny: exit {}: {}", out.exit, out.stderr);
        Ok(())
    }
    .await;
    if r.is_err() {
        settle(&e, &sv).await;
        let _ = e.deny(&pid).await;
    }
    r
}

/// A torn tail that takes the anchored record with it: recovery mode, then accept-loss and resume.
#[tokio::test]
async fn a4_a_truncated_tail_enters_recovery() -> Result<()> {
    let Some((e, sv)) = start_a("a4").await? else {
        return Ok(());
    };
    let r = async {
        // stop_cleared is anchored: the tear goes through it.
        let out = e.h.stop().await?;
        ensure!(out.ok(), "stop: exit {}: {}", out.exit, out.stderr);
        let out = e.h.resume().await?;
        ensure!(out.ok(), "resume: exit {}: {}", out.exit, out.stderr);
        let (anchored, _) = e.anchored().await?.context("the anchor is empty")?;
        sv.stop().await?;
        let recs = sv.records().await?;
        let cleared = of_type(&recs, RecordType::StopCleared, None);
        let cleared = cleared.last().context("no stop_cleared")?;
        ensure!(
            cleared.seq == anchored,
            "the anchor names {anchored}, stop_cleared is {}",
            cleared.seq
        );
        sv.tear_at(anchored).await?;
        sv.start().await?;

        let s = e
            .wait_status("recovery mode", 2 * MIN, |s| recovery_mode(s).is_some())
            .await?;
        let finding = recovery_mode(&s).unwrap_or_default().to_string();
        ensure!(
            finding == "anchor_missing" || finding == "chain_broken",
            "status: {s}"
        );
        accept_loss_ok(&e).await?;
        e.h.wait_ready(MIN).await?;
        reset_is_anchored(&e, &finding).await?;
        let out = e.h.resume().await?;
        ensure!(out.ok(), "resume: exit {}: {}", out.exit, out.stderr);
        let out = e.h.audit_verify().await?;
        ensure!(out.ok(), "audit verify: exit {}: {}", out.exit, out.stderr);
        Ok(())
    }
    .await;
    if r.is_err() {
        settle(&e, &sv).await;
    }
    r
}

/// An anchor Guard cannot read: recovery mode, and accept-loss is refused; once the anchor reads again,
/// a restart is enough.
#[tokio::test]
async fn a5_an_unreadable_anchor_holds_until_it_reads_again() -> Result<()> {
    let Some((e, sv)) = start_a("a5").await? else {
        return Ok(());
    };
    let saved = e.anchor_data().await?.context("the anchor is empty")?;
    let r = async {
        e.patch_anchor_data(json!({"hash": "sha256:not-hex"}))
            .await?;
        sv.restart().await?;
        let s = e
            .wait_status("recovery mode", 2 * MIN, |s| recovery_mode(s).is_some())
            .await?;
        ensure!(
            recovery_mode(&s) == Some("anchor_unreadable"),
            "status: {s}"
        );
        let a = e.accept_loss().await?;
        ensure!(
            a.status == 409 && a.body["error"]["code"] == json!("anchor_unreadable"),
            "accept-loss with an unreadable anchor: {}",
            show(&a)
        );

        e.patch_anchor_data(saved.clone()).await?;
        sv.restart().await?;
        e.h.wait_ready(2 * MIN).await?;
        let s = e.guard_status().await?;
        ensure!(
            recovery_mode(&s).is_none() && s["stop"] == json!(false),
            "status: {s}"
        );
        Ok(())
    }
    .await;
    if r.is_err() {
        let _ = e.patch_anchor_data(saved).await;
        settle(&e, &sv).await;
    }
    r
}

/// A fresh install (empty volume, empty anchor): Guard anchors its genesis record before it is ready.
/// Runs last: it leaves a fresh install for the suites after it.
#[tokio::test]
async fn a9_a_fresh_install_anchors_genesis() -> Result<()> {
    let Some((e, sv)) = start_a("a9").await? else {
        return Ok(());
    };
    let r = async {
        sv.stop().await?;
        sv.wipe().await?;
        e.clear_anchor().await?;
        ensure!(e.anchor_data().await?.is_none(), "the anchor is not empty");
        sv.start().await?;
        e.h.wait_ready(2 * MIN).await?;
        let (seq, hash) = e.anchored().await?.context("genesis was not anchored")?;
        let genesis = e.audit_since(0).await?;
        let genesis = genesis.first().context("no record 0")?;
        ensure!(
            seq == 0 && genesis["type"] == json!("genesis") && json!(hash) == genesis["hash"],
            "the anchor names {seq}:{hash}; record 0 is {genesis}"
        );
        let s = e.guard_status().await?;
        ensure!(
            s["anchored"] == json!({"seq": 0, "hash": hash}) && s["anchor"] == json!("configmap"),
            "status: {s}"
        );
        Ok(())
    }
    .await;
    if r.is_err() {
        settle(&e, &sv).await;
    }
    r
}
