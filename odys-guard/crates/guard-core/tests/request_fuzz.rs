//! No input panics: arbitrary JSON values through `validate`, valid requests with one field replaced by
//! arbitrary JSON, and everything that validates hashes.
#![allow(clippy::unwrap_used)]

mod request_common;

use guard_core::principal::Principal;
use guard_core::request::{action_hash, idempotency_digest, parse_strict_json, validate};
use proptest::prelude::*;
use request_common::*;
use serde_json::{Number, Value, json};

fn arb_json() -> impl Strategy<Value = Value> {
    let leaf = prop_oneof![
        Just(Value::Null),
        any::<bool>().prop_map(Value::from),
        any::<i64>().prop_map(Value::from),
        any::<u64>().prop_map(Value::from),
        any::<f64>().prop_map(|f| Number::from_f64(f).map_or(Value::Null, Value::Number)),
        ".{0,12}".prop_map(Value::from),
        prop_oneof![
            Just("restart"),
            Just("Deployment"),
            Just("agent:odys"),
            Just("2026-12-08T10:15:02Z"),
            Just("opaque"),
            Just("shop"),
        ]
        .prop_map(Value::from),
    ];
    leaf.prop_recursive(5, 64, 8, |inner| {
        prop_oneof![
            prop::collection::vec(inner.clone(), 0..8).prop_map(Value::Array),
            prop::collection::btree_map(
                prop_oneof![
                    "[a-z_]{1,8}",
                    Just("action".to_string()),
                    Just("target".to_string()),
                    Just("kind".to_string()),
                    Just("name".to_string()),
                    Just("signals".to_string()),
                    Just("type".to_string()),
                    Just("value".to_string()),
                ],
                inner,
                0..8
            )
            .prop_map(|m| Value::Object(m.into_iter().collect())),
        ]
    })
}

/// Every JSON pointer inside `v`, as path segments.
fn paths(v: &Value, here: Vec<String>, out: &mut Vec<Vec<String>>) {
    out.push(here.clone());
    match v {
        Value::Object(m) => {
            for (k, x) in m {
                let mut p = here.clone();
                p.push(k.clone());
                paths(x, p, out);
            }
        }
        Value::Array(a) => {
            for (i, x) in a.iter().enumerate() {
                let mut p = here.clone();
                p.push(i.to_string());
                paths(x, p, out);
            }
        }
        _ => {}
    }
}

fn replace_at(v: &mut Value, path: &[String], with: Value) {
    let mut cur = v;
    for seg in path {
        cur = match cur {
            Value::Object(m) => m.get_mut(seg).unwrap(),
            Value::Array(a) => &mut a[seg.parse::<usize>().unwrap()],
            _ => unreachable!(),
        };
    }
    *cur = with;
}

fn full_request() -> Value {
    let mut v = restart();
    v["options"] = json!({ "dry_run": false });
    v["evidence"]["links"] = json!(["https://example.com/a"]);
    v["evidence"]["signals"].as_array_mut().unwrap().push(
        json!({ "type": "opaque", "name": "r", "source": "prometheus",
                      "observed_at": "2026-12-08T10:15:00Z", "value": "0.5", "query": "q" }),
    );
    v
}

fn exercise(v: &Value, p: &Principal) {
    if let Ok(r) = validate(v, p) {
        let params = match &r.params {
            Ok(x) => x.to_json(),
            Err(_) => r.raw_params.clone(),
        };
        let h = action_hash(
            "c",
            r.action.as_str(),
            r.target.hash_json().as_ref(),
            &params,
            &r.principal,
        );
        assert!(h.starts_with("sha256:"));
        let _ = idempotency_digest(&r.principal, None, r.decision_ref.as_deref(), &h, r.dry_run);
    }
    // Whatever validates from a value also survives a round trip through the strict parser.
    let _ = parse_strict_json(v.to_string().as_bytes()).map(|x| validate(&x, p));
}

proptest! {
    #![proptest_config(ProptestConfig::with_cases(512))]

    #[test]
    fn arbitrary_values_never_panic(v in arb_json()) {
        exercise(&v, &odys());
        exercise(&json!({ "action": "restart", "requester": { "id": "agent:odys" }, "x": v }), &odys());
    }

    #[test]
    fn one_field_replaced_never_panics(with in arb_json(), pick in any::<prop::sample::Index>()) {
        let mut v = full_request();
        let mut ps = Vec::new();
        paths(&v, Vec::new(), &mut ps);
        let path = pick.get(&ps).clone();
        replace_at(&mut v, &path, with);
        exercise(&v, &odys());
    }

    #[test]
    fn arbitrary_params_for_every_action_never_panic(params in arb_json(), a in 0usize..10) {
        let names = ["restart", "scale", "rollback", "delete_pod", "cordon", "uncordon",
                     "terminate_db_connections", "status", "list_pending", "exec"];
        let v = request(names[a], Some(deployment("x")), params);
        exercise(&v, &odys());
    }

    #[test]
    fn arbitrary_evidence_never_panics(ev in arb_json()) {
        let mut v = restart();
        v["evidence"] = ev;
        exercise(&v, &odys());
    }
}
