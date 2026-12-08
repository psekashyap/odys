//! Evidence (API.md section 7 and the evidence subschema of section 16): `evidence_missing`,
//! `evidence_invalid`, and the size limits of section 2 that are HTTP errors instead.
#![allow(clippy::unwrap_used)]

mod request_common;

use guard_core::UnixMillis;
use guard_core::request::{EvidenceCheck, Signal, SignalType, SignalValue, limits};
use request_common::*;
use serde_json::{Value, json};

fn sig(extra: Value) -> Value {
    let mut s = json!({ "type": "pods_crashlooping", "source": "kubernetes",
                        "observed_at": "2026-12-08T10:14:55Z" });
    for (k, v) in extra.as_object().unwrap() {
        s[k] = v.clone();
    }
    s
}

fn ev_with(signals: Vec<Value>) -> Value {
    json!({ "observed_at": "2026-12-08T10:15:02Z", "signals": signals })
}

fn valid(ev: Value) -> guard_core::request::Evidence {
    match evidence_of(ev.clone()) {
        EvidenceCheck::Valid { evidence } => evidence,
        other => panic!("expected valid evidence, got {other:?} for {ev}"),
    }
}

#[test]
fn absent_evidence_is_missing() {
    let mut v = restart();
    v.as_object_mut().unwrap().remove("evidence");
    assert_eq!(ok(&v).evidence, EvidenceCheck::Missing);
}

#[test]
fn empty_signals_is_missing() {
    assert_eq!(evidence_of(ev_with(vec![])), EvidenceCheck::Missing);
}

#[test]
fn empty_signals_with_another_violation_is_invalid_not_missing() {
    let mut ev = ev_with(vec![]);
    ev["extra"] = json!(1);
    assert!(names(&evidence_invalid(ev), "/evidence/extra"));
    let ev = json!({ "signals": [] });
    assert!(names(&evidence_invalid(ev), "/evidence/observed_at"));
}

#[test]
fn well_formed_evidence_is_valid_and_typed() {
    let e = valid(evidence());
    assert_eq!(
        e.observed_at,
        UnixMillis::parse_rfc3339("2026-12-08T10:15:02Z").unwrap()
    );
    assert_eq!(
        e.signals,
        vec![Signal {
            ty: SignalType::PodsCrashlooping,
            name: None,
            source: "kubernetes".into(),
            observed_at: UnixMillis::parse_rfc3339("2026-12-08T10:14:55Z").unwrap(),
            value: Some(SignalValue::Int(3)),
            unit: Some("pods".into()),
            query: None,
        }]
    );
    assert_eq!(
        e.summary.as_deref(),
        Some("3 of 4 pods in CrashLoopBackOff")
    );
    assert!(e.links.is_empty());
}

#[test]
fn every_signal_type_is_known() {
    for t in [
        "pods_crashlooping",
        "pods_not_ready",
        "pod_oom_killed",
        "deployment_unavailable",
        "rollout_stalled",
        "node_not_ready",
        "node_pressure",
        "db_connections_saturated",
    ] {
        valid(ev_with(vec![sig(json!({ "type": t }))]));
    }
    valid(ev_with(vec![sig(json!({ "type": "opaque", "name": "x" }))]));
}

#[test]
fn unknown_signal_type_is_invalid() {
    for t in [json!("cpu_high"), json!("Opaque"), json!(1), json!(null)] {
        let p = evidence_invalid(ev_with(vec![sig(json!({ "type": t }))]));
        assert!(names(&p, "/evidence/signals/0/type"), "{t}");
    }
}

#[test]
fn evidence_not_an_object_is_invalid() {
    for ev in [json!("crashlooping"), json!([]), json!(null), json!(3)] {
        assert!(names(&evidence_invalid(ev.clone()), "/evidence"), "{ev}");
    }
}

