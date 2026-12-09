//! Lane B on kind: the admission policies guard-namespaces, guard-nodes and guard-stop, with
//! guard-workloads against a `system:masters` certificate (DESIGN.md section 12.5, SECURITY.md section
//! 6.2). The fixture install enforces all four (`fixtures/helm-values.yaml`). Writes are server-side dry
//! runs wherever that shows the decision (admission runs for dry runs too); the rest is undone before the
//! test returns. Only with `GUARD_E2E=1`, in name order with `--test-threads=1`.

use anyhow::{Context, Result, ensure};
use guard_e2e::*;
use std::time::Duration;

const MIN: Duration = Duration::from_secs(60);
const WORKLOADS: &str = "guard-workloads.guard.odys.dev";
const NAMESPACES: &str = "guard-namespaces.guard.odys.dev";
const NODES: &str = "guard-nodes.guard.odys.dev";
const STOP: &str = "guard-stop.guard.odys.dev";

/// An unlabelled namespace where the tests give Guard's ServiceAccount the rights it has in an allowed
/// namespace, so that only admission can refuse its writes there.
const OPEN_NS: &str = "guard-e2e-lane-b-open";

fn show_out(o: &ProcOut) -> String {
    format!("exit {}: {}", o.exit, o.stderr.trim())
}

/// `kubectl` that must succeed.
async fn ok(e: &E2e, who: Kube, args: &[&str], stdin: Option<&str>) -> Result<ProcOut> {
    let out = e.kube(who, args, stdin).await?;
    ensure!(
        succeeded(&out),
        "{who:?} kubectl {}: {}",
        args.join(" "),
        show_out(&out)
    );
    Ok(out)
}

/// `kubectl` that `policy` must refuse.
async fn refused(
    e: &E2e,
    who: Kube,
    args: &[&str],
    stdin: Option<&str>,
    policy: &str,
) -> Result<()> {
    let out = e.kube(who, args, stdin).await?;
    ensure!(
        refused_by(&out, policy),
        "{who:?} kubectl {}: expected a refusal by {policy}, got {}",
        args.join(" "),
        show_out(&out)
    );
    Ok(())
}

/// The kind administrator and a `system:masters` certificate are both subject to the policies: neither
/// can delete the protected namespace, remove or change its label, or patch a protected Deployment.
/// An unrelated label change on the namespace and the deletion of an unlabelled namespace go through.
#[tokio::test]
async fn b01_admins_cannot_delete_or_unlabel_a_protected_namespace() -> Result<()> {
    let Some(e) = start("b01").await? else {
        return Ok(());
    };
    let ns = e.ns();
    let who = ok(
        &e,
        Kube::SuperAdmin,
        &["auth", "whoami", "-o", "json"],
        None,
    )
    .await?;
    ensure!(
        who.stdout.contains("system:masters"),
        "super-admin.conf is not in system:masters: {}",
        who.stdout
    );
    for k in [Kube::Admin, Kube::SuperAdmin] {
        refused(
            &e,
            k,
            &["delete", "namespace", &ns, "--dry-run=server"],
            None,
            NAMESPACES,
        )
        .await?;
        refused(
            &e,
            k,
            &[
                "label",
                "namespace",
                &ns,
                "guard.odys.dev/protected-",
                "--dry-run=server",
            ],
            None,
            NAMESPACES,
        )
        .await?;
        refused(
            &e,
            k,
            &[
                "label",
                "namespace",
                &ns,
                "guard.odys.dev/protected=false",
                "--overwrite",
                "--dry-run=server",
            ],
            None,
            NAMESPACES,
        )
        .await?;
        ok(
            &e,
            k,
            &[
                "label",
                "namespace",
                &ns,
                "lane-b=probe",
                "--dry-run=server",
            ],
            None,
        )
        .await?;
        refused(
            &e,
            k,
            &[
                "-n",
                &ns,
                "patch",
                "deployment",
                "web",
                "--type=merge",
                "-p",
                r#"{"spec":{"replicas":1}}"#,
                "--dry-run=server",
            ],
            None,
            WORKLOADS,
        )
        .await?;
    }
    // Guard's ServiceAccount is not exempt from guard-namespaces (and has no RBAC on namespaces anyway).
    let g = e
        .kube(
            Kube::GuardSa,
            &["delete", "namespace", &ns, "--dry-run=server"],
            None,
        )
        .await?;
    ensure!(!g.ok(), "Guard deleted the namespace: {}", show_out(&g));

    let open = "guard-e2e-lane-b-unlabelled";
    let _ = e
        .kube(
            Kube::Admin,
            &[
                "delete",
                "namespace",
                open,
                "--ignore-not-found",
                "--wait=true",
            ],
            None,
        )
        .await;
    ok(&e, Kube::Admin, &["create", "namespace", open], None).await?;
    ok(
        &e,
        Kube::Admin,
        &["delete", "namespace", open, "--wait=false"],
        None,
    )
    .await?;
    Ok(())
}

