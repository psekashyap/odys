//! RFC 8785 (JCS) canonical JSON for values that contain no floating-point numbers.
//!
//! Guard's records and hashed objects hold strings, integers, booleans, null, arrays and objects only, so
//! JCS reduces to: object members sorted by the UTF-16 code units of their names, no insignificant
//! whitespace, integers in shortest decimal form, and the JSON.stringify string escaping. A float is an
//! error, never a silent conversion. This module is written out by hand so that no feature of
//! `serde_json` elsewhere in the dependency tree (such as `preserve_order`) can change the bytes.
//!
//! Integers are limited to the range JCS can represent exactly, `-(2^53 - 1)` to `2^53 - 1` (RFC 8785
//! section 3.2.2.3 serialises numbers as IEEE 754 doubles; a larger integer would be rounded by every
//! other JCS implementation). Outside that range the value is refused, like a float.

use serde_json::Value;

/// The largest integer an IEEE 754 double holds exactly (`2^53 - 1`).
pub const MAX_SAFE_INTEGER: u64 = (1 << 53) - 1;

#[derive(Debug, thiserror::Error, PartialEq, Eq)]
pub enum CanonicalError {
    #[error("floating-point number at {0}: canonical form needs integers only")]
    Float(String),
    #[error("integer at {0} is outside -(2^53-1)..=2^53-1 and has no exact canonical form")]
    IntegerOutOfRange(String),
    #[error("value cannot be serialised to JSON: {0}")]
    Serialize(String),
}

/// Replace every number that has no canonical form (a fraction, or an integer outside
/// `-(2^53-1)..=2^53-1`) by its JSON text as a string, so agent-written JSON can always be hashed and
/// recorded. Returns whether anything was replaced.
pub fn stringify_unrepresentable(v: &mut Value) -> bool {
    match v {
        Value::Number(n) => {
            let ok = n
                .as_i64()
                .is_some_and(|i| i.unsigned_abs() <= MAX_SAFE_INTEGER)
                || n.as_u64().is_some_and(|u| u <= MAX_SAFE_INTEGER);
            if ok {
                false
            } else {
                *v = Value::String(n.to_string());
                true
            }
        }
        Value::Array(a) => a
            .iter_mut()
            .fold(false, |acc, x| stringify_unrepresentable(x) | acc),
        Value::Object(m) => m
            .values_mut()
            .fold(false, |acc, x| stringify_unrepresentable(x) | acc),
        _ => false,
    }
}

/// Canonical JSON text of `v`.
pub fn to_canonical_string(v: &serde_json::Value) -> Result<String, CanonicalError> {
    let mut out = String::new();
    let mut path = String::new();
    write_value(&mut out, &mut path, v)?;
    Ok(out)
}

/// Canonical JSON of any serialisable value.
pub fn to_canonical<T: serde::Serialize>(v: &T) -> Result<String, CanonicalError> {
    let value = serde_json::to_value(v).map_err(|e| CanonicalError::Serialize(e.to_string()))?;
    to_canonical_string(&value)
}

/// `sha256:<hex>` of the canonical JSON of `v`.
pub fn canonical_sha256<T: serde::Serialize>(v: &T) -> Result<String, CanonicalError> {
    Ok(crate::sha256_tagged(to_canonical(v)?.as_bytes()))
}

fn path_or_root(path: &str) -> String {
    if path.is_empty() {
        "/".to_string()
    } else {
        path.to_string()
    }
}

fn write_value(out: &mut String, path: &mut String, v: &Value) -> Result<(), CanonicalError> {
    match v {
        Value::Null => out.push_str("null"),
        Value::Bool(true) => out.push_str("true"),
        Value::Bool(false) => out.push_str("false"),
        Value::Number(n) => {
            if let Some(u) = n.as_u64() {
                if u > MAX_SAFE_INTEGER {
                    return Err(CanonicalError::IntegerOutOfRange(path_or_root(path)));
                }
                out.push_str(&u.to_string());
            } else if let Some(i) = n.as_i64() {
                if i.unsigned_abs() > MAX_SAFE_INTEGER {
                    return Err(CanonicalError::IntegerOutOfRange(path_or_root(path)));
                }
                out.push_str(&i.to_string());
            } else {
                return Err(CanonicalError::Float(path_or_root(path)));
            }
        }
        Value::String(s) => write_string(out, s),
        Value::Array(items) => {
            out.push('[');
            for (i, item) in items.iter().enumerate() {
                if i > 0 {
                    out.push(',');
                }
                let len = path.len();
                path.push('/');
                path.push_str(&i.to_string());
                write_value(out, path, item)?;
                path.truncate(len);
            }
            out.push(']');
        }
        Value::Object(map) => {
            // Sort by UTF-16 code units, independent of the map's own iteration order.
            let mut entries: Vec<(&String, &Value)> = map.iter().collect();
            entries.sort_by(|a, b| a.0.encode_utf16().cmp(b.0.encode_utf16()));
            out.push('{');
            for (i, (k, item)) in entries.into_iter().enumerate() {
                if i > 0 {
                    out.push(',');
                }
                write_string(out, k);
                out.push(':');
                let len = path.len();
                path.push('/');
                // JSON Pointer escaping (RFC 6901) so error paths are unambiguous.
                path.push_str(&k.replace('~', "~0").replace('/', "~1"));
                write_value(out, path, item)?;
                path.truncate(len);
            }
            out.push('}');
        }
    }
    Ok(())
}

