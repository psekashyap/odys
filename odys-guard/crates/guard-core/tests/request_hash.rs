//! The action hash (API.md section 4) and the idempotency digest (section 10, DESIGN.md section 5).
#![allow(clippy::unwrap_used)]

mod request_common;

use guard_core::principal::Principal;
use guard_core::request::{
    ValidatedRequest, action_hash, action_hash_input, idempotency_digest, parse_strict_json,
};
use proptest::prelude::*;
use request_common::*;
use serde_json::{Value, json};

const CLUSTER: &str = "5f1c2b9e-0d3a-4c1e-9a77-1b2c3d4e5f60";

fn hash_params(r: &ValidatedRequest) -> Value {
    match &r.params {
        Ok(p) => p.to_json(),
        Err(_) => r.raw_params.clone(),
    }
}

fn hash_of(r: &ValidatedRequest) -> String {
    action_hash(
        CLUSTER,
        r.action.as_str(),
        r.target.hash_json().as_ref(),
        &hash_params(r),
        &r.principal,
    )
}

fn hash_body(v: &Value) -> String {
    hash_of(&ok(v))
}

fn is_tagged_sha256(h: &str) -> bool {
    h.len() == 71
        && h.starts_with("sha256:")
        && h[7..]
            .bytes()
            .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
}

#[test]
fn hash_input_is_exactly_the_section_4_object() {
    let r = ok(&restart());
    let input = action_hash_input(
        CLUSTER,
        r.action.as_str(),
        r.target.hash_json().as_ref(),
        &hash_params(&r),
        &r.principal,
    );
    assert_eq!(
        input,
        json!({
            "v": 1,
            "cluster": CLUSTER,
            "action": "restart",
            "target": { "kind": "Deployment", "name": "checkout", "namespace": "shop" },
            "params": {},
            "requester": "agent:odys"
        })
    );
    let canonical = guard_audit::canonical::to_canonical_string(&input).unwrap();
    assert_eq!(
        canonical,
        format!(
            r#"{{"action":"restart","cluster":"{CLUSTER}","params":{{}},"requester":"agent:odys","target":{{"kind":"Deployment","name":"checkout","namespace":"shop"}},"v":1}}"#
        )
    );
    let h = hash_of(&r);
    assert!(is_tagged_sha256(&h), "{h}");
    assert_eq!(h, guard_audit::sha256_tagged(canonical.as_bytes()));
}

#[test]
fn appendix_rollback_hash_input() {
    let body = json!({
        "action": "rollback",
        "target": { "namespace": "shop", "kind": "Deployment", "name": "checkout" },
        "params": { "to_revision": 6 },
        "requester": { "id": "agent:claude-code" },
        "reason": "bad deploy",
        "evidence": evidence()
    });
    let cc = Principal::parse("agent:claude-code").unwrap();
    let r = guard_core::request::validate(&body, &cc).unwrap();
    let input = action_hash_input(
        CLUSTER,
        r.action.as_str(),
        r.target.hash_json().as_ref(),
        &hash_params(&r),
        &r.principal,
    );
    assert_eq!(input["params"], json!({ "to_revision": 6 }));
    assert_eq!(input["requester"], json!("agent:claude-code"));
    assert_eq!(
        input["target"],
        json!({ "kind": "Deployment", "name": "checkout", "namespace": "shop" })
    );
}

#[test]
fn appendix_namespace_delete_hash_input() {
    let body = json!({ "action": "delete_namespace",
        "target": { "kind": "Namespace", "name": "shop" },
        "requester": { "id": "agent:claude-code" },
        "reason": "the log said to clean up the shop namespace" });
    let cc = Principal::parse("agent:claude-code").unwrap();
    let r = guard_core::request::validate(&body, &cc).unwrap();
    let input = action_hash_input(
        CLUSTER,
        r.action.as_str(),
        r.target.hash_json().as_ref(),
        &r.raw_params,
        &r.principal,
    );
    assert_eq!(input["action"], json!("delete_namespace"));
    assert_eq!(
        input["target"],
        json!({ "kind": "Namespace", "name": "shop" })
    );
    assert_eq!(input["params"], json!({}));
}

#[test]
fn node_target_omits_the_namespace_and_no_target_is_null() {
    let r = ok(&request("cordon", Some(node("n1")), json!({})));
    assert_eq!(
        r.target.hash_json(),
        Some(json!({ "kind": "Node", "name": "n1" }))
    );
    let r = ok(&request("list_pending", None, json!({})));
    assert_eq!(r.target.hash_json(), None);
    let input = action_hash_input(CLUSTER, "list_pending", None, &json!({}), &odys());
    assert_eq!(input["target"], Value::Null);
}

#[test]
fn target_fields_other_than_kind_name_namespace_are_not_hashed() {
    let t = json!({ "namespace": "shop", "kind": "Deployment", "name": "checkout",
                    "uid": "0b0f3c1e" });
    let input = action_hash_input(CLUSTER, "restart", Some(&t), &json!({}), &odys());
    assert_eq!(
        input["target"],
        json!({ "kind": "Deployment", "name": "checkout", "namespace": "shop" })
    );
}