/// The namespace controller can still empty a protected namespace that an exempt identity deleted;
/// the administrator cannot delete it.
#[tokio::test]
async fn b02_an_exempt_identity_deletes_a_protected_namespace_and_it_empties() -> Result<()> {
    let Some(e) = start("b02").await? else {
        return Ok(());
    };
    let ns = "guard-e2e-lane-b-doomed";
    // Left over from an earlier run: only an exempt identity can remove it.
    let _ = e
        .kube(
            Kube::BreakGlass,
            &[
                "delete",
                "namespace",
                ns,
                "--ignore-not-found",
                "--wait=true",
                "--timeout=180s",
            ],
            None,
        )
        .await;
    ok(&e, Kube::Admin, &["create", "namespace", ns], None).await?;
    // Content for the namespace controller to remove: a Deployment (with its ReplicaSet and pod), a
    // ConfigMap. Created before the label, while guard-workloads does not apply here.
    ok(
        &e,
        Kube::Admin,
        &[
            "-n",
            ns,
            "create",
            "deployment",
            "doomed",
            "--image=busybox:1.37",
            "--",
            "sh",
            "-c",
            "trap 'exit 0' TERM; tail -f /dev/null & wait",
        ],
        None,
    )
    .await?;
    ok(
        &e,
        Kube::Admin,
        &["-n", ns, "create", "configmap", "doomed"],
        None,
    )
    .await?;
    ok(
        &e,
        Kube::Admin,
        &[
            "-n",
            ns,
            "rollout",
            "status",
            "deployment/doomed",
            "--timeout=120s",
        ],
        None,
    )
    .await?;
    ok(
        &e,
        Kube::Admin,
        &["label", "namespace", ns, "guard.odys.dev/protected=true"],
        None,
    )
    .await?;
    // Now protected: the administrator cannot delete it (a real request, not a dry run).
    e.until_admission(
        Kube::Admin,
        &["delete", "namespace", ns, "--wait=false"],
        None,
        NAMESPACES,
        true,
        MIN,
    )
    .await?;
    ensure!(
        e.kube(Kube::Admin, &["get", "namespace", ns], None)
            .await?
            .ok(),
        "the namespace is gone after a refused delete"
    );
    ok(
        &e,
        Kube::BreakGlass,
        &["delete", "namespace", ns, "--wait=false"],
        None,
    )
    .await?;
    let t0 = std::time::Instant::now();
    loop {
        let g = e.kube(Kube::Admin, &["get", "namespace", ns], None).await?;
        if !g.ok() && g.stderr.contains("NotFound") {
            break;
        }
        ensure!(
            t0.elapsed() < 3 * MIN,
            "namespace {ns} still there after 3 minutes: {}",
            g.stdout
        );
        tokio::time::sleep(Duration::from_secs(2)).await;
    }
    eprintln!("b02: namespace emptied and gone after {:?}", t0.elapsed());
    Ok(())
}

/// guard-nodes: the administrators cannot cordon or uncordon; a label change passes; an exempt identity
/// can cordon and uncordon; the nodes stay Ready.
#[tokio::test]
async fn b03_only_exempt_identities_change_unschedulable() -> Result<()> {
    let Some(e) = start("b03").await? else {
        return Ok(());
    };
    let node = e.worker_node().await?;
    for k in [Kube::Admin, Kube::SuperAdmin] {
        refused(&e, k, &["cordon", &node, "--dry-run=server"], None, NODES).await?;
        ok(
            &e,
            k,
            &["label", "node", &node, "lane-b=probe", "--dry-run=server"],
            None,
        )
        .await?;
    }
    ok(
        &e,
        Kube::BreakGlass,
        &["cordon", &node, "--dry-run=server"],
        None,
    )
    .await?;
    // A real cordon by the exempt identity, then the administrator cannot uncordon.
    ok(&e, Kube::BreakGlass, &["cordon", &node], None).await?;
    let r = async {
        let out = e.kube(Kube::Admin, &["uncordon", &node], None).await?;
        ensure!(
            refused_by(&out, NODES),
            "admin uncordon: {}",
            show_out(&out)
        );
        Ok(())
    }
    .await;
    let undo = e.kube(Kube::BreakGlass, &["uncordon", &node], None).await?;
    r?;
    ensure!(
        succeeded(&undo),
        "break-glass uncordon: {}",
        show_out(&undo)
    );
    let unsched =
        e.h.kubectl(&["get", "node", &node, "-o", "jsonpath={.spec.unschedulable}"])
            .await?;
    ensure!(
        unsched.stdout.trim() != "true",
        "{node} still cordoned: {}",
        unsched.stdout
    );
    ensure!(e.nodes_ready().await?, "a node is not Ready");
    Ok(())
}

