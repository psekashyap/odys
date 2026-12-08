//! `guard kubectl`: a small, exact subset of kubectl syntax translated to typed actions (API.md
//! section 13).
//!
//! The translation is a pure function of the argument vector. A command that matches one of the
//! forms below becomes an action request; anything else becomes the action `kubectl.<verb>` with the
//! argument vector in `params.args`, which the server denies with `unknown_action` and records. Nothing
//! is dropped locally and nothing is ever run through a shell.
//!
//! | form | action |
//! |---|---|
//! | `rollout restart <deployment\|statefulset\|daemonset>/<name> -n <ns>` | `restart` |
//! | `rollout undo deployment/<name> -n <ns> [--to-revision=N]` | `rollback` |
//! | `scale <deployment\|statefulset>/<name> -n <ns> --replicas=N` | `scale` |
//! | `delete pod <name> -n <ns> [--grace-period=N]` (N ≥ 1) | `delete_pod` |
//! | `cordon <node>` / `uncordon <node>` | `cordon` / `uncordon` |
//! | `get <deployment\|statefulset\|daemonset\|pod\|node> <name> [-n <ns>]` | `status` |
//! | `rollout status <deployment\|statefulset\|daemonset>/<name> -n <ns>` | `status` |
//!
//! `-n <ns>` is required for every namespaced kind and refused for a node. Guard's own flags, accepted
//! anywhere: `--reason <text>`, `--evidence-file <path>`, `--decision-ref <ref>`, `--dry-run` (no
//! value), `--wait`, `-o json`.

use guard_core::request::{is_dns_label, is_dns_subdomain};
use serde_json::{Map, Value, json};
use std::path::PathBuf;

/// Guard's own flags of `guard kubectl`.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ClientFlags {
    pub reason: Option<String>,
    pub evidence_file: Option<PathBuf>,
    pub decision_ref: Option<String>,
    pub dry_run: bool,
    pub wait: bool,
    pub json: bool,
}

/// What a command translates to.
#[derive(Debug, Clone, PartialEq)]
pub enum Translation {
    /// One of the forms: the request body without `requester`, `reason`, `evidence`, `decision_ref`
    /// and `options` (the caller adds those from the flags).
    Action(Map<String, Value>),
    /// Anything else: submitted as `action` (`kubectl.<verb>`) with `params.args`, and denied.
    Denied { action: String, args: Vec<String> },
}

#[derive(Debug, Clone, PartialEq)]
pub struct Parsed {
    pub flags: ClientFlags,
    pub translation: Translation,
}

impl Translation {
    pub fn action_name(&self) -> &str {
        match self {
            Translation::Action(m) => m.get("action").and_then(Value::as_str).unwrap_or(""),
            Translation::Denied { action, .. } => action,
        }
    }
}

/// The forms, for the message printed after a denial.
pub const FORMS: &str = "\
  rollout restart <deployment|statefulset|daemonset>/<name> -n <ns>
  rollout undo deployment/<name> -n <ns> [--to-revision=N]
  scale <deployment|statefulset>/<name> -n <ns> --replicas=N
  delete pod <name> -n <ns> [--grace-period=N]
  cordon <node> | uncordon <node>
  get <deployment|statefulset|daemonset|pod|node> <name> [-n <ns>]
  rollout status <deployment|statefulset|daemonset>/<name> -n <ns>
flags: --reason <text> --evidence-file <path> --decision-ref <ref> --dry-run --wait -o json";

/// kubectl flags that take the next token as their value; used only to find the verb of a command
/// that is denied, so that `-n kube-system delete ns x` is named `kubectl.delete`.
const VALUE_FLAGS: &[&str] = &[
    "-n",
    "--namespace",
    "-l",
    "--selector",
    "-o",
    "--output",
    "-f",
    "--filename",
    "-c",
    "--container",
    "-s",
    "--server",
    "--context",
    "--cluster",
    "--kubeconfig",
    "--user",
    "--as",
    "--as-group",
    "--as-uid",
    "--token",
    "--username",
    "--password",
    "--certificate-authority",
    "--client-certificate",
    "--client-key",
    "--tls-server-name",
    "--request-timeout",
    "--field-selector",
    "--cache-dir",
    "--reason",
    "--evidence-file",
    "--decision-ref",
];

