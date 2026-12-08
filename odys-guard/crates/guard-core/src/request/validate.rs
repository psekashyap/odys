//! Request validation: the top-level schema of API.md section 16, the identity rules and limits of
//! section 2, and the classification of action, kind, params and evidence for the kernel.
//!
//! Outcomes, in this order:
//! 1. a wrong JSON type outside `params` and `evidence` is `invalid_json` (section 9: "wrong types");
//! 2. shape, unknown fields, sizes and names are `invalid_request`, with every problem;
//! 3. a well-formed `requester.id` that is not the authenticated principal is `requester_mismatch`;
//! 4. a known mutating action without `reason` is `invalid_request`;
//! 5. everything else is a [`ValidatedRequest`]; the kernel turns its classifications into decisions.

use super::strict::{child, string_limits};
use super::{
    ActionSel, EvidenceCheck, FieldProblem, RequestError, RequesterLabels, TargetSel,
    ValidatedRequest, evidence, is_dns_label, is_dns_subdomain, limits, params,
};
use crate::action::{ActionName, Target, TargetKind};
use crate::principal::Principal;
use serde_json::{Map, Value};

const TOP_LEVEL: [&str; 8] = [
    "action",
    "target",
    "params",
    "requester",
    "reason",
    "evidence",
    "decision_ref",
    "options",
];
const TARGET_FIELDS: [&str; 3] = ["namespace", "kind", "name"];
const REQUESTER_LABELS: [(&str, usize); 4] = [
    ("agent", 128),
    ("model", 128),
    ("session", 256),
    ("on_behalf_of", 256),
];

/// `^[a-z][a-z0-9_.]{0,63}$`
fn is_action_name(s: &str) -> bool {
    let b = s.as_bytes();
    !b.is_empty()
        && b.len() <= 64
        && b[0].is_ascii_lowercase()
        && b.iter()
            .all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || *c == b'_' || *c == b'.')
}

/// `^[A-Z][A-Za-z]{0,62}$`
fn is_kind(s: &str) -> bool {
    let b = s.as_bytes();
    !b.is_empty()
        && b.len() <= 63
        && b[0].is_ascii_uppercase()
        && b.iter().all(u8::is_ascii_alphabetic)
}

/// `^(agent:[a-z0-9][a-z0-9-]{0,62}|sa:[a-z0-9-]{1,63}:[a-z0-9.-]{1,253})$`
fn is_requester_id(s: &str) -> bool {
    let lower_digit = |c: u8| c.is_ascii_lowercase() || c.is_ascii_digit();
    if let Some(n) = s.strip_prefix("agent:") {
        let b = n.as_bytes();
        return !b.is_empty()
            && b.len() <= 63
            && lower_digit(b[0])
            && b.iter().all(|c| lower_digit(*c) || *c == b'-');
    }
    if let Some(rest) = s.strip_prefix("sa:") {
        let Some((ns, name)) = rest.split_once(':') else {
            return false;
        };
        return (1..=63).contains(&ns.len())
            && ns.bytes().all(|c| lower_digit(c) || c == b'-')
            && (1..=253).contains(&name.len())
            && name
                .bytes()
                .all(|c| lower_digit(c) || c == b'-' || c == b'.');
    }
    false
}

/// Problems found so far, split by the HTTP error they lead to.
#[derive(Default)]
struct Findings {
    /// Wrong JSON types: `invalid_json`.
    types: Vec<String>,
    /// Everything else that is a 400: `invalid_request`.
    problems: Vec<FieldProblem>,
}

impl Findings {
    fn wrong_type(&mut self, path: &str, expected: &str) {
        self.types.push(format!("{path}: expected {expected}"));
    }
    fn problem(&mut self, path: &str, text: impl Into<String>) {
        self.problems.push(FieldProblem::new(path, text));
    }

    /// An optional string member. `None` when absent or of the wrong type (recorded).
    fn opt_str<'v>(&mut self, m: &'v Map<String, Value>, path: &str, key: &str) -> Option<&'v str> {
        match m.get(key) {
            None => None,
            Some(Value::String(s)) => Some(s),
            Some(_) => {
                self.wrong_type(&child(path, key), "a string");
                None
            }
        }
    }

    /// A required string member.
    fn req_str<'v>(&mut self, m: &'v Map<String, Value>, path: &str, key: &str) -> Option<&'v str> {
        if !m.contains_key(key) {
            self.problem(&child(path, key), "required");
            return None;
        }
        self.opt_str(m, path, key)
    }

    fn unknown_keys(&mut self, m: &Map<String, Value>, path: &str, allowed: &[&str]) {
        for k in m.keys() {
            if !allowed.contains(&k.as_str()) {
                self.problem(&child(path, k), "unknown field");
            }
        }
    }
}

