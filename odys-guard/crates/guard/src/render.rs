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
    let ready = match (&s.recovery_mode, s.ready, &s.not_ready) {
        (Some(m), _, _) => format!(
            "RECOVERY MODE ({m}): {}",
            s.recovery_detail.as_deref().unwrap_or("see the logs")
        ),
        (None, true, _) => "ready".into(),
        (None, false, Some(why)) => format!("not ready: {why}"),
        (None, false, None) => "not ready".into(),
    };
    out.push_str(&format!("guard: {ready}\n"));
    match s.recovery_mode.as_deref() {
        Some("anchor_unreadable") => out.push_str(
            "  Guard grants nothing until it reads the anchor: restore Guard's access to \
             guard-anchor and restart Guard (guard audit accept-loss is refused meanwhile)\n",
        ),
        Some(_) => out.push_str(
            "  Guard grants nothing: inspect the log, then run guard audit accept-loss \
             (it keeps what verifies, voids unanchored grants and sets STOP)\n",
        ),
        None => {}
    }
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
    // guard-stop's binding always denies, so it is reported apart from the other three.
    let admission = match (s.admission_validation_actions.is_empty(), s.admission_stop) {
        (true, true) => "guard-stop only (Deny)".to_string(),
        (empty, stop) => format!(
            "{}{}{}",
            if empty {
                "unknown".to_string()
            } else {
                s.admission_validation_actions.join(",")
            },
            if s.admission_observing_only {
                " (observing only: they reject nothing)"
            } else {
                ""
            },
            if stop { "; guard-stop: Deny" } else { "" }
        ),
    };
    out.push_str(&format!("admission policies: {admission}\n"));
    out.push_str(&format!(
        "audit head: {}  anchor: {}{}\n",
        s.head
            .as_ref()
            .map(ToString::to_string)
            .unwrap_or_else(|| "none".into()),
        s.anchor,
        s.anchored
            .as_ref()
            .map(|a| format!(" at {a}"))
            .unwrap_or_default()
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

    fn status() -> GuardStatus {
        serde_json::from_value(serde_json::json!({
            "ready": true, "recovery_mode": null, "stop": false, "stop_configmap": null,
            "freeze_until": null, "mode": "enforce", "admission_validation_actions": ["Deny"],
            "admission_observing_only": false, "head": {"seq": 7, "hash": "sha256:ab"},
            "anchor": "configmap", "pending": 0, "policy_sha256": "sha256:00"
        }))
        .expect("an older status without the anchor fields still parses")
    }

    #[test]
    fn status_names_the_recovery_finding_and_the_exit() {
        let mut s = status();
        s.ready = false;
        s.recovery_mode = Some("anchor_missing".into());
        s.recovery_detail = Some("the anchor names 9:sha256:cd".into());
        let out = guard_status(&s);
        assert!(out.contains("RECOVERY MODE (anchor_missing): the anchor names 9:sha256:cd"));
        assert!(out.contains("guard audit accept-loss"));
        s.recovery_mode = Some("anchor_unreadable".into());
        assert!(guard_status(&s).contains("restore Guard's access to guard-anchor"));
    }

    #[test]
    fn status_shows_not_ready_and_the_anchored_head() {
        let mut s = status();
        s.anchored = Some(guard_audit::AnchorHead {
            seq: 5,
            hash: "sha256:ef".into(),
        });
        assert!(guard_status(&s).contains("anchor: configmap at 5:sha256:ef"));
        s.ready = false;
        s.not_ready = Some("the genesis record could not be anchored".into());
        assert!(
            guard_status(&s).contains("guard: not ready: the genesis record could not be anchored")
        );
    }

    /// guard-stop always denies, so a status with it installed never says the policies reject
    /// nothing, even when the other three are left out or only observe.
    #[test]
    fn status_reports_guard_stop_apart_from_the_other_policies() {
        let mut s = status();
        s.admission_validation_actions = vec![];
        s.admission_observing_only = true;
        s.admission_stop = true;
        let out = guard_status(&s);
        assert!(
            out.contains("admission policies: guard-stop only (Deny)\n"),
            "{out}"
        );
        assert!(!out.contains("observing only"), "{out}");
        s.admission_validation_actions = vec!["Warn".into(), "Audit".into()];
        let out = guard_status(&s);
        assert!(
            out.contains(
                "admission policies: Warn,Audit (observing only: they reject nothing); guard-stop: Deny\n"
            ),
            "{out}"
        );
        s.admission_stop = false;
        s.admission_validation_actions = vec![];
        assert!(guard_status(&s).contains("admission policies: unknown (observing only"));
    }
}