#[test]
fn required_fields() {
    let p = evidence_invalid(json!({ "signals": [sig(json!({}))] }));
    assert!(names(&p, "/evidence/observed_at"));
    let p = evidence_invalid(json!({ "observed_at": "2026-12-08T10:15:02Z" }));
    assert!(names(&p, "/evidence/signals"));
    let p = evidence_invalid(json!({ "observed_at": "2026-12-08T10:15:02Z", "signals": {} }));
    assert!(names(&p, "/evidence/signals"));
    for f in ["type", "source", "observed_at"] {
        let mut s = sig(json!({}));
        s.as_object_mut().unwrap().remove(f);
        let p = evidence_invalid(ev_with(vec![s]));
        assert!(names(&p, &format!("/evidence/signals/0/{f}")), "{f}");
    }
    let p = evidence_invalid(ev_with(vec![json!("pods_crashlooping")]));
    assert!(names(&p, "/evidence/signals/0"));
}

#[test]
fn opaque_signal_needs_a_name() {
    let p = evidence_invalid(ev_with(vec![sig(json!({ "type": "opaque" }))]));
    assert!(names(&p, "/evidence/signals/0/name"));
}

#[test]
fn unknown_fields_are_invalid() {
    let mut ev = evidence();
    ev["verified"] = json!(true);
    assert!(names(&evidence_invalid(ev), "/evidence/verified"));
    let p = evidence_invalid(ev_with(vec![sig(json!({ "confidence": 1 }))]));
    assert!(names(&p, "/evidence/signals/0/confidence"));
}

#[test]
fn timestamps_must_be_rfc3339() {
    for bad in [
        json!("2026-12-08"),
        json!("2026-12-08 10:15:02Z"),
        json!("2026-12-08T10:15:02"),
        json!("yesterday"),
        json!(1733652902),
        json!("2026-13-08T10:15:02Z"),
        json!(format!("2026-12-08T10:15:02.{}Z", "1".repeat(30))),
    ] {
        let mut ev = evidence();
        ev["observed_at"] = bad.clone();
        assert!(
            names(&evidence_invalid(ev), "/evidence/observed_at"),
            "{bad}"
        );
        let p = evidence_invalid(ev_with(vec![sig(json!({ "observed_at": bad }))]));
        assert!(names(&p, "/evidence/signals/0/observed_at"));
    }
    for good in [
        "2026-12-08T10:15:02Z",
        "2026-12-08T10:15:02.123Z",
        "2026-12-08T11:15:02+01:00",
        "2026-12-08t10:15:02z",
    ] {
        let mut ev = evidence();
        ev["observed_at"] = json!(good);
        valid(ev);
    }
}

#[test]
fn signal_values() {
    let e = valid(ev_with(vec![
        sig(json!({ "value": -2 })),
        sig(json!({ "value": "0.41" })),
        sig(json!({ "value": "12" })),
        sig(json!({ "type": "opaque", "name": "r", "value": 0.41 })),
    ]));
    let vals: Vec<_> = e.signals.iter().map(|s| s.value.clone()).collect();
    assert_eq!(
        vals,
        vec![
            Some(SignalValue::Int(-2)),
            Some(SignalValue::Text("0.41".into())),
            Some(SignalValue::Text("12".into())),
            Some(SignalValue::Text("0.41".into())),
        ]
    );
}

#[test]
fn fraction_number_only_on_opaque() {
    let p = evidence_invalid(ev_with(vec![sig(json!({ "value": 0.41 }))]));
    assert!(names(&p, "/evidence/signals/0/value"));
    let p = evidence_invalid(ev_with(vec![sig(json!({ "value": 3.0 }))]));
    assert!(names(&p, "/evidence/signals/0/value"));
}

#[test]
fn bad_signal_values() {
    for bad in [
        json!("three"),
        json!("0.41%"),
        json!(""),
        json!("1e3"),
        json!("x".repeat(65)),
        json!(null),
        json!(true),
        json!([1]),
        json!(u64::MAX),
    ] {
        let p = evidence_invalid(ev_with(vec![sig(json!({ "value": bad.clone() }))]));
        assert!(names(&p, "/evidence/signals/0/value"), "{bad}");
    }
}

