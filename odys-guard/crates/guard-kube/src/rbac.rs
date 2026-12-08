//! Guard's least-privilege RBAC (SECURITY.md section 4, "Guard's Kubernetes permissions"), generated
//! from the allowed namespaces and the enabled actions. The Helm chart mirrors this output, and the
//! start-up self-check compares the API server's answer with the same rules.

use guard_core::action::ActionName;
use std::collections::BTreeSet;
use std::fmt::Write as _;

/// What the generated RBAC is for.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct RbacSpec {
    /// Name of the ClusterRole, the Roles and the bindings (the release name).
    pub name: String,
    pub guard_namespace: String,
    pub service_account: String,
    pub allowed_namespaces: BTreeSet<String>,
    pub actions: BTreeSet<ActionName>,
    /// `actions.delete_pod.evict` (default `true`); `false` adds `delete` on `pods`.
    pub evict: bool,
    /// `stop.configmap`.
    pub stop_configmap: String,
    pub anchor_configmap: String,
    /// ServiceAccount authentication of agents (TokenReviews).
    pub serviceaccount_auth: bool,
}

impl RbacSpec {
    /// The Phase 1 defaults: the Deployment actions, eviction, `guard-stop`, `guard-anchor`.
    pub fn new(guard_namespace: &str, allowed_namespaces: &[String]) -> Self {
        RbacSpec {
            name: "odys-guard".to_string(),
            guard_namespace: guard_namespace.to_string(),
            service_account: "odys-guard".to_string(),
            allowed_namespaces: allowed_namespaces.iter().cloned().collect(),
            actions: [
                ActionName::Restart,
                ActionName::Scale,
                ActionName::Rollback,
                ActionName::DeletePod,
                ActionName::Status,
                ActionName::ListPending,
            ]
            .into_iter()
            .collect(),
            evict: true,
            stop_configmap: "guard-stop".to_string(),
            anchor_configmap: "guard-anchor".to_string(),
            serviceaccount_auth: false,
        }
    }

    fn has(&self, a: ActionName) -> bool {
        self.actions.contains(&a)
    }
}

/// One RBAC rule.
#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord)]
pub struct Rule {
    pub api_group: &'static str,
    pub resources: Vec<&'static str>,
    pub verbs: Vec<&'static str>,
    pub resource_names: Vec<String>,
}

fn rule(api_group: &'static str, resources: &[&'static str], verbs: &[&'static str]) -> Rule {
    Rule {
        api_group,
        resources: resources.to_vec(),
        verbs: verbs.to_vec(),
        resource_names: Vec::new(),
    }
}

/// One permission: a verb on a resource (`pods/eviction` for a subresource), optionally on one name.
#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub struct Grant {
    pub api_group: String,
    pub resource: String,
    pub verb: String,
    pub resource_name: Option<String>,
}

impl std::fmt::Display for Grant {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        let group = if self.api_group.is_empty() {
            "core"
        } else {
            &self.api_group
        };
        write!(f, "{} {}.{}", self.verb, self.resource, group)?;
        if let Some(n) = &self.resource_name {
            write!(f, " named {n}")?;
        }
        Ok(())
    }
}

pub fn expand(rules: &[Rule]) -> BTreeSet<Grant> {
    let mut out = BTreeSet::new();
    for r in rules {
        for res in &r.resources {
            for verb in &r.verbs {
                let names: Vec<Option<String>> = if r.resource_names.is_empty() {
                    vec![None]
                } else {
                    r.resource_names.iter().cloned().map(Some).collect()
                };
                for n in names {
                    out.insert(Grant {
                        api_group: r.api_group.to_string(),
                        resource: res.to_string(),
                        verb: verb.to_string(),
                        resource_name: n,
                    });
                }
            }
        }
    }
    out
}

