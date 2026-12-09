//! The start-up permission self-check (DESIGN.md section 8, SECURITY.md section 4): the things Guard
//! must never be able to do, asked with SelfSubjectAccessReviews; the rules it holds, read with
//! SelfSubjectRulesReviews and compared with what `rbac` generates; and every grant it needs, confirmed
//! with a SelfSubjectAccessReview (which, unlike a rules review, every authorizer answers: ADM-8).

use crate::rbac::{self, Grant, RbacSpec};
use std::collections::BTreeSet;

/// One SelfSubjectAccessReview question.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Never {
    pub group: &'static str,
    pub resource: &'static str,
    pub subresource: &'static str,
    pub verb: &'static str,
}

impl std::fmt::Display for Never {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        let group = if self.group.is_empty() {
            "core"
        } else {
            self.group
        };
        if self.subresource.is_empty() {
            write!(f, "{} {}.{}", self.verb, self.resource, group)
        } else {
            write!(
                f,
                "{} {}/{}.{}",
                self.verb, self.resource, self.subresource, group
            )
        }
    }
}

const fn n(
    group: &'static str,
    resource: &'static str,
    subresource: &'static str,
    verb: &'static str,
) -> Never {
    Never {
        group,
        resource,
        subresource,
        verb,
    }
}

/// The never-list of SECURITY.md section 4, plus a full wildcard.
pub fn never_list() -> Vec<Never> {
    let mut v = vec![
        n("*", "*", "", "*"),
        n("", "secrets", "", "get"),
        n("", "secrets", "", "list"),
        n("", "secrets", "", "watch"),
        n("", "pods", "", "create"),
        n("", "pods", "exec", "create"),
        n("", "pods", "exec", "get"),
        n("", "pods", "attach", "create"),
        n("", "pods", "attach", "get"),
        n("", "pods", "portforward", "create"),
        n("", "pods", "portforward", "get"),
        n("", "pods", "ephemeralcontainers", "update"),
        n("", "pods", "ephemeralcontainers", "patch"),
        n("", "serviceaccounts", "token", "create"),
        n("", "users", "", "impersonate"),
        n("", "groups", "", "impersonate"),
        n("", "serviceaccounts", "", "impersonate"),
        n("", "configmaps", "", "create"),
        n("", "configmaps", "", "delete"),
    ];
    for r in [
        "roles",
        "rolebindings",
        "clusterroles",
        "clusterrolebindings",
    ] {
        for verb in ["create", "update", "patch", "delete"] {
            v.push(n("rbac.authorization.k8s.io", r, "", verb));
        }
    }
    for r in ["roles", "clusterroles"] {
        v.push(n("rbac.authorization.k8s.io", r, "", "escalate"));
        v.push(n("rbac.authorization.k8s.io", r, "", "bind"));
    }
    for r in [
        "validatingadmissionpolicies",
        "validatingadmissionpolicybindings",
        "validatingwebhookconfigurations",
        "mutatingwebhookconfigurations",
        "mutatingadmissionpolicies",
        "mutatingadmissionpolicybindings",
    ] {
        for verb in ["create", "update", "patch", "delete"] {
            v.push(n("admissionregistration.k8s.io", r, "", verb));
        }
    }
    v
}

/// One rule of a SelfSubjectRulesReview answer.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ReviewedRule {
    pub api_groups: Vec<String>,
    pub resources: Vec<String>,
    pub verbs: Vec<String>,
    pub resource_names: Vec<String>,
}

/// One SelfSubjectAccessReview that confirms Guard holds an expected grant.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct AccessQuestion {
    /// `None`: cluster-wide.
    pub namespace: Option<String>,
    pub group: String,
    pub resource: String,
    pub subresource: String,
    pub verb: String,
    pub name: Option<String>,
}

impl AccessQuestion {
    pub fn of(namespace: Option<&str>, g: &Grant) -> Self {
        let (resource, subresource) = match g.resource.split_once('/') {
            Some((r, s)) => (r.to_string(), s.to_string()),
            None => (g.resource.clone(), String::new()),
        };
        AccessQuestion {
            namespace: namespace.map(String::from),
            group: g.api_group.clone(),
            resource,
            subresource,
            verb: g.verb.clone(),
            name: g.resource_name.clone(),
        }
    }
}