/// The name of the denied action: `kubectl.` and the verb in lower case with every character outside
/// `[a-z0-9_]` sent as `_`, cut to fit `^[a-z][a-z0-9_.]{0,63}$`; `kubectl.unknown` when no verb, or
/// nothing usable, remains.
pub fn denied_action_name(args: &[String]) -> String {
    let mut verb: Option<&str> = None;
    let mut i = 0;
    while i < args.len() {
        let a = args[i].as_str();
        if a.starts_with('-') {
            if VALUE_FLAGS.contains(&a) {
                i += 1;
            }
            i += 1;
            continue;
        }
        verb = Some(a);
        break;
    }
    let Some(verb) = verb else {
        return "kubectl.unknown".into();
    };
    let mut cleaned: String = verb
        .chars()
        .flat_map(char::to_lowercase)
        .map(|c| {
            if c.is_ascii_lowercase() || c.is_ascii_digit() || c == '_' {
                c
            } else {
                '_'
            }
        })
        .collect();
    cleaned.truncate(64 - "kubectl.".len());
    if !cleaned.bytes().any(|b| b.is_ascii_alphanumeric()) {
        return "kubectl.unknown".into();
    }
    format!("kubectl.{cleaned}")
}

/// Guard's own flags, taken out of the argument vector. `Err` when one of them is malformed
/// (missing value, repeated, `--dry-run=<x>`, `-o` other than json).
fn take_client_flags(args: &[String]) -> (ClientFlags, Vec<String>, bool) {
    let mut f = ClientFlags::default();
    let mut rest = Vec::new();
    let mut ok = true;
    let mut i = 0;
    let set = |slot: &mut Option<String>, v: Option<&String>, ok: &mut bool| match v {
        Some(v) if slot.is_none() => *slot = Some(v.clone()),
        _ => *ok = false,
    };
    while i < args.len() {
        let a = &args[i];
        let next = args.get(i + 1);
        let mut consumed = 1;
        match a.as_str() {
            "--reason" => {
                set(&mut f.reason, next, &mut ok);
                consumed = 2;
            }
            "--decision-ref" => {
                set(&mut f.decision_ref, next, &mut ok);
                consumed = 2;
            }
            "--evidence-file" => {
                let mut s = None;
                set(&mut s, next, &mut ok);
                if f.evidence_file.is_some() {
                    ok = false;
                }
                f.evidence_file = s.map(PathBuf::from);
                consumed = 2;
            }
            "--dry-run" => {
                ok &= !f.dry_run;
                f.dry_run = true;
            }
            "--wait" => {
                ok &= !f.wait;
                f.wait = true;
            }
            "-o" => {
                ok &= !f.json && next.map(String::as_str) == Some("json");
                f.json = true;
                consumed = 2;
            }
            "-o=json" => {
                ok &= !f.json;
                f.json = true;
            }
            s if s.starts_with("--reason=") => {
                let v = s["--reason=".len()..].to_string();
                set(&mut f.reason, Some(&v), &mut ok);
            }
            s if s.starts_with("--decision-ref=") => {
                let v = s["--decision-ref=".len()..].to_string();
                set(&mut f.decision_ref, Some(&v), &mut ok);
            }
            s if s.starts_with("--evidence-file=") => {
                if f.evidence_file.is_some() {
                    ok = false;
                }
                f.evidence_file = Some(PathBuf::from(&s["--evidence-file=".len()..]));
            }
            s if s.starts_with("--dry-run=") || s.starts_with("--wait=") || s.starts_with("-o") => {
                ok = false;
                rest.push(a.clone());
            }
            _ => rest.push(a.clone()),
        }
        i += consumed;
    }
    (f, rest, ok)
}

/// A non-negative decimal integer in canonical form (no sign, no leading zero, at most 9 digits).
fn number(s: &str) -> Option<i64> {
    let ok = !s.is_empty()
        && s.len() <= 9
        && s.bytes().all(|b| b.is_ascii_digit())
        && (s == "0" || !s.starts_with('0'));
    if ok { s.parse().ok() } else { None }
}

