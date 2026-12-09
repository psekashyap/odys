//! `redact_value` and member names that redact to the same marker.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

use guard_audit::redact::redact_value;
use serde_json::{Map, Value, json};
use std::time::Instant;

/// `n` members named `<prefix><three characters>x`, all with the value 0: 13 bytes each as JSON, so
/// 4,700 of them fit in a 64 KiB request body.
fn object(prefix: &str, n: usize) -> Value {
    const A: &[u8] = b"abcdefghijklmnopqrstuvwxyz0123456789";
    let mut m = Map::new();
    for i in 0..n {
        let c = |d: usize| A[(i / d) % 36] as char;
        m.insert(format!("{prefix}{}{}{}x", c(1296), c(36), c(1)), json!(0));
    }
    Value::Object(m)
}

fn timed(mut v: Value) -> (std::time::Duration, Value) {
    let t = Instant::now();
    redact_value(&mut v);
    (t.elapsed(), v)
}

/// Review finding INPUT-3: member names that all redact to one marker are told apart by `#2`, `#3`...
/// in one pass. Probing for a free suffix from 2 each time made 4,700 such names (a 61 kB body) cost
/// seconds, under the engine's writer lock; now they cost about what harmless names cost.
#[test]
fn colliding_redacted_member_names_are_told_apart_in_linear_time() {
    let (full, out) = timed(object("ogd_", 4700));
    let names: Vec<&String> = out.as_object().unwrap().keys().collect();
    assert_eq!(names.len(), 4700);
    assert!(
        names.iter().all(|k| k.starts_with("[REDACTED:")),
        "{:?}",
        names[0]
    );
    // The same names as before: the marker itself, then `#2` to `#4700`.
    let base = names.iter().map(|k| k.len()).min().unwrap();
    let marker = &names.iter().find(|k| k.len() == base).unwrap()[..];
    for n in 2..=4700 {
        assert!(out.get(format!("{marker}#{n}")).is_some(), "#{n}");
    }
    // About 6 s in a debug build before; some tens of milliseconds now.
    assert!(full < std::time::Duration::from_secs(1), "{full:?}");
}
