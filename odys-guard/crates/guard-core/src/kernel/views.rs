//! Read-only views of the state: the action resource, listings and Guard's view of a target.

use super::gates::Gates;
use super::{ActionEntry, Kernel, ListFilter, Step, freeze_covers};
use crate::action::{ActionName, TargetKey};
use crate::health::HealthSnapshot;
use crate::principal::Principal;
use crate::reason::{Decision, Reason, ReasonCode as C, Status};
use crate::resource::{
    ActionList, ActionResource, ApprovalView, CompensationState, CompensationView, GuardView,
    OutcomeView, RequesterRef, VerdictView,
};
use guard_audit::{AnchorHead, UnixMillis};
use serde_json::Value;

const DEFAULT_LIMIT: usize = 50;
const MAX_LIMIT: usize = 200;

fn verdict_view(s: &str) -> VerdictView {
    match s {
        "improved" => VerdictView::Improved,
        "no_change" => VerdictView::NoChange,
        "worsened" => VerdictView::Worsened,
        _ => VerdictView::Unknown,
    }
}

fn health(v: &Value) -> Option<HealthSnapshot> {
    serde_json::from_value(v.clone()).ok()
}

impl Kernel {
    fn compensation_view(&self, e: &ActionEntry) -> CompensationView {
        let worsened = e.outcome.as_ref().is_some_and(|o| o.verdict == "worsened");
        if !worsened {
            return CompensationView {
                state: CompensationState::None,
                action_id: None,
            };
        }
        let available = e.compensates.is_none()
            && e.execution.as_ref().is_some_and(|x| x.compensate)
            && ActionName::parse(&e.action).is_some_and(|a| a.compensation().is_some());
        if !available {
            return CompensationView {
                state: CompensationState::NotAvailable,
                action_id: None,
            };
        }
        let Some(cid) = &e.compensation_id else {
            return CompensationView {
                state: CompensationState::None,
                action_id: None,
            };
        };
        let state = match self.state.actions.get(cid) {
            // A start the anchor did not confirm sent nothing.
            Some(c) if c.execution.as_ref().is_some_and(|x| !x.confirmed) => {
                CompensationState::Blocked
            }
            Some(c) if c.execution.is_some() => match c.status {
                Some(Status::Failed) => CompensationState::Failed,
                _ => CompensationState::Executed,
            },
            Some(c) if c.step == Step::Closed => CompensationState::Blocked,
            _ => CompensationState::None,
        };
        CompensationView {
            state,
            action_id: Some(cid.clone()),
        }
    }

    pub fn resource(&self, action_id: &str) -> Option<ActionResource> {
        let e = self.state.actions.get(action_id)?;
        let status = e.status?;
        let mut target = e.target.clone();
        let uid = e
            .execution
            .as_ref()
            .and_then(|x| x.pins.get("uid").cloned())
            .or_else(|| e.approval.as_ref().and_then(|a| a.pins.get("uid").cloned()))
            .filter(|u| u.is_string());
        if let (Some(Value::Object(m)), Some(uid)) = (target.as_mut(), uid) {
            m.insert("uid".into(), uid);
        }
        let approval = e.approval.as_ref().map(|a| ApprovalView {
            state: a.state,
            requested_at: a.requested_at.to_rfc3339_secs(),
            expires_at: a.expires_at.to_rfc3339_secs(),
            decided_at: a.decided_at.map(|d| d.to_rfc3339_secs()),
            decided_by: a.decided_by.clone(),
            how_to_approve: format!("guard approve {}", e.id),
        });
        let outcome = e.execution.as_ref().and_then(|x| {
            let watched = match &x.result {
                Some(r) => {
                    r.status == "executed"
                        || matches!(
                            r.code.as_deref(),
                            Some("execution_timeout") | Some("execution_indeterminate")
                        )
                }
                None => false,
            };
            if !watched {
                return None;
            }
            Some(OutcomeView {
                verdict: e
                    .outcome
                    .as_ref()
                    .map_or(VerdictView::Pending, |o| verdict_view(&o.verdict)),
                window_ends_at: x.window_ends_at.to_rfc3339_secs(),
                before: health(&x.before),
                after: e
                    .outcome
                    .as_ref()
                    .and_then(|o| o.after.as_ref())
                    .and_then(health),
                compensation: self.compensation_view(e),
            })
        });
        let mut reasons = e.reasons.clone();
        if reasons.is_empty() {
            reasons.push(Reason::new(C::Interrupted, "no reason recorded"));
        }
        Some(ActionResource {
            id: e.id.clone(),
            status,
            phase: e.phase,
            decision: e.decision.unwrap_or(Decision::Block),
            mode: e.mode,
            action: e.action.clone(),
            target,
            params: e.params.clone(),
            requester: RequesterRef {
                id: e.principal.clone(),
            },
            decision_ref: e.req.as_ref().and_then(|r| r.decision_ref.clone()),
            action_hash: e.action_hash.clone(),
            reasons,
            approval,
            outcome,
            result: e.result.clone(),
            compensates: e.compensates.clone(),
            audit_ref: e.audit_ref.clone().unwrap_or(AnchorHead {
                seq: 0,
                hash: String::new(),
            }),
            retry_after_seconds: e.retry_after_seconds,
            created_at: e.received_at.to_rfc3339_secs(),
            updated_at: e.updated_at.to_rfc3339_secs(),
        })
    }

