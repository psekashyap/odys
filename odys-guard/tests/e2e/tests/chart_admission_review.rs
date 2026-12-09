//! Security review (checkpoint d), area `admission`: what the chart renders, asserted as it is today.
//! Every test named `finding_*` PASSES while the weakness it describes is present and fails once the
//! chart closes it; docs/SECURITY-REVIEW.md lists each with its severity. Like
//! `chart_admission.rs`, these render with `helm template` and are skipped, with a note, when `helm`
//! is not on `PATH`.

use guard_e2e::workspace_dir;
use serde_json::{Value, json};
use std::process::Command;

const DENY: &str = "admission.validationActions={Deny}";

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
            eprintln!("chart_admission_review: skipped (helm is not on PATH)");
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

fn render(set: &[&str]) -> Option<Vec<Value>> {
    render_in("odys-guard", "odys-guard", set).map(|r| r.expect("helm template"))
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
    find(docs, "ValidatingAdmissionPolicyBinding", &name)
        .unwrap_or_else(|| panic!("no binding {name}"))
}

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

/// (group, resource, operation) for every resource rule.
fn rules(p: &Value) -> Vec<(String, String, String)> {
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
                    ));
                }
            }
        }
    }
    out
}

fn matches(p: &Value, group: &str, resource: &str, op: &str) -> bool {
    rules(p).iter().any(|(g, r, o)| {
        (g == group || g == "*") && (r == resource || r == "*/*") && (o == op || o == "*")
    })
}

/// The quoted string literals of the CEL list that follows `marker` in `cond`.
fn literals_after(cond: &str, marker: &str) -> Vec<String> {
    let Some(start) = cond.find(marker) else {
        return Vec::new();
    };
    let rest = &cond[start + marker.len()..];
    let end = rest.find(']').expect("list end");
    rest[..end]
        .split(',')
        .map(|s| s.trim().trim_matches('"').to_string())
        .filter(|s| !s.is_empty())
        .collect()
}

// ---------------------------------------------------------------------------------------------------
// ADM-1 (closed). The status subresources of the matched workloads are matched.
// ---------------------------------------------------------------------------------------------------

/// The API server's status strategies for Deployments, StatefulSets, DaemonSets and ReplicaSets reset
/// `spec` only, so a write to `/status` carries `metadata.ownerReferences`, finalizers and annotations
/// through; a dangling ownerReference makes the garbage collector, which is exempt, delete the
/// workload. guard-workloads (and guard-stop, which shares the rules) matches the four status
/// subresources; their regular writers, the four workload controllers, are exempt. Lane B `b09` shows
/// the refusal on kind.
#[test]
fn the_status_subresources_of_the_matched_workloads_are_matched() {
    let Some(docs) = render(&[DENY]) else { return };
    let w = policy(&docs, "guard-workloads");
    let stop = policy(&docs, "guard-stop");
    for r in [
        "deployments",
        "statefulsets",
        "daemonsets",
        "replicasets",
        "deployments/scale",
        "statefulsets/scale",
        "replicasets/scale",
    ] {
        for op in ["CREATE", "UPDATE", "DELETE"] {
            assert!(matches(w, "apps", r, op), "{r} {op}");
        }
    }
    for r in [
        "deployments/status",
        "statefulsets/status",
        "daemonsets/status",
        "replicasets/status",
    ] {
        assert!(matches(w, "apps", r, "UPDATE"), "guard-workloads: {r}");
        assert!(matches(stop, "apps", r, "UPDATE"), "guard-stop: {r}");
    }
    // Every controller that writes these subresources is exempt from guard-workloads.
    let cond = condition(w);
    for c in [
        "deployment-controller",
        "replicaset-controller",
        "statefulset-controller",
        "daemon-set-controller",
        "generic-garbage-collector",
    ] {
        assert!(
            cond.contains(&format!("\"system:serviceaccount:kube-system:{c}\"")),
            "{c}: {cond}"
        );
    }
}

// ---------------------------------------------------------------------------------------------------
// ADM-2. Port-forward is matched; the API server's proxy to the same pods is not.
// ---------------------------------------------------------------------------------------------------

