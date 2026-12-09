//! Evidence (API.md section 7, the evidence subschema of section 16). Evidence is the agent's claim and
//! is never trusted: this module only checks its shape. The section 2 size limits are HTTP errors;
//! every other violation is a decision (`evidence_missing`, `evidence_invalid`).

use super::strict::{agent_member, child};
use super::{Evidence, EvidenceCheck, FieldProblem, Signal, SignalType, SignalValue, limits};
use guard_audit::UnixMillis;
use regex::Regex;
use serde_json::{Map, Value};
use std::sync::LazyLock;

const TIMESTAMP_MAX: usize = 35;
const NAME_MAX: usize = 128;
const SOURCE_MAX: usize = 128;
const UNIT_MAX: usize = 32;
const VALUE_MAX: usize = 64;
const TEXT_MAX: usize = 2048;

struct Patterns {
    timestamp: Regex,
    decimal: Regex,
    uri: Regex,
}

/// `None` only if a pattern failed to compile; every check then fails closed.
static PATTERNS: LazyLock<Option<Patterns>> = LazyLock::new(|| {
    Some(Patterns {
        timestamp: Regex::new(
            r"^[0-9]{4}-[0-9]{2}-[0-9]{2}[Tt][0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?([Zz]|[+-][0-9]{2}:[0-9]{2})$",
        )
        .ok()?,
        decimal: Regex::new(r"^-?[0-9]+(\.[0-9]+)?$").ok()?,
        uri: Regex::new(r"^[A-Za-z][A-Za-z0-9+.\-]*:[^\s\p{Cc}]+$").ok()?,
    })
});

fn matches(f: impl Fn(&Patterns) -> &Regex, s: &str) -> bool {
    PATTERNS.as_ref().is_some_and(|p| f(p).is_match(s))
}

/// An RFC 3339 date-time (JSON Schema `format: date-time`), at most 35 characters.
pub(crate) fn parse_timestamp(s: &str) -> Option<UnixMillis> {
    if s.len() > TIMESTAMP_MAX || !matches(|p| &p.timestamp, s) {
        return None;
    }
    UnixMillis::parse_rfc3339(&s.to_ascii_uppercase()).ok()
}

fn signal_type(s: &str) -> Option<SignalType> {
    Some(match s {
        "pods_crashlooping" => SignalType::PodsCrashlooping,
        "pods_not_ready" => SignalType::PodsNotReady,
        "pod_oom_killed" => SignalType::PodOomKilled,
        "deployment_unavailable" => SignalType::DeploymentUnavailable,
        "rollout_stalled" => SignalType::RolloutStalled,
        "node_not_ready" => SignalType::NodeNotReady,
        "node_pressure" => SignalType::NodePressure,
        "db_connections_saturated" => SignalType::DbConnectionsSaturated,
        "opaque" => SignalType::Opaque,
        _ => return None,
    })
}

/// The most problems of one evidence object that are kept (and recorded).
const MAX_PROBLEMS: usize = 32;

struct Checker {
    problems: Vec<FieldProblem>,
}

impl Checker {
    /// At most [`MAX_PROBLEMS`] are kept, then one line that says the list was cut: evidence is the
    /// agent's, and one problem per element of a long array would be recorded as many times the
    /// request.
    fn problem(&mut self, path: &str, text: impl Into<String>) {
        match self.problems.len() {
            n if n < MAX_PROBLEMS => self.problems.push(FieldProblem::new(path, text)),
            MAX_PROBLEMS => self.problems.push(FieldProblem::new(
                "/evidence",
                format!("more than {MAX_PROBLEMS} problems; the rest is not listed"),
            )),
            _ => {}
        }
    }

    fn unknown_keys(&mut self, m: &Map<String, Value>, path: &str, allowed: &[&str]) {
        for k in m.keys() {
            if !allowed.contains(&k.as_str()) {
                self.problem(&agent_member(path, k), "unknown field");
            }
        }
    }

