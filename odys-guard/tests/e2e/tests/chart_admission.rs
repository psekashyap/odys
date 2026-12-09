//! The chart's four admission policies, as rendered by `helm template` (DESIGN.md section 12.5,
//! SECURITY.md section 6.2). These check the shape of what the chart installs; whether the API server
//! enforces it is for the kind suite (`tests/lane_b.rs`). Skipped, with a note, when `helm` is not on
//! `PATH` (the CI chart job runs `deploy/admission/generate.sh`, which renders the same objects).

use guard_e2e::workspace_dir;
use serde_json::{Value, json};
use std::process::Command;

const GUARD_SA: &str = "system:serviceaccount:odys-guard:odys-guard";

/// Every object `helm template` renders for release `odys-guard` in namespace `odys-guard`, or `None`
/// without helm. Panics when helm refuses the values (see [`render_err`] for that case).
fn render(set: &[&str]) -> Option<Vec<Value>> {
    render_in("odys-guard", "odys-guard", set).map(|r| r.expect("helm template"))
}

fn render_in(release: &str, ns: &str, set: &[&str]) -> Option<Result<Vec<Value>, String>> {
    let chart = workspace_dir().join("deploy/helm/odys-guard");
    let mut cmd = Command::new("helm");
    cmd.args(["template", release]).arg(&chart).args([
        "--namespace",
        ns,
        "--kube-version",
        "1.37.0",
    ]);
    for s in set {
        cmd.args(["--set", s]);
    }
    let out = match cmd.output() {
        Ok(o) => o,
        Err(_) => {
            eprintln!("chart_admission: skipped (helm is not on PATH)");
            return None;
        }
    };
    if !out.status.success() {
        return Some(Err(String::from_utf8_lossy(&out.stderr).into_owned()));
    }
    let text = String::from_utf8_lossy(&out.stdout).into_owned();
    let mut docs = Vec::new();
    let mut cur = String::new();
    for line in text.lines().chain(std::iter::once("---")) {
        if line == "---" {
            if cur
                .trim()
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
    Some(Ok(docs))
}

fn render_err(set: &[&str]) -> Option<String> {
    match render_in("odys-guard", "odys-guard", set)? {
        Ok(_) => panic!("helm template accepted {set:?}"),
        Err(e) => Some(e),
    }
}

fn find<'a>(docs: &'a [Value], kind: &str, name: &str) -> Option<&'a Value> {
    docs.iter()
        .find(|d| d["kind"] == json!(kind) && d["metadata"]["name"] == json!(name))
}

fn policy<'a>(docs: &'a [Value], short: &str) -> &'a Value {
    let name = format!("{short}.guard.odys.dev");
    find(docs, "ValidatingAdmissionPolicy", &name).unwrap_or_else(|| panic!("no policy {name}"))
}

fn binding<'a>(docs: &'a [Value], short: &str) -> &'a Value {
    let name = format!("{short}.guard.odys.dev");
    let b = find(docs, "ValidatingAdmissionPolicyBinding", &name)
        .unwrap_or_else(|| panic!("no binding {name}"));
    assert_eq!(b["spec"]["policyName"], json!(name));
    b
}

fn policy_names(docs: &[Value]) -> Vec<String> {
    let mut v: Vec<String> = docs
        .iter()
        .filter(|d| d["kind"] == json!("ValidatingAdmissionPolicy"))
        .filter_map(|d| d["metadata"]["name"].as_str().map(str::to_string))
        .collect();
    v.sort();
    v
}

fn binding_names(docs: &[Value]) -> Vec<String> {
    let mut v: Vec<String> = docs
        .iter()
        .filter(|d| d["kind"] == json!("ValidatingAdmissionPolicyBinding"))
        .filter_map(|d| d["metadata"]["name"].as_str().map(str::to_string))
        .collect();
    v.sort();
    v
}

/// The text of the one match condition.
fn condition(p: &Value) -> String {
    let conds = p["spec"]["matchConditions"]
        .as_array()
        .expect("matchConditions");
    assert_eq!(conds.len(), 1, "{conds:?}");
    conds[0]["expression"]
        .as_str()
        .expect("expression")
        .to_string()
}

/// (group, resource, operation, scope) for every resource rule.
fn rules(p: &Value) -> Vec<(String, String, String, String)> {
    let mut out = Vec::new();
    for r in p["spec"]["matchConstraints"]["resourceRules"]
        .as_array()
        .expect("resourceRules")
    {
        for g in r["apiGroups"].as_array().expect("apiGroups") {
            for res in r["resources"].as_array().expect("resources") {
                for op in r["operations"].as_array().expect("operations") {
                    out.push((
                        g.as_str().unwrap_or("").to_string(),
                        res.as_str().unwrap_or("").to_string(),
                        op.as_str().unwrap_or("").to_string(),
                        r["scope"].as_str().unwrap_or("").to_string(),
                    ));
                }
            }
        }
    }
    out
}

