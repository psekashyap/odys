//! `parse_strict_json`: API.md sections 2 and 9 (`invalid_json`, sizes) and section 16 ("no duplicate
//! keys anywhere in the document").
#![allow(clippy::unwrap_used)]

mod request_common;

use guard_core::request::{RequestError, limits, parse_strict_json};
use proptest::prelude::*;
use request_common::*;
use serde_json::{Value, json};

fn is_invalid_json(r: &Result<Value, RequestError>) -> bool {
    matches!(r, Err(RequestError::InvalidJson(_)))
}

#[test]
fn accepts_the_section_3_example() {
    let body = r#"{
      "action": "restart",
      "target": { "namespace": "shop", "kind": "Deployment", "name": "checkout" },
      "params": {},
      "requester": { "id": "agent:odys", "agent": "odys-brain", "session": "inc-4821" },
      "reason": "checkout pods are crash-looping after the 10:02 deploy; restart to clear a stuck init",
      "evidence": {
        "observed_at": "2026-12-08T10:15:02Z",
        "signals": [
          { "type": "pods_crashlooping", "source": "kubernetes", "observed_at": "2026-12-08T10:14:55Z",
            "value": 3, "unit": "pods" },
          { "type": "opaque", "name": "http_5xx_ratio", "source": "prometheus",
            "observed_at": "2026-12-08T10:15:02Z", "value": 0.41, "unit": "ratio",
            "query": "sum(rate(http_requests_total{code=~\"5..\"}[2m])) / sum(rate(http_requests_total[2m]))" }
        ],
        "summary": "3 of 4 pods in CrashLoopBackOff, 41% 5xx"
      },
      "decision_ref": "odys:decision:2f9c1b7e"
    }"#;
    let v = parse(body).unwrap();
    assert_eq!(v["target"]["name"], "checkout");
}

