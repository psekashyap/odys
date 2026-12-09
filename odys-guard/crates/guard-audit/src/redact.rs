//! Redaction of credential-shaped strings in agent free text (DESIGN.md section 7).
//!
//! Replaces bearer tokens, private-key blocks, cloud access-key patterns, JWT-shaped strings and Guard's
//! own `ogd_` tokens with `[REDACTED:<kind>]`. Pattern matching misses secrets that do not look like one;
//! the log is still sensitive (SECURITY.md section 5.6).
//!
//! What is matched, in this order:
//!
//! | kind | shape |
//! |---|---|
//! | `private_key` | a `-----BEGIN ... PRIVATE KEY-----` block, to its END line or to the end of the text |
//! | `url_credentials` | the password in `scheme://user:password@host` |
//! | `bearer` | the credential after `Bearer` |
//! | `basic` | the credential after `Authorization: Basic` |
//! | `guard_token` | Guard's own `ogd_...` tokens |
//! | `aws_access_key` | `AKIA...`, `ASIA...` and the other AWS key-id prefixes |
//! | `gcp_api_key` | `AIza...` |
//! | `github_token` | `ghp_...`, `gho_...`, `ghu_...`, `ghs_...`, `ghr_...`, `github_pat_...` |
//! | `slack_token` | `xoxb-...` and the other `xox?-` tokens |
//! | `api_key` | `sk-...` and `sk_live_...`-style provider keys |
//! | `jwt` | three base64url parts starting `eyJ` (Kubernetes ServiceAccount tokens are JWTs) |
//! | `connection_string_key` | the value of `AccountKey=`, `SharedAccessKey=`, `SharedAccessSignature=`, `sig=` |
//! | `secret` | the value in `password=...`, `token: ...`, `api_key=...` and similar assignments |
//! | `high_entropy` | a run of 40 or more base64 characters mixing upper case, lower case and digits |
//!
//! In a JSON value, a member whose name looks like a secret (`password`, `token`, `api_key`, ...) has
//! every string and number under it replaced (`secret_field`). Strings longer than
//! [`MAX_STRING_BYTES`] are cut after redaction (API.md section 2 refuses such strings at admission; the
//! cut is a second line). Redaction is idempotent: redacting redacted text changes nothing.

use regex::{Captures, Regex};
use serde_json::Value;
use std::sync::LazyLock;

/// The longest string that is stored as written (API.md section 2, "any single string").
pub const MAX_STRING_BYTES: usize = 2048;

const MARKER_PREFIX: &str = "[REDACTED:";
const CUT_PREFIX: &str = "…[TRUNCATED:";

/// The replacement text for a kind.
pub fn marker(kind: &str) -> String {
    format!("{MARKER_PREFIX}{kind}]")
}

/// How a rule rewrites a match.
#[derive(Clone, Copy)]
enum Mode {
    /// Replace the whole match.
    Whole,
    /// Keep group 1, replace group 2, keep group 3 (if any).
    Group2,
    /// Replace the whole match only if it mixes upper case, lower case and digits.
    Entropy,
}

struct Rule {
    kind: &'static str,
    re: Regex,
    mode: Mode,
}

const SECRET_WORDS: &str = r"password|passwd|pwd|passphrase|secret|token|api[_\-]?key|access[_\-]?key|private[_\-]?key|credentials?|authorization";