fn has_rule(p: &Value, group: &str, resource: &str, op: &str, scope: &str) -> bool {
    rules(p)
        .iter()
        .any(|(g, r, o, s)| g == group && r == resource && o == op && s == scope)
}

#[test]
fn defaults_install_workloads_namespaces_and_stop_but_not_nodes() {
    let Some(docs) = render(&[]) else { return };
    let want = vec![
        "guard-namespaces.guard.odys.dev".to_string(),
        "guard-stop.guard.odys.dev".to_string(),
        "guard-workloads.guard.odys.dev".to_string(),
    ];
    assert_eq!(policy_names(&docs), want);
    assert_eq!(binding_names(&docs), want);
}

#[test]
fn admission_disabled_installs_no_policy() {
    let Some(docs) = render(&["admission.enabled=false", "admission.nodes.enabled=true"]) else {
        return;
    };
    assert!(policy_names(&docs).is_empty());
    assert!(binding_names(&docs).is_empty());
}

#[test]
fn each_policy_has_its_own_switch() {
    let Some(docs) = render(&[
        "admission.namespaces.enabled=false",
        "admission.stop.enabled=false",
    ]) else {
        return;
    };
    assert_eq!(
        policy_names(&docs),
        vec!["guard-workloads.guard.odys.dev".to_string()]
    );
    let Some(docs) = render(&[
        "admission.workloads.enabled=false",
        "admission.namespaces.enabled=false",
    ]) else {
        return;
    };
    assert_eq!(
        policy_names(&docs),
        vec!["guard-stop.guard.odys.dev".to_string()]
    );
    let Some(docs) = render(&["admission.nodes.enabled=true"]) else {
        return;
    };
    assert_eq!(policy_names(&docs).len(), 4);
}

#[test]
fn namespaces_policy_is_cluster_scoped_unselected_and_does_not_exempt_guard() {
    let Some(docs) = render(&[]) else { return };
    let p = policy(&docs, "guard-namespaces");
    assert_eq!(p["spec"]["failurePolicy"], json!("Fail"));
    let mut got = rules(p);
    got.sort();
    assert_eq!(
        got,
        vec![
            (
                "".into(),
                "namespaces".into(),
                "DELETE".into(),
                "Cluster".into()
            ),
            (
                "".into(),
                "namespaces".into(),
                "UPDATE".into(),
                "Cluster".into()
            ),
            // The status and finalize strategies keep metadata.labels, so either could remove the
            // label; the namespace controller is exempt by name.
            (
                "".into(),
                "namespaces/finalize".into(),
                "UPDATE".into(),
                "Cluster".into()
            ),
            (
                "".into(),
                "namespaces/status".into(),
                "UPDATE".into(),
                "Cluster".into()
            ),
        ]
    );
    let cond = condition(p);
    assert!(cond.contains("\"system:serviceaccount:kube-system:namespace-controller\""));
    assert!(cond.contains("\"system:kube-controller-manager\""));
    assert!(!cond.contains(GUARD_SA), "Guard is not exempt: {cond}");
    // The decision reads the stored object's label (object is null on DELETE).
    let text = serde_json::to_string(&p["spec"]).expect("json");
    assert!(text.contains("oldObject"), "{text}");
    assert!(text.contains("guard.odys.dev/protected"), "{text}");
    let b = binding(&docs, "guard-namespaces");
    assert!(b["spec"]["matchResources"].is_null(), "no selector: {b}");
    assert_eq!(b["spec"]["validationActions"], json!(["Warn", "Audit"]));
    let Some(docs) = render(&["admission.validationActions={Deny}"]) else {
        return;
    };
    assert_eq!(
        binding(&docs, "guard-namespaces")["spec"]["validationActions"],
        json!(["Deny"])
    );
}

#[test]
fn nodes_policy_matches_node_updates_and_exempts_guard() {
    let Some(docs) = render(&[
        "admission.nodes.enabled=true",
        "admission.exempt.users={system:serviceaccount:kube-system:cluster-autoscaler}",
    ]) else {
        return;
    };
    let p = policy(&docs, "guard-nodes");
    assert_eq!(
        rules(p),
        vec![("".into(), "nodes".into(), "UPDATE".into(), "Cluster".into())]
    );
    let cond = condition(p);
    for exempt in [
        GUARD_SA,
        "system:kube-controller-manager",
        "system:serviceaccount:kube-system:node-controller",
        "system:serviceaccount:kube-system:cluster-autoscaler",
        "system:nodes",
    ] {
        assert!(cond.contains(&format!("\"{exempt}\"")), "{exempt}: {cond}");
    }
    let text = serde_json::to_string(&p["spec"]).expect("json");
    assert!(text.contains("unschedulable"), "{text}");
    let b = binding(&docs, "guard-nodes");
    assert!(b["spec"]["matchResources"].is_null(), "{b}");
    assert_eq!(b["spec"]["validationActions"], json!(["Warn", "Audit"]));
}