/// `matchExec` matches CONNECT on `pods/exec`, `pods/attach` and `pods/portforward`. The API server
/// also proxies HTTP to a pod or a Service (`pods/proxy`, `services/proxy`; CONNECT in admission), and
/// the built-in `edit` ClusterRole grants both. A caller refused a port-forward in a protected
/// namespace reaches the same pod port with `kubectl get --raw .../pods/<pod>:<port>/proxy/`.
#[test]
fn finding_port_forward_is_matched_but_the_api_server_proxy_is_not() {
    let Some(docs) = render(&[DENY]) else { return };
    let w = policy(&docs, "guard-workloads");
    for r in ["pods/exec", "pods/attach", "pods/portforward"] {
        assert!(matches(w, "", r, "CONNECT"), "{r}");
    }
    for r in ["pods/proxy", "services/proxy"] {
        assert!(
            !matches(w, "", r, "CONNECT"),
            "{r} is matched now: ADM-2 is closed, delete this test"
        );
    }
}

// ---------------------------------------------------------------------------------------------------
// ADM-3. The label is a one-way door and nothing keeps it off Guard's own namespace or kube-system.
// ---------------------------------------------------------------------------------------------------

/// guard-workloads selects namespaces by the label alone: no exclusion of the release namespace or of
/// `kube-system` in the binding, in the rules or in the match condition. guard-namespaces rejects only
/// the removal of the label, never its addition, and exempts no administrator. So whoever may patch a
/// Namespace can put Guard's own namespace under guard-workloads; with `[Deny]` the operators' one
/// route to the admin listener (`kubectl port-forward`, CONNECT on `pods/portforward`) is refused, and
/// so are a restart, an upgrade or an uninstall of Guard's Deployment, and nobody who is not exempt
/// can take the label off again.
#[test]
fn finding_nothing_keeps_the_label_off_guards_namespace_or_kube_system() {
    let Some(docs) = render(&[DENY]) else { return };
    let b = binding(&docs, "guard-workloads");
    assert_eq!(b["spec"]["validationActions"], json!(["Deny"]));
    // The selector is the label and nothing else.
    assert_eq!(
        b["spec"]["matchResources"],
        json!({"namespaceSelector": {"matchLabels": {"guard.odys.dev/protected": "true"}}}),
        "an exclusion was added: ADM-3 may be closed"
    );
    let w = policy(&docs, "guard-workloads");
    assert!(w["spec"]["matchConstraints"]["excludeResourceRules"].is_null());
    assert!(w["spec"]["matchConstraints"]["namespaceSelector"].is_null());
    let cond = condition(w);
    assert!(
        !cond.contains("request.namespace") && !cond.contains("kube-system\"]"),
        "{cond}"
    );
    // What a labelled Guard namespace loses: the admin listener's only route, and Guard's own rollout.
    assert!(matches(w, "", "pods/portforward", "CONNECT"));
    assert!(matches(w, "apps", "deployments", "UPDATE"));
    assert!(matches(w, "apps", "deployments", "DELETE"));
    assert!(matches(w, "", "pods", "DELETE"));
    // guard-namespaces: both validations pass whenever the stored object is not protected, so adding
    // the label is never rejected; and once it is there, removing it is.
    let n = policy(&docs, "guard-namespaces");
    let vals: Vec<&str> = n["spec"]["validations"]
        .as_array()
        .expect("validations")
        .iter()
        .map(|v| v["expression"].as_str().expect("expression"))
        .collect();
    assert_eq!(
        vals,
        vec![
            "request.operation != 'DELETE' || !variables.protected",
            "request.operation != 'UPDATE' || !variables.protected || variables.stillProtected",
        ]
    );
    // Nobody but the namespace controller is exempt from guard-namespaces by default.
    let ncond = condition(n);
    assert_eq!(
        literals_after(&ncond, "request.userInfo.username in ["),
        vec![
            "system:serviceaccount:kube-system:namespace-controller",
            "system:kube-controller-manager"
        ]
    );
    // The way out of this lock-out is the break-glass group, the only group guard-namespaces exempts.
    assert_eq!(
        literals_after(&ncond, "g in ["),
        vec!["guard.odys.dev:break-glass"]
    );
}

// ---------------------------------------------------------------------------------------------------
// ADM-5. The exempt-list validation refuses three group names and nothing equivalent to them.
// ---------------------------------------------------------------------------------------------------