impl std::fmt::Display for AccessQuestion {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        let group = if self.group.is_empty() {
            "core"
        } else {
            &self.group
        };
        write!(f, "{} {}", self.verb, self.resource)?;
        if !self.subresource.is_empty() {
            write!(f, "/{}", self.subresource)?;
        }
        write!(f, ".{group}")?;
        if let Some(n) = &self.name {
            write!(f, " named {n}")?;
        }
        match &self.namespace {
            None => write!(f, " (cluster-wide)"),
            Some(ns) => write!(f, " (in {ns})"),
        }
    }
}

/// The grants Guard must hold, each to be confirmed with a SelfSubjectAccessReview (ADM-8): the
/// ClusterRole's once, cluster-wide, and in each of `namespaces` the grants of the Roles there. The
/// baseline grants of `system:basic-user` are not Guard's to need, and are not asked.
pub fn confirmations(spec: &RbacSpec, namespaces: &[String]) -> Vec<(Option<String>, Grant)> {
    let baseline = rbac::baseline_grants();
    let cluster = rbac::expand(&rbac::cluster_rules(spec));
    let mut out: Vec<(Option<String>, Grant)> = cluster
        .iter()
        .filter(|g| !baseline.contains(*g))
        .map(|g| (None, g.clone()))
        .collect();
    let mut seen = BTreeSet::new();
    for ns in namespaces {
        if !seen.insert(ns.as_str()) {
            continue;
        }
        for g in rbac::expected_grants(spec, ns) {
            if !cluster.contains(&g) && !baseline.contains(&g) {
                out.push((Some(ns.clone()), g));
            }
        }
    }
    out
}

/// The start-up warning for a rules review answered `incomplete` (ADM-8). `confirmed`: every access
/// review of [`confirmations`] was allowed; it is said only then.
pub fn incomplete_warning(namespace: &str, confirmed: bool) -> String {
    let tail = if confirmed {
        "the listed rules were compared and every permission Guard needs was confirmed with an access \
         review"
    } else {
        "the listed rules were compared; not every permission Guard needs was confirmed (see the \
         access reviews reported)"
    };
    format!(
        "in {namespace}: the rules review is incomplete (an authorizer in the chain, such as a \
         webhook, cannot list its rules): permissions granted by a webhook authorizer cannot be \
         enumerated, so extra grants there are not detected; {tail}"
    )
}

