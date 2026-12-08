//! RFC 8785 (JCS) canonical JSON for values that contain no floating-point numbers.
//!
//! Guard's records and hashed objects hold strings, integers, booleans, null, arrays and objects only, so
//! JCS reduces to: object members sorted by the UTF-16 code units of their names, no insignificant
//! whitespace, integers in shortest decimal form, and the JSON.stringify string escaping. A float is an
//! error, never a silent conversion. This module is written out by hand so that no feature of
//! `serde_json` elsewhere in the dependency tree (such as `preserve_order`) can change the bytes.

#[derive(Debug, thiserror::Error, PartialEq, Eq)]
pub enum CanonicalError {
    #[error("floating-point number at {0}: canonical form needs integers only")]
    Float(String),
}

/// Canonical JSON text of `v`.
pub fn to_canonical_string(v: &serde_json::Value) -> Result<String, CanonicalError> {
    // TEMP stand-in (request lane): minimal JCS for integer-only values; the audit lane replaces it.
    fn esc(s: &str, out: &mut String) {
        out.push('"');
        for c in s.chars() {
            match c {
                '"' => out.push_str("\\\""),
                '\\' => out.push_str("\\\\"),
                '\u{8}' => out.push_str("\\b"),
                '\t' => out.push_str("\\t"),
                '\n' => out.push_str("\\n"),
                '\u{c}' => out.push_str("\\f"),
                '\r' => out.push_str("\\r"),
                c if (c as u32) < 0x20 => out.push_str(&format!("\\u{:04x}", c as u32)),
                c => out.push(c),
            }
        }
        out.push('"');
    }
    fn go(v: &serde_json::Value, path: &str, out: &mut String) -> Result<(), CanonicalError> {
        use serde_json::Value;
        match v {
            Value::Null => out.push_str("null"),
            Value::Bool(b) => out.push_str(if *b { "true" } else { "false" }),
            Value::Number(n) => {
                if let Some(i) = n.as_i64() {
                    out.push_str(&i.to_string());
                } else if let Some(u) = n.as_u64() {
                    out.push_str(&u.to_string());
                } else {
                    return Err(CanonicalError::Float(path.to_string()));
                }
            }
            Value::String(s) => esc(s, out),
            Value::Array(a) => {
                out.push('[');
                for (i, x) in a.iter().enumerate() {
                    if i > 0 {
                        out.push(',');
                    }
                    go(x, &format!("{path}/{i}"), out)?;
                }
                out.push(']');
            }
            Value::Object(m) => {
                let mut keys: Vec<&String> = m.keys().collect();
                keys.sort_by_key(|k| k.encode_utf16().collect::<Vec<u16>>());
                out.push('{');
                for (i, k) in keys.into_iter().enumerate() {
                    if i > 0 {
                        out.push(',');
                    }
                    esc(k, out);
                    out.push(':');
                    if let Some(x) = m.get(k) {
                        go(x, &format!("{path}/{k}"), out)?;
                    }
                }
                out.push('}');
            }
        }
        Ok(())
    }
    let mut out = String::new();
    go(v, "", &mut out)?;
    Ok(out)
}

/// Canonical JSON of any serialisable value.
pub fn to_canonical<T: serde::Serialize>(v: &T) -> Result<String, CanonicalError> {
    let value = serde_json::to_value(v).map_err(|e| CanonicalError::Float(e.to_string()))?;
    to_canonical_string(&value)
}

/// `sha256:<hex>` of the canonical JSON of `v`.
pub fn canonical_sha256<T: serde::Serialize>(v: &T) -> Result<String, CanonicalError> {
    Ok(crate::sha256_tagged(to_canonical(v)?.as_bytes()))
}