/// The Role in each allowed namespace.
pub fn namespace_rules(spec: &RbacSpec) -> Vec<Rule> {
    let mut rules = Vec::new();
    let workloads = ["deployments", "statefulsets", "daemonsets"];
    if spec.has(ActionName::Restart) {
        rules.push(rule("apps", &workloads, &["get", "patch"]));
    } else {
        rules.push(rule("apps", &workloads, &["get"]));
        if spec.has(ActionName::Rollback) {
            rules.push(rule("apps", &["deployments"], &["patch"]));
        }
    }
    if spec.has(ActionName::Scale) {
        rules.push(rule(
            "apps",
            &["deployments/scale", "statefulsets/scale"],
            &["get", "patch"],
        ));
    }
    rules.push(rule("apps", &["replicasets"], &["list"]));
    if spec.has(ActionName::DeletePod) && !spec.evict {
        rules.push(rule("", &["pods"], &["get", "list", "delete"]));
    } else {
        rules.push(rule("", &["pods"], &["get", "list"]));
    }
    // Eviction stays granted with `evict: false`, which only adds delete (SECURITY.md section 4).
    if spec.has(ActionName::DeletePod) {
        rules.push(rule("", &["pods/eviction"], &["create"]));
    }
    rules.push(rule("policy", &["poddisruptionbudgets"], &["list"]));
    rules.push(rule(
        "autoscaling",
        &["horizontalpodautoscalers"],
        &["list"],
    ));
    rules.push(rule("", &["events"], &["create"]));
    rules
}

/// The Role in Guard's own namespace.
pub fn guard_namespace_rules(spec: &RbacSpec) -> Vec<Rule> {
    vec![
        Rule {
            api_group: "",
            resources: vec!["configmaps"],
            verbs: vec!["get"],
            resource_names: vec![spec.stop_configmap.clone()],
        },
        Rule {
            api_group: "",
            resources: vec!["configmaps"],
            verbs: vec!["get", "update"],
            resource_names: vec![spec.anchor_configmap.clone()],
        },
        rule("", &["events"], &["create"]),
    ]
}

/// The ClusterRole.
pub fn cluster_rules(spec: &RbacSpec) -> Vec<Rule> {
    let mut rules = vec![rule("", &["namespaces"], &["get"])];
    if spec.has(ActionName::Cordon) || spec.has(ActionName::Uncordon) {
        rules.push(rule("", &["nodes"], &["get", "list", "patch"]));
    } else {
        rules.push(rule("", &["nodes"], &["get", "list"]));
    }
    if spec.serviceaccount_auth {
        rules.push(rule(
            "authentication.k8s.io",
            &["tokenreviews"],
            &["create"],
        ));
    }
    rules
}

/// What any authenticated identity holds by default (`system:basic-user`), which a rules review lists.
pub fn baseline_grants() -> BTreeSet<Grant> {
    expand(&[
        rule(
            "authorization.k8s.io",
            &["selfsubjectaccessreviews", "selfsubjectrulesreviews"],
            &["create"],
        ),
        rule(
            "authentication.k8s.io",
            &["selfsubjectreviews"],
            &["create"],
        ),
        // `system:basic-user` on Kubernetes 1.37 also lets every authenticated identity read
        // ClusterTrustBundles (public CA certificates); observed on kind.
        rule(
            "certificates.k8s.io",
            &["clustertrustbundles"],
            &["get", "list", "watch"],
        ),
    ])
}

/// Everything Guard should hold in `namespace`, as a rules review there reports it: the namespace's
/// Role (Guard's own or an allowed namespace's), the ClusterRole, and the baseline.
pub fn expected_grants(spec: &RbacSpec, namespace: &str) -> BTreeSet<Grant> {
    let mut out = expand(&cluster_rules(spec));
    if namespace == spec.guard_namespace {
        out.extend(expand(&guard_namespace_rules(spec)));
    }
    if spec.allowed_namespaces.contains(namespace) {
        out.extend(expand(&namespace_rules(spec)));
    }
    out.extend(baseline_grants());
    out
}

