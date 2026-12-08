//! Redaction of credential-shaped strings in agent free text (DESIGN.md section 7).
//!
//! Replaces bearer tokens, private-key blocks, cloud access-key patterns, JWT-shaped strings and Guard's
//! own `ogd_` tokens with `[REDACTED:<kind>]`. Pattern matching misses secrets that do not look like one;
//! the log is still sensitive (SECURITY.md section 5.6).

/// Redact one string. Returns the new text and whether anything was replaced.
pub fn redact_str(s: &str) -> (String, bool) {
    // TEMP stand-in (kernel lane): Guard's own tokens only.
    if s.contains("ogd_") {
        ("[REDACTED:guard_token]".to_string(), true)
    } else {
        (s.to_string(), false)
    }
}

/// Redact every string inside a JSON value (keys untouched). Returns whether anything was replaced.
pub fn redact_value(v: &mut serde_json::Value) -> bool {
    // TEMP stand-in (kernel lane).
    match v {
        serde_json::Value::String(s) => {
            let (n, r) = redact_str(s);
            *s = n;
            r
        }
        serde_json::Value::Array(a) => a.iter_mut().fold(false, |acc, x| redact_value(x) | acc),
        serde_json::Value::Object(m) => m.values_mut().fold(false, |acc, x| redact_value(x) | acc),
        _ => false,
    }
}
