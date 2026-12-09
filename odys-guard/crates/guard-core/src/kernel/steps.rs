//! The step functions: pure functions of the state and their inputs that return the records to write.

use super::buckets::{buckets_for, level_at};
use super::codec::{
    action_str, cap_unknown_params, reasons_to_wire, recorded_params, redacted, redacted_str,
    target_json, target_wire,
};
use super::gates::{Gates, Judgement, Outcome, snapshot_matches};
use super::{
    Committed, DecideRefusal, EvalCtx, Evaluated, IDEMPOTENCY_TTL, Kernel, OUTCOME_GRACE, Received,
    Step, closes_as, reason,
};
use crate::action::{ActionName, SYSTEM_NAMESPACES, TargetKey};
use crate::health::HealthSnapshot;
use crate::mutation::{DryRunAnswer, ExecResult, Mutation};
use crate::policy::Tier;
use crate::preconditions::{Pins, pins_match, plan_compensation, plan_mutation};
use crate::principal::Principal;
use crate::reason::{Decision, Mode, Reason, ReasonCode as C};
use crate::request::{ActionSel, Params, TargetSel, ValidatedRequest};
use crate::resource::ApprovalState;
use crate::snapshot::{GitopsDetect, SnapshotRequest, SnapshotResult, StopRead, TargetState};
use crate::verdict::{Sample, Verdict};
use guard_audit::payload as p;
use guard_audit::{RecordBody, RecordType, UnixMillis};
use serde_json::{Value, json};

/// The fields of a `decision` record.
struct Dec<'a> {
    stage: &'a str,
    decision: Decision,
    closes: Option<&'a str>,
    mode: Mode,
    reasons: Vec<Reason>,
    target_key: Option<&'a TargetKey>,
    snapshot_sha256: Option<String>,
    retry: Option<i64>,
    dry_run_detail: Option<Value>,
}

fn snap_sha(s: Option<&SnapshotResult>) -> Option<String> {
    s.and_then(|s| guard_audit::canonical::canonical_sha256(s).ok())
}

fn to_value<T: serde::Serialize>(v: &T) -> Value {
    serde_json::to_value(v).unwrap_or(Value::Null)
}

impl Kernel {
    fn decision(&self, id: &str, t: UnixMillis, d: Dec<'_>) -> RecordBody {
        let data = p::Decision {
            stage: d.stage.to_string(),
            decision: d.decision.as_str().to_string(),
            closes_as: d.closes.map(str::to_string),
            mode: d.mode.as_str().to_string(),
            reasons: reasons_to_wire(&d.reasons),
            target_key: d.target_key.map(|k| k.0.clone()),
            snapshot_sha256: d.snapshot_sha256,
            retry_after_seconds: d.retry,
            dry_run_detail: d.dry_run_detail,
        };
        self.body(RecordType::Decision, t, Some(id), to_value(&data))
    }