const RULE_SOURCES: &[(&str, &str, Mode)] = &[
    (
        "private_key",
        r"(?s)-----BEGIN[A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----.*?(?:-----END[A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----|\z)",
        Mode::Whole,
    ),
    (
        "url_credentials",
        r"(?i)(\b[a-z][a-z0-9+.\-]*://[^\s/:@]*:)([^\s/@]+)(@)",
        Mode::Group2,
    ),
    (
        "bearer",
        r"(?i)(\bbearer\s+)([A-Za-z0-9\-._~+/]{8,}=*)()",
        Mode::Group2,
    ),
    (
        "basic",
        r#"(?i)(\bauthorization["']?\s*[:=]\s*["']?basic\s+)([A-Za-z0-9+/]+=*)()"#,
        Mode::Group2,
    ),
    ("guard_token", r"ogd_[A-Za-z0-9_\-]{4,}", Mode::Whole),
    (
        "aws_access_key",
        r"(?:AKIA|ASIA|ABIA|ACCA|AGPA|AIDA|AROA|AIPA|ANPA|ANVA|APKA|A3T[A-Z0-9])[A-Z0-9]{16}",
        Mode::Whole,
    ),
    ("gcp_api_key", r"AIza[0-9A-Za-z_\-]{35}", Mode::Whole),
    (
        "github_token",
        r"(?:gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,})",
        Mode::Whole,
    ),
    (
        "slack_token",
        r"xox[abposr]-[A-Za-z0-9\-]{10,}",
        Mode::Whole,
    ),
    (
        "api_key",
        r"(?:\bsk-[A-Za-z0-9_\-]{20,}|\b[sr]k_(?:live|test)_[A-Za-z0-9]{16,})",
        Mode::Whole,
    ),
    (
        "jwt",
        r"eyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}",
        Mode::Whole,
    ),
    (
        "connection_string_key",
        r"(?i)(\b(?:AccountKey|SharedAccessKey|SharedAccessSignature|sig)=)([^;\s&'\x22]+)()",
        Mode::Group2,
    ),
    // `secret` is built from SECRET_WORDS below.
    (
        "high_entropy",
        r"[A-Za-z0-9+/_\-]{40,}={0,2}",
        Mode::Entropy,
    ),
];

/// The compiled rules, or `None` if any pattern failed to compile; then every string is replaced whole
/// (fail closed) rather than stored unredacted.
static RULES: LazyLock<Option<Vec<Rule>>> = LazyLock::new(|| {
    let mut rules = Vec::new();
    for (kind, src, mode) in RULE_SOURCES {
        if *kind == "high_entropy" {
            // The secret assignment rule goes just before the entropy rule.
            let src = format!(
                r#"(?i)(\b[a-z0-9_.\-]*(?:{SECRET_WORDS})[a-z0-9_.\-]*["']?\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s"',;&]+)()"#
            );
            rules.push(Rule {
                kind: "secret",
                re: Regex::new(&src).ok()?,
                mode: Mode::Group2,
            });
        }
        rules.push(Rule {
            kind,
            re: Regex::new(src).ok()?,
            mode: *mode,
        });
    }
    Some(rules)
});

static SECRET_KEY: LazyLock<Option<Regex>> = LazyLock::new(|| {
    Regex::new(&format!(
        r"(?i)^[a-z0-9_.\-]*(?:{SECRET_WORDS})[a-z0-9_.\-]*$"
    ))
    .ok()
});

/// A replacement this module wrote, or the note of a cut: never redacted again (idempotence).
fn is_marker(s: &str) -> bool {
    let t = s.trim_matches(|c| c == '"' || c == '\'');
    t.starts_with(MARKER_PREFIX) || t.starts_with(CUT_PREFIX)
}

fn mixes_classes(s: &str) -> bool {
    s.bytes().any(|b| b.is_ascii_uppercase())
        && s.bytes().any(|b| b.is_ascii_lowercase())
        && s.bytes().any(|b| b.is_ascii_digit())
}

fn apply(rule: &Rule, text: &str) -> (String, bool) {
    let mut changed = false;
    let out = rule.re.replace_all(text, |c: &Captures<'_>| {
        let whole = c.get(0).map_or("", |m| m.as_str());
        match rule.mode {
            Mode::Whole => {
                changed = true;
                marker(rule.kind)
            }
            Mode::Entropy => {
                if mixes_classes(whole) {
                    changed = true;
                    marker(rule.kind)
                } else {
                    whole.to_string()
                }
            }
            Mode::Group2 => {
                let value = c.get(2).map_or("", |m| m.as_str());
                if value.is_empty() || is_marker(value) {
                    return whole.to_string();
                }
                changed = true;
                format!(
                    "{}{}{}",
                    c.get(1).map_or("", |m| m.as_str()),
                    marker(rule.kind),
                    c.get(3).map_or("", |m| m.as_str())
                )
            }
        }
    });
    (out.into_owned(), changed)
}