#[test]
fn string_field_limits_inside_evidence_are_evidence_invalid() {
    for (f, max) in [("name", 128), ("source", 128), ("unit", 32)] {
        let mut extra = json!({ "type": "opaque", "name": "n" });
        extra[f] = json!("x".repeat(max));
        valid(ev_with(vec![sig(extra.clone())]));
        extra[f] = json!("x".repeat(max + 1));
        let p = evidence_invalid(ev_with(vec![sig(extra)]));
        assert!(names(&p, &format!("/evidence/signals/0/{f}")), "{f}");
    }
    for f in ["name", "source", "unit", "query"] {
        let p = evidence_invalid(ev_with(vec![sig(json!({ f: 7 }))]));
        assert!(names(&p, &format!("/evidence/signals/0/{f}")), "{f}");
    }
    let mut ev = evidence();
    ev["summary"] = json!(["a"]);
    assert!(names(&evidence_invalid(ev), "/evidence/summary"));
}

#[test]
fn links() {
    let mut ev = evidence();
    ev["links"] = json!(["https://grafana.example.com/d/abc", "urn:incident:4821"]);
    assert_eq!(valid(ev).links.len(), 2);
    for bad in [
        json!("https://x"),
        json!([1]),
        json!(["not a url"]),
        json!(["/relative"]),
        json!(["http://a b"]),
    ] {
        let mut ev = evidence();
        ev["links"] = bad.clone();
        let p = evidence_invalid(ev);
        assert!(
            p.iter().any(|x| x.field.starts_with("/evidence/links")),
            "{bad}: {p:?}"
        );
    }
    let mut ev = evidence();
    ev["links"] = json!(vec!["https://x.example/"; limits::MAX_LINKS]);
    valid(ev.clone());
    ev["links"] = json!(vec!["https://x.example/"; limits::MAX_LINKS + 1]);
    assert!(names(&evidence_invalid(ev), "/evidence/links"));
}

#[test]
fn all_evidence_problems_are_collected() {
    let ev = json!({
        "observed_at": "now",
        "signals": [ { "type": "opaque", "source": 1, "observed_at": "later" } ],
        "links": "x"
    });
    let p = evidence_invalid(ev);
    for f in [
        "/evidence/observed_at",
        "/evidence/signals/0/name",
        "/evidence/signals/0/source",
        "/evidence/signals/0/observed_at",
        "/evidence/links",
    ] {
        assert!(names(&p, f), "{f}: {p:?}");
    }
}

// ---- the section 2 limits are HTTP errors ----

#[test]
fn more_than_32_signals_is_invalid_request() {
    let mut v = restart();
    v["evidence"] = ev_with(vec![sig(json!({})); limits::MAX_SIGNALS]);
    assert!(matches!(ok(&v).evidence, EvidenceCheck::Valid { .. }));
    v["evidence"] = ev_with(vec![sig(json!({})); limits::MAX_SIGNALS + 1]);
    assert!(names(&invalid(&v), "/evidence/signals"));
}

#[test]
fn evidence_over_16_kib_is_invalid_request() {
    let mut v = restart();
    let q = "q".repeat(2000);
    v["evidence"] = ev_with(vec![sig(json!({ "query": q })); 9]);
    assert!(serde_json::to_string(&v["evidence"]).unwrap().len() > limits::EVIDENCE_BYTES);
    assert!(names(&invalid(&v), "/evidence"));
}

#[test]
fn evidence_string_over_2048_bytes_is_invalid_request() {
    let mut v = restart();
    v["evidence"]["summary"] = json!("s".repeat(limits::STRING_BYTES + 1));
    assert!(names(&invalid(&v), "/evidence/summary"));
}

#[test]
fn evidence_on_a_read_or_unknown_action_is_still_classified() {
    let v = request("status", Some(deployment("x")), json!({}));
    assert!(matches!(ok(&v).evidence, EvidenceCheck::Valid { .. }));
    let mut v = request("exec", Some(pod("x")), json!({}));
    v["evidence"] = json!("x");
    assert!(matches!(ok(&v).evidence, EvidenceCheck::Invalid { .. }));
}
