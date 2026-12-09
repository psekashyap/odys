//! Pure reads for the outcome watcher, recovery and the operator's approval card (DESIGN.md sections 6
//! and 10).

use super::Kernel;
use super::buckets::{buckets_for, level_at};
use super::gates::Gates;
use super::state::Step;
use crate::action::{ActionName, Target, TargetKey, TargetKind};
use crate::health::HealthSnapshot;
use crate::mutation::Mutation;
use crate::reason::Reason;
use crate::snapshot::StopRead;
use guard_audit::UnixMillis;
use serde_json::{Map, Value, json};

/// The longest string of agent text shown on the approval card, in bytes (after stripping).
pub const CLAIMED_STRING_BYTES: usize = 1024;

/// What the outcome watcher needs for one action (DESIGN.md section 10): the object to watch (for
/// `delete_pod`, the owning workload), the end of the window, the baseline recorded in
/// `execution_started`, and the replica count Guard set (for a scale).
#[derive(Clone, Debug, PartialEq)]
pub struct OutcomePlan {
    pub target: Target,
    pub ends_at: UnixMillis,
    pub before: HealthSnapshot,
    pub desired_after: Option<i64>,
}

impl Kernel {
    /// The outcome plan of an action that is being verified, or that is `worsened` and waits for its
    /// compensation (the re-judgement after a restart). `None` otherwise, and when the baseline cannot
    /// be read back: then nothing is watched and `tick` records `outcome: unknown` (no compensation).
    pub fn outcome_plan(&self, action_id: &str) -> Option<OutcomePlan> {
        let e = self.state.actions.get(action_id)?;
        let watching = match e.step {
            Step::Verifying => true,
            // Also while its compensation was received but has not started (recovery re-judges).
            Step::Compensating => e.compensation_id.as_ref().is_none_or(|c| {
                self.state
                    .actions
                    .get(c)
                    .is_some_and(|ce| matches!(ce.step, Step::Received | Step::Allowed))
            }),
            _ => false,
        };
        if !watching {
            return None;
        }
        // Nothing was sent for a start the anchor did not confirm: there is nothing to watch, and
        // its baseline is not Guard's own reading.
        let x = e.execution.as_ref().filter(|x| x.confirmed)?;
        let before: HealthSnapshot = serde_json::from_value(x.before.clone()).ok()?;
        let target = e.req.as_ref().and_then(|r| match &r.target {
            crate::request::TargetSel::Known { target } => Some(target.clone()),
            _ => None,
        })?;
        let target = match (&target.kind, &e.target_key) {
            (TargetKind::Pod, Some(k)) => owner_of(k).unwrap_or(target),
            _ => target,
        };
        let desired_after = match self.started_mutation(action_id) {
            Some(Mutation::Scale { to, .. }) => Some(to),
            _ => None,
        };
        Some(OutcomePlan {
            target,
            ends_at: x.window_ends_at,
            before,
            desired_after,
        })
    }

    /// The mutation recorded in `execution_started`, if the action started.
    pub fn started_mutation(&self, action_id: &str) -> Option<Mutation> {
        let x = self.state.actions.get(action_id)?.execution.as_ref()?;
        serde_json::from_value(x.mutation.clone()).ok()
    }

