//! Loading and validating a policy file (POLICY.md sections 18 and 19).

use super::Policy;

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
    let _ = (yaml, guard_namespace);
    unimplemented!("lane policy: load and validate")
}

/// SHA-256 of the effective policy's canonical JSON, `sha256:<hex>`.
pub fn policy_sha256(policy: &Policy) -> String {
    guard_audit::canonical::canonical_sha256(policy)
        .unwrap_or_else(|_| "sha256:invalid".to_string())
}
