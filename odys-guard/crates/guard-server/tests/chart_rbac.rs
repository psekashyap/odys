//! The chart's Roles and ClusterRole against the start-up self-check's expectation
//! (`serve::expected_rbac`, `guard_kube::rbac`). Both are meant to be SECURITY.md section 4 exactly; a
//! difference makes Guard refuse to start under the chart's default `server.strictRbac`. Each case
//! renders the chart with `helm template`, loads the policy and server config the chart renders, and
//! compares grants. Skipped, with a note, when `helm` is not on `PATH`.

use guard_kube::rbac::{Grant, cluster_rules, expand, guard_namespace_rules, namespace_rules};
use guard_server::config::ServerConfig;
use guard_server::serve::expected_rbac;
use serde_json::Value;
use std::collections::BTreeSet;
use std::path::PathBuf;
use std::process::Command;

const NS: &str = "odys-guard";
const RELEASE: &str = "odys-guard";

fn chart() -> PathBuf {
    PathBuf::from(env!("CARGO_MANIFEST_DIR")).join("../../deploy/helm/odys-guard")
}

fn render(set: &[&str]) -> Option<Vec<Value>> {
    let mut cmd = Command::new("helm");
    cmd.args(["template", RELEASE]).arg(chart()).args([
        "--namespace",
        NS,
        "--kube-version",
        "1.37.0",
    ]);
    for s in set {
        cmd.args(["--set", s]);
    }
    let out = match cmd.output() {
        Ok(o) => o,
        Err(_) => {
            eprintln!("chart_rbac: skipped (helm is not on PATH)");
            return None;
        }
    };
    assert!(
        out.status.success(),
        "helm template: {}",
        String::from_utf8_lossy(&out.stderr)
    );
    let text = String::from_utf8_lossy(&out.stdout).into_owned();
    let mut docs = Vec::new();
    let mut cur = String::new();
    for line in text.lines().chain(std::iter::once("---")) {
        if line == "---" {
            if cur
                .lines()
                .any(|l| !l.starts_with('#') && !l.trim().is_empty())
            {
                docs.push(serde_saphyr::from_str::<Value>(&cur).expect("rendered YAML parses"));
            }
            cur.clear();
        } else {
            cur.push_str(line);
            cur.push('\n');
        }
    }
    Some(docs)
}

fn find<'a>(docs: &'a [Value], kind: &str, name: &str, ns: Option<&str>) -> &'a Value {
    docs.iter()
        .find(|d| {
            d["kind"] == kind
                && d["metadata"]["name"] == name
                && ns.is_none_or(|n| d["metadata"]["namespace"] == n)
        })
        .unwrap_or_else(|| panic!("no {kind} {name} in {ns:?}"))
}

fn grants(role: &Value) -> BTreeSet<Grant> {
    let mut out = BTreeSet::new();
    for r in role["rules"].as_array().expect("rules") {
        let strs = |k: &str| -> Vec<String> {
            r[k].as_array()
                .map(|a| {
                    a.iter()
                        .map(|v| v.as_str().expect("a string in a rule").to_string())
                        .collect()
                })
                .unwrap_or_default()
        };
        let names: Vec<Option<String>> = match strs("resourceNames") {
            n if n.is_empty() => vec![None],
            n => n.into_iter().map(Some).collect(),
        };
        for g in strs("apiGroups") {
            for res in strs("resources") {
                for verb in strs("verbs") {
                    for n in &names {
                        out.insert(Grant {
                            api_group: g.clone(),
                            resource: res.clone(),
                            verb: verb.clone(),
                            resource_name: n.clone(),
                        });
                    }
                }
            }
        }
    }
    out
}

fn data<'a>(docs: &'a [Value], name: &str, key: &str) -> &'a str {
    find(docs, "ConfigMap", name, Some(NS))["data"][key]
        .as_str()
        .unwrap_or_else(|| panic!("{name}: no {key}"))
}

/// Render with `set` plus one allowed namespace `shop`, and compare the three rule sets.
fn same_as_self_check(set: &[&str]) {
    let mut all = vec!["policy.namespaces.allow={shop}"];
    all.extend_from_slice(set);
    let Some(docs) = render(&all) else { return };
    let cfg: ServerConfig =
        serde_saphyr::from_str(data(&docs, &format!("{RELEASE}-config"), "server.yaml"))
            .expect("rendered server config parses");
    let policy = guard_core::policy::load_policy_str(
        data(&docs, &format!("{RELEASE}-policy"), "policy.yaml"),
        &cfg.guard_namespace,
    )
    .expect("rendered policy loads");
    let spec = expected_rbac(&cfg, &policy, &["shop".to_string()]);
    let cases = [
        (
            "Role in shop",
            grants(find(&docs, "Role", RELEASE, Some("shop"))),
            expand(&namespace_rules(&spec)),
        ),
        (
            "Role in Guard's namespace",
            grants(find(&docs, "Role", &format!("{RELEASE}-self"), Some(NS))),
            expand(&guard_namespace_rules(&spec)),
        ),
        (
            "ClusterRole",
            grants(find(&docs, "ClusterRole", &format!("{NS}-{RELEASE}"), None)),
            expand(&cluster_rules(&spec)),
        ),
    ];
    for (what, chart, expected) in cases {
        let extra: Vec<String> = chart.difference(&expected).map(|g| g.to_string()).collect();
        let missing: Vec<String> = expected.difference(&chart).map(|g| g.to_string()).collect();
        assert!(
            extra.is_empty() && missing.is_empty(),
            "{set:?}: {what}: the chart grants beyond the self-check {extra:?}; it lacks {missing:?}"
        );
    }
}

#[test]
fn the_default_chart_matches_the_self_check() {
    same_as_self_check(&[]);
}

