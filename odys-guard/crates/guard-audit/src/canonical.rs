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
    // TEMP stand-in (kernel lane): sorted keys by UTF-16 code units, serde_json string escaping.
    fn go(v: &serde_json::Value, path: &str, out: &mut String) -> Result<(), CanonicalError> {
        use serde_json::Value;
        match v {
            Value::Null | Value::Bool(_) | Value::String(_) => {
                out.push_str(&v.to_string());
            }
            Value::Number(n) => {
                if n.is_f64() {
                    return Err(CanonicalError::Float(path.to_string()));
                }
                out.push_str(&n.to_string());
            }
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
                keys.sort_by(|a, b| a.encode_utf16().cmp(b.encode_utf16()));
                out.push('{');
                for (i, k) in keys.iter().enumerate() {
                    if i > 0 {
                        out.push(',');
                    }
                    out.push_str(&Value::String((*k).clone()).to_string());
                    out.push(':');
                    if let Some(x) = m.get(*k) {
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