/// JSON.stringify string escaping (RFC 8785 section 3.2.2.2): `"` and `\` escaped, the five control
/// characters with a short form use it, every other control character below U+0020 is `\u00xx` in
/// lowercase hex, and everything else (DEL, U+2028, non-ASCII) is written as itself in UTF-8.
fn write_string(out: &mut String, s: &str) {
    out.push('"');
    for c in s.chars() {
        match c {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            '\u{08}' => out.push_str("\\b"),
            '\t' => out.push_str("\\t"),
            '\n' => out.push_str("\\n"),
            '\u{0C}' => out.push_str("\\f"),
            '\r' => out.push_str("\\r"),
            c if (c as u32) < 0x20 => {
                out.push_str(&format!("\\u{:04x}", c as u32));
            }
            c => out.push(c),
        }
    }
    out.push('"');
}

#[cfg(test)]
mod tests {
    #![allow(clippy::unwrap_used)]
    use super::*;
    use proptest::prelude::*;
    use serde_json::json;

    fn canon(v: &Value) -> String {
        to_canonical_string(v).unwrap()
    }

    #[test]
    fn scalars() {
        assert_eq!(canon(&json!(null)), "null");
        assert_eq!(canon(&json!(true)), "true");
        assert_eq!(canon(&json!(false)), "false");
        assert_eq!(canon(&json!(0)), "0");
        assert_eq!(canon(&json!(-0)), "0");
        assert_eq!(canon(&json!(42)), "42");
        assert_eq!(canon(&json!(-17)), "-17");
        assert_eq!(canon(&json!(MAX_SAFE_INTEGER)), "9007199254740991");
        assert_eq!(
            canon(&json!(-(MAX_SAFE_INTEGER as i64))),
            "-9007199254740991"
        );
    }