#[test]
fn stop_binding_always_denies_and_names_the_param_namespace() {
    let Some(Ok(docs)) = render_in(
        "g",
        "ops",
        &[
            "admission.validationActions={Warn,Audit}",
            "stop.configmap=halt",
            "policy.stop.configmap=halt",
        ],
    ) else {
        return;
    };
    let p = policy(&docs, "guard-stop");
    assert_eq!(p["spec"]["failurePolicy"], json!("Fail"));
    assert_eq!(
        p["spec"]["paramKind"],
        json!({"apiVersion": "v1", "kind": "ConfigMap"})
    );
    assert_eq!(
        condition(p),
        "request.userInfo.username == \"system:serviceaccount:ops:g\""
    );
    let b = binding(&docs, "guard-stop");
    assert_eq!(b["spec"]["validationActions"], json!(["Deny"]));
    assert_eq!(
        b["spec"]["paramRef"],
        json!({"name": "halt", "namespace": "ops", "parameterNotFoundAction": "Allow"})
    );
    assert!(
        b["spec"]["matchResources"].is_null(),
        "every namespace: {b}"
    );
}

#[test]
fn stop_matches_guards_writes_and_never_its_configmaps_or_events() {
    let Some(docs) = render(&["admission.matchEvictions=false"]) else {
        return;
    };
    let p = policy(&docs, "guard-stop");
    for (g, r, op, scope) in [
        ("apps", "deployments", "UPDATE", "Namespaced"),
        ("apps", "statefulsets", "UPDATE", "Namespaced"),
        ("apps", "daemonsets", "UPDATE", "Namespaced"),
        ("apps", "deployments/scale", "UPDATE", "Namespaced"),
        ("apps", "statefulsets/scale", "UPDATE", "Namespaced"),
        ("", "pods", "DELETE", "Namespaced"),
        ("", "pods/eviction", "CREATE", "Namespaced"),
        ("", "nodes", "UPDATE", "Cluster"),
    ] {
        assert!(has_rule(p, g, r, op, scope), "{g}/{r} {op} {scope}");
    }
    for (_, r, _, _) in rules(p) {
        assert!(
            !r.starts_with("configmaps") && !r.starts_with("events") && r != "*",
            "guard-stop must not match {r}"
        );
    }
    // guard-workloads keeps the default: no evictions.
    let w = policy(&docs, "guard-workloads");
    assert!(!has_rule(w, "", "pods/eviction", "CREATE", "Namespaced"));
}

#[test]
fn stop_shares_the_built_in_rules_but_never_the_extra_resources() {
    // SECURITY.md section 6.3 suggests extraResources for ConfigMaps. guard-stop must not pick them up:
    // it has no namespace selector, and Guard's anchor writes and Events must go on during STOP.
    let Some(docs) = render(&[
        "admission.extraResources[0].apiGroups={,events.k8s.io}",
        "admission.extraResources[0].apiVersions={*}",
        "admission.extraResources[0].operations={CREATE,UPDATE,DELETE}",
        "admission.extraResources[0].resources={configmaps,events}",
        "admission.extraResources[1].apiGroups={batch}",
        "admission.extraResources[1].apiVersions={*}",
        "admission.extraResources[1].operations={DELETE}",
        "admission.extraResources[1].resources={jobs}",
    ]) else {
        return;
    };
    let w = policy(&docs, "guard-workloads");
    let s = policy(&docs, "guard-stop");
    assert!(has_rule(w, "", "configmaps", "UPDATE", "Namespaced"));
    assert!(has_rule(w, "batch", "jobs", "DELETE", "Namespaced"));
    let extra = |r: &str| r.starts_with("configmaps") || r.starts_with("events") || r == "jobs";
    for rule in rules(w) {
        if !extra(&rule.1) {
            assert!(rules(s).contains(&rule), "{rule:?} missing from guard-stop");
        }
    }
    for (g, r, op, _) in rules(s) {
        assert!(
            !extra(&r) && r != "*",
            "guard-stop must not match {g}/{r} {op}"
        );
    }
}

#[test]
fn broad_exempt_groups_are_refused_for_every_policy() {
    let Some(err) = render_err(&[
        "admission.workloads.enabled=false",
        "admission.nodes.enabled=true",
        "admission.exempt.groups={system:authenticated}",
    ]) else {
        return;
    };
    assert!(err.contains("system:authenticated"), "{err}");
}