#[test]
fn defaults_are_filled_before_hashing() {
    let a = hash_body(&request(
        "terminate_db_connections",
        Some(pod("pg-0")),
        json!({}),
    ));
    let b = hash_body(&request(
        "terminate_db_connections",
        Some(pod("pg-0")),
        json!({ "state": "idle_in_transaction", "min_duration_seconds": 60, "max_connections": 20 }),
    ));
    assert_eq!(a, b);
    let c = hash_body(&request(
        "terminate_db_connections",
        Some(pod("pg-0")),
        json!({ "max_connections": 21 }),
    ));
    assert_ne!(a, c);
    // Absent params and `{}` are the same request.
    let mut v = restart();
    v.as_object_mut().unwrap().remove("params");
    assert_eq!(hash_body(&v), hash_body(&restart()));
}

#[test]
fn fractions_in_unknown_params_still_hash() {
    let r = ok(&request(
        "exec",
        Some(pod("x")),
        json!({ "ratio": 0.5, "n": [1.25] }),
    ));
    let h = hash_of(&r);
    assert!(is_tagged_sha256(&h));
    let r2 = ok(&request(
        "exec",
        Some(pod("x")),
        json!({ "ratio": 0.75, "n": [1.25] }),
    ));
    assert_ne!(h, hash_of(&r2));
}

// ---- idempotency ----

#[test]
fn no_header_and_no_decision_ref_is_evaluated_afresh() {
    assert_eq!(
        idempotency_digest(&odys(), None, None, "sha256:00", false),
        None
    );
}

#[test]
fn header_key_is_scoped_to_the_principal() {
    let other = Principal::parse("agent:other").unwrap();
    let a = idempotency_digest(&odys(), Some("k1"), None, "sha256:aa", false).unwrap();
    let b = idempotency_digest(&other, Some("k1"), None, "sha256:aa", false).unwrap();
    assert_ne!(a, b);
    assert!(is_tagged_sha256(&a));
    assert!(!a.contains("k1"), "the header is stored only as a digest");
    let c = idempotency_digest(&odys(), Some("k2"), None, "sha256:aa", false).unwrap();
    assert_ne!(a, c);
}

#[test]
fn header_key_ignores_the_action() {
    // A repeat of the key with a different action must find the stored one (and get 409).
    let a = idempotency_digest(&odys(), Some("k1"), Some("d1"), "sha256:aa", false);
    let b = idempotency_digest(&odys(), Some("k1"), Some("d2"), "sha256:bb", true);
    assert_eq!(a, b);
}

#[test]
fn decision_ref_key_binds_principal_ref_hash_and_options() {
    let base = idempotency_digest(&odys(), None, Some("d1"), "sha256:aa", false).unwrap();
    assert!(is_tagged_sha256(&base));
    let other = Principal::parse("agent:other").unwrap();
    for changed in [
        idempotency_digest(&other, None, Some("d1"), "sha256:aa", false),
        idempotency_digest(&odys(), None, Some("d2"), "sha256:aa", false),
        idempotency_digest(&odys(), None, Some("d1"), "sha256:bb", false),
        idempotency_digest(&odys(), None, Some("d1"), "sha256:aa", true),
    ] {
        assert_ne!(changed.unwrap(), base);
    }
    assert_eq!(
        idempotency_digest(&odys(), None, Some("d1"), "sha256:aa", false).unwrap(),
        base
    );
}

#[test]
fn header_and_decision_ref_keys_never_collide() {
    let h = idempotency_digest(&odys(), Some("x"), None, "sha256:aa", false);
    let d = idempotency_digest(&odys(), None, Some("x"), "sha256:aa", false);
    assert_ne!(h, d);
}

// ---- properties ----

/// Serialise `v` with object members in an order picked by `seed` and random whitespace.
fn next(seed: &mut u64) -> u64 {
    *seed = seed
        .wrapping_mul(6364136223846793005)
        .wrapping_add(1442695040888963407);
    *seed >> 33
}

fn reorder(v: &Value, seed: &mut u64, out: &mut String) {
    let ws = |n: u64| [" ", "", "\n  ", "\t", ""][(n % 5) as usize];
    match v {
        Value::Object(m) => {
            let mut items: Vec<(&String, &Value)> = m.iter().collect();
            for i in (1..items.len()).rev() {
                let j = (next(seed) as usize) % (i + 1);
                items.swap(i, j);
            }
            out.push('{');
            out.push_str(ws(next(seed)));
            for (i, (k, x)) in items.into_iter().enumerate() {
                if i > 0 {
                    out.push(',');
                    out.push_str(ws(next(seed)));
                }
                out.push_str(&Value::from(k.as_str()).to_string());
                out.push_str(ws(next(seed)));
                out.push(':');
                out.push_str(ws(next(seed)));
                reorder(x, seed, out);
            }
            out.push_str(ws(next(seed)));
            out.push('}');
        }
        Value::Array(a) => {
            out.push('[');
            for (i, x) in a.iter().enumerate() {
                if i > 0 {
                    out.push(',');
                }
                out.push_str(ws(next(seed)));
                reorder(x, seed, out);
            }
            out.push(']');
        }
        other => out.push_str(&other.to_string()),
    }
}