    /// "Verified by Guard" (DESIGN.md section 6): from Guard's own records only, in full. The action,
    /// target, params and hash; the pins recorded when the approval was requested; why approval is
    /// needed; the compensating action; and the budgets and cooldowns the execution will consume.
    /// `Null` for an unknown id.
    pub fn verified_view(&self, action_id: &str) -> Value {
        let Some(e) = self.state.actions.get(action_id) else {
            return Value::Null;
        };
        let policy = self.policy();
        let t = self.state.high_ts;
        let name = ActionName::parse(&e.action);
        let mut out = Map::new();
        out.insert("action".into(), json!(e.action));
        out.insert("target".into(), e.target.clone().unwrap_or(Value::Null));
        out.insert("params".into(), e.params.clone());
        out.insert("action_hash".into(), json!(e.action_hash));
        out.insert("requester".into(), json!(e.principal));
        out.insert("mode".into(), json!(e.mode.as_str()));
        if let Some(a) = &e.approval {
            out.insert("pins".into(), a.pins.clone());
            out.insert("approval_required_because".into(), json!(a.why));
            out.insert("expires_at".into(), json!(a.expires_at.to_rfc3339_secs()));
        }
        if let Some(name) = name.filter(|n| n.is_mutating()) {
            let common = policy.common(name);
            let compensation = match (name.compensation(), common.compensate) {
                (Some(c), crate::policy::Compensate::Auto) => json!({
                    "action": c.as_str(),
                    "when": "outcome worsened",
                    "window": common.outcome_window,
                }),
                _ => Value::Null,
            };
            out.insert("compensation".into(), compensation);
            let key = e
                .target_key
                .clone()
                .unwrap_or_else(|| TargetKey(String::new()));
            let budgets: Vec<Value> = buckets_for(&policy, name, &key.0, &e.principal)
                .into_iter()
                .map(|(scope, id, cfg)| {
                    let b = level_at(self.state.buckets.get(&id), cfg, t);
                    json!({
                        "scope": scope.as_str(),
                        "bucket": id,
                        "level": b.level,
                        "capacity": cfg.capacity,
                        "takes": 1,
                    })
                })
                .collect();
            out.insert("budgets".into(), json!(budgets));
            out.insert(
                "cooldowns".into(),
                json!({
                    "target": common.cooldown,
                    "namespace": policy.cooldowns.namespace,
                    "global": policy.cooldowns.global,
                }),
            );
        }
        Value::Object(out)
    }

    /// "Claimed by the agent" (DESIGN.md section 6): every string the agent wrote (reason,
    /// `decision_ref`, evidence, requester labels), as recorded (redacted), with control characters,
    /// ANSI escapes and bidirectional controls stripped and each string capped at
    /// [`CLAIMED_STRING_BYTES`]. `Null` for an unknown id.
    pub fn claimed_view(&self, action_id: &str) -> Value {
        let Some(e) = self.state.actions.get(action_id) else {
            return Value::Null;
        };
        let pick = |k: &str| inert_value(e.request.get(k).cloned().unwrap_or(Value::Null));
        json!({
            "written_by": inert_text(&e.principal),
            "reason": pick("reason"),
            "decision_ref": pick("decision_ref"),
            "evidence": pick("evidence"),
            "requester_labels": pick("requester_labels"),
        })
    }

    /// The gates that would refuse this action if it were committed at `now` (DESIGN.md section 6,
    /// "would be blocked now by ..."): Guard's STOP latch, freezes, another open action on the target,
    /// cooldowns and budgets. The STOP ConfigMap and the live state are read at commit, not here.
    pub fn live_gates(&self, action_id: &str, now: UnixMillis) -> Vec<Reason> {
        let Some(e) = self.state.actions.get(action_id) else {
            return vec![];
        };
        let Some(name) = ActionName::parse(&e.action).filter(|n| n.is_mutating()) else {
            return vec![];
        };
        let policy = self.policy();
        let g = Gates {
            st: &self.state,
            policy: &policy,
            now: self.t(now),
            guard_ns: "",
        };
        let key = e
            .target_key
            .clone()
            .unwrap_or_else(|| TargetKey(String::new()));
        let ns = key.namespace();
        let mut out = g.stop_reasons(StopRead::Absent);
        let (block, _) = g.freezes(ns, name);
        out.extend(block.into_iter().map(|(r, _)| r));
        out.extend(g.busy(action_id, &key));
        out.extend(g.cooldowns(&key, ns).into_iter().map(|(r, _)| r));
        out.extend(
            g.budgets(name, &key, &e.principal)
                .into_iter()
                .map(|(r, _)| r),
        );
        out
    }
}