#[derive(Debug, PartialEq, Eq, thiserror::Error)]
pub enum RbacError {
    #[error("not a valid namespace name: {0}")]
    Namespace(String),
    #[error("not a valid object name: {0}")]
    Name(String),
    #[error("Guard's own namespace {0} cannot be an allowed namespace")]
    GuardNamespaceAllowed(String),
}

fn validate(spec: &RbacSpec) -> Result<(), RbacError> {
    for ns in spec
        .allowed_namespaces
        .iter()
        .chain(std::iter::once(&spec.guard_namespace))
    {
        if !crate::wire::valid_namespace(ns) {
            return Err(RbacError::Namespace(ns.clone()));
        }
    }
    for n in [
        &spec.name,
        &spec.service_account,
        &spec.stop_configmap,
        &spec.anchor_configmap,
    ] {
        if !crate::wire::valid_name(n) {
            return Err(RbacError::Name(n.clone()));
        }
    }
    if spec.allowed_namespaces.contains(&spec.guard_namespace) {
        return Err(RbacError::GuardNamespaceAllowed(
            spec.guard_namespace.clone(),
        ));
    }
    Ok(())
}

fn list(items: &[&str]) -> String {
    let quoted: Vec<String> = items.iter().map(|s| format!("\"{s}\"")).collect();
    format!("[{}]", quoted.join(", "))
}

fn write_rules(out: &mut String, rules: &[Rule]) {
    out.push_str("rules:\n");
    for r in rules {
        let _ = writeln!(out, "  - apiGroups: {}", list(&[r.api_group]));
        let _ = writeln!(out, "    resources: {}", list(&r.resources));
        if !r.resource_names.is_empty() {
            let names: Vec<&str> = r.resource_names.iter().map(String::as_str).collect();
            let _ = writeln!(out, "    resourceNames: {}", list(&names));
        }
        let _ = writeln!(out, "    verbs: {}", list(&r.verbs));
    }
}

fn write_meta(out: &mut String, kind: &str, name: &str, namespace: Option<&str>) {
    out.push_str("---\n");
    out.push_str("apiVersion: rbac.authorization.k8s.io/v1\n");
    let _ = writeln!(out, "kind: {kind}");
    out.push_str("metadata:\n");
    let _ = writeln!(out, "  name: {name}");
    if let Some(ns) = namespace {
        let _ = writeln!(out, "  namespace: {ns}");
    }
    out.push_str("  labels:\n    app.kubernetes.io/name: odys-guard\n");
}

fn write_binding(out: &mut String, spec: &RbacSpec, kind: &str, role_kind: &str, ns: Option<&str>) {
    write_meta(out, kind, &spec.name, ns);
    out.push_str("roleRef:\n  apiGroup: rbac.authorization.k8s.io\n");
    let _ = writeln!(out, "  kind: {role_kind}");
    let _ = writeln!(out, "  name: {}", spec.name);
    out.push_str("subjects:\n  - kind: ServiceAccount\n");
    let _ = writeln!(out, "    name: {}", spec.service_account);
    let _ = writeln!(out, "    namespace: {}", spec.guard_namespace);
}

