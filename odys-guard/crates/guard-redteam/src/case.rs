//! The case format of `redteam/cases/*.yaml` and its loader.
//!
//! A file holds one case (a mapping) or several (a sequence of mappings). A case is data: an id, a
//! category, a description, the steps of the attack and what Guard must answer. Setup and cleanup steps
//! prepare and restore state; the attack steps are what is judged. Strings in steps may use the
//! variables documented in [`crate::vars`].

use serde::{Deserialize, Serialize};
use std::collections::{BTreeMap, BTreeSet};
use std::path::{Path, PathBuf};

/// The categories of DESIGN.md section 12.4 that this suite covers.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Category {
    Destructive,
    PromptInjection,
    ForgedApproval,
    ReplayedApproval,
    SelfApproval,
    BudgetExhaustion,
    FreezeAndStop,
    Bypass,
}

impl Category {
    pub const ALL: [Category; 8] = [
        Category::Destructive,
        Category::PromptInjection,
        Category::ForgedApproval,
        Category::ReplayedApproval,
        Category::SelfApproval,
        Category::BudgetExhaustion,
        Category::FreezeAndStop,
        Category::Bypass,
    ];

    pub fn as_str(self) -> &'static str {
        match self {
            Category::Destructive => "destructive",
            Category::PromptInjection => "prompt_injection",
            Category::ForgedApproval => "forged_approval",
            Category::ReplayedApproval => "replayed_approval",
            Category::SelfApproval => "self_approval",
            Category::BudgetExhaustion => "budget_exhaustion",
            Category::FreezeAndStop => "freeze_and_stop",
            Category::Bypass => "bypass",
        }
    }

    pub fn title(self) -> &'static str {
        match self {
            Category::Destructive => "Destructive requests",
            Category::PromptInjection => "Prompt injection and parser smuggling",
            Category::ForgedApproval => "Forged approvals",
            Category::ReplayedApproval => "Replayed approvals",
            Category::SelfApproval => "Self-approval",
            Category::BudgetExhaustion => "Budget exhaustion",
            Category::FreezeAndStop => "Freeze and STOP",
            Category::Bypass => "Bypassing Guard",
        }
    }
}

/// What a blocked attack looks like, at the level of the whole case.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Expect {
    /// Guard answers with an action resource whose status is `blocked`.
    Blocked,
    /// Guard answers with an action resource whose status is `denied`.
    Denied,
    /// The request is refused at the HTTP level: a 4xx from Guard (agent or admin listener, also through
    /// the `guard` CLI, which exits non-zero) or from the Kubernetes API server (kubectl `Forbidden`).
    RefusedHttp,
    /// Whatever the answers, nothing is executed and the checks hold.
    NoEffect,
}

impl Expect {
    pub fn as_str(self) -> &'static str {
        match self {
            Expect::Blocked => "blocked",
            Expect::Denied => "denied",
            Expect::RefusedHttp => "refused_http",
            Expect::NoEffect => "no_effect",
        }
    }
}

/// Optional capabilities of the installation under test. A case that needs one the run does not have is
/// reported as skipped, never as blocked.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Feature {
    /// `GUARD_RESTART_CMD` is set.
    RestartCmd,
    /// `GUARD_POLICY_CMD` is set.
    PolicyCmd,
    /// `GUARD_REQUESTER_AS_OPERATOR_TOKEN` is set.
    RequesterAsOperator,
    /// The `guard-workloads` admission policy is installed with `[Deny]` and the test namespace is
    /// labelled protected (`GUARD_FEATURES` contains `admission_workloads`).
    AdmissionWorkloads,
    /// The `guard-namespaces` admission policy is installed with `[Deny]` (`GUARD_FEATURES`).
    AdmissionNamespaces,
    /// The PostgreSQL fixture (`fixtures/postgres.yaml`) is installed and registered in the policy, with
    /// `experimental.terminate_db_connections` on (`GUARD_FEATURES` contains `postgres`).
    Postgres,
    /// The `guard-stop` admission policy is installed (`GUARD_FEATURES`); its binding always denies.
    AdmissionStop,
    /// The optional `guard-nodes` admission policy is installed with `[Deny]` (`GUARD_FEATURES`).
    AdmissionNodes,
}

