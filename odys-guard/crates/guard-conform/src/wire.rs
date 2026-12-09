//! The payload fields the rules read, as this crate's own structs.
//!
//! These are not the payload types of `guard-audit` or `guard-core`: each holds only what a rule
//! needs, unknown fields are ignored, and a field the log may lack is an `Option`, so that the rule
//! that needs it can say "not checkable" instead of guessing. The envelope (`seq`, `ts`, `type`,
//! `action_id`, `prev`, `hash`) and the time formats are the record format itself and come from
//! `guard-audit`.

use guard_audit::{Dur, UnixMillis};
use serde::Deserialize;
use serde_json::Value;

#[derive(Debug, Deserialize)]
pub struct RequestReceived {
    pub principal: Option<String>,
    pub action_hash: Option<String>,
    pub dry_run: Option<bool>,
    pub compensates: Option<String>,
}

#[derive(Debug, Deserialize)]
pub struct Decision {
    /// `submit`, `commit`, `dry_run` or `recovery`.
    pub stage: Option<String>,
    /// `allow`, `require_approval`, `deny` or `block`.
    pub decision: Option<String>,
    /// `denied` or `blocked` when the record closes the action.
    pub closes_as: Option<String>,
    pub mode: Option<String>,
}

#[derive(Debug, Deserialize)]
pub struct ApprovalRequested {
    pub action_hash: Option<String>,
    pub expires_at: Option<UnixMillis>,
}

#[derive(Debug, Deserialize)]
pub struct ApprovalDecided {
    pub approved: Option<bool>,
    pub by: Option<String>,
    pub shown_hash: Option<String>,
}

#[derive(Debug, Deserialize)]
pub struct Debit {
    pub bucket: Option<String>,
    pub capacity: Option<i64>,
    pub refill_every: Option<Dur>,
    pub level_before: Option<i64>,
}

#[derive(Debug, Deserialize)]
pub struct CooldownStart {
    pub target_cooldown: Option<Dur>,
}

#[derive(Debug, Deserialize)]
pub struct ApprovalUse {
    pub decided_seq: Option<u64>,
    pub by: Option<String>,
}

#[derive(Debug, Deserialize)]
pub struct ExecutionStarted {
    pub action: Option<String>,
    pub action_hash: Option<String>,
    pub target_key: Option<String>,
    pub namespace: Option<String>,
    pub debits: Option<Vec<Debit>>,
    pub cooldown: Option<CooldownStart>,
    pub approval: Option<ApprovalUse>,
    pub compensates: Option<String>,
}

#[derive(Debug, Deserialize)]
pub struct ExecutionResult {
    /// `executed` or `failed`.
    pub status: Option<String>,
    pub code: Option<String>,
}

#[derive(Debug, Deserialize)]
pub struct Outcome {
    pub verdict: Option<String>,
}

#[derive(Debug, Deserialize)]
pub struct FreezeSet {
    pub until: Option<UnixMillis>,
}

#[derive(Debug, Deserialize)]
pub struct Unconfirmed {
    pub seq: Option<u64>,
    pub why: Option<String>,
}

#[derive(Debug, Deserialize)]
pub struct PolicyLoaded {
    pub policy: Option<Value>,
}

/// Decode `data` into one of the structs above; `None` when it does not have that shape.
pub fn read<T: serde::de::DeserializeOwned>(data: &Value) -> Option<T> {
    T::deserialize(data).ok()
}

/// Whether `s` is an operator principal: `operator:` and a name of `[a-z0-9][a-z0-9-]{0,62}`
/// (API.md section 2). Agent (`agent:`), ServiceAccount (`sa:`) and Guard's own principal are not.
pub fn is_operator(s: &str) -> bool {
    let Some(name) = s.strip_prefix("operator:") else {
        return false;
    };
    let ok = |b: u8| b.is_ascii_lowercase() || b.is_ascii_digit();
    !name.is_empty()
        && name.len() <= 63
        && name.bytes().next().is_some_and(ok)
        && name.bytes().all(|b| ok(b) || b == b'-')
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn operator_principals() {
        assert!(is_operator("operator:alice"));
        assert!(is_operator("operator:a-1"));
        for no in [
            "operator:",
            "operator:-a",
            "operator:Alice",
            "agent:bot",
            "sa:shop:default",
            "guard:compensation",
            "alice",
            "",
        ] {
            assert!(!is_operator(no), "{no}");
        }
    }

    #[test]
    fn unknown_fields_are_ignored_and_missing_ones_are_none() {
        let d: Debit = read(&serde_json::json!({"bucket": "global", "later": 1})).unwrap();
        assert_eq!(d.bucket.as_deref(), Some("global"));
        assert_eq!(d.capacity, None);
        assert!(read::<Debit>(&serde_json::json!({"capacity": "many"})).is_none());
    }
}
