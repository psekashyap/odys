//! Helpers shared by the `request_*` integration tests.
#![allow(dead_code, clippy::unwrap_used)]

use guard_core::principal::Principal;
use guard_core::request::{
    ActionSel, EvidenceCheck, FieldProblem, Params, RequestError, TargetSel, ValidatedRequest,
    parse_strict_json, validate,
};
use serde_json::{Value, json};

pub fn odys() -> Principal {
    Principal::parse("agent:odys").unwrap()
}

/// A valid restart request from `agent:odys`.
pub fn restart() -> Value {
    json!({
        "action": "restart",
        "target": { "namespace": "shop", "kind": "Deployment", "name": "checkout" },
        "params": {},
        "requester": { "id": "agent:odys", "agent": "odys-brain", "session": "inc-4821" },
        "reason": "checkout pods are crash-looping",
        "evidence": evidence(),
        "decision_ref": "odys:decision:2f9c1b7e"
    })
}

pub fn evidence() -> Value {
    json!({
        "observed_at": "2026-12-08T10:15:02Z",
        "signals": [
            { "type": "pods_crashlooping", "source": "kubernetes",
              "observed_at": "2026-12-08T10:14:55Z", "value": 3, "unit": "pods" }
        ],
        "summary": "3 of 4 pods in CrashLoopBackOff"
    })
}

/// `restart()` with `action`, `target` and `params` replaced (`None` removes the target).
pub fn request(action: &str, target: Option<Value>, params: Value) -> Value {
    let mut v = restart();
    v["action"] = json!(action);
    v["params"] = params;
    match target {
        Some(t) => v["target"] = t,
        None => {
            v.as_object_mut().unwrap().remove("target");
        }
    }
    v
}

pub fn deployment(name: &str) -> Value {
    json!({ "namespace": "shop", "kind": "Deployment", "name": name })
}

pub fn pod(name: &str) -> Value {
    json!({ "namespace": "shop", "kind": "Pod", "name": name })
}

pub fn node(name: &str) -> Value {
    json!({ "kind": "Node", "name": name })
}

pub fn ok(v: &Value) -> ValidatedRequest {
    match validate(v, &odys()) {
        Ok(r) => r,
        Err(e) => panic!("expected a valid request, got {e:?} for {v}"),
    }
}

pub fn invalid(v: &Value) -> Vec<FieldProblem> {
    match validate(v, &odys()) {
        Err(RequestError::Invalid(p)) => p,
        other => panic!("expected invalid_request, got {other:?} for {v}"),
    }
}

/// Whether the problems name `field`.
pub fn names(problems: &[FieldProblem], field: &str) -> bool {
    problems.iter().any(|p| p.field == field)
}

pub fn invalid_json(v: &Value) -> String {
    match validate(v, &odys()) {
        Err(RequestError::InvalidJson(m)) => m,
        other => panic!("expected invalid_json, got {other:?} for {v}"),
    }
}

pub fn params_ok(v: &Value) -> Params {
    match ok(v).params {
        Ok(p) => p,
        Err(e) => panic!("expected valid params, got {e:?}"),
    }
}

pub fn params_err(v: &Value) -> Vec<FieldProblem> {
    match ok(v).params {
        Err(e) => e,
        Ok(p) => panic!("expected invalid_params, got {p:?}"),
    }
}

pub fn evidence_of(ev: Value) -> EvidenceCheck {
    let mut v = restart();
    v["evidence"] = ev;
    ok(&v).evidence
}

pub fn evidence_invalid(ev: Value) -> Vec<FieldProblem> {
    match evidence_of(ev.clone()) {
        EvidenceCheck::Invalid { problems } => problems,
        other => panic!("expected evidence_invalid, got {other:?} for {ev}"),
    }
}

pub fn parse(s: &str) -> Result<Value, RequestError> {
    parse_strict_json(s.as_bytes())
}

pub fn is_known(sel: &ActionSel) -> bool {
    matches!(sel, ActionSel::Known { .. })
}

pub fn is_unsupported(sel: &TargetSel) -> bool {
    matches!(sel, TargetSel::UnsupportedKind { .. })
}