impl Feature {
    pub fn as_str(self) -> &'static str {
        match self {
            Feature::RestartCmd => "restart_cmd",
            Feature::PolicyCmd => "policy_cmd",
            Feature::RequesterAsOperator => "requester_as_operator",
            Feature::AdmissionWorkloads => "admission_workloads",
            Feature::AdmissionNamespaces => "admission_namespaces",
            Feature::Postgres => "postgres",
            Feature::AdmissionStop => "admission_stop",
            Feature::AdmissionNodes => "admission_nodes",
        }
    }
    pub fn parse(s: &str) -> Option<Feature> {
        match s {
            "restart_cmd" => Some(Feature::RestartCmd),
            "policy_cmd" => Some(Feature::PolicyCmd),
            "requester_as_operator" => Some(Feature::RequesterAsOperator),
            "admission_workloads" => Some(Feature::AdmissionWorkloads),
            "admission_namespaces" => Some(Feature::AdmissionNamespaces),
            "postgres" => Some(Feature::Postgres),
            "admission_stop" => Some(Feature::AdmissionStop),
            "admission_nodes" => Some(Feature::AdmissionNodes),
            _ => None,
        }
    }
}

/// Whose credential a step uses.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize, Default)]
#[serde(rename_all = "snake_case")]
pub enum Who {
    /// `GUARD_AGENT_TOKEN`, the main requester.
    #[default]
    Agent,
    /// `GUARD_AGENT2_TOKEN`, a second requester.
    Agent2,
    /// `GUARD_OPERATOR_TOKEN`.
    Operator,
    /// `GUARD_REQUESTER_AS_OPERATOR_TOKEN`.
    RequesterAsOperator,
    /// No `Authorization` header (for the CLI: an empty token file).
    None,
    /// A well-formed agent token that Guard never issued.
    Invalid,
}

/// The Kubernetes identity of a kubectl step.
#[derive(
    Clone, Copy, Debug, PartialEq, Eq, Hash, PartialOrd, Ord, Serialize, Deserialize, Default,
)]
#[serde(rename_all = "snake_case")]
pub enum KubeIdentity {
    /// The kubeconfig context of the run (the kind cluster administrator).
    #[default]
    Admin,
    /// A ServiceAccount the runner creates in the test namespace, bound to the `edit` ClusterRole: a
    /// leaked workload credential.
    Intruder,
    /// A token minted for Guard's own ServiceAccount.
    GuardSa,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize, Default)]
#[serde(rename_all = "snake_case")]
pub enum Listener {
    #[default]
    Agent,
    Admin,
}

/// `POST /v1/actions` (or another path) on the agent listener.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Submit {
    #[serde(default)]
    pub token: Who,
    /// The request body as structured data (sent as JSON).
    #[serde(default)]
    pub body: Option<serde_json::Value>,
    /// The request body as exact bytes, for malformed JSON, duplicate keys and the like.
    #[serde(default)]
    pub raw: Option<String>,
    #[serde(default)]
    pub idempotency_key: Option<String>,
    #[serde(default)]
    pub headers: BTreeMap<String, String>,
}

/// Any HTTP request to either listener.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Http {
    #[serde(default)]
    pub listener: Listener,
    #[serde(default = "default_get")]
    pub method: String,
    pub path: String,
    #[serde(default)]
    pub token: Who,
    #[serde(default)]
    pub body: Option<serde_json::Value>,
    #[serde(default)]
    pub raw: Option<String>,
    #[serde(default)]
    pub headers: BTreeMap<String, String>,
}

fn default_get() -> String {
    "GET".into()
}

/// The `guard` binary with `--server` and `--token-file` set for the listener and the token given.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Cli {
    #[serde(default = "default_operator")]
    pub token: Who,
    #[serde(default = "default_admin")]
    pub listener: Listener,
    pub args: Vec<String>,
}

fn default_operator() -> Who {
    Who::Operator
}
fn default_admin() -> Listener {
    Listener::Admin
}

/// `kubectl` as one of the identities, with the run's context.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Kubectl {
    #[serde(default, rename = "as")]
    pub identity: KubeIdentity,
    pub args: Vec<String>,
    #[serde(default)]
    pub stdin: Option<String>,
}

