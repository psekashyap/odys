//! Terminal output. Everything printed that came from the server passes through [`sanitize`], so
//! agent text (already redacted and stripped by the server) cannot move the cursor, recolour the
//! screen, reverse text or hide characters even if the server let something through.

use guard_core::resource::ActionResource;
use guard_server::api::{ApprovalCard, GuardStatus};
use serde_json::Value;

/// Bidirectional controls and invisible formatting characters.
fn is_hidden_format(c: char) -> bool {
    matches!(c,
        '\u{061C}' | '\u{200B}'..='\u{200F}' | '\u{202A}'..='\u{202E}' | '\u{2060}'..='\u{2064}'
        | '\u{2066}'..='\u{2069}' | '\u{FEFF}' | '\u{FFF9}'..='\u{FFFB}')
}

/// Replace control characters (C0, DEL, C1, which includes ESC and so every ANSI sequence),
/// bidirectional overrides and zero-width characters with a visible `\u{…}` escape. Newlines and tabs
/// are kept when `keep_newlines` is set.
pub fn sanitize_text(s: &str, keep_newlines: bool) -> String {
    let mut out = String::with_capacity(s.len());
    for c in s.chars() {
        if keep_newlines && (c == '\n' || c == '\t') {
            out.push(c);
        } else if c.is_control() || is_hidden_format(c) {
            out.push_str(&format!("\\u{{{:04X}}}", c as u32));
        } else {
            out.push(c);
        }
    }
    out
}

/// A multi-line block from the server, safe for a terminal.
pub fn sanitize(s: &str) -> String {
    sanitize_text(s, true)
}

/// Pretty JSON, safe for a terminal and still valid JSON: the characters [`sanitize`] escapes can
/// only stand inside strings here (serde_json already escapes C0), so they become `\uXXXX`.
pub fn json_block(v: &Value) -> String {
    let pretty = serde_json::to_string_pretty(v).unwrap_or_else(|_| "null".into());
    let mut out = String::with_capacity(pretty.len());
    for c in pretty.chars() {
        if c != '\n' && (c.is_control() || is_hidden_format(c)) {
            out.push_str(&format!("\\u{:04x}", c as u32));
        } else {
            out.push(c);
        }
    }
    out
}

/// The one-line summary of an action: `STATUS code: message [id]`.
pub fn status_line(r: &ActionResource) -> String {
    sanitize_text(&guard_server::mcp::status_line(r), false)
}

/// What `guard show` and `guard approve` print: Guard's verified block apart from the agent's claims.
pub fn card(c: &ApprovalCard) -> String {
    let r = &c.resource;
    let mut out = String::new();
    out.push_str(&format!(
        "Action {}  {}  status {}\n",
        r.id,
        r.action,
        r.status.as_str()
    ));
    out.push_str(&format!(
        "Requested by {}  at {}\n",
        r.requester.id, r.created_at
    ));
    out.push_str(&format!("Action hash  {}\n", r.action_hash));
    if let Some(a) = &r.approval {
        out.push_str(&format!("Approval expires at {}\n", a.expires_at));
    }
    out.push_str("\n=== Verified by Guard (from Guard's own record) ===\n");
    out.push_str(&json_block(&c.verified));
    out.push('\n');
    out.push_str("\n=== Live gates now ===\n");
    if c.live_gates.is_empty() {
        out.push_str("none would refuse right now\n");
    }
    for g in &c.live_gates {
        out.push_str(&format!(
            "would be blocked now by {}: {}\n",
            g.code.as_str(),
            g.message
        ));
    }
    out.push_str("\n=== Claimed by the agent (untrusted; not verified; never executed) ===\n");
    out.push_str(&json_block(&c.claimed));
    out.push('\n');
    sanitize(&out)
}