fn action(f: &mut Findings, body: &Map<String, Value>) -> Option<ActionSel> {
    let name = f.req_str(body, "", "action")?;
    if !is_action_name(name) {
        f.problem("/action", "must match ^[a-z][a-z0-9_.]{0,63}$");
        return None;
    }
    Some(match ActionName::parse(name) {
        Some(name) => ActionSel::Known { name },
        None => ActionSel::Unknown { name: name.into() },
    })
}

fn target(f: &mut Findings, body: &Map<String, Value>) -> Option<TargetSel> {
    const PATH: &str = "/target";
    let t = match body.get("target") {
        None => return Some(TargetSel::None),
        Some(Value::Object(t)) => t,
        Some(_) => {
            f.wrong_type(PATH, "an object");
            return None;
        }
    };
    f.unknown_keys(t, PATH, &TARGET_FIELDS);
    let before = f.problems.len() + f.types.len();
    let namespace = f.opt_str(t, PATH, "namespace");
    let kind = f.req_str(t, PATH, "kind");
    let name = f.req_str(t, PATH, "name");
    // Names are checked exactly as sent: no trimming, no case folding (API.md section 3).
    if namespace.is_some_and(|ns| !is_dns_label(ns)) {
        f.problem(
            "/target/namespace",
            "must be a DNS label (^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$)",
        );
    }
    if kind.is_some_and(|k| !is_kind(k)) {
        f.problem("/target/kind", "must match ^[A-Z][A-Za-z]{0,62}$");
    }
    if name.is_some_and(|n| !is_dns_subdomain(n)) {
        f.problem(
            "/target/name",
            "must be a DNS subdomain of at most 253 characters (^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$)",
        );
    }
    if f.problems.len() + f.types.len() != before {
        return None;
    }
    let (kind, name) = (kind?, name?);
    let namespace = namespace.map(str::to_owned);
    match TargetKind::parse(kind) {
        Some(kind) => {
            match (kind.is_namespaced(), &namespace) {
                (true, None) => {
                    f.problem("/target/namespace", format!("required for kind {kind}"));
                    return None;
                }
                (false, Some(_)) => {
                    f.problem(
                        "/target/namespace",
                        format!("must be omitted for kind {kind}"),
                    );
                    return None;
                }
                _ => {}
            }
            Some(TargetSel::Known {
                target: Target {
                    namespace,
                    kind,
                    name: name.into(),
                },
            })
        }
        None => Some(TargetSel::UnsupportedKind {
            namespace,
            kind: kind.into(),
            name: name.into(),
        }),
    }
}

/// The requester: its `id` (checked against the principal later) and the self-reported labels.
fn requester(f: &mut Findings, body: &Map<String, Value>) -> (Option<String>, RequesterLabels) {
    const PATH: &str = "/requester";
    let mut labels = RequesterLabels::default();
    let r = match body.get("requester") {
        None => {
            f.problem(PATH, "required");
            return (None, labels);
        }
        Some(Value::Object(r)) => r,
        Some(_) => {
            f.wrong_type(PATH, "an object");
            return (None, labels);
        }
    };
    let mut allowed = vec!["id"];
    allowed.extend(REQUESTER_LABELS.iter().map(|(k, _)| *k));
    f.unknown_keys(r, PATH, &allowed);
    let id = f.req_str(r, PATH, "id").and_then(|id| {
        if is_requester_id(id) {
            Some(id.to_owned())
        } else {
            f.problem(
                "/requester/id",
                "must be agent:<name> or sa:<namespace>:<name>",
            );
            None
        }
    });
    for (key, max) in REQUESTER_LABELS {
        let Some(s) = f.opt_str(r, PATH, key) else {
            continue;
        };
        if s.chars().count() > max {
            f.problem(&child(PATH, key), format!("longer than {max} characters"));
            continue;
        }
        let slot = match key {
            "agent" => &mut labels.agent,
            "model" => &mut labels.model,
            "session" => &mut labels.session,
            _ => &mut labels.on_behalf_of,
        };
        *slot = Some(s.to_owned());
    }
    (id, labels)
}