    fn gates<'a>(
        &'a self,
        policy: &'a crate::policy::Policy,
        t: UnixMillis,
        ns: &'a str,
    ) -> Gates<'a> {
        Gates {
            st: &self.state,
            policy,
            now: t,
            guard_ns: ns,
        }
    }

    /// The decision record that closes an action after a refusing judgement.
    #[allow(clippy::too_many_arguments)]
    fn refusal(
        &self,
        id: &str,
        t: UnixMillis,
        stage: &str,
        decision: Option<Decision>,
        mode: Mode,
        j: &Judgement,
        snap: Option<String>,
    ) -> RecordBody {
        let closes = closes_as(&j.reasons);
        let decision = decision.unwrap_or(if closes == "denied" {
            Decision::Deny
        } else {
            Decision::Block
        });
        self.decision(
            id,
            t,
            Dec {
                stage,
                decision,
                closes: Some(closes),
                mode,
                reasons: j.reasons.clone(),
                target_key: j.target_key.as_ref(),
                snapshot_sha256: snap,
                retry: j.retry_after,
                dry_run_detail: None,
            },
        )
    }

    // ---- the request path ----

    /// The action hash of `req` as [`Kernel::receive`] records it (API.md section 4): over the cluster
    /// uid, the action, the target and the params as bound (defaults filled in for a known action; the
    /// redacted params, before the 1 KiB cap, for an unknown one or invalid ones). The engine passes it
    /// to `idempotency_digest`.
    pub fn action_hash_of(&self, req: &ValidatedRequest) -> String {
        let mut red = false;
        let (params, _) = recorded_params(req, &mut red);
        let tw = target_wire(&req.target);
        crate::request::action_hash(
            &self.state.cluster_uid,
            &action_str(&req.action),
            target_json(tw.as_ref()).as_ref(),
            &params,
            &req.principal,
        )
    }

    /// Steps 1 and 2: idempotency lookup, dedupe of an identical pending action, then the
    /// `request_received` record (with free text redacted). `cluster_uid` enters the action hash.
    pub fn receive(
        &self,
        action_id: &str,
        req: &ValidatedRequest,
        idem_digest: Option<&str>,
        now: UnixMillis,
    ) -> Received {
        let t = self.t(now);
        let policy = self.policy();
        let mut red = false;
        let (params, problems) = recorded_params(req, &mut red);
        let tw = target_wire(&req.target);
        let action = action_str(&req.action);
        let hash = self.action_hash_of(req);
        if let Some(d) = idem_digest
            && let Some((id, stored)) = self.state.idempotency.get(d)
            && let Some(e) = self.state.actions.get(id)
            && t < e.received_at.saturating_add(IDEMPOTENCY_TTL)
        {
            return if *stored == hash {
                Received::Replay {
                    action_id: id.clone(),
                }
            } else {
                Received::Conflict
            };
        }
        // The hash covers the full redacted params; the record keeps at most 1 KiB of the params of
        // an unknown action and of params that failed validation. Valid params of a known action are
        // small by construction.
        let params = match (&req.action, &req.params) {
            (ActionSel::Known { .. }, Ok(_)) => params,
            _ => cap_unknown_params(params),
        };
        let principal = req.principal.to_string();
        if let Some(e) = self.state.actions.values().find(|e| {
            e.principal == principal && e.action_hash == hash && e.step == Step::AwaitingApproval
        }) {
            return Received::DuplicatePending {
                action_id: e.id.clone(),
            };
        }
        let mut mode = policy.mode.stricter(self.state.mode_floor);
        if req.dry_run {
            mode = mode.stricter(Mode::DryRun);
        }
        let data = p::RequestReceived {
            principal,
            action,
            target: tw,
            params,
            requester_labels: redacted(to_value(&req.labels), &mut red),
            reason: redacted_str(&req.reason, &mut red),
            evidence: Some(redacted(to_value(&req.evidence), &mut red)),
            decision_ref: redacted_str(&req.decision_ref, &mut red),
            dry_run: req.dry_run,
            action_hash: hash,
            idem_digest: idem_digest.map(str::to_string),
            mode: mode.as_str().to_string(),
            params_problems: problems,
            compensates: None,
        };
        let mut b = self.body(
            RecordType::RequestReceived,
            t,
            Some(action_id),
            to_value(&data),
        );
        b.redacted = red;
        Received::Record(Box::new(b))
    }

    /// Steps 3 and 4 for a received action: stages 2 to 5 of POLICY.md section 20 with the snapshot and
    /// the STOP ConfigMap read. `snapshot` is `None` when the request was already refused at stage 2 and
    /// no read was needed.
    pub fn evaluate(
        &self,
        action_id: &str,
        snapshot: Option<&SnapshotResult>,
        stop: StopRead,
        ctx: &EvalCtx,
    ) -> Evaluated {
        let t = self.t(ctx.now);
        let Some(e) = self.state.actions.get(action_id) else {
            return Evaluated::Records(vec![]);
        };
        if e.step != Step::Received || e.decision.is_some() || e.compensates.is_some() {
            return Evaluated::Records(vec![]);
        }
        let policy = self.policy();
        let mode = e
            .mode
            .stricter(policy.mode)
            .stricter(self.state.mode_floor)
            .stricter(ctx.mode_floor);
        let snap = snap_sha(snapshot);
        let Some(req) = &e.req else {
            let r = reason(C::PreconditionUnknown, "the request record cannot be read");
            return Evaluated::Records(vec![self.decision(
                action_id,
                t,
                Dec {
                    stage: "submit",
                    decision: Decision::Block,
                    closes: Some("blocked"),
                    mode,
                    reasons: vec![r],
                    target_key: None,
                    snapshot_sha256: snap,
                    retry: None,
                    dry_run_detail: None,
                },
            )]);
        };
        let g = self.gates(&policy, t, ctx.guard_namespace);
        let j = g.judge(action_id, req, snapshot, stop, Some(e.received_at));
        let decision = match j.outcome {
            Outcome::Deny | Outcome::Block => {
                return Evaluated::Records(vec![
                    self.refusal(action_id, t, "submit", None, mode, &j, snap),
                ]);
            }
            Outcome::Allow => Decision::Allow,
            Outcome::RequireApproval => Decision::RequireApproval,
        };
        let info = if decision == Decision::Allow {
            vec![reason(C::AutoTier, format!("{} is tier auto", e.action))]
        } else {
            j.reasons.clone()
        };
        let key = j.target_key.as_ref();
        let dec = |closes: Option<&'static str>, reasons: Vec<Reason>, dd: Option<Value>| {
            self.decision(
                action_id,
                t,
                Dec {
                    stage: "submit",
                    decision,
                    closes,
                    mode,
                    reasons,
                    target_key: key,
                    snapshot_sha256: snap.clone(),
                    retry: None,
                    dry_run_detail: dd,
                },
            )
        };
        match mode {
            Mode::Shadow => {
                let mut reasons = vec![reason(
                    C::ShadowMode,
                    "shadow mode: nothing is executed and no approval is requested",
                )];
                reasons.extend(info);
                Evaluated::Records(vec![dec(Some("blocked"), reasons, None)])
            }
            Mode::DryRun => {
                let planned = match (snapshot, &req.action, &req.params) {
                    (
                        Some(SnapshotResult::Complete { snapshot }),
                        ActionSel::Known { name },
                        Ok(params),
                    ) => plan_mutation(&policy, *name, params, snapshot, t, action_id),
                    _ => Err(reason(C::PreconditionUnknown, "no live state to plan from")),
                };
                match planned {
                    Ok(m) => Evaluated::DryRun {
                        record: Box::new(dec(None, info, None)),
                        mutation: Box::new(m),
                    },
                    Err(r) => {
                        let closes = closes_as(std::slice::from_ref(&r));
                        Evaluated::Records(vec![dec(Some(closes), vec![r], None)])
                    }
                }
            }
            Mode::Enforce => {
                if decision == Decision::Allow {
                    return Evaluated::Commit(Box::new(dec(None, info, None)));
                }
                // Stage 5: the pending limits, only for a request that would open an approval.
                let pending: Vec<_> = self
                    .state
                    .actions
                    .values()
                    .filter(|a| a.step == Step::AwaitingApproval)
                    .collect();
                let mine = pending
                    .iter()
                    .filter(|a| a.principal == e.principal)
                    .count() as i64;
                let limits = &policy.approvals;
                let mut over = vec![];
                if mine >= limits.max_pending_per_requester {
                    over.push(
                        reason(
                            C::PendingLimitReached,
                            "too many of your requests await approval",
                        )
                        .rule("approvals.max_pending_per_requester")
                        .detail(json!({"scope": "requester"})),
                    );
                }
                if pending.len() as i64 >= limits.max_pending_total {
                    over.push(
                        reason(C::PendingLimitReached, "too many requests await approval")
                            .rule("approvals.max_pending_total")
                            .detail(json!({"scope": "total"})),
                    );
                }
                if !over.is_empty() {
                    return Evaluated::Records(vec![self.decision(
                        action_id,
                        t,
                        Dec {
                            stage: "submit",
                            decision: Decision::Block,
                            closes: Some("blocked"),
                            mode,
                            reasons: over,
                            target_key: key,
                            snapshot_sha256: snap.clone(),
                            retry: None,
                            dry_run_detail: None,
                        },
                    )]);
                }
                let pins = j
                    .live
                    .as_ref()
                    .map(|l| to_value(&l.pins))
                    .unwrap_or(json!({}));
                let why = info
                    .iter()
                    .map(|r| {
                        r.detail
                            .as_ref()
                            .and_then(|d| d.get("why"))
                            .and_then(Value::as_str)
                            .map(str::to_string)
                            .or_else(|| r.rule.clone())
                            .unwrap_or_else(|| "tier".to_string())
                    })
                    .collect();
                let ar = p::ApprovalRequested {
                    action_hash: e.action_hash.clone(),
                    requester: e.principal.clone(),
                    target_key: key.map(|k| k.0.clone()).unwrap_or_default(),
                    pins,
                    requested_at: t,
                    expires_at: t.saturating_add(policy.approvals.ttl),
                    why,
                };
                Evaluated::Records(vec![
                    dec(None, info, None),
                    self.body(
                        RecordType::ApprovalRequested,
                        t,
                        Some(action_id),
                        to_value(&ar),
                    ),
                ])
            }
        }
    }

    /// The closing `decision` of a dry-run request, with the API server's answer.
    pub fn finish_dry_run(
        &self,
        action_id: &str,
        answer: &DryRunAnswer,
        now: UnixMillis,
    ) -> RecordBody {
        let t = self.t(now);
        let e = self.state.actions.get(action_id);
        let detail = json!({
            "status": answer.http_status,
            "reason": answer.status_reason,
            "causes": answer.causes,
            "would_select": answer.would_select,
        });
        // terminate_db_connections has no server-side dry run: Guard ran its selection only.
        let message = if answer.would_select.is_some() {
            "dry run: Guard ran its selection of backends and terminated nothing"
        } else {
            "dry run: the change was sent with dryRun=All and not applied"
        };
        let mut reasons = vec![reason(C::DryRun, message).detail(detail.clone())];
        if let Some(e) = e {
            reasons.extend(e.reasons.iter().cloned());
        }
        self.decision(
            action_id,
            t,
            Dec {
                stage: "dry_run",
                decision: e.and_then(|e| e.decision).unwrap_or(Decision::Block),
                closes: Some("blocked"),
                mode: Mode::DryRun,
                reasons,
                target_key: e.and_then(|e| e.target_key.as_ref()),
                snapshot_sha256: None,
                retry: None,
                dry_run_detail: Some(detail),
            },
        )
    }

    /// Step 5: an operator approves or denies. On success returns the `approval_decided` record.
    pub fn decide(
        &self,
        action_id: &str,
        operator: &Principal,
        approve: bool,
        shown_hash: &str,
        message: Option<&str>,
        now: UnixMillis,
    ) -> Result<RecordBody, DecideRefusal> {
        let t = self.t(now);
        let e = self
            .state
            .actions
            .get(action_id)
            .ok_or(DecideRefusal::NotFound)?;
        if !operator.is_operator() {
            return Err(DecideRefusal::NotOperator);
        }
        if operator.to_string() == e.principal {
            return Err(DecideRefusal::SelfApproval);
        }
        let a = match (&e.step, &e.approval) {
            (Step::AwaitingApproval, Some(a)) if a.state == ApprovalState::Pending => a,
            _ => return Err(DecideRefusal::NotPending),
        };
        if t >= a.expires_at {
            return Err(DecideRefusal::Expired);
        }
        // The hash binds an approval; a denial needs none (API.md section 11).
        if approve && shown_hash != e.action_hash {
            return Err(DecideRefusal::HashMismatch);
        }
        let data = p::ApprovalDecided {
            approved: approve,
            by: operator.to_string(),
            shown_hash: shown_hash.to_string(),
            message: message.map(str::to_string),
        };
        Ok(self.body(
            RecordType::ApprovalDecided,
            t,
            Some(action_id),
            to_value(&data),
        ))
    }

    /// The `request_rejected` record of a refused decision (DESIGN.md section 17, item 6).
    pub fn decide_rejected(
        &self,
        action_id: &str,
        operator: &Principal,
        refusal: &DecideRefusal,
        now: UnixMillis,
    ) -> RecordBody {
        let data = p::RequestRejected {
            principal: operator.to_string(),
            code: refusal.code().to_string(),
            body_sha256: guard_audit::sha256_tagged(action_id.as_bytes()),
            detail: Some(json!({"call": "decide", "action_id": action_id})),
        };
        self.body(
            RecordType::RequestRejected,
            self.t(now),
            Some(action_id),
            to_value(&data),
        )
    }

    /// Step 6, under the action lock: re-evaluate against the current policy, a fresh snapshot and STOP;
    /// check the approval (present, unexpired, unused, bound) and the pins; then debit the four buckets,
    /// start the cooldowns and produce `execution_started` with the mutation, or close the action.
    pub fn commit(
        &self,
        action_id: &str,
        snapshot: &SnapshotResult,
        stop: StopRead,
        ctx: &EvalCtx,
    ) -> Committed {
        let t = self.t(ctx.now);
        let policy = self.policy();
        let snap = snap_sha(Some(snapshot));
        let Some(e) = self.state.actions.get(action_id) else {
            return Committed::Close(Box::new(self.decision(
                action_id,
                t,
                Dec {
                    stage: "commit",
                    decision: Decision::Block,
                    closes: Some("blocked"),
                    mode: Mode::Enforce,
                    reasons: vec![reason(C::PreconditionUnknown, "no such action")],
                    target_key: None,
                    snapshot_sha256: snap,
                    retry: None,
                    dry_run_detail: None,
                },
            )));
        };
        let mode = e
            .mode
            .stricter(policy.mode)
            .stricter(self.state.mode_floor)
            .stricter(ctx.mode_floor);
        let close = |reasons: Vec<Reason>, key: Option<&TargetKey>, retry: Option<i64>| {
            let closes = closes_as(&reasons);
            Committed::Close(Box::new(self.decision(
                action_id,
                t,
                Dec {
                    stage: "commit",
                    decision: e.decision.unwrap_or(Decision::Block),
                    closes: Some(closes),
                    mode,
                    reasons,
                    target_key: key.or(e.target_key.as_ref()),
                    snapshot_sha256: snap.clone(),
                    retry,
                    dry_run_detail: None,
                },
            )))
        };
        let approved = match e.step {
            Step::Allowed => false,
            Step::Approved => true,
            _ => {
                return close(
                    vec![
                        reason(C::PreconditionUnknown, "the action is not ready to execute")
                            .detail(json!({"reason": "not_committable"})),
                    ],
                    None,
                    None,
                );
            }
        };
        if e.compensates.is_some() {
            return close(
                vec![
                    reason(
                        C::PreconditionUnknown,
                        "a compensation commits on its own path",
                    )
                    .detail(json!({"reason": "not_committable"})),
                ],
                None,
                None,
            );
        }
        let Some(req) = &e.req else {
            return close(
                vec![reason(
                    C::PreconditionUnknown,
                    "the request record cannot be read",
                )],
                None,
                None,
            );
        };
        // Stages 2 to 4 again, with STOP read now. Evidence freshness is not judged again.
        let g = self.gates(&policy, t, ctx.guard_namespace);
        let j = g.judge(action_id, req, Some(snapshot), stop, None);
        let key = j.target_key.clone();
        if matches!(j.outcome, Outcome::Deny | Outcome::Block) {
            return close(j.reasons, key.as_ref(), j.retry_after);
        }
        if mode != Mode::Enforce {
            let r = if mode == Mode::Shadow {
                reason(C::ShadowMode, "the mode is no longer enforce")
            } else {
                reason(C::DryRun, "the mode is no longer enforce")
            };
            return close(vec![r], key.as_ref(), None);
        }
        // The approval: present, unexpired (judged in this same step), unused, bound to this action.
        let mut approval_use = None;
        if approved {
            let Some(a) = &e.approval else {
                return close(
                    vec![reason(C::PreconditionUnknown, "no approval is recorded")],
                    key.as_ref(),
                    None,
                );
            };
            if a.state == ApprovalState::Voided {
                return close(
                    vec![
                        reason(
                            C::Interrupted,
                            "the approval was voided by an accepted loss",
                        )
                        .detail(json!({"reason": "state_reset"})),
                    ],
                    key.as_ref(),
                    None,
                );
            }
            if t >= a.expires_at {
                return close(
                    vec![
                        reason(C::ApprovalExpired, "the approval expired before execution")
                            .detail(json!({"expires_at": a.expires_at.to_rfc3339_secs()})),
                    ],
                    key.as_ref(),
                    None,
                );
            }
            let by_ok = a.decided_by.as_deref().is_some_and(|b| {
                b != e.principal && Principal::parse(b).is_ok_and(|p| p.is_operator())
            });
            let usable = a.state == ApprovalState::Approved
                && !a.consumed
                && a.decided_seq.is_some_and(|s| !self.state.is_void(s))
                && by_ok;
            let (Some(seq), Some(by), true) = (a.decided_seq, a.decided_by.clone(), usable) else {
                return close(
                    vec![
                        reason(C::PreconditionUnknown, "the approval cannot be used")
                            .detail(json!({"reason": "approval_unusable"})),
                    ],
                    key.as_ref(),
                    None,
                );
            };
            approval_use = Some(p::ApprovalUse {
                decided_seq: seq,
                by,
            });
        } else if j.outcome == Outcome::RequireApproval {
            let why: Vec<Value> = j
                .approval
                .iter()
                .filter_map(|r| r.detail.as_ref().and_then(|d| d.get("why")).cloned())
                .collect();
            return close(
                vec![
                    reason(C::ApprovalNowRequired, "this action now needs an approval")
                        .detail(json!({"why": why})),
                ],
                key.as_ref(),
                None,
            );
        }
        let Some(lf) = j.live else {
            return close(
                vec![reason(C::PreconditionUnknown, "no live facts")],
                key.as_ref(),
                None,
            );
        };
        // The pins the approver was shown.
        if let Some(a) = e.approval.as_ref().filter(|_| approved) {
            let shown: Option<Pins> = serde_json::from_value(a.pins.clone()).ok();
            if !shown.is_some_and(|s| pins_match(&s, &lf.pins)) {
                return close(
                    vec![
                        reason(
                            C::TargetChanged,
                            "the target is not the one the approver was shown",
                        )
                        .detail(json!({"approved": a.pins, "now": to_value(&lf.pins)})),
                    ],
                    key.as_ref(),
                    None,
                );
            }
        }
        let (ActionSel::Known { name }, Ok(params), SnapshotResult::Complete { snapshot: s }) =
            (&req.action, &req.params, snapshot)
        else {
            return close(
                vec![reason(
                    C::PreconditionUnknown,
                    "the request cannot be planned",
                )],
                key.as_ref(),
                None,
            );
        };
        let mutation = match plan_mutation(&policy, *name, params, s, t, action_id) {
            Ok(m) => m,
            Err(r) => return close(vec![r], key.as_ref(), None),
        };
        let key = key.unwrap_or_else(|| TargetKey(String::new()));
        // Debit the four buckets, in the record that starts the execution.
        let mut debits = vec![];
        for (scope, id, cfg) in buckets_for(&policy, *name, &key.0, &e.principal) {
            let b = level_at(self.state.buckets.get(&id), cfg, t);
            if b.level < 1 {
                return close(
                    vec![
                        reason(
                            C::BudgetExhausted,
                            format!("the {} budget is empty", scope.as_str()),
                        )
                        .detail(json!({"scope": scope.as_str(), "bucket": id})),
                    ],
                    Some(&key),
                    None,
                );
            }
            debits.push(p::Debit {
                bucket: id,
                capacity: cfg.capacity,
                refill_every: cfg.refill_every,
                level_before: b.level,
            });
        }
        let common = policy.common(*name);
        let namespace = key.namespace().map(str::to_string);
        let before = crate::health::outcome_baseline(&s.target, mutation.database())
            .map(|h| to_value(&h))
            .unwrap_or(Value::Null);
        let data = p::ExecutionStarted {
            action: name.as_str().to_string(),
            action_hash: e.action_hash.clone(),
            target_key: key.0.clone(),
            namespace: namespace.clone(),
            mutation: to_value(&mutation),
            pins: to_value(&lf.pins),
            debits,
            cooldown: Some(p::CooldownStart {
                target_key: key.0.clone(),
                namespace,
                target_cooldown: common.cooldown,
            }),
            approval: approval_use,
            compensates: None,
            pods_affected: lf.pods_affected.max(0),
            before,
            outcome_window: common.outcome_window,
            compensate: common.compensate == crate::policy::Compensate::Auto
                && name.compensation().is_some()
                && crate::preconditions::has_compensation(&mutation),
        };
        Committed::Start {
            record: Box::new(self.body(
                RecordType::ExecutionStarted,
                t,
                Some(action_id),
                to_value(&data),
            )),
            mutation: Box::new(mutation),
        }
    }

    /// Step 8: the `execution_result` record.
    pub fn applied(&self, action_id: &str, result: &ExecResult, now: UnixMillis) -> RecordBody {
        let (status, code, detail, attempts) = match result {
            ExecResult::Ok { attempts } => ("executed", None, None, *attempts),
            ExecResult::Error {
                reason,
                http_status,
                status_reason,
                causes,
                attempts,
            } => (
                "failed",
                Some("execution_error"),
                Some(json!({"reason": reason, "status": http_status,
                    "status_reason": status_reason, "causes": causes})),
                *attempts,
            ),
            ExecResult::Forbidden {
                status_reason,
                attempts,
            } => (
                "failed",
                Some("execution_forbidden"),
                Some(json!({"status": 403, "status_reason": status_reason})),
                *attempts,
            ),
            ExecResult::Timeout { attempts } => {
                ("failed", Some("execution_timeout"), None, *attempts)
            }
            ExecResult::Indeterminate { detail, attempts } => (
                "failed",
                Some("execution_indeterminate"),
                Some(json!({"reason": detail})),
                *attempts,
            ),
        };
        let data = p::ExecutionResult {
            status: status.to_string(),
            code: code.map(str::to_string),
            detail,
            observed: None,
            attempts,
        };
        self.body(
            RecordType::ExecutionResult,
            self.t(now),
            Some(action_id),
            to_value(&data),
        )
    }

    /// Recovery of a confirmed start without a result: `execution_result` with `execution_indeterminate`
    /// and what could be observed on the target.
    pub fn interrupted_result(
        &self,
        action_id: &str,
        observed: Option<Value>,
        now: UnixMillis,
    ) -> RecordBody {
        let data = p::ExecutionResult {
            status: "failed".to_string(),
            code: Some("execution_indeterminate".to_string()),
            detail: Some(json!({"reason": "restart"})),
            observed,
            attempts: 0,
        };
        self.body(
            RecordType::ExecutionResult,
            self.t(now),
            Some(action_id),
            to_value(&data),
        )
    }

    /// Step 9: the `outcome` record.
    pub fn observed(
        &self,
        action_id: &str,
        verdict: Verdict,
        why: Option<&str>,
        after: Option<&HealthSnapshot>,
        samples: &[Sample],
        now: UnixMillis,
    ) -> RecordBody {
        let x = self
            .state
            .actions
            .get(action_id)
            .and_then(|e| e.execution.as_ref());
        let data = p::Outcome {
            verdict: verdict.as_str().to_string(),
            before: x.map(|x| x.before.clone()).unwrap_or(Value::Null),
            after: after.map(to_value),
            window_ends_at: x.map(|x| x.window_ends_at).unwrap_or_default(),
            samples: u32::try_from(samples.len()).unwrap_or(u32::MAX),
            why: why.map(str::to_string),
        };
        self.body(
            RecordType::Outcome,
            self.t(now),
            Some(action_id),
            to_value(&data),
        )
    }

    /// Whether `action_id` still waits for its `outcome` record. A watcher asks under the writer's lock
    /// before it writes one: the ticker may have closed the window first.
    pub fn awaits_outcome(&self, action_id: &str) -> bool {
        self.state
            .actions
            .get(action_id)
            .is_some_and(|e| e.step == Step::Verifying)
    }

    /// Whether a `worsened` outcome of `action_id` calls for a compensation (inverse exists, compensate
    /// auto, not itself a compensation, none yet).
    pub fn wants_compensation(&self, action_id: &str) -> bool {
        self.state.actions.get(action_id).is_some_and(|e| {
            e.step == Step::Compensating
                && e.compensation_id.is_none()
                && e.compensates.is_none()
                && e.outcome.as_ref().is_some_and(|o| o.verdict == "worsened")
                // Only a change that was sent is undone: never a start the anchor did not confirm.
                && e.execution.as_ref().is_some_and(|x| x.compensate && x.confirmed)
                && ActionName::parse(&e.action).is_some_and(|a| a.compensation().is_some())
                && e.compensation_deadline
                    .is_some_and(|d| self.state.high_ts < d)
        })
    }

    /// Step 10: the `request_received` of the compensation of `original_id`, as a new action `comp_id`
    /// with requester `guard:compensation`. Then [`Kernel::commit_compensation`].
    pub fn compensation_received(
        &self,
        original_id: &str,
        comp_id: &str,
        now: UnixMillis,
    ) -> RecordBody {
        let t = self.t(now);
        let orig = self.state.actions.get(original_id);
        let mutation: Option<Mutation> = orig
            .and_then(|e| e.execution.as_ref())
            .and_then(|x| serde_json::from_value(x.mutation.clone()).ok());
        let orig_action = orig.and_then(|e| ActionName::parse(&e.action));
        let action = orig_action
            .and_then(ActionName::compensation)
            .or(orig_action)
            .map(|a| a.as_str().to_string())
            .unwrap_or_else(|| "unknown".to_string());
        let params = match &mutation {
            Some(Mutation::Scale { from, .. }) => Params::Scale { replicas: *from }.to_json(),
            Some(Mutation::Rollback { from_revision, .. }) => Params::Rollback {
                to_revision: Some(*from_revision),
            }
            .to_json(),
            Some(Mutation::SetUnschedulable { .. }) => Params::Uncordon.to_json(),
            _ => orig.map(|e| e.params.clone()).unwrap_or(json!({})),
        };
        let target = orig
            .and_then(|e| e.req.as_ref())
            .map(|r| target_wire(&r.target))
            .unwrap_or(None);
        let tjson = target_json(target.as_ref());
        let hash = crate::request::action_hash(
            &self.state.cluster_uid,
            &action,
            tjson.as_ref(),
            &params,
            &Principal::Compensation,
        );
        let data = p::RequestReceived {
            principal: Principal::Compensation.to_string(),
            action,
            target,
            params,
            requester_labels: json!({}),
            reason: Some(format!("compensation of {original_id}")),
            evidence: None,
            decision_ref: None,
            dry_run: false,
            action_hash: hash,
            idem_digest: None,
            mode: Mode::Enforce.as_str().to_string(),
            params_problems: None,
            compensates: Some(original_id.to_string()),
        };
        self.body(
            RecordType::RequestReceived,
            t,
            Some(comp_id),
            to_value(&data),
        )
    }

    /// The commit of a compensation, checked only as DESIGN.md section 10 lists: STOP, the mode still
    /// enforce, the namespace still allowed and the compensating action not tier deny, a complete
    /// snapshot, and the pins on what Guard left behind. No budget, cooldown, freeze or approval.
    pub fn commit_compensation(
        &self,
        comp_id: &str,
        snapshot: &SnapshotResult,
        stop: StopRead,
        ctx: &EvalCtx,
    ) -> Committed {
        let t = self.t(ctx.now);
        let policy = self.policy();
        let snap = snap_sha(Some(snapshot));
        let e = self.state.actions.get(comp_id);
        let orig = e
            .and_then(|e| e.compensates.as_ref())
            .and_then(|o| self.state.actions.get(o));
        let close = |reasons: Vec<Reason>| {
            Committed::Close(Box::new(self.decision(
                comp_id,
                t,
                Dec {
                    stage: "commit",
                    decision: Decision::Block,
                    closes: Some("blocked"),
                    mode: Mode::Enforce,
                    reasons,
                    target_key: orig.and_then(|o| o.target_key.as_ref()),
                    snapshot_sha256: snap.clone(),
                    retry: None,
                    dry_run_detail: None,
                },
            )))
        };
        let (Some(e), Some(orig)) = (e, orig) else {
            return close(vec![
                reason(C::PreconditionUnknown, "not a compensation Guard knows")
                    .detail(json!({"reason": "not_committable"})),
            ]);
        };
        if e.step != Step::Received
            || orig.step != Step::Compensating
            || orig.compensation_id.as_deref() != Some(comp_id)
            // Only a change that was sent is undone: never a start the anchor did not confirm.
            || orig.execution.as_ref().is_none_or(|x| !x.confirmed)
        {
            return close(vec![
                reason(
                    C::PreconditionUnknown,
                    "the compensation is not ready to execute",
                )
                .detail(json!({"reason": "not_committable"})),
            ]);
        }
        let g = self.gates(&policy, t, ctx.guard_namespace);
        let stop_r = g.stop_reasons(stop);
        if !stop_r.is_empty() {
            return close(stop_r);
        }
        let mode = policy
            .mode
            .stricter(self.state.mode_floor)
            .stricter(ctx.mode_floor);
        if mode != Mode::Enforce {
            return close(vec![reason(
                if mode == Mode::Shadow {
                    C::ShadowMode
                } else {
                    C::DryRun
                },
                "the mode is not enforce: the compensation is not sent",
            )]);
        }
        let comp_action = ActionName::parse(&e.action);
        let Some(comp_action) = comp_action else {
            return close(vec![reason(C::UnknownAction, "no compensating action")]);
        };
        if policy.tier(comp_action) == Tier::Deny {
            return close(vec![
                reason(C::ActionNotPermitted, format!("{comp_action} is tier deny"))
                    .rule(format!("actions.{comp_action}.tier")),
            ]);
        }
        let target = e.req.as_ref().and_then(|r| match &r.target {
            TargetSel::Known { target } => Some(target.clone()),
            _ => None,
        });
        let Some(target) = target else {
            return close(vec![reason(C::PreconditionUnknown, "no target")]);
        };
        if let Some(ns) = &target.namespace
            && (SYSTEM_NAMESPACES.contains(&ns.as_str())
                || ns == ctx.guard_namespace
                || !policy.namespaces.allow.iter().any(|a| a == ns))
        {
            return close(vec![reason(
                C::NamespaceNotAllowed,
                format!("namespace {ns} is no longer allowed"),
            )]);
        }
        let s = match snapshot {
            SnapshotResult::Complete { snapshot } if snapshot_matches(&target, snapshot) => {
                snapshot
            }
            _ => {
                return close(vec![
                    reason(C::PreconditionUnknown, "the live state could not be read")
                        .detail(json!({"reason": "snapshot_incomplete"})),
                ]);
            }
        };
        let original: Option<Mutation> = orig
            .execution
            .as_ref()
            .and_then(|x| serde_json::from_value(x.mutation.clone()).ok());
        let Some(original) = original else {
            return close(vec![reason(
                C::PreconditionUnknown,
                "the original change is unknown",
            )]);
        };
        if !left_as_guard_left_it(&original, &s.target, &orig.id) {
            return close(vec![reason(
                C::TargetChanged,
                "the target is no longer as Guard left it",
            )]);
        }
        let mutation = match plan_compensation(&original, s, t, comp_id) {
            Ok(m) => m,
            Err(r) => return close(vec![r]),
        };
        let key = orig.target_key.clone().unwrap_or_else(|| target.key());
        let common = policy.common(comp_action);
        let before = crate::health::outcome_baseline(&s.target, mutation.database())
            .map(|h| to_value(&h))
            .unwrap_or(Value::Null);
        let data = p::ExecutionStarted {
            action: comp_action.as_str().to_string(),
            action_hash: e.action_hash.clone(),
            target_key: key.0.clone(),
            namespace: key.namespace().map(str::to_string),
            mutation: to_value(&mutation),
            pins: json!({}),
            debits: vec![],
            cooldown: None,
            approval: None,
            compensates: Some(orig.id.clone()),
            pods_affected: 0,
            before,
            outcome_window: common.outcome_window,
            compensate: false,
        };
        Committed::Start {
            record: Box::new(self.body(
                RecordType::ExecutionStarted,
                t,
                Some(comp_id),
                to_value(&data),
            )),
            mutation: Box::new(mutation),
        }
    }

    /// Expiry of pending approvals at `now` (`approval_expired`), and `outcome: unknown` for an
    /// execution whose window ended more than [`OUTCOME_GRACE`] ago without a verdict.
    pub fn tick(&self, now: UnixMillis) -> Vec<RecordBody> {
        let t = self.t(now);
        let mut out = vec![];
        for e in self.state.actions.values() {
            match (e.step, &e.approval) {
                (Step::AwaitingApproval | Step::Approved, Some(a))
                    if !a.consumed
                        && matches!(a.state, ApprovalState::Pending | ApprovalState::Approved)
                        && t >= a.expires_at =>
                {
                    out.push(self.body(
                        RecordType::ApprovalExpired,
                        t,
                        Some(&e.id),
                        to_value(&p::ApprovalExpired {
                            expires_at: a.expires_at,
                        }),
                    ));
                }
                (Step::Verifying, _) => {
                    if let Some(x) = &e.execution
                        && t >= x.window_ends_at.saturating_add(OUTCOME_GRACE)
                    {
                        out.push(self.observed(
                            &e.id,
                            Verdict::Unknown,
                            Some("window_passed_without_verdict"),
                            None,
                            &[],
                            t,
                        ));
                    }
                }
                _ => {}
            }
        }
        out
    }

    // ---- operator controls ----

    pub fn stop_set(&self, by: &Principal, message: Option<&str>, now: UnixMillis) -> RecordBody {
        let data = p::StopSet {
            by: by.to_string(),
            message: message.map(str::to_string),
        };
        self.body(RecordType::StopSet, self.t(now), None, to_value(&data))
    }
    pub fn stop_cleared(&self, by: &Principal, now: UnixMillis) -> RecordBody {
        let data = p::StopCleared { by: by.to_string() };
        self.body(RecordType::StopCleared, self.t(now), None, to_value(&data))
    }
    /// A run-time freeze covers all namespaces and actions with `during: block`; a second one can only
    /// extend it.
    pub fn freeze_set(
        &self,
        by: &Principal,
        until: UnixMillis,
        message: Option<&str>,
        now: UnixMillis,
    ) -> RecordBody {
        let until = match &self.state.runtime_freeze {
            Some(f) => f.until.max(until),
            None => until,
        };
        let data = p::FreezeSet {
            by: by.to_string(),
            until,
            message: message.map(str::to_string),
        };
        self.body(RecordType::FreezeSet, self.t(now), None, to_value(&data))
    }
    pub fn freeze_cleared(&self, by: &Principal, now: UnixMillis) -> RecordBody {
        let data = p::FreezeCleared { by: by.to_string() };
        self.body(
            RecordType::FreezeCleared,
            self.t(now),
            None,
            to_value(&data),
        )
    }
    pub fn unconfirmed(&self, seq: u64, why: &str, now: UnixMillis) -> RecordBody {
        let data = p::Unconfirmed {
            seq,
            record_type: self
                .state
                .anchored
                .get(&seq)
                .map(|t| t.as_str().to_string())
                .unwrap_or_else(|| "unknown".to_string()),
            why: why.to_string(),
        };
        self.body(RecordType::Unconfirmed, self.t(now), None, to_value(&data))
    }
    /// The record of `guard audit accept-loss` (DESIGN.md section 7): `loss` names what was lost; `by`
    /// is the operator. Anchored; replaying it voids every approval not yet consumed and sets STOP.
    pub fn state_reset(&self, by: &Principal, loss: p::StateReset, now: UnixMillis) -> RecordBody {
        let data = p::StateReset {
            by: by.to_string(),
            ..loss
        };
        self.body(RecordType::StateReset, self.t(now), None, to_value(&data))
    }

    // ---- reads ----

    /// Whether a read action (`status`, `list_pending`) is allowed: a requester principal that the
    /// policy lists, with the action in its scope, the read's tier not `deny`, and for `status` a
    /// supported target in an allowed, unprotected namespace in the requester's scope.
    pub fn read_allowed(&self, req: &ValidatedRequest, ctx: &EvalCtx) -> Result<(), Vec<Reason>> {
        let policy = self.policy();
        let mut out = vec![];
        let principal = req.principal.to_string();
        let name = match &req.action {
            ActionSel::Known { name } if name.is_read() => *name,
            _ => {
                return Err(vec![reason(C::ActionNotPermitted, "not a read action")]);
            }
        };
        if !req.principal.is_requester() {
            out.push(reason(
                C::RequesterNotPermitted,
                format!("{principal} is not a requester principal"),
            ));
        }
        if policy.tier(name) == Tier::Deny {
            out.push(
                reason(C::ActionNotPermitted, format!("{name} is tier deny"))
                    .rule(format!("actions.{name}.tier")),
            );
        }
        let requester = policy.requester(&principal);
        match requester {
            None => out.push(
                reason(
                    C::RequesterNotPermitted,
                    format!("{principal} is not a listed requester"),
                )
                .rule("requesters"),
            ),
            Some(r) if !r.actions.matches(name.as_str()) => out.push(
                reason(
                    C::RequesterNotPermitted,
                    format!("{principal} may not ask for {name}"),
                )
                .rule("requesters"),
            ),
            _ => {}
        }
        if name == ActionName::Status {
            match &req.target {
                TargetSel::Known { target } => {
                    if !name.supported_kinds().contains(&target.kind) {
                        out.push(reason(
                            C::KindNotSupported,
                            "status does not apply to this kind",
                        ));
                    }
                    if let Some(ns) = &target.namespace {
                        if SYSTEM_NAMESPACES.contains(&ns.as_str()) || ns == ctx.guard_namespace {
                            out.push(reason(
                                C::NamespaceProtected,
                                format!("namespace {ns} is protected"),
                            ));
                        } else if !policy.namespaces.allow.iter().any(|a| a == ns) {
                            out.push(
                                reason(
                                    C::NamespaceNotAllowed,
                                    format!("namespace {ns} is not on the allow-list"),
                                )
                                .rule("namespaces.allow"),
                            );
                        } else if requester.is_some_and(|r| !r.namespaces.matches(ns)) {
                            out.push(reason(
                                C::RequesterNotPermitted,
                                format!("{principal} may not read {ns}"),
                            ));
                        }
                    } else if requester.is_some_and(|r| !r.namespaces.is_all()) {
                        // A cluster-scoped target (a Node): only a requester with every namespace
                        // in scope, as for cordon and uncordon (POLICY.md section 5).
                        out.push(reason(
                            C::RequesterNotPermitted,
                            format!("{principal} may not read cluster-scoped objects"),
                        ));
                    }
                }
                TargetSel::UnsupportedKind { kind, .. } => out.push(reason(
                    C::KindNotSupported,
                    format!("Guard does not act on {kind}"),
                )),
                TargetSel::None => out.push(reason(C::KindNotSupported, "status needs a target")),
            }
        }
        if out.is_empty() { Ok(()) } else { Err(out) }
    }

    /// A read action (`status`, `list_pending`): the compact `read` record. The read is recorded as
    /// executed only when `allowed` and the kernel's own check agree.
    pub fn read(
        &self,
        action_id: &str,
        req: &ValidatedRequest,
        allowed: bool,
        now: UnixMillis,
    ) -> RecordBody {
        let ctx = EvalCtx {
            now,
            guard_namespace: "",
            mode_floor: Mode::Enforce,
        };
        let check = self.read_allowed(req, &ctx);
        let (status, reasons) = match (allowed, check) {
            (true, Ok(())) => ("executed", vec![]),
            (_, Err(rs)) => ("denied", rs),
            (false, Ok(())) => (
                "denied",
                vec![reason(C::ActionNotPermitted, "the read was refused")],
            ),
        };
        let data = p::Read {
            principal: req.principal.to_string(),
            action: action_str(&req.action),
            target: target_wire(&req.target),
            status: status.to_string(),
            reasons: reasons_to_wire(&reasons),
        };
        self.body(
            RecordType::Read,
            self.t(now),
            Some(action_id),
            to_value(&data),
        )
    }

    // ---- what the shell must read or watch ----

    /// What the shell must read before `evaluate`, `commit` or `commit_compensation` for this action:
    /// the target (with the ReplicaSet history for a rollback) and the GitOps markers of the policy.
    /// `None` when no cluster read is needed: an unknown or read action, an action that is no longer
    /// open, or one that stage 2 already refuses.
    pub fn snapshot_request(&self, action_id: &str) -> Option<SnapshotRequest> {
        let e = self.state.actions.get(action_id)?;
        if e.read || !matches!(e.step, Step::Received | Step::Allowed | Step::Approved) {
            return None;
        }
        let req = e.req.as_ref()?;
        let ActionSel::Known { name } = &req.action else {
            return None;
        };
        if name.is_read() {
            return None;
        }
        let TargetSel::Known { target } = &req.target else {
            return None;
        };
        let policy = self.policy();
        if e.compensates.is_none() {
            let g = self.gates(&policy, self.state.high_ts, "");
            if !g.stage2(req).deny.is_empty() {
                return None;
            }
        }
        let gitops = GitopsDetect {
            argocd: policy
                .gitops
                .detect
                .contains(&crate::policy::GitopsTool::Argocd),
            flux: policy
                .gitops
                .detect
                .contains(&crate::policy::GitopsTool::Flux),
            extra_labels: policy
                .gitops
                .extra_markers
                .iter()
                .filter_map(|m| match m {
                    crate::policy::Marker::Label(l) => Some(l.clone()),
                    _ => None,
                })
                .collect(),
            extra_annotations: policy
                .gitops
                .extra_markers
                .iter()
                .filter_map(|m| match m {
                    crate::policy::Marker::Annotation(a) => Some(a.clone()),
                    _ => None,
                })
                .collect(),
        };
        // terminate_db_connections measures the registered database the pod runs (DESIGN.md section 9).
        let database = match (name, target.namespace.as_deref()) {
            (ActionName::TerminateDbConnections, Some(ns)) => {
                policy.database_for_pod(ns, &target.name).cloned()
            }
            _ => None,
        };
        Some(SnapshotRequest {
            target: target.clone(),
            with_history: *name == ActionName::Rollback,
            gitops,
            database,
        })
    }

    /// The name of the STOP ConfigMap of the policy in force (`None` before a policy is loaded).
    pub fn stop_configmap(&self) -> Option<&str> {
        self.state
            .policy
            .as_ref()
            .map(|p| p.stop.configmap.as_str())
    }
}

/// The pins on what Guard left behind (DESIGN.md section 10): replicas still what Guard set, the
/// template still the one the rollback wrote, the node still cordoned by Guard (its annotation with the
/// original id, while Guard alone owns `spec.unschedulable`; see `NodeFacts::cordoned_by_guard`).
fn left_as_guard_left_it(original: &Mutation, now: &TargetState, original_id: &str) -> bool {
    match (original, now) {
        (Mutation::Scale { uid, to, .. }, TargetState::Workload(w)) => {
            w.uid == *uid && w.desired == *to
        }
        (
            Mutation::Rollback {
                uid,
                to_template_hash,
                ..
            },
            TargetState::Workload(w),
        ) => w.uid == *uid && w.current_template_hash.as_deref() == Some(to_template_hash.as_str()),
        (
            Mutation::SetUnschedulable {
                uid,
                unschedulable: true,
                ..
            },
            TargetState::Node(n),
        ) => {
            n.uid == *uid && n.unschedulable && n.cordoned_by_guard.as_deref() == Some(original_id)
        }
        _ => false,
    }
}