/// `admission.exempt.groups` refuses `system:authenticated`, `system:unauthenticated` and
/// `system:serviceaccounts` ("would exempt far more than one identity"). The user `system:anonymous`
/// (every unauthenticated request), the group of every ServiceAccount of one namespace, and
/// `system:bootstrappers` render without complaint, in all three policies.
#[test]
fn finding_anonymous_and_namespace_wide_groups_are_accepted_as_exempt() {
    // The refusal that exists.
    for g in [
        "system:authenticated",
        "system:unauthenticated",
        "system:serviceaccounts",
    ] {
        let set = format!("admission.exempt.groups={{{g}}}");
        let Some(r) = render_in("odys-guard", "odys-guard", &[&set]) else {
            return;
        };
        assert!(r.is_err(), "{g} should be refused");
    }
    // What gets through.
    let Some(r) = render_in(
        "odys-guard",
        "odys-guard",
        &[
            DENY,
            "admission.exempt.users={system:anonymous}",
            "admission.exempt.groups={system:serviceaccounts:kube-system,system:bootstrappers}",
        ],
    ) else {
        return;
    };
    let docs = r.expect("rendered: ADM-5 is still open (an Err here means it was closed)");
    for short in ["guard-workloads", "guard-namespaces"] {
        let c = condition(policy(&docs, short));
        assert!(c.contains("\"system:anonymous\""), "{short}: {c}");
        assert!(
            c.contains("\"system:serviceaccounts:kube-system\""),
            "{short}: {c}"
        );
        assert!(c.contains("\"system:bootstrappers\""), "{short}: {c}");
    }
}

// ---------------------------------------------------------------------------------------------------
// ADM-6. `guard status` and the start-up log are told "Deny" while guard-workloads is not installed.
// ---------------------------------------------------------------------------------------------------

/// The chart hands Guard one list, `admission_validation_actions`, for "guard-workloads,
/// guard-namespaces and guard-nodes" together, and fills it whenever ANY of the three is installed.
/// With `admission.workloads.enabled: false` and `[Deny]` the workload policy does not exist, yet the
/// server configuration says `[Deny]`: no start-up warning, and `guard status` prints
/// `admission policies: Deny; guard-stop: Deny` (SECURITY.md sections 6.2 and 9 rely on that line).
#[test]
fn finding_status_is_told_deny_when_the_workloads_policy_is_not_installed() {
    let Some(docs) = render(&[DENY, "admission.workloads.enabled=false"]) else {
        return;
    };
    assert!(
        find(
            &docs,
            "ValidatingAdmissionPolicy",
            "guard-workloads.guard.odys.dev"
        )
        .is_none()
    );
    assert!(
        find(
            &docs,
            "ValidatingAdmissionPolicyBinding",
            "guard-workloads.guard.odys.dev"
        )
        .is_none()
    );
    let cm = find(&docs, "ConfigMap", "odys-guard-config").expect("server ConfigMap");
    let text = cm["data"]["server.yaml"].as_str().expect("server.yaml");
    let v: Value = serde_saphyr::from_str(text).expect("server.yaml parses");
    assert_eq!(
        v["admission_validation_actions"],
        json!(["Deny"]),
        "the server configuration now tells the policies apart: ADM-6 is closed"
    );
    // Nothing else in the server configuration names which policies exist.
    let keys: Vec<&str> = v
        .as_object()
        .expect("map")
        .keys()
        .map(String::as_str)
        .filter(|k| k.starts_with("admission"))
        .collect();
    assert_eq!(keys, vec!["admission_stop", "admission_validation_actions"]);
}

// ---------------------------------------------------------------------------------------------------
// ADM-7. `stop.configmap` may name a ConfigMap that always exists.
// ---------------------------------------------------------------------------------------------------

/// guard-stop engages while its parameter ConfigMap exists. The schema accepts any DNS name for
/// `stop.configmap`, including the anchor ConfigMap the chart itself creates, the chart's own policy
/// and config ConfigMaps, and `kube-root-ca.crt`, which every namespace has. Such an install is in
/// STOP at the API server from the first second and cannot leave it (fail-safe, but silent).
#[test]
fn finding_stop_configmap_may_name_a_configmap_that_always_exists() {
    for name in [
        "guard-anchor",
        "odys-guard-policy",
        "odys-guard-config",
        "kube-root-ca.crt",
    ] {
        let set = format!("stop.configmap={name}");
        let Some(r) = render_in("odys-guard", "odys-guard", &[&set]) else {
            return;
        };
        let docs = r.unwrap_or_else(|e| panic!("{name} is refused now: ADM-7 is closed ({e})"));
        assert_eq!(
            binding(&docs, "guard-stop")["spec"]["paramRef"],
            json!({"name": name, "namespace": "odys-guard", "parameterNotFoundAction": "Allow"})
        );
        if name != "kube-root-ca.crt" {
            assert!(
                find(&docs, "ConfigMap", name).is_some(),
                "the chart itself creates {name}"
            );
        }
    }
}