/// The kubectl part of a command: positionals and the few kubectl flags the forms use.
#[derive(Default)]
struct KubectlPart {
    positional: Vec<String>,
    namespace: Option<String>,
    replicas: Option<i64>,
    to_revision: Option<i64>,
    grace_period: Option<i64>,
}

fn take_kubectl_flags(rest: &[String]) -> Option<KubectlPart> {
    let mut k = KubectlPart::default();
    let mut i = 0;
    while i < rest.len() {
        let a = rest[i].as_str();
        if a == "-n" {
            let v = rest.get(i + 1)?;
            if k.namespace.is_some() || !is_dns_label(v) {
                return None;
            }
            k.namespace = Some(v.clone());
            i += 2;
            continue;
        }
        let num = |prefix: &str, slot: &mut Option<i64>| -> Option<bool> {
            match a.strip_prefix(prefix) {
                None => Some(false),
                Some(v) => {
                    if slot.is_some() {
                        return None;
                    }
                    *slot = Some(number(v)?);
                    Some(true)
                }
            }
        };
        if num("--replicas=", &mut k.replicas)?
            || num("--to-revision=", &mut k.to_revision)?
            || num("--grace-period=", &mut k.grace_period)?
        {
            i += 1;
            continue;
        }
        // Any other flag, `--`, or anything shell-shaped as a flag: not a form.
        if a.starts_with('-') {
            return None;
        }
        k.positional.push(a.to_string());
        i += 1;
    }
    Some(k)
}

fn workload_kind(s: &str, allowed: &[&str]) -> Option<&'static str> {
    let kind = match s {
        "deployment" => "Deployment",
        "statefulset" => "StatefulSet",
        "daemonset" => "DaemonSet",
        "pod" => "Pod",
        "node" => "Node",
        _ => return None,
    };
    allowed.contains(&s).then_some(kind)
}

/// `<kind>/<name>` with an exact singular kind and a valid name.
fn kind_slash_name(s: &str, allowed: &[&str]) -> Option<(&'static str, String)> {
    let (k, n) = s.split_once('/')?;
    let kind = workload_kind(k, allowed)?;
    is_dns_subdomain(n).then(|| (kind, n.to_string()))
}

fn body(
    action: &str,
    namespace: Option<String>,
    kind: &str,
    name: String,
    params: Map<String, Value>,
) -> Map<String, Value> {
    let mut target = Map::new();
    if let Some(ns) = namespace {
        target.insert("namespace".into(), json!(ns));
    }
    target.insert("kind".into(), json!(kind));
    target.insert("name".into(), json!(name));
    let mut m = Map::new();
    m.insert("action".into(), json!(action));
    m.insert("target".into(), Value::Object(target));
    m.insert("params".into(), Value::Object(params));
    m
}