    /// The caller's own actions, newest first, and the compensations of its actions.
    pub fn list(&self, principal: &Principal, filter: &ListFilter) -> ActionList {
        let me = principal.to_string();
        let limit = match filter.limit {
            0 => DEFAULT_LIMIT,
            n => n.min(MAX_LIMIT),
        };
        let mine = |e: &ActionEntry| {
            e.principal == me
                || e.compensates
                    .as_ref()
                    .and_then(|o| self.state.actions.get(o))
                    .is_some_and(|o| o.principal == me)
        };
        let mut items: Vec<&ActionEntry> = self
            .state
            .actions
            .values()
            .filter(|e| e.status.is_some() && mine(e))
            .filter(|e| filter.status.is_none_or(|s| e.status == Some(s)))
            .filter(|e| filter.action.as_ref().is_none_or(|a| &e.action == a))
            .filter(|e| {
                filter.namespace.as_ref().is_none_or(|ns| {
                    e.target
                        .as_ref()
                        .and_then(|t| t.get("namespace"))
                        .and_then(Value::as_str)
                        == Some(ns.as_str())
                })
            })
            .filter(|e| {
                filter
                    .after
                    .as_ref()
                    .is_none_or(|a| e.id.as_str() < a.as_str())
            })
            .collect();
        // Ids are ULIDs: their order is the order of creation.
        items.sort_by(|a, b| b.id.cmp(&a.id));
        let more = items.len() > limit;
        items.truncate(limit);
        let next = if more {
            items.last().map(|e| e.id.clone())
        } else {
            None
        };
        ActionList {
            items: items.iter().filter_map(|e| self.resource(&e.id)).collect(),
            next,
        }
    }

    /// Guard's own view of a target for the `status` action (cooldown end, STOP, freeze, busy). STOP
    /// here is Guard's latch; the shell adds what it read of the STOP ConfigMap.
    pub fn guard_view(&self, target_key: &TargetKey, now: UnixMillis) -> GuardView {
        let t = self.t(now);
        let policy = self.policy();
        let g = Gates {
            st: &self.state,
            policy: &policy,
            now: t,
            guard_ns: "",
        };
        let ns = target_key.namespace();
        let freeze = self
            .state
            .runtime_freeze
            .as_ref()
            .is_some_and(|f| t < f.until)
            || policy.freezes.iter().any(|f| {
                ActionName::ALL
                    .iter()
                    .filter(|a| a.is_mutating())
                    .any(|a| freeze_covers(f, ns, a.as_str(), t).is_some())
            });
        let busy = self
            .state
            .actions
            .values()
            .any(|e| e.target_key.as_ref() == Some(target_key) && e.holds_target(t));
        let cooldown_until = g
            .cooldown_ends(target_key, ns)
            .iter()
            .filter_map(|(_, end)| *end)
            .max()
            .map(|u| u.to_rfc3339_secs());
        GuardView {
            stop: self.state.stop.is_some(),
            freeze,
            busy,
            cooldown_until,
        }
    }
}