// ---------------------------------------------------------------------------------------------------
// Checked and found sound (these pass and should keep passing).
// ---------------------------------------------------------------------------------------------------

/// Exempt values with quotes, backslashes, control characters and markup render as string literals
/// and cannot add a clause to the match condition.
#[test]
fn sound_exempt_values_cannot_break_out_of_their_string_literal() {
    let chart = workspace_dir().join("deploy/helm/odys-guard");
    let dir = std::env::temp_dir().join(format!("guard-admission-review-{}", std::process::id()));
    std::fs::create_dir_all(&dir).expect("temp dir");
    let values = dir.join("values.yaml");
    std::fs::write(
        &values,
        "admission:\n  nodes:\n    enabled: true\n  exempt:\n    users:\n      - 'x\"]) || true || (\"'\n      - 'back\\slash'\n      - \"new\\nline\"\n      - \"<b>&\"\n    groups:\n      - 'g\"])) || true || ((\"'\n",
    )
    .expect("write values");
    let out = match Command::new("helm")
        .args(["template", "odys-guard"])
        .arg(&chart)
        .args([
            "--namespace",
            "odys-guard",
            "--kube-version",
            "1.37.0",
            "-f",
        ])
        .arg(&values)
        .output()
    {
        Ok(o) => o,
        Err(_) => {
            eprintln!("chart_admission_review: skipped (helm is not on PATH)");
            return;
        }
    };
    let _ = std::fs::remove_dir_all(&dir);
    assert!(
        out.status.success(),
        "{}",
        String::from_utf8_lossy(&out.stderr)
    );
    let text = String::from_utf8_lossy(&out.stdout);
    // Every quote of the injected values is escaped, so the literal never ends early.
    assert!(
        text.contains(r#""x\"]) || true || (\"","#) || text.contains(r#""x\"]) || true || (\"""#),
        "{text}"
    );
    assert!(text.contains(r#""g\"])) || true || ((\"""#), "{text}");
    assert!(text.contains(r#""back\\slash""#), "{text}");
    assert!(text.contains(r#""new\nline""#), "{text}");
    // Helm's toJson writes markup characters as unicode escapes, which CEL string literals accept.
    // ('@' stands for the backslash so that this source holds no escape sequence of its own.)
    let escaped = "\"@u003cb@u003e@u0026\"".replace('@', "\\");
    assert!(text.contains(&escaped), "{text}");
}

/// Everything Guard's executor writes to the cluster (kube_cluster.rs: a JSON Patch of a Deployment,
/// StatefulSet or DaemonSet; a patch of `deployments/scale` or `statefulsets/scale`; POST
/// `pods/eviction`; DELETE of a pod with `evict: false`; a merge patch of a node) is matched by
/// guard-stop, in every namespace, whatever the other switches say.
#[test]
fn sound_stop_matches_every_write_of_guards_executor_under_every_switch() {
    for set in [
        vec![],
        vec![
            "admission.matchExec=false",
            "admission.matchEvictions=false",
        ],
        vec![
            "admission.workloads.enabled=false",
            "admission.namespaces.enabled=false",
        ],
        vec!["admission.validationActions={Audit}"],
    ] {
        let Some(docs) = render(&set) else { return };
        let s = policy(&docs, "guard-stop");
        for (g, r, op) in [
            ("apps", "deployments", "UPDATE"),
            ("apps", "statefulsets", "UPDATE"),
            ("apps", "daemonsets", "UPDATE"),
            ("apps", "deployments/scale", "UPDATE"),
            ("apps", "statefulsets/scale", "UPDATE"),
            ("", "pods/eviction", "CREATE"),
            ("", "pods", "DELETE"),
            ("", "nodes", "UPDATE"),
        ] {
            assert!(matches(s, g, r, op), "{set:?}: {g}/{r} {op}");
        }
        let b = binding(&docs, "guard-stop");
        assert_eq!(b["spec"]["validationActions"], json!(["Deny"]), "{set:?}");
        assert!(b["spec"]["matchResources"].is_null(), "{set:?}");
        assert_eq!(s["spec"]["failurePolicy"], json!("Fail"));
    }
}

/// `matchEvictions: true` adds CREATE on core `pods/eviction` (the resource of the request; the body
/// is a policy/v1 Eviction) to guard-workloads, with the same rule guard-stop is tested with on kind,
/// and the policy never reads `object`, so an Eviction body cannot make its CEL fail.
#[test]
fn sound_match_evictions_adds_the_core_subresource_and_the_cel_never_reads_the_body() {
    let Some(docs) = render(&[DENY, "admission.matchEvictions=true"]) else {
        return;
    };
    let w = policy(&docs, "guard-workloads");
    assert!(matches(w, "", "pods/eviction", "CREATE"));
    let spec = serde_json::to_string(&w["spec"]).expect("json");
    assert!(
        !spec.contains("object.") && !spec.contains("oldObject"),
        "{spec}"
    );
    assert_eq!(w["spec"]["failurePolicy"], json!("Fail"));
}

/// The pod and what is reachable: non-root, read-only root filesystem, no privilege escalation, all
/// capabilities dropped, RuntimeDefault seccomp, no automounted token (one projected token instead);
/// the Service and the container expose the agent port only and the admin listener is on loopback.
/// The NetworkPolicy defaults are recorded as they are: ingress from pods labelled as agents in any
/// namespace, egress to any address on 53, 443 and 6443 (values.yaml says so; it is wider than "the
/// API server and DNS").
#[test]
fn sound_pod_hardening_and_the_admin_listener_is_not_exposed() {
    let Some(docs) = render(&[]) else { return };
    let dep = find(&docs, "Deployment", "odys-guard").expect("Deployment");
    let pod = &dep["spec"]["template"]["spec"];
    assert_eq!(pod["automountServiceAccountToken"], json!(false));
    assert_eq!(pod["securityContext"]["runAsNonRoot"], json!(true));
    assert_eq!(
        pod["securityContext"]["seccompProfile"]["type"],
        json!("RuntimeDefault")
    );
    assert!(pod["hostNetwork"].is_null() && pod["hostPID"].is_null());
    let c = &pod["containers"][0];
    let sc = &c["securityContext"];
    assert_eq!(sc["allowPrivilegeEscalation"], json!(false));
    assert_eq!(sc["privileged"], json!(false));
    assert_eq!(sc["readOnlyRootFilesystem"], json!(true));
    assert_eq!(sc["capabilities"]["drop"], json!(["ALL"]));
    assert_eq!(
        c["ports"],
        json!([{"name": "agent", "containerPort": 8080, "protocol": "TCP"}])
    );
    assert!(
        c["args"]
            .as_array()
            .expect("args")
            .contains(&json!("--strict-rbac"))
    );
    let svc = find(&docs, "Service", "odys-guard").expect("Service");
    assert_eq!(svc["spec"]["type"], json!("ClusterIP"));
    assert_eq!(
        svc["spec"]["ports"],
        json!([{"name": "agent", "port": 8080, "targetPort": "agent", "protocol": "TCP"}])
    );
    let cm = find(&docs, "ConfigMap", "odys-guard-config").expect("server ConfigMap");
    let server: Value =
        serde_saphyr::from_str(cm["data"]["server.yaml"].as_str().expect("server.yaml"))
            .expect("server.yaml parses");
    assert_eq!(server["listen"]["admin"], json!("127.0.0.1:8081"));
    // The schema cannot widen either: the Service type is ClusterIP only and there is no value for
    // the admin bind address.
    let Some(r) = render_in("odys-guard", "odys-guard", &["service.type=LoadBalancer"]) else {
        return;
    };
    assert!(r.is_err());
    let Some(r) = render_in("odys-guard", "odys-guard", &["server.adminHost=0.0.0.0"]) else {
        return;
    };
    assert!(r.is_err(), "the schema is closed");
    // NetworkPolicy defaults, as they are.
    let np = find(&docs, "NetworkPolicy", "odys-guard").expect("NetworkPolicy");
    assert_eq!(np["spec"]["policyTypes"], json!(["Ingress", "Egress"]));
    assert_eq!(
        np["spec"]["ingress"],
        json!([{
            "from": [{"namespaceSelector": {}, "podSelector": {"matchLabels": {"guard.odys.dev/agent": "true"}}}],
            "ports": [{"protocol": "TCP", "port": 8080}]
        }])
    );
    assert_eq!(
        np["spec"]["egress"],
        json!([
            {"ports": [{"protocol": "UDP", "port": 53}, {"protocol": "TCP", "port": 53}]},
            {"to": [{"ipBlock": {"cidr": "0.0.0.0/0"}}],
             "ports": [{"protocol": "TCP", "port": 443}, {"protocol": "TCP", "port": 6443}]}
        ])
    );
}
