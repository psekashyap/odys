//! The action hash (API.md section 4) and the idempotency digest (section 10, DESIGN.md section 5).

use crate::principal::Principal;
use guard_audit::canonical::canonical_sha256;
use serde_json::{Map, Value, json};

/// `{kind, name, namespace}` of a target object, nothing else (a `uid` is a pin, not part of the hash).
fn hash_target(t: &Value) -> Value {
    match t {
        Value::Object(m) => {
            let mut out = Map::new();
            for k in ["kind", "name", "namespace"] {
                if let Some(v) = m.get(k) {
                    out.insert(k.into(), v.clone());
                }
            }
            Value::Object(out)
        }
        other => other.clone(),
    }
}

/// Numbers with a fraction replaced by their decimal text. The hashed object of a known action never
/// has one (typed params are integers); the params of an unknown action can, and are hashed this way so
/// that canonical JSON, which refuses floats, always has an answer.
fn without_floats(v: &Value) -> Value {
    match v {
        Value::Number(n) if n.as_i64().is_none() && n.as_u64().is_none() => {
            Value::String(n.to_string())
        }
        Value::Array(a) => Value::Array(a.iter().map(without_floats).collect()),
        Value::Object(m) => Value::Object(
            m.iter()
                .map(|(k, x)| (k.clone(), without_floats(x)))
                .collect(),
        ),
        other => other.clone(),
    }
}

pub(crate) fn input(
    cluster_uid: &str,
    action: &str,
    target: Option<&Value>,
    params: &Value,
    requester: &Principal,
) -> Value {
    json!({
        "v": 1,
        "cluster": cluster_uid,
        "action": action,
        "target": target.map_or(Value::Null, hash_target),
        "params": without_floats(params),
        "requester": requester.to_string(),
    })
}

/// `sha256:` + hex of the canonical JSON of `v`. `v` holds no float, so canonical JSON cannot refuse it;
/// should it ever, the digest is still taken (over a distinct, tagged serialisation), never skipped.
pub(crate) fn digest(v: &Value) -> String {
    match canonical_sha256(v) {
        Ok(h) => h,
        Err(_) => guard_audit::sha256_tagged(format!("noncanonical:{v}").as_bytes()),
    }
}

pub(crate) fn idempotency(
    principal: &Principal,
    header: Option<&str>,
    decision_ref: Option<&str>,
    action_hash: &str,
    dry_run: bool,
) -> Option<String> {
    let principal = principal.to_string();
    let key = match (header, decision_ref) {
        // An explicit key is scoped to the principal only: a repeat with another action must find it.
        (Some(h), _) => json!({
            "v": 1,
            "kind": "idempotency_key",
            "principal": principal,
            "key": h,
        }),
        (None, Some(d)) => json!({
            "v": 1,
            "kind": "decision_ref",
            "principal": principal,
            "decision_ref": d,
            "action_hash": action_hash,
            "options": { "dry_run": dry_run },
        }),
        (None, None) => return None,
    };
    Some(digest(&key))
}