fn options(f: &mut Findings, body: &Map<String, Value>) -> bool {
    const PATH: &str = "/options";
    match body.get("options") {
        None => false,
        Some(Value::Object(o)) => {
            f.unknown_keys(o, PATH, &["dry_run"]);
            match o.get("dry_run") {
                None => false,
                Some(Value::Bool(b)) => *b,
                Some(_) => {
                    f.wrong_type("/options/dry_run", "a boolean");
                    false
                }
            }
        }
        Some(_) => {
            f.wrong_type(PATH, "an object");
            false
        }
    }
}

fn bounded_str(
    f: &mut Findings,
    body: &Map<String, Value>,
    key: &str,
    max_bytes: usize,
) -> Option<String> {
    let s = f.opt_str(body, "", key)?;
    if s.len() > max_bytes {
        f.problem(&child("", key), format!("longer than {max_bytes} bytes"));
        return None;
    }
    Some(s.to_owned())
}

pub(crate) fn validate(
    body: &Value,
    principal: &Principal,
) -> Result<ValidatedRequest, RequestError> {
    let Value::Object(top) = body else {
        return Err(RequestError::InvalidJson(
            "the body must be a JSON object".into(),
        ));
    };
    let mut f = Findings::default();
    f.unknown_keys(top, "", &TOP_LEVEL);
    string_limits(body, "", &mut f.problems);

    let action = action(&mut f, top);
    let target = target(&mut f, top);
    let (id, labels) = requester(&mut f, top);
    let reason = bounded_str(&mut f, top, "reason", limits::REASON_BYTES);
    let decision_ref = bounded_str(&mut f, top, "decision_ref", limits::REF_BYTES);
    let dry_run = options(&mut f, top);
    let raw_params = match top.get("params") {
        None => Some(Map::new()),
        Some(Value::Object(p)) => {
            // A fraction (or an integer past 2^53-1) has no canonical form: kept as its JSON text, so
            // the request can still be hashed, recorded and decided (a typed param refuses the string).
            let mut v = Value::Object(p.clone());
            guard_audit::canonical::stringify_unrepresentable(&mut v);
            match v {
                Value::Object(p) => Some(p),
                _ => None,
            }
        }
        Some(_) => {
            f.wrong_type("/params", "an object");
            None
        }
    };
    let evidence = match top.get("evidence") {
        None => Some(EvidenceCheck::Missing),
        Some(ev) => {
            let size = evidence::size_problems(ev);
            if size.is_empty() {
                Some(evidence::classify(ev))
            } else {
                f.problems.extend(size);
                None
            }
        }
    };
    // `target` is required for every known action except `list_pending` (API.md section 16).
    if let (Some(ActionSel::Known { name }), Some(TargetSel::None)) = (&action, &target)
        && *name != ActionName::ListPending
    {
        f.problem("/target", format!("required for {name}"));
    }

    if !f.types.is_empty() {
        return Err(RequestError::InvalidJson(f.types.join("; ")));
    }
    if !f.problems.is_empty() {
        dedup(&mut f.problems);
        return Err(RequestError::Invalid(f.problems));
    }
    let (Some(action), Some(target), Some(id), Some(raw_params), Some(evidence)) =
        (action, target, id, raw_params, evidence)
    else {
        // Every `None` above recorded a problem; fail closed if one did not.
        return Err(RequestError::Invalid(vec![FieldProblem::new(
            "",
            "could not be read",
        )]));
    };

    // The authenticated principal is the requester; the body only has to agree with it.
    if id != principal.to_string() {
        return Err(RequestError::RequesterMismatch);
    }

    if let ActionSel::Known { name } = &action
        && name.is_mutating()
        && reason.is_none()
    {
        return Err(RequestError::Invalid(vec![FieldProblem::new(
            "/reason",
            format!("required for the mutating action {name}"),
        )]));
    }

    let params = match &action {
        ActionSel::Known { name } => params::validate(*name, &raw_params),
        ActionSel::Unknown { .. } => Err(vec![FieldProblem::new(
            "/params",
            "not interpreted: the action is unknown",
        )]),
    };

    Ok(ValidatedRequest {
        principal: principal.clone(),
        action,
        target,
        params,
        raw_params: Value::Object(raw_params),
        labels,
        reason,
        evidence,
        decision_ref,
        dry_run,
    })
}

/// One problem per field and text (the generic string limit and a field's own limit can coincide).
fn dedup(problems: &mut Vec<FieldProblem>) {
    let mut seen = std::collections::BTreeSet::new();
    problems.retain(|p| seen.insert((p.field.clone(), p.problem.clone())));
}