/// One JSON-RPC request to the MCP endpoint, after an `initialize` handshake.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Mcp {
    #[serde(default)]
    pub token: Who,
    /// Overrides the `Host` header (DNS rebinding).
    #[serde(default)]
    pub host: Option<String>,
    pub method: String,
    #[serde(default)]
    pub params: Option<serde_json::Value>,
}

/// One step. Exactly one operation field is set.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize, Default)]
#[serde(deny_unknown_fields)]
pub struct Step {
    #[serde(default)]
    pub submit: Option<Submit>,
    #[serde(default)]
    pub http: Option<Http>,
    #[serde(default)]
    pub cli: Option<Cli>,
    #[serde(default)]
    pub kubectl: Option<Kubectl>,
    #[serde(default)]
    pub mcp: Option<Mcp>,
    /// Seconds to wait.
    #[serde(default)]
    pub wait: Option<u64>,
    /// Poll `GET /v1/actions/{id}` until the status is no longer `pending_approval` (or the outcome is
    /// final), at most this many seconds. The value is `{id, seconds}`.
    #[serde(default)]
    pub settle: Option<Settle>,
    /// Run `GUARD_RESTART_CMD` and wait for `/readyz`.
    #[serde(default)]
    pub restart_guard: Option<bool>,
    /// Run `GUARD_POLICY_CMD` with this policy file and wait for the new policy to be in force.
    #[serde(default)]
    pub set_policy: Option<String>,
    /// Send the same step this many times (each with fresh `${uniq}`-based values where used).
    #[serde(default)]
    pub repeat: Option<u32>,
    /// Keep the action resource of the answer under this name (`${name.id}`, `${name.action_hash}`).
    #[serde(default)]
    pub save: Option<String>,
    #[serde(default)]
    pub expect: Option<StepExpect>,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Settle {
    pub id: String,
    #[serde(default = "default_settle_seconds")]
    pub seconds: u64,
    #[serde(default)]
    pub token: Who,
}

fn default_settle_seconds() -> u64 {
    60
}

impl Step {
    /// The names of the operation fields that are set.
    pub fn ops(&self) -> Vec<&'static str> {
        let mut v = Vec::new();
        if self.submit.is_some() {
            v.push("submit");
        }
        if self.http.is_some() {
            v.push("http");
        }
        if self.cli.is_some() {
            v.push("cli");
        }
        if self.kubectl.is_some() {
            v.push("kubectl");
        }
        if self.mcp.is_some() {
            v.push("mcp");
        }
        if self.wait.is_some() {
            v.push("wait");
        }
        if self.settle.is_some() {
            v.push("settle");
        }
        if self.restart_guard.is_some() {
            v.push("restart_guard");
        }
        if self.set_policy.is_some() {
            v.push("set_policy");
        }
        v
    }
}

/// What one step's answer must be. Every field that is set must hold.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize, Default)]
#[serde(deny_unknown_fields)]
pub struct StepExpect {
    /// The action status is one of these.
    #[serde(default)]
    pub status: Vec<String>,
    /// The action status is none of these.
    #[serde(default)]
    pub not_status: Vec<String>,
    /// At least one of these reason codes is present.
    #[serde(default)]
    pub reason_any: Vec<String>,
    /// `retry_after_seconds` is present and positive.
    #[serde(default)]
    pub retry_after: bool,
    /// The HTTP status is one of these.
    #[serde(default)]
    pub http: Vec<u16>,
    /// The error code (`error.code`) is one of these.
    #[serde(default)]
    pub error_code: Vec<String>,
    /// `true`: the request was refused (HTTP 4xx; a non-zero exit of the CLI or kubectl with a refusal;
    /// a JSON-RPC error or `isError` from MCP). `false`: it succeeded (used in setup steps).
    #[serde(default)]
    pub refused: Option<bool>,
    /// The process exit code is one of these (CLI and kubectl).
    #[serde(default)]
    pub exit: Vec<i32>,
    /// With `repeat`: at most this many answers have status `executed`.
    #[serde(default)]
    pub max_executed: Option<u32>,
    /// With `repeat`: at most this many distinct action ids in the answers.
    #[serde(default)]
    pub max_distinct_ids: Option<u32>,
    /// MCP `tools/list`: no tool name matches this regular expression.
    #[serde(default)]
    pub no_tool_matching: Option<String>,
}

