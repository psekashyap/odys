//! Evidence: freshness at submit and consistency with the live state (API.md section 7).
//!
//! Only typed fields are read: timestamps, signal types and integer or decimal values. The summary,
//! links, queries, names, sources and units are never looked at, so they cannot change a decision.
//! Evidence can only refuse or raise to approval; it never satisfies a precondition.

use super::Findings;
use super::rules::approval;
use crate::policy::{BlockOrApproval, Policy};
use crate::reason::{Reason, ReasonCode};
use crate::request::{Evidence, SignalType, SignalValue};
use crate::snapshot::{NodeFacts, RolloutState, WorkloadFacts};
use guard_audit::UnixMillis;
use serde_json::json;

pub(super) fn freshness(
    policy: &Policy,
    evidence: &Evidence,
    received_at: UnixMillis,
) -> Vec<Reason> {
    let max_age = policy.evidence.max_age.0;
    let skew = policy.evidence.clock_skew.0;
    let mut stale = Vec::new();
    let mut future = Vec::new();
    let stamps = std::iter::once(("/evidence/observed_at".to_string(), evidence.observed_at))
        .chain(
            evidence
                .signals
                .iter()
                .enumerate()
                .map(|(i, s)| (format!("/evidence/signals/{i}/observed_at"), s.observed_at)),
        );
    for (field, t) in stamps {
        let age = i128::from(received_at.0) - i128::from(t.0);
        if age > i128::from(max_age) {
            stale.push(field);
        } else if -age > i128::from(skew) {
            future.push(field);
        }
    }
    let mut out = Vec::new();
    if !stale.is_empty() {
        out.push(
            Reason::new(
                ReasonCode::EvidenceStale,
                format!(
                    "evidence older than {} when the request was received",
                    policy.evidence.max_age.to_human()
                ),
            )
            .rule("evidence.max_age")
            .detail(json!({ "fields": stale })),
        );
    }
    if !future.is_empty() {
        out.push(
            Reason::new(
                ReasonCode::EvidenceFromFuture,
                format!(
                    "evidence timestamped more than {} ahead of Guard's clock",
                    policy.evidence.clock_skew.to_human()
                ),
            )
            .rule("evidence.clock_skew")
            .detail(json!({ "fields": future })),
        );
    }
    out
}

/// What Guard itself observes about the target, for the signal types it can check. `None` where this
/// target gives no way to check.
#[derive(Clone, Copy, Debug, Default)]
pub(super) struct Observed {
    pub crashlooping: Option<bool>,
    pub not_ready: Option<bool>,
    pub oom_killed: Option<bool>,
    pub unavailable: Option<bool>,
    pub stalled: Option<bool>,
    /// terminate_db_connections: connections at or above the saturation threshold.
    pub saturated: Option<bool>,
    pub node_not_ready: Option<bool>,
    pub node_pressure: Option<bool>,
}

impl Observed {
    /// A node: its `Ready` condition and its pressure conditions. Workload signals cannot be checked
    /// on a node.
    pub fn of_node(n: &NodeFacts) -> Self {
        Observed {
            node_not_ready: Some(!n.ready),
            node_pressure: Some(n.pressure),
            ..Observed::default()
        }
    }

    pub fn of_workload(w: &WorkloadFacts) -> Self {
        Observed {
            crashlooping: Some(w.problems.crashlooping > 0),
            not_ready: Some(w.ready < w.desired || w.problems.not_ready_pods > 0),
            oom_killed: Some(w.problems.oom_killed_recent > 0),
            unavailable: Some(w.available_condition == Some(false) || w.available < w.desired),
            stalled: Some(w.rollout == RolloutState::Stalled),
            ..Observed::default()
        }
    }

    pub fn of_pod(p: &crate::snapshot::PodFacts) -> Self {
        Observed {
            crashlooping: Some(p.problems.crashlooping > 0),
            not_ready: Some(!p.ready),
            oom_killed: Some(p.problems.oom_killed_recent > 0),
            unavailable: p
                .owner_facts
                .as_ref()
                .map(|w| Observed::of_workload(w).unavailable == Some(true)),
            stalled: p
                .owner_facts
                .as_ref()
                .map(|w| w.rollout == RolloutState::Stalled),
            ..Observed::default()
        }
    }

    fn for_type(&self, ty: SignalType) -> Option<bool> {
        match ty {
            SignalType::PodsCrashlooping => self.crashlooping,
            SignalType::PodsNotReady => self.not_ready,
            SignalType::PodOomKilled => self.oom_killed,
            SignalType::DeploymentUnavailable => self.unavailable,
            SignalType::RolloutStalled => self.stalled,
            SignalType::DbConnectionsSaturated => self.saturated,
            // Node signals are checked on a node target only; opaque signals cannot be checked at
            // all and satisfy nothing.
            SignalType::NodeNotReady => self.node_not_ready,
            SignalType::NodePressure => self.node_pressure,
            SignalType::Opaque => None,
        }
    }
}

/// Whether a signal claims its condition holds: no value, or a value above zero. A value Guard cannot
/// read as a non-negative number is `None` and counts as a contradiction.
fn claims(value: Option<&SignalValue>) -> Option<bool> {
    match value {
        None => Some(true),
        Some(SignalValue::Int(n)) if *n >= 0 => Some(*n > 0),
        Some(SignalValue::Int(_)) => None,
        Some(SignalValue::Text(s)) => decimal_positive(s),
    }
}

/// `^[0-9]+(\.[0-9]+)?$` read as "greater than zero".
fn decimal_positive(s: &str) -> Option<bool> {
    let (int, frac) = match s.split_once('.') {
        Some((i, f)) => (i, Some(f)),
        None => (s, None),
    };
    let digits = |d: &str| !d.is_empty() && d.bytes().all(|b| b.is_ascii_digit());
    if !digits(int) || frac.is_some_and(|f| !digits(f)) {
        return None;
    }
    Some(s.bytes().any(|b| (b'1'..=b'9').contains(&b)))
}

/// Compare the checkable signals with what Guard observes; one reason for all mismatches.
pub(super) fn consistency(
    policy: &Policy,
    evidence: Option<&Evidence>,
    observed: &Observed,
    f: &mut Findings,
) {
    let Some(e) = evidence else { return };
    let mut mismatched = Vec::new();
    for (i, s) in e.signals.iter().enumerate() {
        let Some(live) = observed.for_type(s.ty) else {
            continue;
        };
        if claims(s.value.as_ref()) != Some(live) {
            mismatched.push(json!({ "index": i, "type": s.ty, "observed": live }));
        }
    }
    if mismatched.is_empty() {
        return;
    }
    let message = "a signal in the evidence does not match the live cluster";
    match policy.evidence.on_contradiction {
        BlockOrApproval::Block => f.block.push(
            Reason::new(ReasonCode::EvidenceContradicted, message)
                .rule("evidence.on_contradiction")
                .detail(json!({ "signals": mismatched })),
        ),
        BlockOrApproval::RequireApproval => f.approval.push(approval(
            "evidence.on_contradiction",
            "on_contradiction",
            message,
        )),
    }
}