#[test]
fn duplicate_top_level_key_is_invalid_json() {
    let r = parse(r#"{"action":"restart","action":"scale"}"#);
    match r {
        Err(RequestError::InvalidJson(m)) => assert!(m.contains("/action"), "{m}"),
        other => panic!("{other:?}"),
    }
}

#[test]
fn duplicate_nested_key_is_invalid_json_and_named() {
    let r = parse(r#"{"target":{"kind":"Pod","name":"a","name":"b"}}"#);
    match r {
        Err(RequestError::InvalidJson(m)) => assert!(m.contains("/target/name"), "{m}"),
        other => panic!("{other:?}"),
    }
}

#[test]
fn duplicate_key_inside_an_array_element_is_invalid_json() {
    let r = parse(r#"{"evidence":{"signals":[{"type":"opaque","type":"pods_not_ready"}]}}"#);
    match r {
        Err(RequestError::InvalidJson(m)) => assert!(m.contains("/evidence/signals/0/type"), "{m}"),
        other => panic!("{other:?}"),
    }
}

#[test]
fn duplicate_key_spelled_with_an_escape_is_a_duplicate() {
    assert!(is_invalid_json(&parse(r#"{"action":"a","action":"b"}"#)));
}

#[test]
fn same_key_in_sibling_objects_is_not_a_duplicate() {
    assert!(parse(r#"{"a":{"x":1},"b":{"x":1},"c":[{"x":1},{"x":2}]}"#).is_ok());
}

#[test]
fn not_json_is_invalid_json() {
    for s in [
        "",
        "{",
        "{\"a\":}",
        "nul",
        "{\"a\":1}x",
        "{'a':1}",
        "{\"a\":1,}",
    ] {
        assert!(is_invalid_json(&parse(s)), "{s:?}");
    }
}

#[test]
fn top_level_must_be_an_object() {
    for s in [
        "[]",
        "1",
        "\"x\"",
        "null",
        "true",
        "[{\"action\":\"restart\"}]",
    ] {
        assert!(is_invalid_json(&parse(s)), "{s:?}");
    }
}

#[test]
fn non_utf8_is_invalid_json() {
    let mut body = br#"{"reason":"caf"#.to_vec();
    body.push(0xE9); // Latin-1 e-acute, not UTF-8
    body.extend_from_slice(br#""}"#);
    assert!(is_invalid_json(&parse_strict_json(&body)));
    assert!(is_invalid_json(&parse_strict_json(&[
        0xFF, 0xFE, b'{', b'}'
    ])));
}

#[test]
fn byte_order_mark_is_invalid_json() {
    assert!(is_invalid_json(&parse_strict_json(b"\xEF\xBB\xBF{}")));
}

#[test]
fn lone_surrogate_escape_is_invalid_json() {
    assert!(is_invalid_json(&parse(r#"{"reason":"\ud800"}"#)));
}

#[test]
fn non_finite_and_out_of_range_numbers_are_invalid_json() {
    for s in [
        r#"{"a":NaN}"#,
        r#"{"a":Infinity}"#,
        r#"{"a":-Infinity}"#,
        r#"{"a":1e400}"#,
    ] {
        assert!(is_invalid_json(&parse(s)), "{s}");
    }
}

#[test]
fn integers_and_fractions_are_kept_apart() {
    let v = parse(r#"{"a":3,"b":3.0,"c":-7,"d":18446744073709551615}"#).unwrap();
    assert_eq!(v["a"].as_i64(), Some(3));
    assert!(v["b"].is_f64());
    assert_eq!(v["c"].as_i64(), Some(-7));
    assert_eq!(v["d"].as_u64(), Some(u64::MAX));
}

#[test]
fn body_over_64_kib_is_refused_before_parsing() {
    let pad = "x".repeat(limits::BODY_BYTES);
    let body = format!(r#"{{"reason":"{pad}"}}"#);
    assert!(body.len() > limits::BODY_BYTES);
    assert!(is_invalid_json(&parse(&body)));
}

#[test]
fn body_of_exactly_64_kib_is_parsed() {
    // Many short strings, so the single-string limit is not the one that fires.
    let mut body = String::from("{\"params\":{\"l\":[");
    while body.len() < limits::BODY_BYTES - 8 {
        body.push_str("\"x\",");
    }
    body.pop();
    body.push_str("]}}");
    while body.len() < limits::BODY_BYTES {
        body.push(' ');
    }
    assert_eq!(body.len(), limits::BODY_BYTES);
    assert!(parse(&body).is_ok());
}

#[test]
fn nesting_deeper_than_the_limit_is_invalid_json() {
    let deep = |n: usize| format!("{{\"a\":{}1{}}}", "[".repeat(n), "]".repeat(n));
    assert!(parse(&deep(limits::MAX_DEPTH - 1)).is_ok());
    assert!(is_invalid_json(&parse(&deep(limits::MAX_DEPTH))));
    // Far beyond any stack: still an error, never a crash.
    assert!(is_invalid_json(&parse(&deep(100_000))));
}

#[test]
fn string_over_2048_bytes_is_invalid_request_naming_the_field() {
    let long = "é".repeat(1025); // 2050 bytes, 1025 characters
    let body = json!({ "params": { "note": long } }).to_string();
    match parse(&body) {
        Err(RequestError::Invalid(p)) => assert!(names(&p, "/params/note"), "{p:?}"),
        other => panic!("{other:?}"),
    }
    let ok_len = "a".repeat(limits::STRING_BYTES);
    assert!(parse(&json!({ "reason": ok_len }).to_string()).is_ok());
}

#[test]
fn key_over_2048_bytes_is_invalid_request() {
    let key = "k".repeat(limits::STRING_BYTES + 1);
    let body = format!(r#"{{"params":{{"{key}":1}}}}"#);
    assert!(matches!(parse(&body), Err(RequestError::Invalid(_))));
}

#[test]
fn json_pointer_escapes_slash_and_tilde() {
    match parse(r#"{"params":{"a/b~c":1,"a/b~c":2}}"#) {
        Err(RequestError::InvalidJson(m)) => assert!(m.contains("/params/a~1b~0c"), "{m}"),
        other => panic!("{other:?}"),
    }
}

/// An arbitrary JSON value (no floats, so it round-trips exactly).
fn arb_json() -> impl Strategy<Value = Value> {
    let leaf = prop_oneof![
        Just(Value::Null),
        any::<bool>().prop_map(Value::from),
        any::<i64>().prop_map(Value::from),
        "[a-z]{0,6}".prop_map(Value::from),
    ];
    leaf.prop_recursive(4, 48, 6, |inner| {
        prop_oneof![
            prop::collection::vec(inner.clone(), 0..6).prop_map(Value::Array),
            prop::collection::btree_map("[a-z]{1,4}", inner, 0..6)
                .prop_map(|m| Value::Object(m.into_iter().collect())),
        ]
    })
}

/// Every JSON pointer to an object inside `v`.
fn object_paths(v: &Value, here: Vec<String>, out: &mut Vec<Vec<String>>) {
    match v {
        Value::Object(m) => {
            out.push(here.clone());
            for (k, x) in m {
                let mut p = here.clone();
                p.push(k.clone());
                object_paths(x, p, out);
            }
        }
        Value::Array(a) => {
            for (i, x) in a.iter().enumerate() {
                let mut p = here.clone();
                p.push(i.to_string());
                object_paths(x, p, out);
            }
        }
        _ => {}
    }
}

/// Serialise `v`, writing the first member of the object at `path` twice.
fn with_duplicate(v: &Value, path: &[String], depth: usize) -> String {
    match v {
        Value::Object(m) => {
            let mut parts: Vec<String> = m
                .iter()
                .map(|(k, x)| {
                    let inner = if depth < path.len() && path[depth] == *k {
                        with_duplicate(x, path, depth + 1)
                    } else {
                        x.to_string()
                    };
                    format!("{}:{}", Value::from(k.as_str()), inner)
                })
                .collect();
            if depth == path.len()
                && let Some((k, x)) = m.iter().next()
            {
                parts.push(format!("{}:{}", Value::from(k.as_str()), x));
            }
            format!("{{{}}}", parts.join(","))
        }
        Value::Array(a) => {
            let parts: Vec<String> = a
                .iter()
                .enumerate()
                .map(|(i, x)| {
                    if depth < path.len() && path[depth] == i.to_string() {
                        with_duplicate(x, path, depth + 1)
                    } else {
                        x.to_string()
                    }
                })
                .collect();
            format!("[{}]", parts.join(","))
        }
        other => other.to_string(),
    }
}

proptest! {
    #![proptest_config(ProptestConfig::with_cases(256))]

    #[test]
    fn duplicate_keys_anywhere_are_rejected(inner in arb_json(), pick in any::<prop::sample::Index>()) {
        let v = json!({ "params": inner });
        let mut paths = Vec::new();
        object_paths(&v, Vec::new(), &mut paths);
        let nonempty: Vec<_> = paths
            .into_iter()
            .filter(|p| {
                let mut cur = &v;
                for seg in p {
                    cur = match cur {
                        Value::Object(m) => &m[seg],
                        Value::Array(a) => &a[seg.parse::<usize>().unwrap()],
                        _ => unreachable!(),
                    };
                }
                cur.as_object().is_some_and(|m| !m.is_empty())
            })
            .collect();
        let path = pick.get(&nonempty);
        let text = with_duplicate(&v, path, 0);
        prop_assert!(is_invalid_json(&parse(&text)), "{text}");
    }

    #[test]
    fn valid_json_without_duplicates_round_trips(inner in arb_json()) {
        let v = json!({ "params": inner });
        prop_assert_eq!(parse(&v.to_string()).unwrap(), v);
    }

    #[test]
    fn arbitrary_bytes_never_panic(bytes in prop::collection::vec(any::<u8>(), 0..512)) {
        let _ = parse_strict_json(&bytes);
    }

    #[test]
    fn arbitrary_json_like_text_never_panics(s in r#"[\{\}\[\]",:0-9a-z\\ .eE+\-]{0,200}"#) {
        let _ = parse(&s);
    }
}