/// Compare a rules review of `namespace` with what Guard should hold there. Returns `(unexpected,
/// missing)`, each a list of readable lines. An `incomplete` review is still compared, and an extra
/// listed rule still counts; no grant is reported missing from it, because what an authorizer that
/// cannot list its rules grants is not in it ([`confirmations`] asks for those).
pub fn compare(
    spec: &RbacSpec,
    namespace: &str,
    rules: &[ReviewedRule],
    non_resource_wildcard: bool,
    incomplete: bool,
) -> (Vec<String>, Vec<String>) {
    let mut unexpected = Vec::new();
    let mut held = BTreeSet::new();
    for r in rules {
        let wild = r.api_groups.iter().any(|g| g == "*")
            || r.resources.iter().any(|x| x == "*" || x.ends_with("/*"))
            || r.verbs.iter().any(|v| v == "*");
        if wild {
            unexpected.push(format!(
                "in {namespace}: wildcard rule (groups {:?}, resources {:?}, verbs {:?})",
                r.api_groups, r.resources, r.verbs
            ));
            continue;
        }
        for g in &r.api_groups {
            for res in &r.resources {
                for verb in &r.verbs {
                    let names: Vec<Option<String>> = if r.resource_names.is_empty() {
                        vec![None]
                    } else {
                        r.resource_names.iter().cloned().map(Some).collect()
                    };
                    for name in names {
                        held.insert(Grant {
                            api_group: g.clone(),
                            resource: res.clone(),
                            verb: verb.clone(),
                            resource_name: name,
                        });
                    }
                }
            }
        }
    }
    if non_resource_wildcard {
        unexpected.push(format!("in {namespace}: wildcard non-resource rule"));
    }
    let expected = rbac::expected_grants(spec, namespace);
    for g in held.difference(&expected) {
        // Anything held beyond the expected set is extra, including an unrestricted form of a grant
        // that is expected only for one name.
        unexpected.push(format!("in {namespace}: {g}"));
    }
    if incomplete {
        // ADM-8. The review lists only what the authorizers that can enumerate rules grant (RBAC); a
        // webhook authorizer's grants are not listed. What is listed was compared above, and an extra
        // rule there still counts. Whether Guard holds what it needs is decided by the access reviews
        // of `confirmations`, which go through every authorizer.
        return (unexpected, Vec::new());
    }
    let missing = expected
        .difference(&held)
        .filter(|g| {
            // A grant without a name restriction covers the same grant restricted to a name.
            g.resource_name.is_none()
                || !held.contains(&Grant {
                    resource_name: None,
                    ..(*g).clone()
                })
        })
        .filter(|g| !rbac::baseline_grants().contains(g))
        .map(|g| format!("in {namespace}: {g}"))
        .collect();
    (unexpected, missing)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn rr(groups: &[&str], resources: &[&str], verbs: &[&str], names: &[&str]) -> ReviewedRule {
        let s = |v: &[&str]| v.iter().map(|x| x.to_string()).collect();
        ReviewedRule {
            api_groups: s(groups),
            resources: s(resources),
            verbs: s(verbs),
            resource_names: s(names),
        }
    }

    fn exact(spec: &RbacSpec, ns: &str) -> Vec<ReviewedRule> {
        rbac::expected_grants(spec, ns)
            .into_iter()
            .map(|g| {
                rr(
                    &[g.api_group.as_str()],
                    &[g.resource.as_str()],
                    &[g.verb.as_str()],
                    &g.resource_name
                        .iter()
                        .map(String::as_str)
                        .collect::<Vec<_>>(),
                )
            })
            .collect()
    }

    #[test]
    fn exact_rules_are_clean() {
        let spec = RbacSpec::new("odys-guard", &["shop".to_string()]);
        for ns in ["shop", "odys-guard"] {
            let (u, m) = compare(&spec, ns, &exact(&spec, ns), false, false);
            assert!(u.is_empty() && m.is_empty(), "{ns}: {u:?} {m:?}");
        }
    }

    #[test]
    fn extra_wildcard_and_missing_are_reported() {
        let spec = RbacSpec::new("odys-guard", &["shop".to_string()]);
        let mut rules = exact(&spec, "shop");
        rules.retain(|r| r.resources != ["pods/eviction"]);
        rules.push(rr(&[""], &["secrets"], &["get"], &[]));
        let (u, m) = compare(&spec, "shop", &rules, false, false);
        assert_eq!(u, vec!["in shop: get secrets.core".to_string()]);
        assert_eq!(m, vec!["in shop: create pods/eviction.core".to_string()]);
        let (u, _) = compare(
            &spec,
            "shop",
            &[rr(&["*"], &["*"], &["*"], &[])],
            true,
            true,
        );
        // The wildcard rule and the wildcard non-resource rule; an incomplete review adds no line.
        assert_eq!(u.len(), 2, "{u:?}");
    }

    // ADM-8: a review answered `incomplete` (a webhook authorizer in the chain) is still compared.

    #[test]
    fn an_incomplete_review_of_exactly_the_charts_rules_is_clean() {
        let spec = RbacSpec::new("odys-guard", &["shop".to_string()]);
        for ns in ["shop", "odys-guard"] {
            let (u, m) = compare(&spec, ns, &exact(&spec, ns), false, true);
            assert!(u.is_empty() && m.is_empty(), "{ns}: {u:?} {m:?}");
        }
    }

    #[test]
    fn an_incomplete_review_still_reports_a_listed_extra_rule() {
        let spec = RbacSpec::new("odys-guard", &["shop".to_string()]);
        let mut rules = exact(&spec, "shop");
        rules.push(rr(&[""], &["secrets"], &["get"], &[]));
        let (u, _) = compare(&spec, "shop", &rules, false, true);
        assert_eq!(u, vec!["in shop: get secrets.core".to_string()]);
    }

    #[test]
    fn an_incomplete_review_leaves_unlisted_grants_to_the_access_reviews() {
        // What a webhook authorizer grants is not listed; the access reviews confirm it instead.
        let spec = RbacSpec::new("odys-guard", &["shop".to_string()]);
        let mut rules = exact(&spec, "shop");
        rules.retain(|r| r.resources != ["pods/eviction"]);
        let (u, m) = compare(&spec, "shop", &rules, false, true);
        assert!(u.is_empty() && m.is_empty(), "{u:?} {m:?}");
    }

    #[test]
    fn a_grant_becomes_the_attributes_of_its_access_review() {
        let g = |group: &str, resource: &str, verb: &str, name: Option<&str>| Grant {
            api_group: group.into(),
            resource: resource.into(),
            verb: verb.into(),
            resource_name: name.map(String::from),
        };
        let q = AccessQuestion::of(Some("shop"), &g("", "pods/eviction", "create", None));
        assert_eq!(
            (
                q.group.as_str(),
                q.resource.as_str(),
                q.subresource.as_str()
            ),
            ("", "pods", "eviction")
        );
        assert_eq!(
            (q.verb.as_str(), q.namespace.as_deref(), q.name),
            ("create", Some("shop"), None)
        );
        let q = AccessQuestion::of(
            Some("odys-guard"),
            &g("", "configmaps", "update", Some("odys-guard-anchor")),
        );
        assert_eq!(
            (q.resource.as_str(), q.subresource.as_str()),
            ("configmaps", "")
        );
        assert_eq!(q.name.as_deref(), Some("odys-guard-anchor"));
        assert_eq!(
            q.to_string(),
            "update configmaps.core named odys-guard-anchor (in odys-guard)"
        );
        let q = AccessQuestion::of(None, &g("", "nodes", "list", None));
        assert_eq!(q.to_string(), "list nodes.core (cluster-wide)");
    }

    #[test]
    fn the_confirmations_cover_every_expected_grant_once() {
        let spec = RbacSpec::new("odys-guard", &["shop".to_string(), "web".to_string()]);
        let namespaces = [
            "odys-guard".to_string(),
            "shop".to_string(),
            "web".to_string(),
        ];
        let qs = confirmations(&spec, &namespaces);
        // The ClusterRole's grants once, cluster-wide.
        let cluster = rbac::expand(&rbac::cluster_rules(&spec));
        let asked_cluster: BTreeSet<Grant> = qs
            .iter()
            .filter(|(ns, _)| ns.is_none())
            .map(|(_, g)| g.clone())
            .collect();
        assert_eq!(asked_cluster, cluster);
        for ns in &namespaces {
            let asked: BTreeSet<Grant> = qs
                .iter()
                .filter(|(n, _)| n.as_deref() == Some(ns.as_str()))
                .map(|(_, g)| g.clone())
                .collect();
            let want: BTreeSet<Grant> = rbac::expected_grants(&spec, ns)
                .difference(&cluster)
                .filter(|g| !rbac::baseline_grants().contains(g))
                .cloned()
                .collect();
            assert_eq!(asked, want, "{ns}");
            assert!(!asked.is_empty(), "{ns}");
        }
        // Nothing twice, and never a baseline grant (`system:basic-user` differs between versions).
        let all: BTreeSet<_> = qs.iter().collect();
        assert_eq!(all.len(), qs.len());
        assert!(qs.iter().all(|(_, g)| !rbac::baseline_grants().contains(g)));
    }

    #[test]
    fn unnamed_grant_of_a_named_one_is_extra() {
        let spec = RbacSpec::new("odys-guard", &[]);
        let mut rules = exact(&spec, "odys-guard");
        rules.push(rr(&[""], &["configmaps"], &["get"], &[]));
        let (u, m) = compare(&spec, "odys-guard", &rules, false, false);
        assert_eq!(u, vec!["in odys-guard: get configmaps.core".to_string()]);
        assert!(m.is_empty());
    }
}
