//! Start-up recovery (DESIGN.md section 11): what to do with each action replay leaves open.

use super::codec::reasons_to_wire;
use super::{Kernel, RecoveryPlan, Step, reason};
use crate::reason::{Decision, ReasonCode as C};
use crate::resource::ApprovalState;
use crate::verdict::Verdict;
use guard_audit::payload as p;
use guard_audit::{RecordBody, RecordType, UnixMillis};
use serde_json::json;

impl Kernel {
    fn interrupted(&self, id: &str, why: &str, t: UnixMillis) -> RecordBody {
        let e = self.state.actions.get(id);
        let data = p::Decision {
            stage: "recovery".to_string(),
            decision: e
                .and_then(|e| e.decision)
                .unwrap_or(Decision::Block)
                .as_str()
                .to_string(),
            closes_as: Some("blocked".to_string()),
            mode: e.map(|e| e.mode).unwrap_or_default().as_str().to_string(),
            reasons: reasons_to_wire(&[reason(
                C::Interrupted,
                "Guard stopped before the action could run; nothing was sent for it",
            )
            .detail(json!({ "reason": why }))]),
            target_key: e.and_then(|e| e.target_key.as_ref()).map(|k| k.0.clone()),
            snapshot_sha256: None,
            retry_after_seconds: None,
            dry_run_detail: None,
        };
        self.body(
            RecordType::Decision,
            t,
            Some(id),
            serde_json::to_value(&data).unwrap_or_default(),
        )
    }

    /// Close a compensation that was received but never started (recovery decided not to run it).
    /// Its original closes with it.
    pub fn compensation_interrupted(
        &self,
        comp_id: &str,
        why: &str,
        now: UnixMillis,
    ) -> RecordBody {
        self.interrupted(comp_id, why, self.t(now))
    }

    /// What start-up must do after replay (DESIGN.md section 11).
    pub fn recover(&self, now: UnixMillis) -> RecoveryPlan {
        let t = self.t(now);
        let mut plan = RecoveryPlan::default();
        for seq in &self.state.pending_unconfirmed {
            plan.records
                .push(self.unconfirmed(*seq, "after_anchor_at_startup", t));
        }
        for e in self.state.actions.values() {
            if e.read || e.step == Step::Closed {
                continue;
            }
            let id = e.id.as_str();
            let voided = e
                .approval
                .as_ref()
                .is_some_and(|a| a.state == ApprovalState::Voided);
            match e.step {
                // Died while evaluating, or between an automatic decision and its commit: an auto-tier
                // action is never committed at recovery.
                Step::Received | Step::Allowed => {
                    // A compensation that was received but never started: its original keeps the
                    // worsened outcome, so it is re-judged rather than dropped (DESIGN.md section 11).
                    let orig = e
                        .compensates
                        .as_deref()
                        .and_then(|o| self.state.actions.get(o));
                    if let Some(o) = orig.filter(|o| {
                        o.step == Step::Compensating && o.compensation_id.as_deref() == Some(id)
                    }) {
                        if o.compensation_deadline.is_some_and(|d| t < d) {
                            plan.resume_compensation
                                .push((o.id.clone(), id.to_string()));
                        } else {
                            plan.records.push(self.interrupted(id, "restart", t));
                            plan.unresolved_worsened.push(o.id.clone());
                        }
                        continue;
                    }
                    plan.records.push(self.interrupted(id, "restart", t));
                }
                Step::AwaitingApproval | Step::Approved if voided => {
                    plan.records.push(self.interrupted(id, "state_reset", t));
                }
                Step::AwaitingApproval | Step::Approved => {
                    let Some(a) = &e.approval else {
                        plan.records.push(self.interrupted(id, "restart", t));
                        continue;
                    };
                    if t >= a.expires_at {
                        plan.records.push(
                            self.body(
                                RecordType::ApprovalExpired,
                                t,
                                Some(id),
                                serde_json::to_value(p::ApprovalExpired {
                                    expires_at: a.expires_at,
                                })
                                .unwrap_or_default(),
                            ),
                        );
                    } else if e.step == Step::Approved {
                        plan.commit_once.push(id.to_string());
                    }
                }
                Step::Executing => {
                    let confirmed = e.execution.as_ref().is_some_and(|x| x.confirmed);
                    if confirmed {
                        plan.indeterminate.push(id.to_string());
                    } else {
                        plan.records.push(self.interrupted(id, "not_anchored", t));
                        // A compensation whose start the anchor did not confirm was not sent, and
                        // closing it closes its original: the worsened change is still in place
                        // and a human must look.
                        if let Some(o) = e
                            .compensates
                            .as_deref()
                            .and_then(|o| self.state.actions.get(o))
                            .filter(|o| o.step == Step::Compensating)
                        {
                            plan.unresolved_worsened.push(o.id.clone());
                        }
                    }
                }
                Step::Verifying => {
                    let open = e.execution.as_ref().is_some_and(|x| t < x.window_ends_at);
                    if open {
                        plan.resume_watch.push(id.to_string());
                    } else {
                        plan.records.push(self.observed(
                            id,
                            Verdict::Unknown,
                            Some("restarted_after_window"),
                            None,
                            &[],
                            t,
                        ));
                    }
                }
                Step::Compensating => {
                    if e.compensation_id.is_none() {
                        if e.compensation_deadline.is_some_and(|d| t < d) {
                            plan.rejudge_worsened.push(id.to_string());
                        } else {
                            plan.unresolved_worsened.push(id.to_string());
                        }
                    }
                }
                Step::Closed => {}
            }
        }
        plan
    }
}