#[test]
fn deny_with_warn_or_an_unknown_action_is_refused() {
    for (set, want) in [
        (
            "admission.validationActions={Deny,Warn}",
            "cannot be combined",
        ),
        (
            "admission.validationActions={Warn,Deny,Audit}",
            "cannot be combined",
        ),
        // The schema or the template refuses these; either names the value.
        (
            "admission.validationActions={Deny,Block}",
            "validationActions",
        ),
        (
            "admission.validationActions={Deny,Deny}",
            "validationActions",
        ),
    ] {
        let Some(err) = render_err(&[set]) else {
            return;
        };
        assert!(err.contains(want), "{set}: {err}");
    }
}

/// What the chart tells Guard about the installed policies, for `guard status`: the first three's
/// validationActions (empty when none of them is installed) and, apart, whether guard-stop is.
fn server_admission(set: &[&str]) -> Option<(Value, Value)> {
    let docs = render(set)?;
    let cm = find(&docs, "ConfigMap", "odys-guard-config").expect("server ConfigMap");
    let text = cm["data"]["server.yaml"].as_str().expect("server.yaml");
    let v: Value = serde_saphyr::from_str(text).expect("server.yaml parses");
    Some((
        v["admission_validation_actions"].clone(),
        v["admission_stop"].clone(),
    ))
}

#[test]
fn server_config_reports_guard_stop_apart_from_the_other_policies() {
    let Some(got) = server_admission(&[]) else {
        return;
    };
    assert_eq!(got, (json!(["Warn", "Audit"]), json!(true)));
    let only_stop = [
        "admission.workloads.enabled=false",
        "admission.namespaces.enabled=false",
    ];
    assert_eq!(
        server_admission(&only_stop).expect("helm"),
        (json!([]), json!(true))
    );
    assert_eq!(
        server_admission(&["admission.stop.enabled=false"]).expect("helm"),
        (json!(["Warn", "Audit"]), json!(false))
    );
    assert_eq!(
        server_admission(&["admission.enabled=false"]).expect("helm"),
        (json!([]), json!(false))
    );
}

/// The break-glass group (SECURITY.md section 6.2): one documented group is exempt from the three
/// policies that constrain other identities, whatever the values say, so that an administrator can
/// always reach a protected namespace, a protected Namespace object and the nodes while the policies
/// deny. It is not an exemption from guard-stop, which matches only Guard's own ServiceAccount.
const BREAK_GLASS: &str = "guard.odys.dev:break-glass";

#[test]
fn the_break_glass_group_is_exempt_from_every_policy_that_constrains_others() {
    let Some(docs) = render(&["admission.nodes.enabled=true"]) else {
        return;
    };
    for short in ["guard-workloads", "guard-namespaces", "guard-nodes"] {
        let c = condition(policy(&docs, short));
        assert!(
            c.contains("request.userInfo.groups.exists(g, g in [") && c.contains(BREAK_GLASS),
            "{short} does not exempt the break-glass group: {c}"
        );
    }
    // STOP still holds for Guard's own identity, whatever groups a request names.
    let stop = condition(policy(&docs, "guard-stop"));
    assert!(!stop.contains(BREAK_GLASS), "{stop}");
    assert!(!stop.contains("groups"), "{stop}");
}

#[test]
fn the_break_glass_group_cannot_be_removed_and_stays_beside_the_operators_list() {
    // With the operator's own exemptions, it is still there.
    let Some(docs) = render(&[
        "admission.nodes.enabled=true",
        "admission.exempt.groups={ci:deployers}",
        "admission.exempt.users={system:serviceaccount:argocd:argocd-application-controller}",
    ]) else {
        return;
    };
    for short in ["guard-workloads", "guard-namespaces", "guard-nodes"] {
        let c = condition(policy(&docs, short));
        assert!(
            c.contains(BREAK_GLASS) && c.contains("ci:deployers"),
            "{short}: {c}"
        );
    }
    // It can be renamed, never emptied, and never set to a group that holds everybody.
    let docs = render(&["admission.breakGlass.group=acme:sre-break-glass"]).expect("helm");
    let c = condition(policy(&docs, "guard-workloads"));
    assert!(
        c.contains("acme:sre-break-glass") && !c.contains(BREAK_GLASS),
        "{c}"
    );
    // (The values schema refuses the empty name; the template refuses a removed key.)
    let err = render_err(&["admission.breakGlass.group="]).expect("helm");
    assert!(err.contains("breakGlass/group"), "{err}");
    let err = render_err(&["admission.breakGlass=null"]).expect("helm");
    assert!(err.contains("admission.breakGlass.group"), "{err}");
    for broad in [
        "system:authenticated",
        "system:unauthenticated",
        "system:serviceaccounts",
        "system:nodes",
    ] {
        let err = render_err(&[&format!("admission.breakGlass.group={broad}")]).expect("helm");
        assert!(err.contains("admission.breakGlass.group"), "{broad}: {err}");
    }
}