#[test]
fn delete_without_eviction_matches_the_self_check() {
    same_as_self_check(&["policy.actions.delete_pod.evict=false"]);
}

#[test]
fn cordon_on_matches_the_self_check() {
    same_as_self_check(&[
        "policy.experimental.cordon=true",
        "policy.actions.cordon.tier=approval",
        "policy.actions.uncordon.tier=auto",
    ]);
}

#[test]
fn node_tiers_without_the_switch_grant_no_node_patch() {
    same_as_self_check(&[
        "policy.actions.cordon.tier=approval",
        "policy.actions.uncordon.tier=auto",
    ]);
}

#[test]
fn serviceaccount_auth_matches_the_self_check() {
    same_as_self_check(&["server.serviceAccountAuth.enabled=true"]);
}

/// Security review (checkpoint d), area `admission`: the switch combinations the tests above leave out.
/// The chart and the self-check agree in each (a difference would be a silent over-grant, or a Guard
/// that refuses to start under `server.strictRbac`).
#[test]
fn review_more_switch_combinations_match_the_self_check() {
    let cases: [&[&str]; 8] = [
        // A renamed STOP ConfigMap: the chart writes the name into the policy, the Role and the binding.
        &["stop.configmap=halt"],
        // No in-cluster anchor: the anchor rule stays on both sides (SECURITY.md section 4 lists it
        // unconditionally).
        &["server.auditAnchor=none"],
        // One node tier `deny`, the other not: node patch is granted and expected.
        &[
            "policy.experimental.cordon=true",
            "policy.actions.cordon.tier=deny",
            "policy.actions.uncordon.tier=auto",
        ],
        &[
            "policy.experimental.cordon=true",
            "policy.actions.cordon.tier=approval",
            "policy.actions.uncordon.tier=deny",
        ],
        // The switch on with both tiers at the chart default `deny`: no node patch on either side.
        &["policy.experimental.cordon=true"],
        // Everything at once.
        &[
            "policy.actions.delete_pod.evict=false",
            "policy.experimental.cordon=true",
            "policy.actions.cordon.tier=approval",
            "server.serviceAccountAuth.enabled=true",
            "stop.configmap=halt",
            "server.auditAnchor=none",
        ],
        // Database credentials and the workload switch add no Kubernetes permission.
        &[
            "databaseCredentials[0].name=orders",
            "databaseCredentials[0].existingSecret=orders-db",
            "policy.experimental.statefulset_daemonset=true",
        ],
        // The admission and hardening switches: none of them changes Guard's RBAC.
        &[
            "admission.enabled=false",
            "server.strictRbac=false",
            "networkPolicy.enabled=false",
        ],
    ];
    for set in cases {
        same_as_self_check(set);
    }
}

/// Security review (checkpoint d): nothing in the rendered RBAC goes beyond SECURITY.md section 4 in
/// form either: no wildcard, no Secret, no exec-like or token subresource, no `create` or `delete` on
/// ConfigMaps, every ConfigMap rule carries `resourceNames`, `delete` only on pods, and every binding
/// names Guard's ServiceAccount in Guard's namespace and nothing else.
#[test]
fn review_rendered_rbac_has_no_wildcard_secret_or_unnamed_configmap_rule() {
    let Some(docs) = render(&[
        "policy.namespaces.allow={shop,pay}",
        "policy.actions.delete_pod.evict=false",
        "policy.experimental.cordon=true",
        "policy.actions.cordon.tier=approval",
        "server.serviceAccountAuth.enabled=true",
    ]) else {
        return;
    };
    let mut roles = 0;
    let mut bindings = 0;
    for d in &docs {
        let kind = d["kind"].as_str().unwrap_or("");
        if kind == "Role" || kind == "ClusterRole" {
            roles += 1;
            let ns = d["metadata"]["namespace"].as_str();
            assert!(
                matches!(ns, None | Some("shop") | Some("pay") | Some(NS)),
                "a Role in {ns:?}"
            );
            for g in grants(d) {
                let text = g.to_string();
                assert!(
                    g.api_group != "*" && g.resource != "*" && g.verb != "*",
                    "wildcard: {text}"
                );
                assert!(!g.resource.ends_with("/*"), "{text}");
                assert!(g.resource != "secrets", "{text}");
                for sub in [
                    "exec",
                    "attach",
                    "portforward",
                    "ephemeralcontainers",
                    "proxy",
                    "token",
                    "status",
                ] {
                    assert!(!g.resource.ends_with(&format!("/{sub}")), "{text}");
                }
                assert!(
                    !matches!(g.verb.as_str(), "impersonate" | "escalate" | "bind"),
                    "{text}"
                );
                if g.resource == "configmaps" {
                    assert!(g.resource_name.is_some(), "unnamed ConfigMap rule: {text}");
                    assert!(matches!(g.verb.as_str(), "get" | "update"), "{text}");
                    assert_eq!(ns, Some(NS), "{text}");
                }
                if g.verb == "delete" {
                    assert_eq!(g.resource, "pods", "{text}");
                }
            }
        }
        if kind == "RoleBinding" || kind == "ClusterRoleBinding" {
            bindings += 1;
            let subjects = d["subjects"].as_array().expect("subjects");
            assert_eq!(subjects.len(), 1, "{d}");
            assert_eq!(subjects[0]["kind"], "ServiceAccount");
            assert_eq!(subjects[0]["name"], RELEASE);
            assert_eq!(subjects[0]["namespace"], NS);
        }
    }
    assert_eq!((roles, bindings), (4, 4));
    let sa = find(&docs, "ServiceAccount", RELEASE, Some(NS));
    assert_eq!(sa["automountServiceAccountToken"], false);
}