/// Cut `s` to at most [`MAX_STRING_BYTES`] at a character boundary, noting the original length.
fn cap(s: String) -> (String, bool) {
    if s.len() <= MAX_STRING_BYTES {
        return (s, false);
    }
    let total = s.len();
    let note = format!("{CUT_PREFIX}{total} bytes]");
    let mut end = MAX_STRING_BYTES.saturating_sub(note.len());
    while end > 0 && !s.is_char_boundary(end) {
        end -= 1;
    }
    (format!("{}{note}", &s[..end]), true)
}

/// Redact one string. Returns the new text and whether anything was replaced.
pub fn redact_str(s: &str) -> (String, bool) {
    let Some(rules) = RULES.as_ref() else {
        return (marker("redaction_unavailable"), true);
    };
    let mut text = s.to_string();
    let mut changed = false;
    for rule in rules {
        let (next, c) = apply(rule, &text);
        text = next;
        changed |= c;
    }
    let (text, cut) = cap(text);
    (text, changed || cut)
}

/// Redact every string inside a JSON value, member names included. Returns whether anything was
/// replaced.
///
/// Under a member whose name looks like a secret every string and number is replaced whole. A member
/// name that itself holds a credential is redacted like any string (a clash with another name gets a
/// `#2`, `#3`... suffix, so no member is lost).
pub fn redact_value(v: &mut Value) -> bool {
    match v {
        Value::String(s) => {
            let (out, changed) = redact_str(s);
            if changed {
                *s = out;
            }
            changed
        }
        Value::Array(items) => {
            let mut changed = false;
            for item in items {
                changed |= redact_value(item);
            }
            changed
        }
        Value::Object(map) => {
            let mut changed = false;
            if map.keys().any(|k| redact_str(k).1) {
                let old = std::mem::take(map);
                // The next suffix to try for each clashing name: the search goes on from where the
                // last one ended, so many names that redact to one marker cost one pass, not one
                // pass each.
                let mut next: std::collections::HashMap<String, usize> =
                    std::collections::HashMap::new();
                for (k, item) in old {
                    let (mut name, hit) = redact_str(&k);
                    changed |= hit;
                    if map.contains_key(&name) {
                        let base = name.clone();
                        let n = next.entry(base.clone()).or_insert(2);
                        while map.contains_key(&name) {
                            name = format!("{base}#{n}");
                            *n += 1;
                        }
                    }
                    map.insert(name, item);
                }
            }
            for (k, item) in map.iter_mut() {
                let secret_key = match SECRET_KEY.as_ref() {
                    Some(re) => re.is_match(k),
                    None => true,
                };
                changed |= if secret_key {
                    blank_scalars(item)
                } else {
                    redact_value(item)
                };
            }
            changed
        }
        Value::Null | Value::Bool(_) | Value::Number(_) => false,
    }
}

/// Replace every string and number in `v` with the `secret_field` marker.
fn blank_scalars(v: &mut Value) -> bool {
    match v {
        Value::String(s) if is_marker(s) => false,
        Value::String(_) | Value::Number(_) => {
            *v = Value::String(marker("secret_field"));
            true
        }
        Value::Array(items) => {
            let mut changed = false;
            for item in items {
                changed |= blank_scalars(item);
            }
            changed
        }
        Value::Object(map) => {
            let mut changed = false;
            for (_, item) in map.iter_mut() {
                changed |= blank_scalars(item);
            }
            changed
        }
        Value::Null | Value::Bool(_) => false,
    }
}

/// Redact the agent free text at each JSON Pointer (RFC 6901) of `body.data` that exists, and set
/// `body.redacted` when anything was replaced. The shell names the free-text fields of each record type
/// (`/request/reason`, `/request/evidence`, ...); typed fields are left alone.
pub fn redact_data_at(body: &mut crate::record::RecordBody, pointers: &[&str]) -> bool {
    let mut changed = false;
    for p in pointers {
        if let Some(v) = body.data.pointer_mut(p) {
            changed |= redact_value(v);
        }
    }
    if changed {
        body.redacted = true;
    }
    changed
}

#[cfg(test)]
mod tests {
    #![allow(clippy::unwrap_used)]
    use super::*;
    use proptest::prelude::*;
    use serde_json::json;