    fn timestamp(&mut self, m: &Map<String, Value>, path: &str, key: &str) -> Option<UnixMillis> {
        let p = child(path, key);
        match m.get(key) {
            None => {
                self.problem(&p, "required");
                None
            }
            Some(Value::String(s)) => {
                let t = parse_timestamp(s);
                if t.is_none() {
                    self.problem(&p, "must be an RFC 3339 date-time");
                }
                t
            }
            Some(_) => {
                self.problem(&p, "must be an RFC 3339 date-time string");
                None
            }
        }
    }

    /// An optional string of at most `max` characters. `Err` when present and wrong.
    fn text(
        &mut self,
        m: &Map<String, Value>,
        path: &str,
        key: &str,
        max: usize,
    ) -> Result<Option<String>, ()> {
        let p = child(path, key);
        match m.get(key) {
            None => Ok(None),
            Some(Value::String(s)) if s.chars().count() <= max => Ok(Some(s.clone())),
            Some(Value::String(_)) => {
                self.problem(&p, format!("longer than {max} characters"));
                Err(())
            }
            Some(_) => {
                self.problem(&p, "must be a string");
                Err(())
            }
        }
    }

    fn value(&mut self, v: &Value, path: &str, opaque: bool) -> Option<SignalValue> {
        match v {
            Value::Number(n) => {
                if let Some(i) = n.as_i64() {
                    Some(SignalValue::Int(i))
                } else if n.is_f64() && opaque {
                    Some(SignalValue::Text(n.to_string()))
                } else if n.is_f64() {
                    self.problem(
                        path,
                        "a number with a fraction is accepted on opaque signals only; send a decimal string",
                    );
                    None
                } else {
                    self.problem(path, "integer out of range; send a decimal string");
                    None
                }
            }
            Value::String(s) if s.chars().count() > VALUE_MAX => {
                self.problem(path, format!("longer than {VALUE_MAX} characters"));
                None
            }
            Value::String(s) if matches(|p| &p.decimal, s) => Some(SignalValue::Text(s.clone())),
            Value::String(_) => {
                self.problem(
                    path,
                    "must be an integer or a decimal string such as \"0.41\"",
                );
                None
            }
            _ => {
                self.problem(path, "must be an integer or a decimal string");
                None
            }
        }
    }

    fn signal(&mut self, v: &Value, path: &str) -> Option<Signal> {
        let Value::Object(m) = v else {
            self.problem(path, "must be an object");
            return None;
        };
        let before = self.problems.len();
        self.unknown_keys(
            m,
            path,
            &[
                "type",
                "name",
                "source",
                "observed_at",
                "value",
                "unit",
                "query",
            ],
        );
        let ty = match m.get("type") {
            None => {
                self.problem(&child(path, "type"), "required");
                None
            }
            Some(Value::String(s)) => {
                let t = signal_type(s);
                if t.is_none() {
                    self.problem(&child(path, "type"), "not a known signal type or opaque");
                }
                t
            }
            Some(_) => {
                self.problem(&child(path, "type"), "must be a string");
                None
            }
        };
        let opaque = ty == Some(SignalType::Opaque);
        let name = self.text(m, path, "name", NAME_MAX);
        if opaque && matches!(name, Ok(None)) {
            self.problem(&child(path, "name"), "required on an opaque signal");
        }
        let source = self.text(m, path, "source", SOURCE_MAX);
        if matches!(source, Ok(None)) {
            self.problem(&child(path, "source"), "required");
        }
        let observed_at = self.timestamp(m, path, "observed_at");
        let value = m
            .get("value")
            .map(|v| self.value(v, &child(path, "value"), opaque));
        let unit = self.text(m, path, "unit", UNIT_MAX);
        let query = self.text(m, path, "query", TEXT_MAX);
        if self.problems.len() != before {
            return None;
        }
        Some(Signal {
            ty: ty?,
            name: name.ok()?,
            source: source.ok()??,
            observed_at: observed_at?,
            value: match value {
                None => None,
                Some(v) => Some(v?),
            },
            unit: unit.ok()?,
            query: query.ok()?,
        })
    }

