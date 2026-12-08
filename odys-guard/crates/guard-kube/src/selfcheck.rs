//! The start-up permission self-check (DESIGN.md section 8, SECURITY.md section 4): the things Guard
//! must never be able to do, asked with SelfSubjectAccessReviews, and the rules it holds, read with
//! SelfSubjectRulesReviews and compared with what `rbac` generates.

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

/// Compare a rules review of `namespace` with what Guard should hold there. Returns `(unexpected,
/// missing)`, each a list of readable lines.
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
    if incomplete {
        unexpected.push(format!(
            "in {namespace}: the rules review is incomplete, so the permissions cannot be verified"
        ));
    }
    let expected = rbac::expected_grants(spec, namespace);
    for g in held.difference(&expected) {
        // A name-restricted grant is covered by the same grant without a name restriction only when
        // that one is expected too; otherwise it is extra.
        unexpected.push(format!("in {namespace}: {g}"));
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
        assert_eq!(u.len(), 3);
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
