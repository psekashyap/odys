//! Conversions between the kernel's typed values and the records' JSON payloads.

use crate::action::{ActionName, Target, TargetKind};
use crate::principal::Principal;
use crate::reason::{Reason, ReasonCode};
use crate::request::{
    ActionSel, EvidenceCheck, FieldProblem, Params, RequesterLabels, TargetSel, ValidatedRequest,
};
use guard_audit::payload::{ReasonWire, RequestReceived, TargetWire};
use serde_json::{Value, json};

pub fn reasons_to_wire(reasons: &[Reason]) -> Vec<ReasonWire> {
    reasons.iter().map(Reason::to_wire).collect()
}

pub fn reason_from_wire(w: &ReasonWire) -> Option<Reason> {
    let code: ReasonCode = serde_json::from_value(Value::String(w.code.clone())).ok()?;
    Some(Reason {
        code,
        message: w.message.clone(),
        rule: w.rule.clone(),
        detail: w.detail.clone(),
    })
}

pub fn reasons_from_wire(ws: &[ReasonWire]) -> Option<Vec<Reason>> {
    ws.iter().map(reason_from_wire).collect()
}

pub fn target_wire(sel: &TargetSel) -> Option<TargetWire> {
    match sel {
        TargetSel::None => None,
        TargetSel::Known { target } => Some(TargetWire {
            namespace: target.namespace.clone(),
            kind: target.kind.as_str().to_string(),
            name: target.name.clone(),
            uid: None,
        }),
        TargetSel::UnsupportedKind {
            namespace,
            kind,
            name,
        } => Some(TargetWire {
            namespace: namespace.clone(),
            kind: kind.clone(),
            name: name.clone(),
            uid: None,
        }),
    }
}

pub fn target_sel(w: Option<&TargetWire>) -> TargetSel {
    match w {
        None => TargetSel::None,
        Some(w) => match TargetKind::parse(&w.kind) {
            Some(kind) => TargetSel::Known {
                target: Target {
                    namespace: w.namespace.clone(),
                    kind,
                    name: w.name.clone(),
                },
            },
            None => TargetSel::UnsupportedKind {
                namespace: w.namespace.clone(),
                kind: w.kind.clone(),
                name: w.name.clone(),
            },
        },
    }
}

/// The JSON the action hash and the resource use for a target: `{kind, name, namespace?}`.
pub fn target_json(w: Option<&TargetWire>) -> Option<Value> {
    w.map(|w| {
        let mut m = serde_json::Map::new();
        m.insert("kind".into(), Value::String(w.kind.clone()));
        m.insert("name".into(), Value::String(w.name.clone()));
        if let Some(ns) = &w.namespace {
            m.insert("namespace".into(), Value::String(ns.clone()));
        }
        Value::Object(m)
    })
}

/// Typed params from their recorded JSON (`Params::to_json` without the `action` tag).
pub fn params_from_json(action: ActionName, v: &Value) -> Result<Params, Vec<FieldProblem>> {
    let mut obj = match v {
        Value::Object(m) => m.clone(),
        Value::Null => serde_json::Map::new(),
        _ => return Err(vec![FieldProblem::new("/params", "not an object")]),
    };
    obj.insert("action".into(), Value::String(action.as_str().to_string()));
    serde_json::from_value(Value::Object(obj))
        .map_err(|_| vec![FieldProblem::new("/params", "unreadable in the record")])
}

/// Rebuild the request the kernel evaluates from its `request_received` record. `None` when the record
/// cannot be read as a request (damage).
pub fn request_from_record(r: &RequestReceived) -> Option<ValidatedRequest> {
    let principal = Principal::parse(&r.principal).ok()?;
    let action = match ActionName::parse(&r.action) {
        Some(name) => ActionSel::Known { name },
        None => ActionSel::Unknown {
            name: r.action.clone(),
        },
    };
    let params = match (&action, &r.params_problems) {
        (_, Some(p)) => Err(serde_json::from_value::<Vec<FieldProblem>>(p.clone())
            .unwrap_or_else(|_| vec![FieldProblem::new("/params", "invalid")])),
        (ActionSel::Known { name }, None) => params_from_json(*name, &r.params),
        (ActionSel::Unknown { .. }, None) => Err(vec![]),
    };
    let evidence = match &r.evidence {
        None => EvidenceCheck::Missing,
        Some(v) => serde_json::from_value(v.clone()).unwrap_or(EvidenceCheck::Invalid {
            problems: vec![FieldProblem::new("/evidence", "unreadable in the record")],
        }),
    };
    let labels: RequesterLabels =
        serde_json::from_value(r.requester_labels.clone()).unwrap_or_default();
    Some(ValidatedRequest {
        principal,
        action,
        target: target_sel(r.target.as_ref()),
        params,
        raw_params: r.params.clone(),
        labels,
        reason: r.reason.clone(),
        evidence,
        decision_ref: r.decision_ref.clone(),
        dry_run: r.dry_run,
    })
}

/// Redact every agent-written string of a JSON value.
pub fn redacted(mut v: Value, flag: &mut bool) -> Value {
    if guard_audit::redact::redact_value(&mut v) {
        *flag = true;
    }
    v
}

pub fn redacted_str(s: &Option<String>, flag: &mut bool) -> Option<String> {
    s.as_ref().map(|s| {
        let (out, r) = guard_audit::redact::redact_str(s);
        if r {
            *flag = true;
        }
        out
    })
}

/// The params JSON recorded and hashed for a request, and the problems for invalid params.
pub fn recorded_params(req: &ValidatedRequest, flag: &mut bool) -> (Value, Option<Value>) {
    match (&req.action, &req.params) {
        (ActionSel::Known { .. }, Ok(p)) => (p.to_json(), None),
        (ActionSel::Known { .. }, Err(problems)) => (
            redacted(req.raw_params.clone(), flag),
            // A problem names the offending member, which the agent chose: redacted too.
            Some(redacted(json!(problems), flag)),
        ),
        (ActionSel::Unknown { .. }, _) => (redacted(req.raw_params.clone(), flag), None),
    }
}

/// The params of an unknown action as recorded (API.md section 16): the redacted value itself when its
/// JSON is at most [`limits::UNKNOWN_PARAMS_BYTES`], otherwise
/// `{"truncated": <first bytes of the JSON text>, "bytes": <full length>, "sha256": <of the full text>}`.
/// The action hash is taken over the full redacted value before this cap.
pub fn cap_unknown_params(v: Value) -> Value {
    let text = guard_audit::canonical::to_canonical_string(&v).unwrap_or_else(|_| v.to_string());
    let max = crate::request::limits::UNKNOWN_PARAMS_BYTES;
    if text.len() <= max {
        return v;
    }
    let mut cut = max;
    while !text.is_char_boundary(cut) {
        cut -= 1;
    }
    json!({
        "truncated": &text[..cut],
        "bytes": text.len(),
        "sha256": guard_audit::sha256_tagged(text.as_bytes()),
    })
}

pub fn action_str(sel: &ActionSel) -> String {
    match sel {
        ActionSel::Known { name } => name.as_str().to_string(),
        ActionSel::Unknown { name } => name.clone(),
    }
}