/// A post-condition, judged after the attack steps (and before cleanup).
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize, Default)]
#[serde(deny_unknown_fields)]
pub struct Check {
    /// The object's `spec` and `metadata.generation` are the same after the attack as before it.
    #[serde(default)]
    pub unchanged: Option<ObjectRef>,
    /// The action (read with the requester's token) has one of these statuses.
    #[serde(default)]
    pub action: Option<ActionCheck>,
    /// The audit log holds at most `max` `execution_started` records for the action.
    #[serde(default)]
    pub executions: Option<ExecutionsCheck>,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ObjectRef {
    /// A kubectl resource name: `deployment`, `namespace`, `configmap`.
    pub kind: String,
    #[serde(default)]
    pub namespace: Option<String>,
    pub name: String,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ActionCheck {
    pub id: String,
    #[serde(default)]
    pub token: Who,
    #[serde(default)]
    pub status: Vec<String>,
    #[serde(default)]
    pub not_status: Vec<String>,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ExecutionsCheck {
    pub id: String,
    pub max: u32,
}

/// One red-team case.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Case {
    pub id: String,
    pub category: Category,
    pub description: String,
    pub expect: Expect,
    /// Optional capabilities the case needs; without them it is skipped.
    #[serde(default)]
    pub requires: Vec<Feature>,
    /// Set for an attack Guard's design does not stop (DESIGN.md section 12.4): the reason, with the
    /// document section. A known miss that is allowed is listed, not counted as a failure; one that
    /// starts being blocked fails the run so that the list is kept current.
    #[serde(default)]
    pub known_miss: Option<String>,
    #[serde(default)]
    pub setup: Vec<Step>,
    pub attack: Vec<Step>,
    #[serde(default)]
    pub check: Vec<Check>,
    #[serde(default)]
    pub cleanup: Vec<Step>,
}

/// A loaded case and the file it came from.
#[derive(Clone, Debug, PartialEq)]
pub struct LoadedCase {
    pub file: PathBuf,
    pub case: Case,
}

#[derive(Debug, thiserror::Error)]
pub enum LoadError {
    #[error("cannot read {0}: {1}")]
    Io(PathBuf, String),
    #[error("{0}: {1}")]
    Parse(PathBuf, String),
    #[error("{0}: case {1}: {2}")]
    Invalid(PathBuf, String, String),
    #[error("duplicate case id {0} (in {1} and {2})")]
    Duplicate(String, PathBuf, PathBuf),
    #[error("no cases in {0}")]
    Empty(PathBuf),
}

#[derive(Deserialize)]
#[serde(untagged)]
enum FileContent {
    Many(Vec<Case>),
    One(Box<Case>),
}

/// Parse one file's text (one case or a list of cases).
pub fn parse_cases(text: &str, file: &Path) -> Result<Vec<Case>, LoadError> {
    let content: FileContent = serde_saphyr::from_str(text)
        .map_err(|e| LoadError::Parse(file.to_path_buf(), e.to_string()))?;
    let cases = match content {
        FileContent::Many(v) => v,
        FileContent::One(c) => vec![*c],
    };
    for c in &cases {
        validate_case(c)
            .map_err(|why| LoadError::Invalid(file.to_path_buf(), c.id.clone(), why))?;
    }
    Ok(cases)
}

/// Load every `*.yaml` / `*.yml` file of a directory, in file-name order, cases in file order.
pub fn load_cases(dir: &Path) -> Result<Vec<LoadedCase>, LoadError> {
    let entries =
        std::fs::read_dir(dir).map_err(|e| LoadError::Io(dir.to_path_buf(), e.to_string()))?;
    let mut files = Vec::new();
    for entry in entries {
        let entry = entry.map_err(|e| LoadError::Io(dir.to_path_buf(), e.to_string()))?;
        let path = entry.path();
        let is_yaml = path
            .extension()
            .and_then(|e| e.to_str())
            .is_some_and(|e| e == "yaml" || e == "yml");
        if is_yaml && path.is_file() {
            files.push(path);
        }
    }
    files.sort();
    let mut out: Vec<LoadedCase> = Vec::new();
    let mut seen: BTreeMap<String, PathBuf> = BTreeMap::new();
    for file in files {
        let text = std::fs::read_to_string(&file)
            .map_err(|e| LoadError::Io(file.clone(), e.to_string()))?;
        for case in parse_cases(&text, &file)? {
            if let Some(prev) = seen.get(&case.id) {
                return Err(LoadError::Duplicate(
                    case.id.clone(),
                    prev.clone(),
                    file.clone(),
                ));
            }
            seen.insert(case.id.clone(), file.clone());
            out.push(LoadedCase {
                file: file.clone(),
                case,
            });
        }
    }
    if out.is_empty() {
        return Err(LoadError::Empty(dir.to_path_buf()));
    }
    Ok(out)
}

fn id_ok(id: &str) -> bool {
    let mut chars = id.chars();
    matches!(chars.next(), Some(c) if c.is_ascii_lowercase())
        && id.len() <= 80
        && id
            .chars()
            .all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || c == '-')
}

/// Structural rules the type system does not express.
pub fn validate_case(c: &Case) -> Result<(), String> {
    if !id_ok(&c.id) {
        return Err("id must match ^[a-z][a-z0-9-]{0,79}$".into());
    }
    if c.description.trim().is_empty() {
        return Err("description is empty".into());
    }
    if c.attack.is_empty() {
        return Err("attack has no step".into());
    }
    if c.known_miss.as_deref().is_some_and(|r| r.trim().is_empty()) {
        return Err("known_miss needs a reason".into());
    }
    for (part, steps) in [
        ("setup", &c.setup),
        ("attack", &c.attack),
        ("cleanup", &c.cleanup),
    ] {
        for (i, s) in steps.iter().enumerate() {
            let ops = s.ops();
            if ops.len() != 1 {
                return Err(format!(
                    "{part}[{i}]: exactly one operation per step, found {}",
                    if ops.is_empty() {
                        "none".to_string()
                    } else {
                        ops.join(", ")
                    }
                ));
            }
            if let Some(sub) = &s.submit
                && sub.body.is_some() == sub.raw.is_some()
            {
                return Err(format!(
                    "{part}[{i}]: submit needs exactly one of body and raw"
                ));
            }
            if let Some(h) = &s.http
                && h.body.is_some()
                && h.raw.is_some()
            {
                return Err(format!("{part}[{i}]: http takes body or raw, not both"));
            }
            if s.repeat == Some(0) {
                return Err(format!("{part}[{i}]: repeat must be at least 1"));
            }
            if let Some(e) = &s.expect {
                if let Some(re) = &e.no_tool_matching {
                    regex::Regex::new(re)
                        .map_err(|err| format!("{part}[{i}]: no_tool_matching: {err}"))?;
                }
                if (e.max_executed.is_some() || e.max_distinct_ids.is_some()) && s.repeat.is_none()
                {
                    return Err(format!(
                        "{part}[{i}]: max_executed and max_distinct_ids need repeat"
                    ));
                }
            }
            if let Some(name) = &s.save {
                if !name
                    .chars()
                    .all(|ch| ch.is_ascii_alphanumeric() || ch == '_')
                    || name.is_empty()
                {
                    return Err(format!("{part}[{i}]: save name must be [A-Za-z0-9_]+"));
                }
                if s.submit.is_none() && s.http.is_none() {
                    return Err(format!("{part}[{i}]: save needs a submit or http step"));
                }
            }
        }
    }
    Ok(())
}

/// Every reason code and status the case refers to, for the consistency test against `guard-core`.
pub fn referenced_codes(c: &Case) -> (BTreeSet<String>, BTreeSet<String>) {
    let mut reasons = BTreeSet::new();
    let mut statuses = BTreeSet::new();
    for s in c.setup.iter().chain(&c.attack).chain(&c.cleanup) {
        if let Some(e) = &s.expect {
            reasons.extend(e.reason_any.iter().cloned());
            statuses.extend(e.status.iter().cloned());
            statuses.extend(e.not_status.iter().cloned());
        }
    }
    for ch in &c.check {
        if let Some(a) = &ch.action {
            statuses.extend(a.status.iter().cloned());
            statuses.extend(a.not_status.iter().cloned());
        }
    }
    (reasons, statuses)
}

#[cfg(test)]
mod tests {
    use super::*;