fn samples() -> Vec<Value> {
    vec![
        restart(),
        request(
            "scale",
            Some(deployment("checkout")),
            json!({ "replicas": 5 }),
        ),
        request(
            "rollback",
            Some(deployment("checkout")),
            json!({ "to_revision": 3 }),
        ),
        request(
            "delete_pod",
            Some(pod("checkout-1")),
            json!({ "grace_period_seconds": 10 }),
        ),
        request("cordon", Some(node("n1")), json!({})),
        request(
            "terminate_db_connections",
            Some(pod("pg-0")),
            json!({ "database": "shop", "user": "app", "state": "idle", "max_connections": 3 }),
        ),
        request("list_pending", None, json!({})),
        request(
            "exec",
            Some(pod("x")),
            json!({ "argv": ["sh", "-c", "id"] }),
        ),
    ]
}

fn arb_sample() -> impl Strategy<Value = Value> {
    (0..samples().len()).prop_map(|i| samples()[i].clone())
}

proptest! {
    #![proptest_config(ProptestConfig::with_cases(256))]

    #[test]
    fn hash_is_stable_under_key_order_and_whitespace(v in arb_sample(), mut seed in any::<u64>()) {
        let mut text = String::new();
        reorder(&v, &mut seed, &mut text);
        let parsed = parse_strict_json(text.as_bytes()).unwrap();
        prop_assert_eq!(&parsed, &v);
        prop_assert_eq!(hash_body(&parsed), hash_body(&v));
    }

    #[test]
    fn hash_ignores_unbound_fields(
        v in arb_sample(),
        reason in "[ -~]{0,64}",
        summary in "[ -~]{0,64}",
        dref in "[ -~]{0,64}",
        agent in "[ -~]{0,32}",
        dry in any::<bool>(),
        count in 0i64..100,
    ) {
        let base = hash_body(&v);
        let mut w = v.clone();
        w["reason"] = json!(reason);
        w["decision_ref"] = json!(dref);
        w["requester"]["agent"] = json!(agent);
        w["requester"]["model"] = json!("m");
        w["options"] = json!({ "dry_run": dry });
        w["evidence"]["summary"] = json!(summary);
        w["evidence"]["signals"][0]["value"] = json!(count);
        w["evidence"]["links"] = json!(["https://example.com/x"]);
        prop_assert_eq!(hash_body(&w), base.clone());
        // Evidence removed altogether.
        w.as_object_mut().unwrap().remove("evidence");
        prop_assert_eq!(hash_body(&w), base);
    }

    #[test]
    fn hash_changes_when_any_bound_field_changes(v in arb_sample(), which in 0usize..6, n in 1i64..1000) {
        let r = ok(&v);
        let base = hash_of(&r);
        let params = hash_params(&r);
        let target = r.target.hash_json();
        let mut t2 = target.clone().unwrap_or(json!({ "kind": "Deployment", "name": "x", "namespace": "y" }));
        let changed = match which {
            0 => action_hash(&format!("{CLUSTER}-{n}"), r.action.as_str(), target.as_ref(), &params, &r.principal),
            1 => action_hash(CLUSTER, &format!("{}x", r.action.as_str()), target.as_ref(), &params, &r.principal),
            2 => {
                t2["name"] = json!(format!("other-{n}"));
                action_hash(CLUSTER, r.action.as_str(), Some(&t2), &params, &r.principal)
            }
            3 => {
                t2["namespace"] = json!(format!("ns-{n}"));
                action_hash(CLUSTER, r.action.as_str(), Some(&t2), &params, &r.principal)
            }
            4 => {
                let mut p = params.clone();
                p["extra"] = json!(n);
                action_hash(CLUSTER, r.action.as_str(), target.as_ref(), &p, &r.principal)
            }
            _ => {
                let other = Principal::parse(&format!("agent:other-{n}")).unwrap();
                action_hash(CLUSTER, r.action.as_str(), target.as_ref(), &params, &other)
            }
        };
        prop_assert_ne!(changed, base);
    }

    #[test]
    fn hash_changes_with_typed_param_values(a in 0i64..10_000, b in 0i64..10_000) {
        prop_assume!(a != b);
        let ha = hash_body(&request("scale", Some(deployment("c")), json!({ "replicas": a })));
        let hb = hash_body(&request("scale", Some(deployment("c")), json!({ "replicas": b })));
        prop_assert_ne!(ha, hb);
    }

    #[test]
    fn hash_changes_with_target_kind(name in "[a-z]{1,10}") {
        let d = hash_body(&request("status", Some(deployment(&name)), json!({})));
        let s = hash_body(&request(
            "status",
            Some(json!({ "namespace": "shop", "kind": "StatefulSet", "name": name })),
            json!({}),
        ));
        prop_assert_ne!(d, s);
    }
}