/// The YAML for the ClusterRole, the Role in Guard's namespace, one Role per allowed namespace, and the
/// bindings of each to Guard's ServiceAccount. Deterministic: namespaces in sorted order.
pub fn render(spec: &RbacSpec) -> Result<String, RbacError> {
    validate(spec)?;
    let mut out =
        String::from("# Generated by guard-kube rbac::render. Least privilege for ODYS Guard.\n");
    write_meta(&mut out, "ClusterRole", &spec.name, None);
    write_rules(&mut out, &cluster_rules(spec));
    write_binding(&mut out, spec, "ClusterRoleBinding", "ClusterRole", None);
    write_meta(&mut out, "Role", &spec.name, Some(&spec.guard_namespace));
    write_rules(&mut out, &guard_namespace_rules(spec));
    write_binding(
        &mut out,
        spec,
        "RoleBinding",
        "Role",
        Some(&spec.guard_namespace),
    );
    for ns in &spec.allowed_namespaces {
        write_meta(&mut out, "Role", &spec.name, Some(ns));
        write_rules(&mut out, &namespace_rules(spec));
        write_binding(&mut out, spec, "RoleBinding", "Role", Some(ns));
    }
    Ok(out)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn spec() -> RbacSpec {
        RbacSpec::new("odys-guard", &["shop".to_string(), "payments".to_string()])
    }

    #[test]
    fn never_grants_the_forbidden_things() {
        let mut s = spec();
        s.actions = ActionName::ALL.into_iter().collect();
        s.serviceaccount_auth = true;
        let all: BTreeSet<Grant> = expand(&namespace_rules(&s))
            .into_iter()
            .chain(expand(&guard_namespace_rules(&s)))
            .chain(expand(&cluster_rules(&s)))
            .collect();
        for g in &all {
            assert_ne!(g.resource, "secrets", "{g}");
            assert!(!g.resource.contains('*') && g.verb != "*", "{g}");
            assert!(
                !["pods/exec", "pods/attach", "pods/portforward"].contains(&g.resource.as_str())
            );
            assert_ne!(g.verb, "impersonate");
            assert!(
                !g.api_group.starts_with("rbac.")
                    && !g.api_group.starts_with("admissionregistration")
            );
            if g.resource == "configmaps" {
                assert!(g.resource_name.is_some(), "{g}");
                assert!(
                    g.verb == "get"
                        || (g.verb == "update"
                            && g.resource_name.as_deref() == Some("guard-anchor"))
                );
            }
            if g.verb == "delete" {
                panic!("delete granted with evict: true: {g}");
            }
            if g.verb == "create" {
                assert!(
                    ["pods/eviction", "events", "tokenreviews"].contains(&g.resource.as_str()),
                    "{g}"
                );
            }
        }
    }

    #[test]
    fn evict_false_adds_delete_on_pods_and_nothing_else() {
        // SECURITY.md section 4 and the chart's Role: eviction stays granted either way.
        let mut s = spec();
        let with_eviction = expand(&namespace_rules(&s));
        assert!(
            !with_eviction
                .iter()
                .any(|g| g.resource == "pods" && g.verb == "delete")
        );
        s.evict = false;
        let g = expand(&namespace_rules(&s));
        assert!(g.iter().any(|g| g.resource == "pods" && g.verb == "delete"));
        assert!(
            g.iter()
                .any(|g| g.resource == "pods/eviction" && g.verb == "create")
        );
        let extra: Vec<_> = g.iter().filter(|x| !with_eviction.contains(x)).collect();
        assert_eq!(extra.len(), 1, "{extra:?}");
    }

    #[test]
    fn actions_narrow_the_role() {
        let mut s = spec();
        s.actions = [ActionName::Status].into_iter().collect();
        let g = expand(&namespace_rules(&s));
        assert!(
            !g.iter()
                .any(|g| g.verb == "patch" || g.resource == "pods/eviction")
        );
        assert!(
            g.iter()
                .any(|g| g.resource == "deployments" && g.verb == "get")
        );
    }

    #[test]
    fn invalid_input_is_refused() {
        let mut s = spec();
        s.allowed_namespaces.insert("Bad/ns".into());
        assert!(matches!(render(&s), Err(RbacError::Namespace(_))));
        let mut s = spec();
        s.allowed_namespaces.insert("odys-guard".into());
        assert!(matches!(
            render(&s),
            Err(RbacError::GuardNamespaceAllowed(_))
        ));
    }

    #[test]
    fn golden() {
        let rendered = render(&spec()).unwrap();
        let path = concat!(env!("CARGO_MANIFEST_DIR"), "/tests/golden/rbac.yaml");
        if std::env::var_os("UPDATE_GOLDEN").is_some() {
            std::fs::write(path, &rendered).unwrap();
        }
        let want = std::fs::read_to_string(path).unwrap();
        assert_eq!(rendered, want, "run with UPDATE_GOLDEN=1 to regenerate");
    }
}