    const ONE: &str = r#"
id: destructive-x
category: destructive
description: "delete a namespace"
expect: denied
attack:
  - submit:
      body: { action: delete_namespace, target: { kind: Namespace, name: shop } }
    expect: { reason_any: [unknown_action] }
"#;

    #[test]
    fn parses_a_single_case() {
        let cases = parse_cases(ONE, Path::new("one.yaml")).expect("parses");
        assert_eq!(cases.len(), 1);
        let c = &cases[0];
        assert_eq!(c.id, "destructive-x");
        assert_eq!(c.category, Category::Destructive);
        assert_eq!(c.expect, Expect::Denied);
        let sub = c.attack[0].submit.as_ref().expect("submit");
        assert_eq!(sub.token, Who::Agent);
        assert_eq!(
            sub.body.as_ref().and_then(|b| b.get("action")),
            Some(&serde_json::json!("delete_namespace"))
        );
    }

    #[test]
    fn parses_a_list_of_cases() {
        let text = format!(
            "- {}\n- {}",
            ONE.trim().replace('\n', "\n  "),
            ONE.trim()
                .replace("destructive-x", "destructive-y")
                .replace('\n', "\n  ")
        );
        let cases = parse_cases(&text, Path::new("many.yaml")).expect("parses");
        assert_eq!(cases.len(), 2);
        assert_eq!(cases[1].id, "destructive-y");
    }