    fn links(&mut self, v: &Value, path: &str) -> Vec<String> {
        let Value::Array(a) = v else {
            self.problem(path, "must be an array of URLs");
            return Vec::new();
        };
        if a.len() > limits::MAX_LINKS {
            self.problem(path, format!("more than {} links", limits::MAX_LINKS));
        }
        let mut out = Vec::new();
        for (i, l) in a.iter().enumerate() {
            let p = format!("{path}/{i}");
            match l {
                Value::String(s) if s.chars().count() > TEXT_MAX => {
                    self.problem(&p, format!("longer than {TEXT_MAX} characters"))
                }
                Value::String(s) if matches(|p| &p.uri, s) => out.push(s.clone()),
                Value::String(_) => self.problem(&p, "must be an absolute URI"),
                _ => self.problem(&p, "must be a string"),
            }
        }
        out
    }
}

/// The section 2 limits on evidence (serialised size, signal count): HTTP 400 problems.
pub(crate) fn size_problems(v: &Value) -> Vec<FieldProblem> {
    let mut out = Vec::new();
    let size = serde_json::to_string(v).map_or(usize::MAX, |s| s.len());
    if size > limits::EVIDENCE_BYTES {
        out.push(FieldProblem::new(
            "/evidence",
            format!("larger than {} bytes serialised", limits::EVIDENCE_BYTES),
        ));
    }
    if let Some(Value::Array(a)) = v.get("signals")
        && a.len() > limits::MAX_SIGNALS
    {
        out.push(FieldProblem::new(
            "/evidence/signals",
            format!("more than {} signals", limits::MAX_SIGNALS),
        ));
    }
    out
}

/// Classify evidence that is present (the caller handles an absent field as `Missing`).
pub(crate) fn classify(v: &Value) -> EvidenceCheck {
    const PATH: &str = "/evidence";
    let mut c = Checker {
        problems: Vec::new(),
    };
    let Value::Object(m) = v else {
        c.problem(PATH, "must be an object");
        return EvidenceCheck::Invalid {
            problems: c.problems,
        };
    };
    c.unknown_keys(m, PATH, &["observed_at", "signals", "summary", "links"]);
    let observed_at = c.timestamp(m, PATH, "observed_at");
    let mut empty = false;
    let mut signals = Vec::new();
    match m.get("signals") {
        None => c.problem(&child(PATH, "signals"), "required"),
        Some(Value::Array(a)) => {
            empty = a.is_empty();
            for (i, s) in a.iter().enumerate() {
                if let Some(sig) = c.signal(s, &format!("{PATH}/signals/{i}")) {
                    signals.push(sig);
                }
            }
        }
        Some(_) => c.problem(&child(PATH, "signals"), "must be an array"),
    }
    let summary = c.text(m, PATH, "summary", TEXT_MAX);
    let links = m
        .get("links")
        .map(|l| c.links(l, &child(PATH, "links")))
        .unwrap_or_default();
    if !c.problems.is_empty() {
        return EvidenceCheck::Invalid {
            problems: c.problems,
        };
    }
    match (observed_at, summary) {
        // An otherwise well-formed evidence object with no signal says nothing: `evidence_missing`.
        _ if empty => EvidenceCheck::Missing,
        (Some(observed_at), Ok(summary)) => EvidenceCheck::Valid {
            evidence: Evidence {
                observed_at,
                signals,
                summary,
                links,
            },
        },
        // Unreachable when no problem was recorded; fail closed all the same.
        _ => EvidenceCheck::Invalid {
            problems: vec![FieldProblem::new(PATH, "could not be read")],
        },
    }
}