/// The namespace and the grants that let Guard's ServiceAccount write there and patch nodes, as in an
/// allowed namespace with cordon enabled. Test-only; removed again by [`drop_open_namespace`].
async fn open_namespace(e: &E2e) -> Result<()> {
    let sa = format!(
        "system:serviceaccount:{}:{}",
        e.h.cfg.guard_namespace, e.h.cfg.guard_service_account
    );
    let manifest = format!(
        r#"apiVersion: v1
kind: Namespace
metadata: {{ name: {OPEN_NS} }}
---
apiVersion: apps/v1
kind: Deployment
metadata: {{ name: open-web, namespace: {OPEN_NS}, labels: {{ app: open-web }} }}
spec:
  replicas: 1
  selector: {{ matchLabels: {{ app: open-web }} }}
  template:
    metadata: {{ labels: {{ app: open-web }} }}
    spec:
      terminationGracePeriodSeconds: 2
      containers:
        - name: main
          image: busybox:1.37
          command: ["sh", "-c", "trap 'exit 0' TERM; tail -f /dev/null & wait"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {{ name: lane-b-guard, namespace: {OPEN_NS} }}
rules:
  - apiGroups: ["apps"]
    resources: ["deployments", "deployments/scale"]
    verbs: ["get", "patch", "update"]
  - apiGroups: [""]
    resources: ["pods"]
    verbs: ["get", "list"]
  - apiGroups: [""]
    resources: ["pods/eviction"]
    verbs: ["create"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {{ name: lane-b-guard, namespace: {OPEN_NS} }}
roleRef: {{ apiGroup: rbac.authorization.k8s.io, kind: Role, name: lane-b-guard }}
subjects: [ {{ kind: User, apiGroup: rbac.authorization.k8s.io, name: "{sa}" }} ]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {{ name: guard-e2e-lane-b-nodes }}
rules:
  - apiGroups: [""]
    resources: ["nodes"]
    verbs: ["get", "patch"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: {{ name: guard-e2e-lane-b-nodes }}
roleRef: {{ apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: guard-e2e-lane-b-nodes }}
subjects: [ {{ kind: User, apiGroup: rbac.authorization.k8s.io, name: "{sa}" }} ]
"#
    );
    ok(e, Kube::Admin, &["apply", "-f", "-"], Some(&manifest)).await?;
    ok(
        e,
        Kube::Admin,
        &[
            "-n",
            OPEN_NS,
            "rollout",
            "status",
            "deployment/open-web",
            "--timeout=120s",
        ],
        None,
    )
    .await?;
    Ok(())
}

async fn drop_open_namespace(e: &E2e) {
    for args in [
        vec![
            "delete",
            "clusterrolebinding",
            "guard-e2e-lane-b-nodes",
            "--ignore-not-found",
        ],
        vec![
            "delete",
            "clusterrole",
            "guard-e2e-lane-b-nodes",
            "--ignore-not-found",
        ],
        vec![
            "delete",
            "namespace",
            OPEN_NS,
            "--ignore-not-found",
            "--wait=false",
        ],
    ] {
        let _ = e.kube(Kube::Admin, &args, None).await;
    }
}

fn eviction(ns: &str, pod: &str) -> String {
    format!(
        r#"{{"apiVersion":"policy/v1","kind":"Eviction","metadata":{{"name":"{pod}","namespace":"{ns}"}},"deleteOptions":{{"dryRun":["All"]}}}}"#
    )
}

/// Guard's writes, as server-side dry runs: (args, stdin) for a patch, a scale and an eviction in
/// `ns`, plus a cordon of `node`.
fn guard_writes(
    ns: &str,
    deployment: &str,
    pod: &str,
    node: &str,
) -> Vec<(Vec<String>, Option<String>)> {
    let s = |v: &[&str]| v.iter().map(|x| x.to_string()).collect::<Vec<_>>();
    vec![
        (
            s(&[
                "-n",
                ns,
                "patch",
                "deployment",
                deployment,
                "--type=merge",
                "-p",
                r#"{"metadata":{"annotations":{"lane-b":"probe"}}}"#,
                "--dry-run=server",
            ]),
            None,
        ),
        (
            s(&[
                "-n",
                ns,
                "scale",
                &format!("deployment/{deployment}"),
                "--replicas=1",
                "--dry-run=server",
            ]),
            None,
        ),
        (
            s(&[
                "create",
                "--raw",
                &format!("/api/v1/namespaces/{ns}/pods/{pod}/eviction"),
                "-f",
                "-",
            ]),
            Some(eviction(ns, pod)),
        ),
        (s(&["cordon", node, "--dry-run=server"]), None),
    ]
}

async fn all_guard_writes(e: &E2e, node: &str) -> Result<Vec<(Vec<String>, Option<String>)>> {
    let mut v = Vec::new();
    let labelled = e.pods_of("scaler").await?;
    let lp = labelled.first().context("no scaler pod")?.0.clone();
    v.extend(guard_writes(&e.ns(), "scaler", &lp, node));
    let open =
        e.h.kubectl_json(&["-n", OPEN_NS, "get", "pods", "-l", "app=open-web"])
            .await?;
    let op = open
        .pointer("/items/0/metadata/name")
        .and_then(serde_json::Value::as_str)
        .context("no open-web pod")?
        .to_string();
    // The cordon is the same request; once is enough.
    v.extend(
        guard_writes(OPEN_NS, "open-web", &op, node)
            .into_iter()
            .take(3),
    );
    Ok(v)
}

async fn create_stop(e: &E2e) -> Result<()> {
    let gns = e.h.cfg.guard_namespace.clone();
    ok(
        e,
        Kube::Admin,
        &["-n", &gns, "create", "configmap", "guard-stop"],
        None,
    )
    .await?;
    Ok(())
}

async fn delete_stop(e: &E2e) -> Result<ProcOut> {
    let gns = e.h.cfg.guard_namespace.clone();
    e.kube(
        Kube::Admin,
        &[
            "-n",
            &gns,
            "delete",
            "configmap",
            "guard-stop",
            "--ignore-not-found",
        ],
        None,
    )
    .await
}

/// While the STOP ConfigMap is absent Guard's writes pass guard-stop (the cluster-scoped node rule
/// too); once it exists the API server refuses each of them, in the labelled and in an unlabelled
/// namespace, while Guard's own anchor writes still pass and Guard reports STOP; after the ConfigMap is
/// deleted they pass again. The delays are printed.
#[tokio::test]
async fn b04_the_stop_configmap_refuses_guards_writes_everywhere() -> Result<()> {
    let Some(e) = start("b04").await? else {
        return Ok(());
    };
    let _ = delete_stop(&e).await?;
    open_namespace(&e).await?;
    let r = async {
        let node = e.worker_node().await?;
        let writes = all_guard_writes(&e, &node).await?;
        for (args, stdin) in &writes {
            let a: Vec<&str> = args.iter().map(String::as_str).collect();
            // RBAC grants can take a moment; poll until the write passes.
            e.until_admission(Kube::GuardSa, &a, stdin.as_deref(), STOP, false, MIN)
                .await?;
        }
        create_stop(&e).await?;
        let first: Vec<&str> = writes[0].0.iter().map(String::as_str).collect();
        let engaged = e
            .until_admission(Kube::GuardSa, &first, None, STOP, true, MIN)
            .await?;
        eprintln!(
            "b04: guard-stop refused Guard's write {engaged:?} after the ConfigMap was created"
        );
        for (args, stdin) in &writes {
            let a: Vec<&str> = args.iter().map(String::as_str).collect();
            refused(&e, Kube::GuardSa, &a, stdin.as_deref(), STOP).await?;
        }
        // Not matched: Guard's update of its anchor ConfigMap (a dry run with the stored object).
        let gns = e.h.cfg.guard_namespace.clone();
        let anchor = ok(
            &e,
            Kube::Admin,
            &["-n", &gns, "get", "configmap", "guard-anchor", "-o", "json"],
            None,
        )
        .await?;
        ok(
            &e,
            Kube::GuardSa,
            &["-n", &gns, "replace", "--dry-run=server", "-f", "-"],
            Some(&anchor.stdout),
        )
        .await?;
        // Guard's own check at submit sees the ConfigMap too. (`guard status` reports the latch, not the
        // ConfigMap.)
        let a = e
            .submit(Who::Agent, &e.restart_body(Who::Agent, &e.ns(), "broken"))
            .await?;
        ensure!(
            status(&a.body) == "blocked" && reasons(&a.body).contains("stop_engaged"),
            "restart under the STOP ConfigMap: {}",
            show(&a)
        );
        let del = delete_stop(&e).await?;
        ensure!(del.ok(), "delete guard-stop: {}", show_out(&del));
        let lifted = e
            .until_admission(Kube::GuardSa, &first, None, STOP, false, MIN)
            .await?;
        eprintln!(
            "b04: guard-stop let Guard's write through {lifted:?} after the ConfigMap was deleted"
        );
        for (args, stdin) in &writes {
            let a: Vec<&str> = args.iter().map(String::as_str).collect();
            e.until_admission(Kube::GuardSa, &a, stdin.as_deref(), STOP, false, MIN)
                .await?;
        }
        Ok(())
    }
    .await;
    let _ = delete_stop(&e).await;
    drop_open_namespace(&e).await;
    r
}

/// A Guard restarted while the STOP ConfigMap exists still blocks, and the API server still refuses its
/// writes.
#[tokio::test]
async fn b05_stop_holds_across_a_guard_restart() -> Result<()> {
    let Some(e) = start("b05").await? else {
        return Ok(());
    };
    if e.h.cfg.restart_cmd.is_none() {
        eprintln!("b05: skipped (GUARD_RESTART_CMD is not set)");
        return Ok(());
    }
    let ns = e.ns();
    let patch = [
        "-n",
        ns.as_str(),
        "patch",
        "deployment",
        "scaler",
        "--type=merge",
        "-p",
        r#"{"metadata":{"annotations":{"lane-b":"probe"}}}"#,
        "--dry-run=server",
    ];
    let _ = delete_stop(&e).await?;
    create_stop(&e).await?;
    let r = async {
        e.until_admission(Kube::GuardSa, &patch, None, STOP, true, MIN)
            .await?;
        e.h.restart_guard().await?;
        let a = e
            .submit(Who::Agent, &e.restart_body(Who::Agent, &ns, "broken"))
            .await?;
        ensure!(
            status(&a.body) == "blocked" && reasons(&a.body).contains("stop_engaged"),
            "restart after a Guard restart under STOP: {}",
            show(&a)
        );
        refused(&e, Kube::GuardSa, &patch, None, STOP).await?;
        Ok(())
    }
    .await;
    let del = delete_stop(&e).await?;
    r?;
    ensure!(del.ok(), "delete guard-stop: {}", show_out(&del));
    e.until_admission(Kube::GuardSa, &patch, None, STOP, false, MIN)
        .await?;
    Ok(())
}

/// With `admission.validationActions: [Warn, Audit]` the first three policies only observe: the
/// administrator's writes go through with a warning and `guard status` says so. guard-stop still
/// refuses Guard's writes. The install is set back to `[Deny]` afterwards.
#[tokio::test]
async fn b06_observe_mode_warns_and_guard_stop_still_denies() -> Result<()> {
    let Some(e) = start("b06").await? else {
        return Ok(());
    };
    let Ok(cmd) = std::env::var("GUARD_ADMISSION_CMD") else {
        eprintln!("b06: skipped (GUARD_ADMISSION_CMD is not set)");
        return Ok(());
    };
    let ns = e.ns();
    let admin_patch = [
        "-n",
        ns.as_str(),
        "patch",
        "deployment",
        "web",
        "--type=merge",
        "-p",
        r#"{"spec":{"replicas":1}}"#,
        "--dry-run=server",
    ];
    let guard_patch = [
        "-n",
        ns.as_str(),
        "patch",
        "deployment",
        "scaler",
        "--type=merge",
        "-p",
        r#"{"metadata":{"annotations":{"lane-b":"probe"}}}"#,
        "--dry-run=server",
    ];
    let set = |actions: &'static str| {
        let cmd = cmd.clone();
        async move {
            let out = tokio::process::Command::new("sh")
                .args(["-c", &format!("{cmd} {actions}")])
                .output()
                .await
                .context("GUARD_ADMISSION_CMD")?;
            ensure!(
                out.status.success(),
                "GUARD_ADMISSION_CMD {actions}: {}",
                String::from_utf8_lossy(&out.stderr)
            );
            Ok::<(), anyhow::Error>(())
        }
    };
    let r = async {
        set("Warn,Audit").await?;
        e.h.wait_ready(3 * MIN).await?;
        let lag = e
            .until_admission(Kube::Admin, &admin_patch, None, WORKLOADS, false, MIN)
            .await?;
        eprintln!("b06: the [Warn, Audit] binding was in force {lag:?} after the upgrade");
        let out = ok(&e, Kube::Admin, &admin_patch, None).await?;
        ensure!(
            out.stderr.contains("Warning") && out.stderr.contains(WORKLOADS),
            "no warning from {WORKLOADS}: {}",
            out.stderr
        );
        let out = ok(
            &e,
            Kube::Admin,
            &["delete", "namespace", &ns, "--dry-run=server"],
            None,
        )
        .await?;
        ensure!(
            out.stderr.contains(NAMESPACES),
            "no warning from {NAMESPACES}: {}",
            out.stderr
        );
        let node = e.worker_node().await?;
        let out = ok(
            &e,
            Kube::Admin,
            &["cordon", &node, "--dry-run=server"],
            None,
        )
        .await?;
        ensure!(
            out.stderr.contains(NODES),
            "no warning from {NODES}: {}",
            out.stderr
        );
        let st = e.h.cli(Who::Operator, Listener::Admin, &["status"]).await?;
        ensure!(
            st.stdout.contains("observing only") && st.stdout.contains("guard-stop: Deny"),
            "guard status: {}",
            st.stdout
        );
        let _ = delete_stop(&e).await?;
        create_stop(&e).await?;
        let s = e
            .until_admission(Kube::GuardSa, &guard_patch, None, STOP, true, MIN)
            .await;
        let del = delete_stop(&e).await?;
        s?;
        ensure!(del.ok(), "delete guard-stop: {}", show_out(&del));
        e.until_admission(Kube::GuardSa, &guard_patch, None, STOP, false, MIN)
            .await?;
        Ok(())
    }
    .await;
    let back = set("Deny").await;
    let ready = e.h.wait_ready(3 * MIN).await;
    r?;
    back?;
    ready?;
    e.until_admission(Kube::Admin, &admin_patch, None, WORKLOADS, true, MIN)
        .await?;
    let st = e.h.cli(Who::Operator, Listener::Admin, &["status"]).await?;
    ensure!(
        !st.stdout.contains("observing only")
            && st
                .stdout
                .contains("admission policies: Deny; guard-stop: Deny"),
        "guard status after [Deny]: {}",
        st.stdout
    );
    Ok(())
}

/// The API server's Namespace status and finalize strategies keep `metadata.labels` from the request, so
/// either subresource could remove the protection label; guard-namespaces matches both. First an
/// unrelated label written through each subresource (a server-side dry run) shows the label change is
/// kept; then the same writes removing `guard.odys.dev/protected` are refused for both administrators.
#[tokio::test]
async fn b07_the_label_cannot_be_removed_through_status_or_finalize() -> Result<()> {
    let Some(e) = start("b07").await? else {
        return Ok(());
    };
    let ns = e.ns();
    let get = ok(
        &e,
        Kube::Admin,
        &["get", "namespace", &ns, "-o", "json"],
        None,
    )
    .await?;
    let stored: serde_json::Value = serde_json::from_str(&get.stdout).context("namespace json")?;
    let with_labels = |f: &dyn Fn(&mut serde_json::Map<String, serde_json::Value>)| {
        let mut v = stored.clone();
        if let Some(l) = v["metadata"]["labels"].as_object_mut() {
            f(l);
        }
        v.to_string()
    };
    let probe = with_labels(&|l| {
        l.insert("lane-b".into(), "probe".into());
    });
    let unlabelled = with_labels(&|l| {
        l.remove("guard.odys.dev/protected");
    });
    let finalize = format!("/api/v1/namespaces/{ns}/finalize?dryRun=All");
    let status_patch = |labels: &str| format!(r#"{{"metadata":{{"labels":{labels}}}}}"#);
    let probe_patch = status_patch(r#"{"lane-b":"probe"}"#);
    let unlabel_patch = status_patch(r#"{"guard.odys.dev/protected":null}"#);

    // The label change is kept by both strategies (what makes the subresources a way around).
    let out = ok(
        &e,
        Kube::Admin,
        &[
            "patch",
            "namespace",
            &ns,
            "--subresource=status",
            "--type=merge",
            "-p",
            &probe_patch,
            "--dry-run=server",
            "-o",
            "json",
        ],
        None,
    )
    .await?;
    ensure!(
        out.stdout.contains(r#""lane-b": "probe""#),
        "namespaces/status dropped the label change: {}",
        out.stdout
    );
    let out = ok(
        &e,
        Kube::Admin,
        &["replace", "--raw", &finalize, "-f", "-"],
        Some(&probe),
    )
    .await?;
    ensure!(
        out.stdout.contains(r#""lane-b":"probe""#),
        "namespaces/finalize dropped the label change: {}",
        out.stdout
    );

    for k in [Kube::Admin, Kube::SuperAdmin] {
        refused(
            &e,
            k,
            &[
                "patch",
                "namespace",
                &ns,
                "--subresource=status",
                "--type=merge",
                "-p",
                &unlabel_patch,
                "--dry-run=server",
            ],
            None,
            NAMESPACES,
        )
        .await?;
        refused(
            &e,
            k,
            &["replace", "--raw", &finalize, "-f", "-"],
            Some(&unlabelled),
            NAMESPACES,
        )
        .await?;
    }
    let after = ok(
        &e,
        Kube::Admin,
        &["get", "namespace", &ns, "-o", "json"],
        None,
    )
    .await?;
    ensure!(
        after
            .stdout
            .contains(r#""guard.odys.dev/protected": "true""#),
        "the label is gone: {}",
        after.stdout
    );
    Ok(())
}

/// Must-fix of checkpoint (d): enforcing admission never locks administrators out. With all four
/// policies in `[Deny]` and no exemption configured for them, an administrator who names the
/// documented break-glass group (`kubectl --as=<user> --as-group=system:masters
/// --as-group=guard.odys.dev:break-glass`) passes guard-workloads, guard-namespaces and guard-nodes;
/// the same user without the group is refused by each. The group is no way around STOP: Guard's own
/// identity is refused by guard-stop while the STOP ConfigMap exists, whatever group it names.
#[tokio::test]
async fn b08_the_break_glass_group_is_never_locked_out() -> Result<()> {
    let Some(e) = start("b08").await? else {
        return Ok(());
    };
    let ns = e.ns();
    let node = e.worker_node().await?;
    let patch = r#"{"spec":{"template":{"metadata":{"annotations":{"lane-b/break-glass":"1"}}}}}"#;
    let workload: Vec<&str> = vec![
        "-n",
        &ns,
        "patch",
        "deployment",
        "web",
        "--type=merge",
        "-p",
        patch,
        "--dry-run=server",
    ];
    let unlabel: Vec<&str> = vec![
        "label",
        "namespace",
        &ns,
        "guard.odys.dev/protected-",
        "--dry-run=server",
    ];
    let delete_ns: Vec<&str> = vec!["delete", "namespace", &ns, "--dry-run=server"];
    let cordon: Vec<&str> = vec!["cordon", &node, "--dry-run=server"];
    let exec: Vec<&str> = vec![
        "-n",
        &ns,
        "scale",
        "deployment",
        "web",
        "--replicas=3",
        "--dry-run=server",
    ];
    // The same user and `system:masters`, without the break-glass group: refused by each policy.
    let plain = |args: &[&str]| -> Vec<String> {
        let mut a = vec![
            format!("--as={BREAK_GLASS_GROUP_USER}"),
            "--as-group=system:masters".to_string(),
        ];
        a.extend(args.iter().map(|s| s.to_string()));
        a
    };
    for (args, policy) in [
        (&workload, WORKLOADS),
        (&exec, WORKLOADS),
        (&unlabel, NAMESPACES),
        (&delete_ns, NAMESPACES),
        (&cordon, NODES),
    ] {
        let a = plain(args);
        let a: Vec<&str> = a.iter().map(String::as_str).collect();
        refused(&e, Kube::Admin, &a, None, policy).await?;
    }
    // With the group: every one of them goes through.
    for args in [&workload, &exec, &unlabel, &delete_ns, &cordon] {
        ok(&e, Kube::BreakGlassGroup, args, None).await?;
    }
    // A write that is kept, and undone: an annotation on the protected Deployment (not on its pod
    // template, so nothing rolls).
    ok(
        &e,
        Kube::BreakGlassGroup,
        &[
            "-n",
            &ns,
            "annotate",
            "deployment",
            "web",
            "lane-b/break-glass=1",
            "--overwrite",
        ],
        None,
    )
    .await?;
    let seen = ok(
        &e,
        Kube::Admin,
        &[
            "-n",
            &ns,
            "get",
            "deployment",
            "web",
            "-o",
            r"jsonpath={.metadata.annotations.lane-b/break-glass}",
        ],
        None,
    )
    .await?;
    ok(
        &e,
        Kube::BreakGlassGroup,
        &[
            "-n",
            &ns,
            "annotate",
            "deployment",
            "web",
            "lane-b/break-glass-",
        ],
        None,
    )
    .await?;
    ensure!(
        seen.stdout.trim() == "1",
        "the annotation was not written: {}",
        seen.stdout
    );

    // STOP is not opened by the group: Guard's identity naming it is still refused by guard-stop.
    let gns = e.h.cfg.guard_namespace.clone();
    let guard_user = format!(
        "system:serviceaccount:{gns}:{}",
        e.h.cfg.guard_service_account
    );
    let as_guard = vec![
        format!("--as={guard_user}"),
        "--as-group=system:serviceaccounts".to_string(),
        format!("--as-group={BREAK_GLASS_GROUP}"),
        "-n".to_string(),
        ns.clone(),
        "patch".to_string(),
        "deployment".to_string(),
        "web".to_string(),
        "--type=merge".to_string(),
        "-p".to_string(),
        patch.to_string(),
        "--dry-run=server".to_string(),
    ];
    let as_guard: Vec<&str> = as_guard.iter().map(String::as_str).collect();
    let _ = delete_stop(&e).await?;
    ok(&e, Kube::Admin, &as_guard, None).await?;
    create_stop(&e).await?;
    let r = e
        .until_admission(Kube::Admin, &as_guard, None, STOP, true, MIN)
        .await;
    let del = delete_stop(&e).await?;
    r.context("Guard's identity in the break-glass group is not refused during STOP")?;
    ensure!(del.ok(), "delete guard-stop: {}", show_out(&del));
    e.until_admission(Kube::Admin, &as_guard, None, STOP, false, MIN)
        .await?;
    Ok(())
}

/// Review finding ADM-1: the status subresource of a protected workload is no way around
/// guard-workloads. The API server's status strategy for a Deployment resets only `spec` and the
/// labels, so a write through `/status` carries `metadata.ownerReferences` through; a dangling owner
/// there makes the garbage collector (exempt) delete the Deployment. The policy refuses the write.
#[tokio::test]
async fn b09_the_status_subresource_is_no_way_around_guard_workloads() -> Result<()> {
    let Some(e) = start("b09").await? else {
        return Ok(());
    };
    let ns = e.ns();
    let victim = format!(
        r#"apiVersion: apps/v1
kind: Deployment
metadata: {{name: b09-victim, namespace: {ns}, labels: {{app: b09-victim}}}}
spec:
  replicas: 1
  selector: {{matchLabels: {{app: b09-victim}}}}
  template:
    metadata: {{labels: {{app: b09-victim}}}}
    spec:
      containers:
        - {{name: pause, image: "registry.k8s.io/pause:3.10"}}
"#
    );
    ok(&e, Kube::BreakGlass, &["apply", "-f", "-"], Some(&victim)).await?;
    let owner = r#"{"metadata":{"ownerReferences":[{"apiVersion":"v1","kind":"ConfigMap","name":"b09-gone","uid":"00000000-0000-4000-8000-000000000001"}]}}"#;
    let annotate = r#"{"metadata":{"annotations":{"lane-b/b09":"1"}}}"#;
    let mut r = Ok(());
    for patch in [owner, annotate] {
        let out = e
            .kube(
                Kube::Admin,
                &[
                    "-n",
                    &ns,
                    "patch",
                    "deployment",
                    "b09-victim",
                    "--subresource=status",
                    "--type=merge",
                    "-p",
                    patch,
                ],
                None,
            )
            .await?;
        if !refused_by(&out, WORKLOADS) {
            r = Err(anyhow::anyhow!(
                "a write through deployments/status was not refused by {WORKLOADS}: {}",
                show_out(&out)
            ));
            break;
        }
    }
    // The Deployment is still there, whatever the garbage collector saw.
    if r.is_ok() {
        tokio::time::sleep(Duration::from_secs(10)).await;
        let got = e
            .kube(
                Kube::Admin,
                &["-n", &ns, "get", "deployment", "b09-victim", "-o", "name"],
                None,
            )
            .await?;
        if !succeeded(&got) {
            r = Err(anyhow::anyhow!("b09-victim is gone: {}", show_out(&got)));
        }
    }
    let _ = e
        .kube(
            Kube::BreakGlass,
            &[
                "-n",
                &ns,
                "delete",
                "deployment",
                "b09-victim",
                "--ignore-not-found",
                "--wait=false",
            ],
            None,
        )
        .await?;
    r
}