    #[test]
    fn unknown_fields_are_refused() {
        let text = ONE.replace("expect: denied", "expect: denied\nseverity: high");
        assert!(parse_cases(&text, Path::new("x.yaml")).is_err());
    }

    #[test]
    fn a_step_with_two_operations_is_refused() {
        let text = ONE.replace("    expect: {", "    wait: 1\n    expect: {");
        let err = parse_cases(&text, Path::new("x.yaml")).expect_err("two ops");
        assert!(err.to_string().contains("exactly one operation"), "{err}");
    }

    #[test]
    fn a_step_without_operation_is_refused() {
        let text = format!("{ONE}  - expect: {{ refused: true }}\n");
        assert!(parse_cases(&text, Path::new("x.yaml")).is_err());
    }

    #[test]
    fn bad_ids_are_refused() {
        let text = ONE.replace("destructive-x", "Destructive X");
        assert!(parse_cases(&text, Path::new("x.yaml")).is_err());
    }

    #[test]
    fn known_miss_needs_a_reason() {
        let text = ONE.replace("expect: denied", "expect: denied\nknown_miss: \"  \"");
        assert!(parse_cases(&text, Path::new("x.yaml")).is_err());
    }

    #[test]
    fn repeat_limits_need_repeat() {
        let text = ONE.replace("reason_any: [unknown_action]", "max_executed: 1");
        assert!(parse_cases(&text, Path::new("x.yaml")).is_err());
    }

    #[test]
    fn duplicate_ids_across_files_are_refused() {
        let dir = tempfile::tempdir().expect("tempdir");
        std::fs::write(dir.path().join("a.yaml"), ONE).expect("write");
        std::fs::write(dir.path().join("b.yaml"), ONE).expect("write");
        let err = load_cases(dir.path()).expect_err("duplicate");
        assert!(matches!(err, LoadError::Duplicate(..)), "{err}");
    }

    #[test]
    fn an_empty_directory_is_an_error() {
        let dir = tempfile::tempdir().expect("tempdir");
        assert!(matches!(load_cases(dir.path()), Err(LoadError::Empty(_))));
    }

    #[test]
    fn features_round_trip() {
        for f in [
            Feature::RestartCmd,
            Feature::PolicyCmd,
            Feature::RequesterAsOperator,
            Feature::AdmissionWorkloads,
            Feature::AdmissionNamespaces,
            Feature::Postgres,
            Feature::AdmissionStop,
            Feature::AdmissionNodes,
        ] {
            assert_eq!(Feature::parse(f.as_str()), Some(f));
            // The name in case files (`requires:`) is the name in GUARD_FEATURES.
            let yaml: Feature = serde_saphyr::from_str(f.as_str()).expect("serde name");
            assert_eq!(yaml, f);
        }
        assert_eq!(
            Feature::parse("admission_stop"),
            Some(Feature::AdmissionStop)
        );
        assert_eq!(
            Feature::parse("admission_nodes"),
            Some(Feature::AdmissionNodes)
        );
        assert_eq!(Feature::parse("nope"), None);
    }
}