    #[test]
    fn no_whitespace_and_nesting() {
        let v = json!({"b": [1, 2, {"z": null, "a": "x"}], "a": {}});
        assert_eq!(canon(&v), r#"{"a":{},"b":[1,2,{"a":"x","z":null}]}"#);
        assert_eq!(canon(&json!([])), "[]");
        assert_eq!(canon(&json!({})), "{}");
    }

    #[test]
    fn unrepresentable_numbers_become_strings() {
        let mut v =
            serde_json::json!({"a": 2.5, "b": [1, 1.0e300], "c": 9007199254740993u64, "d": 3});
        assert!(stringify_unrepresentable(&mut v));
        assert_eq!(v["a"], "2.5");
        assert_eq!(v["c"], "9007199254740993");
        assert_eq!(v["d"], 3);
        assert!(to_canonical_string(&v).is_ok());
        let mut w = serde_json::json!({"x": 1});
        assert!(!stringify_unrepresentable(&mut w));
    }

    #[test]
    fn floats_are_errors_with_a_path() {
        assert_eq!(
            to_canonical_string(&json!(1.5)),
            Err(CanonicalError::Float("/".into()))
        );
        assert_eq!(
            to_canonical_string(&json!({"a": [0, {"b/c": 0.1}]})),
            Err(CanonicalError::Float("/a/1/b~1c".into()))
        );
        // 1.0 is a float in serde_json, and is refused rather than written as 1.
        assert!(matches!(
            to_canonical_string(&json!({"x": 1.0})),
            Err(CanonicalError::Float(_))
        ));
    }

    #[test]
    fn integers_beyond_2_pow_53_are_refused() {
        assert_eq!(
            to_canonical_string(&json!({"n": MAX_SAFE_INTEGER + 1})),
            Err(CanonicalError::IntegerOutOfRange("/n".into()))
        );
        assert!(to_canonical_string(&json!(u64::MAX)).is_err());
        assert!(to_canonical_string(&json!(i64::MIN)).is_err());
        assert!(to_canonical_string(&json!(-(MAX_SAFE_INTEGER as i64) - 1)).is_err());
    }

    #[test]
    fn string_escaping_follows_json_stringify() {
        let s: String = (0u32..0x20).filter_map(char::from_u32).collect();
        assert_eq!(
            canon(&Value::String(s)),
            "\"\\u0000\\u0001\\u0002\\u0003\\u0004\\u0005\\u0006\\u0007\\b\\t\\n\\u000b\\f\\r\\u000e\\u000f\\u0010\\u0011\\u0012\\u0013\\u0014\\u0015\\u0016\\u0017\\u0018\\u0019\\u001a\\u001b\\u001c\\u001d\\u001e\\u001f\""
        );
        assert_eq!(canon(&json!("a\"b\\c/d")), r#""a\"b\\c/d""#);
        // DEL, U+2028, non-ASCII and astral characters are written as themselves.
        assert_eq!(
            canon(&json!("\u{7f}\u{2028}é€😀")),
            "\"\u{7f}\u{2028}é€😀\""
        );
    }

    #[test]
    fn keys_sort_by_utf16_code_units() {
        // The distinguishing case is U+FB33 (0xFB33) against U+1F600 (0xD83D 0xDE00): UTF-16 order
        // puts the emoji first, while UTF-8 byte order and code point order put U+FB33 first.
        let v = json!({"\u{FB33}": 1, "\u{1F600}": 2, "a": 3, "\u{20AC}": 4, "\r": 5, "1": 6});
        assert_eq!(
            canon(&v),
            "{\"\\r\":5,\"1\":6,\"a\":3,\"\u{20AC}\":4,\"\u{1F600}\":2,\"\u{FB33}\":1}"
        );
    }

    #[test]
    fn rfc8785_sorting_example() {
        // The property-sorting example of RFC 8785 section 3.2.3 (numbers replaced by integers).
        let text = r#"{"\u20ac":"Euro Sign","\r":"Carriage Return","\ufb33":"Hebrew Letter Dalet With Dagesh","1":"One","\ud83d\ude00":"Emoji: Grinning Face","\u0080":"Control","\u00f6":"Latin Small Letter O With Diaeresis"}"#;
        let v: Value = serde_json::from_str(text).unwrap();
        let out = canon(&v);
        let order: Vec<&str> = [
            "Carriage Return",
            "One",
            "Control",
            "Latin Small Letter O With Diaeresis",
            "Euro Sign",
            "Emoji: Grinning Face",
            "Hebrew Letter Dalet With Dagesh",
        ]
        .to_vec();
        let mut last = 0;
        for name in order {
            let at = out.find(name).unwrap();
            assert!(at > last, "{name} out of order in {out}");
            last = at;
        }
    }

    #[test]
    fn serialisable_types_and_digest() {
        #[derive(serde::Serialize)]
        struct S {
            z: u32,
            a: &'static str,
        }
        assert_eq!(
            to_canonical(&S { z: 1, a: "x" }).unwrap(),
            r#"{"a":"x","z":1}"#
        );
        assert_eq!(
            canonical_sha256(&json!({})).unwrap(),
            crate::sha256_tagged(b"{}")
        );
    }

    #[test]
    fn output_parses_back_to_the_same_value() {
        let v = json!({"k": ["\u{0}", "\u{1f}", "x\ny", {"\u{e9}": -5}], "": true});
        let out = canon(&v);
        let back: Value = serde_json::from_str(&out).unwrap();
        assert_eq!(back, v);
    }

    fn arb_json() -> impl Strategy<Value = Value> {
        let leaf = prop_oneof![
            Just(Value::Null),
            any::<bool>().prop_map(Value::Bool),
            (-(MAX_SAFE_INTEGER as i64)..=(MAX_SAFE_INTEGER as i64)).prop_map(|n| json!(n)),
            any::<String>().prop_map(Value::String),
        ];
        leaf.prop_recursive(4, 48, 6, |inner| {
            prop_oneof![
                prop::collection::vec(inner.clone(), 0..6).prop_map(Value::Array),
                prop::collection::vec((any::<String>(), inner), 0..6)
                    .prop_map(|kv| Value::Object(kv.into_iter().collect())),
            ]
        })
    }

    /// Rebuild every object of `v` with its members inserted in an order given by `seed`.
    fn permute(v: &Value, seed: u64) -> Value {
        match v {
            Value::Array(a) => Value::Array(a.iter().map(|x| permute(x, seed)).collect()),
            Value::Object(m) => {
                let mut entries: Vec<(String, Value)> = m
                    .iter()
                    .map(|(k, x)| (k.clone(), permute(x, seed.rotate_left(7))))
                    .collect();
                // A deterministic shuffle keyed by `seed`.
                let mut s = seed | 1;
                for i in (1..entries.len()).rev() {
                    s ^= s << 13;
                    s ^= s >> 7;
                    s ^= s << 17;
                    let j = (s % (i as u64 + 1)) as usize;
                    entries.swap(i, j);
                }
                Value::Object(entries.into_iter().collect())
            }
            other => other.clone(),
        }
    }

    proptest! {
        #[test]
        fn deterministic_under_key_permutation(v in arb_json(), seed in any::<u64>()) {
            let a = canon(&v);
            let b = canon(&permute(&v, seed));
            prop_assert_eq!(&a, &b);
            // And the canonical text is a fixed point: parse and re-canonicalise.
            let back: Value = serde_json::from_str(&a).unwrap();
            prop_assert_eq!(&back, &v);
            prop_assert_eq!(canon(&back), a);
        }
    }
}