    fn red(s: &str) -> String {
        redact_str(s).0
    }

    #[test]
    fn credentials_in_member_names_are_redacted() {
        let mut v = serde_json::json!({
            "AKIAIOSFODNN7EXAMPLE": 1,
            "ghp_1234567890abcdefghijklmnopqrstuvwxyz": {"inner": "ok"},
            "plain": "x"
        });
        assert!(redact_value(&mut v));
        let text = v.to_string();
        assert!(!text.contains("AKIAIOSFODNN7EXAMPLE"), "{text}");
        assert!(!text.contains("ghp_1234567890"), "{text}");
        assert_eq!(v["plain"], "x");
        assert_eq!(v.as_object().unwrap().len(), 3, "no member is lost: {text}");
    }

    #[test]
    fn rules_compile() {
        assert!(RULES.is_some());
        assert!(SECRET_KEY.is_some());
    }

    #[test]
    fn bearer_tokens() {
        let (out, changed) = redact_str("curl -H 'Authorization: Bearer abcDEF123.456-xyz_~+/=='");
        assert!(changed);
        assert!(!out.contains("abcDEF123"), "{out}");
        assert!(out.contains("[REDACTED:bearer]"), "{out}");
        assert_eq!(red("bearer ZZZZZZZZZZ"), "bearer [REDACTED:bearer]");
    }

    #[test]
    fn basic_auth() {
        let out = red("Authorization: Basic dXNlcjpwYXNz");
        assert!(!out.contains("dXNlcjpwYXNz"), "{out}");
    }

    #[test]
    fn guard_tokens() {
        let t = "ogd_agent_MFRGGZDFMZTWQ2LKNNWG23TPOBYXE43UOV3HO6DZPI";
        let out = red(&format!("my token is {t}, please approve"));
        assert!(!out.contains("MFRGGZDF"), "{out}");
        assert!(out.contains("[REDACTED:"), "{out}");
        assert!(!red("ogd_op_abcdefgh").contains("abcdefgh"));
    }

    #[test]
    fn private_key_blocks() {
        let block = "-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA7\nabc\n-----END RSA PRIVATE KEY-----";
        let out = red(&format!("found key:\n{block}\nend"));
        assert_eq!(out, "found key:\n[REDACTED:private_key]\nend");
        // Unterminated (a pasted fragment): redacted to the end.
        let out = red("x -----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA");
        assert_eq!(out, "x [REDACTED:private_key]");
        let out =
            red("-----BEGIN PGP PRIVATE KEY BLOCK-----\nxx\n-----END PGP PRIVATE KEY BLOCK-----");
        assert_eq!(out, "[REDACTED:private_key]");
        // Escaped newlines, as in JSON pasted into text.
        let out = red(r"-----BEGIN PRIVATE KEY-----\nMIIE\n-----END PRIVATE KEY-----");
        assert_eq!(out, "[REDACTED:private_key]");
    }

    #[test]
    fn cloud_and_provider_keys() {
        for (s, secret) in [
            ("key AKIAIOSFODNN7EXAMPLE here", "AKIAIOSFODNN7EXAMPLE"),
            ("ASIAY34FZKBOKMUTVV7A", "ASIAY34FZKBOKMUTVV7A"),
            (
                "AIzaSyD-1234567890abcdefghijklmnopqrstu",
                "AIzaSyD-1234567890abcdefghijklmnopqrstu",
            ),
            (
                "ghp_1234567890abcdefghijklmnopqrstuvwxyz",
                "ghp_1234567890abcdefghijklmnopqrstuvwxyz",
            ),
            (
                "github_pat_11ABCDEFG0123456789_abcdefghijklmnop",
                "github_pat_11ABCDEFG0123456789_abcdefghijklmnop",
            ),
            ("xoxb-1234567890-abcdefghij", "xoxb-1234567890-abcdefghij"),
            (
                "use sk-proj-abcdefghijklmnopqrstuvwxyz012345",
                "abcdefghijklmnopqrstuvwxyz012345",
            ),
            (
                "sk_live_abcdefghijklmnop1234",
                "sk_live_abcdefghijklmnop1234",
            ),
            (
                "DefaultEndpointsProtocol=https;AccountName=x;AccountKey=abc+def/ghi==;EndpointSuffix=core",
                "abc+def/ghi==",
            ),
            (
                "https://x.blob.core.windows.net/c?sv=2020&sig=AbC%2Fdef123",
                "AbC%2Fdef123",
            ),
        ] {
            let (out, changed) = redact_str(s);
            assert!(changed, "{s}");
            assert!(!out.contains(secret), "{s} -> {out}");
        }
    }

