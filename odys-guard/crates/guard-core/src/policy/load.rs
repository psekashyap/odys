//! Loading and validating a policy file (POLICY.md sections 18 and 19).
//!
//! Three steps, each collecting every problem it finds rather than stopping at the first:
//!
//! 1. YAML to a generic tree with `serde-saphyr`, configured strictly: one document, at most
//!    [`MAX_POLICY_BYTES`], duplicate keys rejected, anchors, aliases and merge keys (`<<`) rejected,
//!    application tags (`!foo`) rejected, only `true`/`false` as booleans (so `off`, `no` and `yes` stay
//!    strings), no non-finite floats. POLICY.md does not mention anchors; they are refused because a
//!    policy has no need for them and an alias is the classic way to make a small file expand into a
//!    large one.
//! 2. The tree to the typed [`Policy`] (`read.rs`): a closed schema at every depth (an unknown key is a
//!    problem, with a suggestion when a known key is close), integers and durations only, every default
//!    of section 3 filled in.
//! 3. Semantic validation (`validate.rs`): the envelope of section 18 and the cross-field rules.

use super::Policy;
use super::read::{self, Problems};
use super::validate;

/// The largest policy file accepted, in bytes: the size limit of a ConfigMap, which is how a policy
/// reaches Guard in a cluster.
pub const MAX_POLICY_BYTES: usize = 1024 * 1024;

/// The path used for a problem that belongs to the document as a whole.
pub(super) const DOCUMENT: &str = "<document>";

/// One problem, with its dotted path, for example
/// `actions.scale.bounds.max_replica: unknown key (did you mean max_replicas?)`.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PolicyProblem {
    pub path: String,
    pub problem: String,
}

impl std::fmt::Display for PolicyProblem {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(f, "{}: {}", self.path, self.problem)
    }
}

#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
pub enum PolicyError {
    /// Every problem found, not only the first.
    #[error("invalid policy ({} problem(s))", .0.len())]
    Invalid(Vec<PolicyProblem>),
}

/// Parse a policy YAML document: closed schema at every depth, no duplicate keys, integers and durations
/// only, defaults filled in, then the envelope of section 18 and the cross-field rules. `guard_namespace`
/// is Guard's own namespace, which `namespaces.allow` must not contain.
pub fn load_policy_str(yaml: &str, guard_namespace: &str) -> Result<Policy, PolicyError> {
    let invalid = |problem: String| {
        PolicyError::Invalid(vec![PolicyProblem {
            path: DOCUMENT.to_string(),
            problem,
        }])
    };
    if yaml.len() > MAX_POLICY_BYTES {
        return Err(invalid(format!(
            "the file is {} bytes; a policy may hold at most {MAX_POLICY_BYTES}",
            yaml.len()
        )));
    }
    let tree: serde_json::Value = serde_saphyr::from_str_with_options(yaml, yaml_options())
        .map_err(|e| invalid(yaml_error(&e)))?;

    let mut problems = Problems::default();
    let policy = read::policy(&tree, &mut problems);
    // A key that could not be read has been replaced by its default; validating that default would only
    // repeat the problem in other words, so a validation problem on the same path, below it or above it
    // is dropped. What it would have said is reported once the reading problem is fixed.
    let read_paths: Vec<String> = problems.list.iter().map(|p| p.path.clone()).collect();
    let mut checks = Problems::default();
    validate::policy(&policy, guard_namespace, &mut checks);
    for p in checks.list {
        if !read_paths
            .iter()
            .any(|r| covers(r, &p.path) || covers(&p.path, r))
        {
            problems.list.push(p);
        }
    }
    if problems.list.is_empty() {
        Ok(policy)
    } else {
        Err(PolicyError::Invalid(problems.list))
    }
}

/// Whether the problem path `inner` is `outer` or lies below it.
fn covers(outer: &str, inner: &str) -> bool {
    match inner.strip_prefix(outer) {
        Some(rest) => rest.is_empty() || rest.starts_with('.') || rest.starts_with('['),
        None => false,
    }
}

fn yaml_options() -> serde_saphyr::Options {
    serde_saphyr::options! {
        budget: serde_saphyr::budget! {
            max_documents: 1,
            max_anchors: 0,
            max_aliases: 0,
            max_merge_keys: 0,
            max_depth: 32,
            max_nodes: 100_000,
            max_total_scalar_bytes: MAX_POLICY_BYTES,
        },
        duplicate_keys: serde_saphyr::DuplicateKeyPolicy::Error,
        merge_keys: serde_saphyr::MergeKeyPolicy::Error,
        strict_booleans: true,
        reject_unsupported_tags: true,
        allow_numeric_underscores: false,
        leading_zero_numbers_as_strings: true,
        legacy_octal_numbers: false,
        non_finite_float_policy: serde_saphyr::options::NonFiniteFloatPolicy::Reject,
        with_snippet: false,
    }
}

/// A YAML error in Guard's words where the library's would point at its own options.
fn yaml_error(e: &serde_saphyr::Error) -> String {
    use serde_saphyr::budget::BudgetBreach;
    let at = e
        .location()
        .map(|l| format!(" (line {}, column {})", l.line(), l.column()))
        .unwrap_or_default();
    match e.without_snippet() {
        serde_saphyr::Error::DuplicateMappingKey { key, .. } => match key {
            Some(k) => format!("duplicate key {k:?}{at}"),
            None => format!("duplicate key{at}"),
        },
        serde_saphyr::Error::Budget { breach, .. } => match breach {
            BudgetBreach::Anchors { .. } | BudgetBreach::Aliases { .. } => {
                format!("YAML anchors and aliases are not allowed in a policy{at}")
            }
            BudgetBreach::MergeKeys { .. } => {
                format!("YAML merge keys (<<) are not allowed in a policy{at}")
            }
            BudgetBreach::Documents { .. } => {
                format!("a policy file holds exactly one YAML document{at}")
            }
            other => format!("the document exceeds a parser limit ({other:?}){at}"),
        },
        serde_saphyr::Error::MergeKeyNotAllowed { .. } => {
            format!("YAML merge keys (<<) are not allowed in a policy{at}")
        }
        other => format!("not valid YAML for a policy: {other}"),
    }
}

/// SHA-256 of the effective policy's canonical JSON, `sha256:<hex>`.
pub fn policy_sha256(policy: &Policy) -> String {
    guard_audit::canonical::canonical_sha256(policy)
        .unwrap_or_else(|_| "sha256:invalid".to_string())
}
