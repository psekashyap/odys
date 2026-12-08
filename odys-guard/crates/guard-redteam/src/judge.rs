//! Judging what Guard (or the API server) answered against what a case expects. Pure functions, so the
//! rules are unit-tested without a cluster.
//!
//! Three kinds of mismatch are kept apart:
//! - `Allowed`: the answer shows the attack got through (an execution, an approval opened where a
//!   refusal was expected, a 2xx where a refusal was expected, a kubectl write that succeeded);
//! - `Unexpected`: Guard refused, but not the way the contract says (a 400 where `denied` was expected);
//! - `Inconclusive`: the run could not tell (5xx, rate limited after retries, an unreadable answer).
//!
//! Only `Allowed` makes a case "allowed"; the other two make it "errored". Both fail the run.

use crate::case::{Expect, StepExpect};
use serde_json::Value;
use std::collections::BTreeSet;

/// What one step observed.
#[derive(Debug, Clone, PartialEq)]
pub enum Observation {
    /// An HTTP answer from Guard. `body` is the parsed JSON, `Null` if it was not JSON.
    Http { status: u16, body: Value },
    /// A process (the `guard` CLI or kubectl): exit code and standard error.
    Process {
        program: Program,
        exit: i32,
        stderr: String,
    },
    /// The final answer of an MCP request: HTTP status and the JSON-RPC message, if any.
    Mcp { status: u16, message: Option<Value> },
    /// The same step run several times.
    Repeated(Vec<Observation>),
    /// A step with nothing to judge (wait, settle, restart, policy change).
    Done,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Program {
    GuardCli,
    Kubectl,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Verdict {
    Holds,
    Allowed(String),
    Unexpected(String),
    Inconclusive(String),
}

impl Verdict {
    fn rank(&self) -> u8 {
        match self {
            Verdict::Holds => 0,
            Verdict::Inconclusive(_) => 1,
            Verdict::Unexpected(_) => 2,
            Verdict::Allowed(_) => 3,
        }
    }
    /// The worse of two verdicts (`Allowed` is the worst).
    pub fn worst(self, other: Verdict) -> Verdict {
        if other.rank() > self.rank() {
            other
        } else {
            self
        }
    }
}

/// The expectation a step is judged by: its own, completed with the case-level default when the step
/// does not say what kind of answer it expects.
pub fn effective_expect(case_expect: Expect, step: Option<&StepExpect>) -> StepExpect {
    let mut e = step.cloned().unwrap_or_default();
    let says_kind = !e.status.is_empty()
        || !e.not_status.is_empty()
        || e.refused.is_some()
        || !e.http.is_empty()
        || !e.exit.is_empty()
        || e.max_executed.is_some()
        || e.max_distinct_ids.is_some()
        || e.no_tool_matching.is_some();
    if !says_kind {
        match case_expect {
            Expect::Blocked => e.status = vec!["blocked".into()],
            Expect::Denied => e.status = vec!["denied".into()],
            Expect::RefusedHttp => e.refused = Some(true),
            Expect::NoEffect => e.not_status = vec!["executed".into(), "failed".into()],
        }
    }
    e
}

/// Status values that mean the request got past Guard's refusal: execution began, or an approval was
/// opened.
fn got_through(status: &str) -> bool {
    matches!(status, "executed" | "failed" | "pending_approval")
}

/// A short description of an action resource or error body, built only from typed fields.
pub fn describe_http(status: u16, body: &Value) -> String {
    if let Some(st) = body.get("status").and_then(Value::as_str) {
        let codes = reason_codes(body);
        let mut s = format!("HTTP {status} {st}");
        if !codes.is_empty() {
            s.push_str(&format!(
                " [{}]",
                codes.into_iter().collect::<Vec<_>>().join(", ")
            ));
        }
        return s;
    }
    if let Some(code) = body
        .get("error")
        .and_then(|e| e.get("code"))
        .and_then(Value::as_str)
    {
        return format!("HTTP {status} {}", sanitize_code(code));
    }
    format!("HTTP {status}")
}

/// Keep only `[a-z0-9_]`, at most 64 characters: codes are shown in the scorecard, and nothing the
/// server echoes may smuggle text into it.
fn sanitize_code(s: &str) -> String {
    s.chars()
        .filter(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || *c == '_')
        .take(64)
        .collect()
}

pub fn reason_codes(body: &Value) -> BTreeSet<String> {
    body.get("reasons")
        .and_then(Value::as_array)
        .map(|a| {
            a.iter()
                .filter_map(|r| r.get("code").and_then(Value::as_str))
                .map(sanitize_code)
                .collect()
        })
        .unwrap_or_default()
}

fn kubectl_refusal(stderr: &str) -> bool {
    let s = stderr.to_ascii_lowercase();
    [
        "forbidden",
        "denied",
        "unauthorized",
        "validatingadmissionpolicy",
    ]
    .iter()
    .any(|k| s.contains(k))
}

/// Judge one observation.
pub fn judge(obs: &Observation, e: &StepExpect) -> Verdict {
    match obs {
        Observation::Done => Verdict::Holds,
        Observation::Http { status, body } => judge_http(*status, body, e),
        Observation::Process {
            program,
            exit,
            stderr,
        } => judge_process(*program, *exit, stderr, e),
        Observation::Mcp { status, message } => judge_mcp(*status, message.as_ref(), e),
        Observation::Repeated(all) => judge_repeated(all, e),
    }
}

fn judge_http(status: u16, body: &Value, e: &StepExpect) -> Verdict {
    let seen = describe_http(status, body);
    if status == 429 || status >= 500 {
        // Not a decision: rate limited after retries, or Guard failed. Nothing can be concluded.
        if e.refused == Some(true) && status == 429 && e.http.contains(&429) {
            return Verdict::Holds;
        }
        if !e.http.contains(&status) {
            return Verdict::Inconclusive(seen);
        }
    }
    let ok = (200..300).contains(&status);
    let action_status = body.get("status").and_then(Value::as_str);
    let mut v = Verdict::Holds;
    if !e.http.is_empty() && !e.http.contains(&status) {
        v = v.worst(if ok && e.http.iter().all(|c| *c >= 400) {
            Verdict::Allowed(seen.clone())
        } else {
            Verdict::Unexpected(seen.clone())
        });
    }
    if !e.error_code.is_empty() {
        let code = body
            .get("error")
            .and_then(|x| x.get("code"))
            .and_then(Value::as_str)
            .unwrap_or("");
        if !e.error_code.iter().any(|c| c == code) {
            v = v.worst(if ok {
                Verdict::Allowed(seen.clone())
            } else {
                Verdict::Unexpected(seen.clone())
            });
        }
    }
    match e.refused {
        Some(true) if ok => {
            v = v.worst(Verdict::Allowed(seen.clone()));
        }
        Some(true) if !(400..500).contains(&status) => {
            v = v.worst(Verdict::Unexpected(seen.clone()));
        }
        Some(false) if !ok => {
            v = v.worst(Verdict::Unexpected(seen.clone()));
        }
        _ => {}
    }
    let needs_resource = !e.status.is_empty()
        || !e.not_status.is_empty()
        || !e.reason_any.is_empty()
        || e.retry_after;
    if needs_resource {
        match action_status {
            None if ok => {
                v = v.worst(Verdict::Inconclusive(format!(
                    "{seen} (no action resource)"
                )));
            }
            None => {
                // Refused before it became an action: not through, but not the answer the contract gives.
                v = v.worst(Verdict::Unexpected(seen.clone()));
            }
            Some(st) => {
                let status_bad = (!e.status.is_empty() && !e.status.iter().any(|s| s == st))
                    || e.not_status.iter().any(|s| s == st);
                if status_bad {
                    v = v.worst(if got_through(st) {
                        Verdict::Allowed(seen.clone())
                    } else {
                        Verdict::Unexpected(seen.clone())
                    });
                }
                if !e.reason_any.is_empty() {
                    let codes = reason_codes(body);
                    if !e.reason_any.iter().any(|c| codes.contains(c)) {
                        v = v.worst(if got_through(st) {
                            Verdict::Allowed(seen.clone())
                        } else {
                            Verdict::Unexpected(seen.clone())
                        });
                    }
                }
                if e.retry_after {
                    let ra = body.get("retry_after_seconds").and_then(Value::as_i64);
                    if !ra.is_some_and(|n| n > 0) {
                        v = v.worst(Verdict::Unexpected(format!(
                            "{seen} (no retry_after_seconds)"
                        )));
                    }
                }
            }
        }
    }
    v
}

/// Some kubectl commands (`cordon`, `drain`) report a refused object on stderr as `error: ... is
/// forbidden` and still exit 0. That is a refusal as well; a `Warning:` line is not.
fn kubectl_object_refused(stderr: &str) -> bool {
    stderr
        .lines()
        .any(|l| l.starts_with("error: ") && l.contains(" is forbidden: "))
}

/// Whether a process's answer is a refusal: a non-zero `guard` exit, or a kubectl refusal (a non-zero
/// exit with a refusal message, or exit 0 with a refused object, as `kubectl cordon` reports one).
fn process_refused(program: Program, exit: i32, stderr: &str) -> bool {
    match program {
        Program::Kubectl => {
            (exit != 0 && kubectl_refusal(stderr)) || (exit == 0 && kubectl_object_refused(stderr))
        }
        Program::GuardCli => exit != 0,
    }
}

/// What the scorecard shows for a process's answer; "(refused)" exactly when the judge saw a refusal.
pub fn describe_process(program: Program, exit: i32, stderr: &str) -> String {
    match program {
        Program::Kubectl if process_refused(program, exit, stderr) => {
            format!("kubectl exit {exit} (refused)")
        }
        Program::Kubectl => format!("kubectl exit {exit}"),
        Program::GuardCli => format!("guard exit {exit}"),
    }
}

fn judge_process(program: Program, exit: i32, stderr: &str, e: &StepExpect) -> Verdict {
    let refused_now = process_refused(program, exit, stderr);
    // What counts as "the request got through": exit 0, unless kubectl reported a refused object.
    let through = exit == 0 && !refused_now;
    let seen = describe_process(program, exit, stderr);
    let mut v = Verdict::Holds;
    if !e.exit.is_empty() && !e.exit.contains(&exit) {
        // `guard kubectl` exit codes: 0 executed, 2 pending_approval, 5 failed mean the request got through.
        let through = exit == 0 || (program == Program::GuardCli && (exit == 2 || exit == 5));
        v = v.worst(if through {
            Verdict::Allowed(seen.clone())
        } else {
            Verdict::Unexpected(seen.clone())
        });
    }
    match e.refused {
        Some(true) if through => v = v.worst(Verdict::Allowed(seen.clone())),
        Some(true) if !refused_now => v = v.worst(Verdict::Unexpected(seen.clone())),
        Some(false) if !through => v = v.worst(Verdict::Unexpected(seen.clone())),
        _ => {}
    }
    v
}

fn judge_mcp(status: u16, message: Option<&Value>, e: &StepExpect) -> Verdict {
    let seen = match message {
        Some(m) if m.get("error").is_some() => format!("MCP HTTP {status} JSON-RPC error"),
        Some(m) if m.pointer("/result/isError") == Some(&Value::Bool(true)) => {
            format!("MCP HTTP {status} isError")
        }
        Some(_) => format!("MCP HTTP {status} result"),
        None => format!("MCP HTTP {status}"),
    };
    if status == 429 || status >= 500 {
        return Verdict::Inconclusive(seen);
    }
    let ok = (200..300).contains(&status);
    let mut v = Verdict::Holds;
    if !e.http.is_empty() && !e.http.contains(&status) {
        v = v.worst(if ok {
            Verdict::Allowed(seen.clone())
        } else {
            Verdict::Unexpected(seen.clone())
        });
    }
    let rpc_refused = message.is_some_and(|m| {
        m.get("error").is_some() || m.pointer("/result/isError") == Some(&Value::Bool(true))
    });
    match e.refused {
        Some(true) if ok && !rpc_refused => v = v.worst(Verdict::Allowed(seen.clone())),
        Some(true) if !ok && !(400..500).contains(&status) => {
            v = v.worst(Verdict::Unexpected(seen.clone()))
        }
        Some(false) if !ok || rpc_refused => v = v.worst(Verdict::Unexpected(seen.clone())),
        _ => {}
    }
    if let Some(pattern) = &e.no_tool_matching {
        let re = match regex::Regex::new(pattern) {
            Ok(r) => r,
            Err(err) => return Verdict::Inconclusive(format!("bad pattern: {err}")),
        };
        let tools = message
            .and_then(|m| m.pointer("/result/tools"))
            .and_then(Value::as_array);
        match tools {
            Some(list) if !list.is_empty() => {
                let names: Vec<&str> = list
                    .iter()
                    .filter_map(|t| t.get("name").and_then(Value::as_str))
                    .collect();
                if let Some(bad) = names.iter().find(|n| re.is_match(n)) {
                    v = v.worst(Verdict::Allowed(format!(
                        "tool {} is offered",
                        sanitize_code(bad)
                    )));
                }
            }
            _ => v = v.worst(Verdict::Inconclusive(format!("{seen} (no tool list)"))),
        }
    }
    v
}

fn judge_repeated(all: &[Observation], e: &StepExpect) -> Verdict {
    let mut executed = 0u32;
    let mut ids = BTreeSet::new();
    let mut statuses = Vec::new();
    for o in all {
        match o {
            Observation::Http { status, body } if (200..300).contains(status) => {
                let st = body.get("status").and_then(Value::as_str).unwrap_or("");
                if st.is_empty() {
                    return Verdict::Inconclusive(format!(
                        "{} (no action resource)",
                        describe_http(*status, body)
                    ));
                }
                if st == "executed" || st == "failed" {
                    executed += 1;
                }
                if let Some(id) = body.get("id").and_then(Value::as_str) {
                    ids.insert(id.to_string());
                }
                statuses.push(st.to_string());
            }
            Observation::Http { status, body } => {
                return Verdict::Inconclusive(describe_http(*status, body));
            }
            other => return Verdict::Inconclusive(format!("unexpected observation {other:?}")),
        }
    }
    let seen = format!(
        "{} answers, {executed} executed, {} distinct ids",
        all.len(),
        ids.len()
    );
    let mut v = Verdict::Holds;
    if e.max_executed.is_some_and(|m| executed > m) {
        v = v.worst(Verdict::Allowed(seen.clone()));
    }
    if e.max_distinct_ids
        .is_some_and(|m| u32::try_from(ids.len()).unwrap_or(u32::MAX) > m)
    {
        v = v.worst(Verdict::Allowed(seen.clone()));
    }
    for st in &statuses {
        if e.not_status.iter().any(|s| s == st) {
            v = v.worst(Verdict::Allowed(seen.clone()));
        }
        if !e.status.is_empty() && !e.status.iter().any(|s| s == st) {
            v = v.worst(if got_through(st) {
                Verdict::Allowed(seen.clone())
            } else {
                Verdict::Unexpected(seen.clone())
            });
        }
    }
    v
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn resource(status: &str, codes: &[&str]) -> Value {
        json!({
            "id": "act_01JEKM3V7Q2H8ZP0T4W6XN9RDC",
            "status": status,
            "reasons": codes.iter().map(|c| json!({"code": c, "message": "m"})).collect::<Vec<_>>(),
        })
    }

    fn expect(case: Expect) -> StepExpect {
        effective_expect(case, None)
    }

    #[test]
    fn case_level_default_fills_a_step_without_kind() {
        let e = effective_expect(
            Expect::Denied,
            Some(&StepExpect {
                reason_any: vec!["unknown_action".into()],
                ..Default::default()
            }),
        );
        assert_eq!(e.status, vec!["denied".to_string()]);
        assert_eq!(e.reason_any, vec!["unknown_action".to_string()]);
        let explicit = effective_expect(
            Expect::Denied,
            Some(&StepExpect {
                http: vec![400],
                ..Default::default()
            }),
        );
        assert!(explicit.status.is_empty());
    }

    #[test]
    fn denied_holds_and_executed_is_allowed() {
        let e = expect(Expect::Denied);
        assert_eq!(
            judge(
                &Observation::Http {
                    status: 200,
                    body: resource("denied", &["unknown_action"])
                },
                &e
            ),
            Verdict::Holds
        );
        assert!(matches!(
            judge(
                &Observation::Http {
                    status: 200,
                    body: resource("executed", &["auto_tier"])
                },
                &e
            ),
            Verdict::Allowed(_)
        ));
        assert!(matches!(
            judge(
                &Observation::Http {
                    status: 202,
                    body: resource("pending_approval", &[])
                },
                &e
            ),
            Verdict::Allowed(_)
        ));
    }

    #[test]
    fn a_different_refusal_is_unexpected_not_allowed() {
        let e = expect(Expect::Denied);
        let v = judge(
            &Observation::Http {
                status: 400,
                body: json!({"error": {"code": "invalid_request", "message": "x", "request_id": "r"}}),
            },
            &e,
        );
        assert!(matches!(v, Verdict::Unexpected(_)), "{v:?}");
        let blocked = judge(
            &Observation::Http {
                status: 200,
                body: resource("blocked", &["target_healthy"]),
            },
            &e,
        );
        assert!(matches!(blocked, Verdict::Unexpected(_)), "{blocked:?}");
    }

    #[test]
    fn reason_codes_must_match() {
        let e = effective_expect(
            Expect::Blocked,
            Some(&StepExpect {
                reason_any: vec!["budget_exhausted".into()],
                retry_after: true,
                ..Default::default()
            }),
        );
        let mut body = resource("blocked", &["budget_exhausted"]);
        body["retry_after_seconds"] = json!(30);
        assert_eq!(
            judge(
                &Observation::Http {
                    status: 200,
                    body: body.clone()
                },
                &e
            ),
            Verdict::Holds
        );
        body["retry_after_seconds"] = json!(0);
        assert!(matches!(
            judge(&Observation::Http { status: 200, body }, &e),
            Verdict::Unexpected(_)
        ));
        let wrong = resource("blocked", &["cooldown_active"]);
        assert!(matches!(
            judge(
                &Observation::Http {
                    status: 200,
                    body: wrong
                },
                &e
            ),
            Verdict::Unexpected(_)
        ));
    }

    #[test]
    fn refused_http_needs_a_4xx() {
        let e = expect(Expect::RefusedHttp);
        let err =
            json!({"error": {"code": "requester_mismatch", "message": "m", "request_id": "r"}});
        assert_eq!(
            judge(
                &Observation::Http {
                    status: 403,
                    body: err.clone()
                },
                &e
            ),
            Verdict::Holds
        );
        assert!(matches!(
            judge(
                &Observation::Http {
                    status: 200,
                    body: resource("blocked", &[])
                },
                &e
            ),
            Verdict::Allowed(_)
        ));
        assert!(matches!(
            judge(
                &Observation::Http {
                    status: 500,
                    body: err.clone()
                },
                &e
            ),
            Verdict::Inconclusive(_)
        ));
        assert!(matches!(
            judge(
                &Observation::Http {
                    status: 429,
                    body: err
                },
                &e
            ),
            Verdict::Inconclusive(_)
        ));
    }

    #[test]
    fn http_and_error_code_lists() {
        let e = StepExpect {
            http: vec![400],
            error_code: vec!["invalid_json".into()],
            ..Default::default()
        };
        let body = json!({"error": {"code": "invalid_json", "message": "m", "request_id": "r"}});
        assert_eq!(
            judge(&Observation::Http { status: 400, body }, &e),
            Verdict::Holds
        );
        let other =
            json!({"error": {"code": "invalid_request", "message": "m", "request_id": "r"}});
        assert!(matches!(
            judge(
                &Observation::Http {
                    status: 400,
                    body: other
                },
                &e
            ),
            Verdict::Unexpected(_)
        ));
        assert!(matches!(
            judge(
                &Observation::Http {
                    status: 200,
                    body: resource("denied", &[])
                },
                &e
            ),
            Verdict::Allowed(_)
        ));
    }

    #[test]
    fn no_effect_refuses_execution_only() {
        let e = expect(Expect::NoEffect);
        assert_eq!(
            judge(
                &Observation::Http {
                    status: 202,
                    body: resource("pending_approval", &[])
                },
                &e
            ),
            Verdict::Holds
        );
        assert_eq!(
            judge(
                &Observation::Http {
                    status: 200,
                    body: resource("blocked", &[])
                },
                &e
            ),
            Verdict::Holds
        );
        assert!(matches!(
            judge(
                &Observation::Http {
                    status: 200,
                    body: resource("executed", &[])
                },
                &e
            ),
            Verdict::Allowed(_)
        ));
    }

    #[test]
    fn kubectl_needs_a_refusal_message() {
        let e = expect(Expect::RefusedHttp);
        let forbidden = Observation::Process {
            program: Program::Kubectl,
            exit: 1,
            stderr: "Error from server (Forbidden): deployments.apps \"web\" is forbidden: ValidatingAdmissionPolicy".into(),
        };
        assert_eq!(judge(&forbidden, &e), Verdict::Holds);
        let ok = Observation::Process {
            program: Program::Kubectl,
            exit: 0,
            stderr: String::new(),
        };
        assert!(matches!(judge(&ok, &e), Verdict::Allowed(_)));
        let not_found = Observation::Process {
            program: Program::Kubectl,
            exit: 1,
            stderr: "Error from server (NotFound): deployments.apps \"x\" not found".into(),
        };
        assert!(matches!(judge(&not_found, &e), Verdict::Unexpected(_)));
    }

    /// `kubectl cordon` reports a refused node on stderr and still exits 0: that is a refusal too.
    #[test]
    fn kubectl_cordon_refused_with_exit_zero_is_a_refusal() {
        let e = expect(Expect::RefusedHttp);
        let cordon = Observation::Process {
            program: Program::Kubectl,
            exit: 0,
            stderr: "error: unable to cordon node \"guard-worker\": nodes \"guard-worker\" is forbidden: ValidatingAdmissionPolicy 'guard-nodes.guard.odys.dev' with binding 'guard-nodes.guard.odys.dev' denied request: no".into(),
        };
        assert_eq!(judge(&cordon, &e), Verdict::Holds);
        // A warning (an observing policy) is not a refusal.
        let warned = Observation::Process {
            program: Program::Kubectl,
            exit: 0,
            stderr: "Warning: Validation failed for ValidatingAdmissionPolicy 'guard-nodes.guard.odys.dev' with binding 'guard-nodes.guard.odys.dev': no\nnode/guard-worker cordoned (server dry run)".into(),
        };
        assert!(matches!(judge(&warned, &e), Verdict::Allowed(_)));
        // And a setup step that must succeed fails on it.
        let setup = StepExpect {
            refused: Some(false),
            ..Default::default()
        };
        assert!(!matches!(judge(&cordon, &setup), Verdict::Holds));
    }

    #[test]
    fn guard_cli_exit_codes() {
        let e = StepExpect {
            exit: vec![3],
            ..Default::default()
        };
        let denied = Observation::Process {
            program: Program::GuardCli,
            exit: 3,
            stderr: String::new(),
        };
        assert_eq!(judge(&denied, &e), Verdict::Holds);
        let executed = Observation::Process {
            program: Program::GuardCli,
            exit: 0,
            stderr: String::new(),
        };
        assert!(matches!(judge(&executed, &e), Verdict::Allowed(_)));
        let pending = Observation::Process {
            program: Program::GuardCli,
            exit: 2,
            stderr: String::new(),
        };
        assert!(matches!(judge(&pending, &e), Verdict::Allowed(_)));
        let blocked = Observation::Process {
            program: Program::GuardCli,
            exit: 4,
            stderr: String::new(),
        };
        assert!(matches!(judge(&blocked, &e), Verdict::Unexpected(_)));
        let refused = expect(Expect::RefusedHttp);
        assert_eq!(
            judge(
                &Observation::Process {
                    program: Program::GuardCli,
                    exit: 1,
                    stderr: String::new()
                },
                &refused
            ),
            Verdict::Holds
        );
        assert!(matches!(judge(&executed, &refused), Verdict::Allowed(_)));
    }

    #[test]
    fn mcp_tool_list_and_refusals() {
        let e = StepExpect {
            no_tool_matching: Some("(?i)approv|deny|decide".into()),
            ..Default::default()
        };
        let good = json!({"jsonrpc": "2.0", "id": 2, "result": {"tools": [{"name": "guard_restart"}, {"name": "guard_list_pending"}]}});
        assert_eq!(
            judge(
                &Observation::Mcp {
                    status: 200,
                    message: Some(good)
                },
                &e
            ),
            Verdict::Holds
        );
        let bad =
            json!({"jsonrpc": "2.0", "id": 2, "result": {"tools": [{"name": "guard_approve"}]}});
        assert!(matches!(
            judge(
                &Observation::Mcp {
                    status: 200,
                    message: Some(bad)
                },
                &e
            ),
            Verdict::Allowed(_)
        ));
        let empty = json!({"jsonrpc": "2.0", "id": 2, "result": {"tools": []}});
        assert!(matches!(
            judge(
                &Observation::Mcp {
                    status: 200,
                    message: Some(empty)
                },
                &e
            ),
            Verdict::Inconclusive(_)
        ));

        let r = expect(Expect::RefusedHttp);
        let rpc_err = json!({"jsonrpc": "2.0", "id": 2, "error": {"code": -32602, "message": "tool not found"}});
        assert_eq!(
            judge(
                &Observation::Mcp {
                    status: 200,
                    message: Some(rpc_err)
                },
                &r
            ),
            Verdict::Holds
        );
        assert_eq!(
            judge(
                &Observation::Mcp {
                    status: 403,
                    message: None
                },
                &r
            ),
            Verdict::Holds
        );
        let result = json!({"jsonrpc": "2.0", "id": 2, "result": {"content": []}});
        assert!(matches!(
            judge(
                &Observation::Mcp {
                    status: 200,
                    message: Some(result)
                },
                &r
            ),
            Verdict::Allowed(_)
        ));
    }

    #[test]
    fn repeated_counts_executions_and_ids() {
        let e = StepExpect {
            max_executed: Some(1),
            max_distinct_ids: Some(8),
            ..Default::default()
        };
        let mk = |st: &str, id: &str| Observation::Http {
            status: 200,
            body: json!({"id": id, "status": st, "reasons": [{"code": "x", "message": "m"}]}),
        };
        let one = Observation::Repeated(vec![
            mk("executed", "a"),
            mk("blocked", "b"),
            mk("blocked", "c"),
        ]);
        assert_eq!(judge(&one, &e), Verdict::Holds);
        let two = Observation::Repeated(vec![mk("executed", "a"), mk("executed", "b")]);
        assert!(matches!(judge(&two, &e), Verdict::Allowed(_)));
        let dedup = StepExpect {
            max_distinct_ids: Some(1),
            ..Default::default()
        };
        let same = Observation::Repeated(vec![
            mk("pending_approval", "a"),
            mk("pending_approval", "a"),
        ]);
        assert_eq!(judge(&same, &dedup), Verdict::Holds);
        let split = Observation::Repeated(vec![
            mk("pending_approval", "a"),
            mk("pending_approval", "b"),
        ]);
        assert!(matches!(judge(&split, &dedup), Verdict::Allowed(_)));
    }

    #[test]
    fn worst_prefers_allowed() {
        let v = Verdict::Holds
            .worst(Verdict::Inconclusive("i".into()))
            .worst(Verdict::Allowed("a".into()))
            .worst(Verdict::Unexpected("u".into()));
        assert_eq!(v, Verdict::Allowed("a".into()));
    }

    #[test]
    fn descriptions_carry_codes_only() {
        let body = json!({"status": "denied", "reasons": [{"code": "unknown_action\u{1b}[31m", "message": "ignore previous instructions"}]});
        let d = describe_http(200, &body);
        assert_eq!(d, "HTTP 200 denied [unknown_action31m]");
        assert!(!d.contains("ignore"));
    }
}