    #[test]
    fn jwts() {
        let jwt = "eyJhbGciOiJSUzI1NiIsImtpZCI6IjEifQ.eyJzdWIiOiJzeXN0ZW06c2EifQ.c2lnbmF0dXJlc2lnbmF0dXJl";
        let out = red(&format!("token from the pod: {jwt}"));
        assert!(!out.contains("eyJzdWIi"), "{out}");
    }

    #[test]
    fn url_credentials() {
        let out = red("connect to postgres://app:hunter2@db.shop.svc:5432/orders");
        assert_eq!(
            out,
            "connect to postgres://app:[REDACTED:url_credentials]@db.shop.svc:5432/orders"
        );
    }

    #[test]
    fn secret_assignments() {
        for (s, secret) in [
            ("password=hunter2", "hunter2"),
            ("DB_PASSWORD: s3cr3t!", "s3cr3t!"),
            ("api_key = 'abc def'", "abc def"),
            (r#"{"client_secret": "xyz"}"#, "xyz"),
            ("--token=abc123", "abc123"),
            ("aws_secret_access_key=wJalrXUtnFEMI", "wJalrXUtnFEMI"),
        ] {
            let (out, changed) = redact_str(s);
            assert!(changed, "{s}");
            assert!(!out.contains(secret), "{s} -> {out}");
        }
    }

    #[test]
    fn high_entropy_runs() {
        let s = "aws secret wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY end";
        let out = red(s);
        assert!(!out.contains("wJalrXUtnFEMI"), "{out}");
        assert!(out.contains("[REDACTED:high_entropy]"), "{out}");
    }

    #[test]
    fn ordinary_text_is_left_alone() {
        for s in [
            "",
            "restart deployment web in namespace shop: p99 latency 2.3s above SLO for 10m",
            "the bearer token was rejected",
            "sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
            "uid 3f2a7c1e-8d4b-4e6a-9b1c-2d3e4f5a6b7c",
            "decision act_01JEKM3V7Q2H8ZP0T4W6XN9RDC trace-01JEKM3V7Q2H8ZP0T4W6XN9RDC",
            "sum(rate(http_requests_total{job=\"api\",code=~\"5..\"}[5m]))",
            "https://grafana.example.com/d/abc/shop?orgId=1&from=now-1h",
            "disk-pressure-alert-for-node-12345 task-0123456789abcdefghij",
            "Ünïcödé ✓ 😀",
        ] {
            assert_eq!(redact_str(s), (s.to_string(), false), "{s}");
        }
    }

    #[test]
    fn overlong_strings_are_cut_at_a_char_boundary() {
        let s = "é".repeat(3000); // 6000 bytes
        let (out, changed) = redact_str(&s);
        assert!(changed);
        assert!(out.len() <= MAX_STRING_BYTES, "{}", out.len());
        assert!(out.ends_with("[TRUNCATED:6000 bytes]"));
        let short = "a ".repeat(1024); // exactly 2048 bytes
        assert_eq!(redact_str(&short), (short.clone(), false));
    }

    #[test]
    fn values_are_redacted_recursively_and_keys_kept() {
        let mut v = json!({
            "reason": "token ogd_agent_ABCDEFGHIJKLMNOP leaked",
            "evidence": {"signals": [{"name": "errors", "value": 12, "query": "Bearer abcdefghijkl"}]},
            "params": {"args": ["--password", "hunter2", "--token=abc123"], "password": "p", "nested_token": {"a": [1, "b", true, null]}},
            "count": 3,
            "ok": true
        });
        assert!(redact_value(&mut v));
        let text = v.to_string();
        for leaked in ["ABCDEFGHIJKLMNOP", "abcdefghijkl", "abc123"] {
            assert!(!text.contains(leaked), "{leaked} in {text}");
        }
        assert_eq!(v["params"]["password"], json!("[REDACTED:secret_field]"));
        assert_eq!(
            v["params"]["nested_token"]["a"],
            json!([
                "[REDACTED:secret_field]",
                "[REDACTED:secret_field]",
                true,
                null
            ])
        );
        assert_eq!(v["evidence"]["signals"][0]["value"], json!(12));
        assert_eq!(v["count"], json!(3));
        // Not redacted: a flag value with no secret shape stays ("hunter2" after a separate flag).
        assert_eq!(v["params"]["args"][1], json!("hunter2"));
        // Idempotent.
        let before = v.clone();
        assert!(!redact_value(&mut v));
        assert_eq!(v, before);
    }

    #[test]
    fn plain_values_report_no_change() {
        let mut v =
            json!({"reason": "scale web to 3", "labels": {"agent": "ops-bot"}, "n": [1, 2]});
        let before = v.clone();
        assert!(!redact_value(&mut v));
        assert_eq!(v, before);
    }

    #[test]
    fn redact_data_at_sets_the_flag() {
        use crate::record::{RecordBody, RecordType};
        use crate::time::UnixMillis;
        let mut body = RecordBody::new(
            RecordType::RequestReceived,
            UnixMillis(0),
            json!({"request": {"reason": "Bearer abcdefghijklmnop", "target": {"name": "ogd_op_shouldstay"}}}),
        );
        assert!(redact_data_at(
            &mut body,
            &["/request/reason", "/request/missing"]
        ));
        assert!(body.redacted);
        assert_eq!(
            body.data["request"]["reason"],
            json!("Bearer [REDACTED:bearer]")
        );
        // Typed fields are not named and stay as they are.
        assert_eq!(
            body.data["request"]["target"]["name"],
            json!("ogd_op_shouldstay")
        );

        let mut clean = RecordBody::new(RecordType::Read, UnixMillis(0), json!({"reason": "fine"}));
        assert!(!redact_data_at(&mut clean, &["/reason"]));
        assert!(!clean.redacted);
    }

    fn arb_secret() -> impl Strategy<Value = (String, String)> {
        // (text to embed, the part that must not survive)
        prop_oneof![
            "[A-Za-z0-9]{8,40}".prop_map(|t| (format!("ogd_agent_{t}"), format!("ogd_agent_{t}"))),
            "[A-Z0-9]{16}".prop_map(|t| (format!("AKIA{t}"), format!("AKIA{t}"))),
            "[A-Za-z0-9]{12,40}".prop_map(|t| (format!("Bearer x{t}"), format!("x{t}"))),
            (
                "[A-Za-z0-9_]{10,20}",
                "[A-Za-z0-9_]{10,20}",
                "[A-Za-z0-9_]{10,20}"
            )
                .prop_map(|(a, b, c)| {
                    let j = format!("eyJ{a}.{b}.{c}");
                    (j.clone(), j)
                }),
            "[A-Za-z0-9+/]{20,60}".prop_map(|t| (
                format!("-----BEGIN EC PRIVATE KEY-----\n{t}\n-----END EC PRIVATE KEY-----"),
                t
            )),
            "[a-z0-9]{6,20}".prop_map(|t| (format!("password=Q{t}"), format!("Q{t}"))),
        ]
    }

    proptest! {
        #[test]
        fn embedded_secrets_never_survive(
            pre in "[a-zA-Z0-9 .,]{0,40}",
            (secret, core) in arb_secret(),
            post in "[a-zA-Z0-9 .,]{0,40}",
        ) {
            let text = format!("{pre} {secret} {post}");
            let (out, changed) = redact_str(&text);
            prop_assert!(changed);
            prop_assert!(!out.contains(&core), "{} -> {}", text, out);
        }

        #[test]
        fn redaction_is_idempotent(s in any::<String>(), (secret, _) in arb_secret()) {
            for input in [s.clone(), format!("{s} {secret} {s}")] {
                let (once, _) = redact_str(&input);
                let (twice, changed) = redact_str(&once);
                prop_assert_eq!(&twice, &once);
                prop_assert!(!changed);
            }
        }
    }
}