/// `ns/Kind/name` of a workload, as a target.
fn owner_of(k: &TargetKey) -> Option<Target> {
    let parts: Vec<&str> = k.0.splitn(3, '/').collect();
    let [ns, kind, name] = parts.as_slice() else {
        return None;
    };
    let kind = TargetKind::parse(kind).filter(|k| k.is_workload())?;
    Some(Target {
        namespace: Some((*ns).to_string()),
        kind,
        name: (*name).to_string(),
    })
}

/// Whether `c` is a bidirectional formatting control (embeddings, overrides, isolates, marks).
fn is_bidi(c: char) -> bool {
    matches!(
        c,
        '\u{061C}' | '\u{200E}' | '\u{200F}' | '\u{202A}'..='\u{202E}' | '\u{2066}'..='\u{2069}'
    )
}

/// Agent text made inert: ANSI escape sequences (CSI, OSC and two-byte escapes) removed, then every
/// other control character (newline and tab kept) and bidirectional control removed, then capped at
/// [`CLAIMED_STRING_BYTES`] on a character boundary with `…` appended.
pub fn inert_text(s: &str) -> String {
    let mut out = String::with_capacity(s.len().min(CLAIMED_STRING_BYTES + 3));
    let mut it = s.chars().peekable();
    while let Some(c) = it.next() {
        match c {
            '\u{1b}' => match it.next() {
                // CSI: parameters and intermediates, then one final byte in @..~.
                Some('[') => {
                    for d in it.by_ref() {
                        if ('@'..='~').contains(&d) {
                            break;
                        }
                    }
                }
                // OSC, DCS, SOS, PM, APC: to BEL or ESC \.
                Some(']' | 'P' | 'X' | '^' | '_') => {
                    while let Some(d) = it.next() {
                        if d == '\u{7}' {
                            break;
                        }
                        if d == '\u{1b}' {
                            if it.peek() == Some(&'\\') {
                                it.next();
                            }
                            break;
                        }
                    }
                }
                _ => {}
            },
            // C1 CSI.
            '\u{9b}' => {
                for d in it.by_ref() {
                    if ('@'..='~').contains(&d) {
                        break;
                    }
                }
            }
            '\n' | '\t' => out.push(c),
            c if c.is_control() || is_bidi(c) => {}
            c => out.push(c),
        }
    }
    if out.len() > CLAIMED_STRING_BYTES {
        let mut cut = CLAIMED_STRING_BYTES;
        while !out.is_char_boundary(cut) {
            cut -= 1;
        }
        out.truncate(cut);
        out.push('…');
    }
    out
}

/// [`inert_text`] over every string (and object key) in a JSON value.
pub fn inert_value(v: Value) -> Value {
    match v {
        Value::String(s) => Value::String(inert_text(&s)),
        Value::Array(a) => Value::Array(a.into_iter().map(inert_value).collect()),
        Value::Object(m) => Value::Object(
            m.into_iter()
                .map(|(k, x)| (inert_text(&k), inert_value(x)))
                .collect(),
        ),
        other => other,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn inert_text_strips_escapes_controls_and_bidi() {
        assert_eq!(inert_text("ok\u{1b}[31mred\u{1b}[0m"), "okred");
        assert_eq!(inert_text("a\u{1b}]0;title\u{7}b"), "ab");
        assert_eq!(inert_text("a\u{1b}]8;;http://x\u{1b}\\b"), "ab");
        assert_eq!(inert_text("x\u{202e}gnp.exe"), "xgnp.exe");
        assert_eq!(inert_text("a\u{0}b\rc\nd\te"), "abc\nd\te");
        assert_eq!(inert_text("\u{9b}2Jclear"), "clear");
    }

    #[test]
    fn inert_text_caps_on_a_char_boundary() {
        let s = "é".repeat(CLAIMED_STRING_BYTES);
        let out = inert_text(&s);
        assert!(out.len() <= CLAIMED_STRING_BYTES + '…'.len_utf8());
        assert!(out.ends_with('…'));
    }

    #[test]
    fn inert_value_reaches_keys_and_nested_strings() {
        let v = inert_value(json!({"k\u{202e}": ["\u{1b}[1mx"]}));
        assert_eq!(v, json!({"k": ["x"]}));
    }
}