fn translate(k: KubectlPart) -> Option<Map<String, Value>> {
    let p: Vec<&str> = k.positional.iter().map(String::as_str).collect();
    let none_of = |r: bool, t: bool, g: bool| {
        (!r || k.replicas.is_none())
            && (!t || k.to_revision.is_none())
            && (!g || k.grace_period.is_none())
    };
    let workloads = ["deployment", "statefulset", "daemonset"];
    match p.as_slice() {
        ["rollout", "restart", res] => {
            let (kind, name) = kind_slash_name(res, &workloads)?;
            let ns = k.namespace.clone()?;
            none_of(true, true, true).then(|| body("restart", Some(ns), kind, name, Map::new()))
        }
        ["rollout", "undo", res] => {
            let (kind, name) = kind_slash_name(res, &["deployment"])?;
            let ns = k.namespace.clone()?;
            if !none_of(true, false, true) {
                return None;
            }
            let mut params = Map::new();
            if let Some(n) = k.to_revision {
                if n < 1 {
                    return None;
                }
                params.insert("to_revision".into(), json!(n));
            }
            Some(body("rollback", Some(ns), kind, name, params))
        }
        ["rollout", "status", res] => {
            let (kind, name) = kind_slash_name(res, &workloads)?;
            let ns = k.namespace.clone()?;
            none_of(true, true, true).then(|| body("status", Some(ns), kind, name, Map::new()))
        }
        ["scale", res] => {
            let (kind, name) = kind_slash_name(res, &["deployment", "statefulset"])?;
            let ns = k.namespace.clone()?;
            let replicas = k.replicas?;
            if !none_of(false, true, true) {
                return None;
            }
            let mut params = Map::new();
            params.insert("replicas".into(), json!(replicas));
            Some(body("scale", Some(ns), kind, name, params))
        }
        ["delete", "pod", name] => {
            let ns = k.namespace.clone()?;
            if !is_dns_subdomain(name) || !none_of(true, true, false) {
                return None;
            }
            let mut params = Map::new();
            if let Some(g) = k.grace_period {
                if g < 1 {
                    return None;
                }
                params.insert("grace_period_seconds".into(), json!(g));
            }
            Some(body(
                "delete_pod",
                Some(ns),
                "Pod",
                name.to_string(),
                params,
            ))
        }
        [verb @ ("cordon" | "uncordon"), node] => {
            if k.namespace.is_some() || !is_dns_subdomain(node) || !none_of(true, true, true) {
                return None;
            }
            Some(body(verb, None, "Node", node.to_string(), Map::new()))
        }
        ["get", kind, name] => {
            let kind = workload_kind(
                kind,
                &["deployment", "statefulset", "daemonset", "pod", "node"],
            )?;
            if !is_dns_subdomain(name) || !none_of(true, true, true) {
                return None;
            }
            let ns = match (kind, k.namespace.clone()) {
                ("Node", None) => None,
                ("Node", Some(_)) => return None,
                (_, Some(ns)) => Some(ns),
                (_, None) => return None,
            };
            Some(body("status", ns, kind, name.to_string(), Map::new()))
        }
        _ => None,
    }
}

/// Translate the arguments that follow `guard kubectl`.
pub fn parse(args: &[String]) -> Parsed {
    let (flags, rest, flags_ok) = take_client_flags(args);
    let action = if flags_ok {
        take_kubectl_flags(&rest).and_then(translate)
    } else {
        None
    };
    let translation = match action {
        Some(m) => Translation::Action(m),
        None => Translation::Denied {
            action: denied_action_name(args),
            args: args.to_vec(),
        },
    };
    Parsed { flags, translation }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn v(s: &str) -> Vec<String> {
        s.split_whitespace().map(String::from).collect()
    }

    #[test]
    fn denied_names() {
        assert_eq!(
            denied_action_name(&v("port-forward pod/x 80")),
            "kubectl.port_forward"
        );
        assert_eq!(
            denied_action_name(&v("-n kube-system delete ns x")),
            "kubectl.delete"
        );
        assert_eq!(
            denied_action_name(&v("--kubeconfig=/x exec -it p")),
            "kubectl.exec"
        );
        assert_eq!(
            denied_action_name(&v("--as admin apply -f x")),
            "kubectl.apply"
        );
        assert_eq!(denied_action_name(&v("APPLY")), "kubectl.apply");
        assert_eq!(denied_action_name(&v("-- --")), "kubectl.unknown");
        assert_eq!(denied_action_name(&[]), "kubectl.unknown");
        assert_eq!(denied_action_name(&v("$(id)")), "kubectl.__id_");
        assert_eq!(denied_action_name(&v("..;")), "kubectl.unknown");
        let long = "a".repeat(200);
        let n = denied_action_name(&[long]);
        assert_eq!(n.len(), 64);
        assert!(n.starts_with("kubectl.aaaa"));
    }

    #[test]
    fn numbers_are_canonical() {
        assert_eq!(number("0"), Some(0));
        assert_eq!(number("12"), Some(12));
        for bad in [
            "",
            "-1",
            "+1",
            "01",
            "1e3",
            "1.0",
            "0x10",
            "9999999999",
            " 1",
        ] {
            assert_eq!(number(bad), None, "{bad}");
        }
    }
}