/// One line per pending request.
pub fn pending_line(c: &ApprovalCard) -> String {
    let r = &c.resource;
    let target = r
        .target
        .as_ref()
        .map(|t| {
            let ns = t["namespace"]
                .as_str()
                .map(|n| format!("{n}/"))
                .unwrap_or_default();
            format!(
                "{ns}{}/{}",
                t["kind"].as_str().unwrap_or("?"),
                t["name"].as_str().unwrap_or("?")
            )
        })
        .unwrap_or_else(|| "-".into());
    let gates: Vec<String> = c.live_gates.iter().map(|g| g.code.as_str()).collect();
    sanitize_text(
        &format!(
            "{}  {}  {}  {}  {}{}",
            r.id,
            r.action,
            target,
            r.requester.id,
            short_hash(&r.action_hash),
            if gates.is_empty() {
                String::new()
            } else {
                format!("  would be blocked now by {}", gates.join(", "))
            }
        ),
        false,
    )
}

/// `sha256:` and the first 12 hex digits.
pub fn short_hash(h: &str) -> String {
    let hex = h.strip_prefix("sha256:").unwrap_or(h);
    format!("sha256:{}", hex.chars().take(12).collect::<String>())
}

/// `guard status` and the answers of stop, resume, freeze and unfreeze.
pub fn guard_status(s: &GuardStatus) -> String {
    let mut out = String::new();
    let ready = match (&s.recovery_mode, s.ready) {
        (Some(m), _) => format!("RECOVERY MODE: {m}"),
        (None, true) => "ready".into(),
        (None, false) => "not ready".into(),
    };
    out.push_str(&format!("guard: {ready}\n"));
    out.push_str(&format!(
        "STOP: {}{}\n",
        if s.stop { "ENGAGED" } else { "off" },
        s.stop_configmap
            .as_ref()
            .map(|c| format!(" (ConfigMap {c})"))
            .unwrap_or_default()
    ));
    out.push_str(&format!(
        "freeze: {}\n",
        s.freeze_until
            .as_ref()
            .map(|u| format!("until {u}"))
            .unwrap_or_else(|| "none".into())
    ));
    out.push_str(&format!("mode: {}\n", s.mode));
    out.push_str(&format!(
        "admission policies: {}{}\n",
        if s.admission_validation_actions.is_empty() {
            "unknown".to_string()
        } else {
            s.admission_validation_actions.join(",")
        },
        if s.admission_observing_only {
            " (observing only: they reject nothing)"
        } else {
            ""
        }
    ));
    out.push_str(&format!(
        "audit head: {}  anchor: {}\n",
        s.head
            .as_ref()
            .map(ToString::to_string)
            .unwrap_or_else(|| "none".into()),
        s.anchor
    ));
    out.push_str(&format!("pending approvals: {}\n", s.pending));
    out.push_str(&format!("policy: {}\n", s.policy_sha256));
    sanitize(&out)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn json_block_is_terminal_safe_and_still_json() {
        let v = serde_json::json!({"reason": "ok \u{202E}evil\u{202C} \u{1b}[2J \u{85}"});
        let out = json_block(&v);
        assert!(
            !out.chars()
                .any(|c| c.is_control() && c != '\n' || is_hidden_format(c))
        );
        let back: Value = serde_json::from_str(&out).expect("valid JSON");
        assert_eq!(back, v);
    }

    #[test]
    fn escapes_terminal_tricks() {
        let s = "ok\u{1b}[2J\u{202E}evil\u{200B}\u{9b}31m\r\nnext";
        let out = sanitize(s);
        assert!(!out.contains('\u{1b}'));
        assert!(!out.contains('\u{202E}'));
        assert!(!out.contains('\u{200B}'));
        assert!(!out.contains('\u{9b}'));
        assert!(!out.contains('\r'));
        assert!(out.contains("\\u{001B}[2J"));
        assert!(out.contains("\\u{202E}evil"));
        assert!(out.ends_with("\nnext"));
        assert_eq!(sanitize_text("a\nb", false), "a\\u{000A}b");
    }
}
