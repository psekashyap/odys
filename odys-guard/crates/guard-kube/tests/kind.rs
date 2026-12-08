//! Integration tests against a real cluster (the kind cluster `guard`). Skipped unless
//! `GUARD_KIND_TESTS=1`. Need `kubectl` on PATH; the context is `GUARD_KIND_CONTEXT` (default
//! `kind-guard`). Every test works in its own namespaces `lane-kube-*`, deleted at the end.
//!
//! GUARD_KIND_TESTS=1 cargo test -p guard-kube --test kind -- --test-threads=4

#![allow(clippy::unwrap_used, clippy::expect_used)]

use guard_core::action::{ActionName, Target, TargetKind};
use guard_core::mutation::{ExecResult, FIELD_MANAGER, Mutation};
use guard_core::snapshot::{
    GitopsDetect, NamespaceState, OwnerKind, PodOwner, RolloutState, Snapshot, SnapshotRequest,
    SnapshotResult, StopRead, TargetState, WorkloadFacts,
};
use guard_kube::kube_cluster::KubeCluster;
use guard_kube::rbac::{self, RbacSpec};
use guard_kube::{Cluster, ExecCtx};
use std::io::Write;
use std::process::{Command, Stdio};
use std::sync::atomic::{AtomicU32, Ordering};
use std::time::Duration;

fn enabled() -> bool {
    if std::env::var("GUARD_KIND_TESTS").as_deref() == Ok("1") {
        true
    } else {
        eprintln!("skipped: set GUARD_KIND_TESTS=1 to run against the kind cluster");
        false
    }
}

fn context() -> String {
    std::env::var("GUARD_KIND_CONTEXT").unwrap_or_else(|_| "kind-guard".to_string())
}

fn kubectl(args: &[&str], stdin: Option<&str>) -> Result<String, String> {
    let ctx = context();
    let mut cmd = Command::new("kubectl");
    cmd.arg("--context").arg(&ctx).args(args);
    cmd.stdin(if stdin.is_some() {
        Stdio::piped()
    } else {
        Stdio::null()
    })
    .stdout(Stdio::piped())
    .stderr(Stdio::piped());
    let mut child = cmd.spawn().map_err(|e| format!("kubectl: {e}"))?;
    if let Some(input) = stdin {
        child
            .stdin
            .take()
            .unwrap()
            .write_all(input.as_bytes())
            .unwrap();
    }
    let out = child.wait_with_output().map_err(|e| e.to_string())?;
    if out.status.success() {
        Ok(String::from_utf8_lossy(&out.stdout).trim().to_string())
    } else {
        Err(String::from_utf8_lossy(&out.stderr).to_string())
    }
}

fn k(args: &[&str]) -> String {
    kubectl(args, None).unwrap_or_else(|e| panic!("kubectl {args:?}: {e}"))
}

fn apply(yaml: &str) {
    kubectl(&["apply", "-f", "-"], Some(yaml)).unwrap_or_else(|e| panic!("apply: {e}\n{yaml}"));
}

/// A namespace for one test, deleted when dropped.
struct Ns(String);

static COUNTER: AtomicU32 = AtomicU32::new(0);

impl Ns {
    fn new(tag: &str) -> Self {
        let n = format!(
            "lane-kube-{tag}-{}-{}",
            std::process::id(),
            COUNTER.fetch_add(1, Ordering::SeqCst)
        );
        k(&["create", "namespace", &n]);
        Ns(n)
    }
}

impl Drop for Ns {
    fn drop(&mut self) {
        let _ = kubectl(&["delete", "namespace", &self.0, "--wait=false"], None);
    }
}

fn deployment_yaml(ns: &str, name: &str, replicas: i64) -> String {
    format!(
        "apiVersion: apps/v1
kind: Deployment
metadata: {{name: {name}, namespace: {ns}}}
spec:
  replicas: {replicas}
  selector: {{matchLabels: {{app: {name}}}}}
  template:
    metadata: {{labels: {{app: {name}}}}}
    spec:
      terminationGracePeriodSeconds: 1
      containers:
        - name: main
          image: registry.k8s.io/pause:3.10
          imagePullPolicy: IfNotPresent
"
    )
}

fn create_deployment(ns: &str, name: &str, replicas: i64) {
    apply(&deployment_yaml(ns, name, replicas));
    wait_rollout(ns, name);
}

fn wait_rollout(ns: &str, name: &str) {
    k(&[
        "-n",
        ns,
        "rollout",
        "status",
        &format!("deployment/{name}"),
        "--timeout=180s",
    ]);
}

async fn admin() -> KubeCluster {
    KubeCluster::connect_context(None, Some(&context()), "default")
        .await
        .expect("connect")
}

fn dep(ns: &str, name: &str) -> Target {
    Target {
        namespace: Some(ns.into()),
        kind: TargetKind::Deployment,
        name: name.into(),
    }
}

async fn snap(c: &KubeCluster, t: Target, history: bool) -> Snapshot {
    let req = SnapshotRequest {
        target: t,
        with_history: history,
        gitops: GitopsDetect {
            argocd: true,
            flux: true,
            extra_labels: vec![],
            extra_annotations: vec![],
        },
        database: None,
    };
    match c.snapshot(&req).await {
        SnapshotResult::Complete { snapshot } => snapshot,
        SnapshotResult::Incomplete { what } => panic!("incomplete: {what}"),
    }
}

async fn workload(c: &KubeCluster, ns: &str, name: &str, history: bool) -> WorkloadFacts {
    match snap(c, dep(ns, name), history).await.target {
        TargetState::Workload(w) => *w,
        other => panic!("not a workload: {other:?}"),
    }
}

fn restart(w: &WorkloadFacts, at: &str) -> Mutation {
    Mutation::Restart {
        namespace: w.namespace.clone(),
        kind: TargetKind::Deployment,
        name: w.name.clone(),
        uid: w.uid.clone(),
        generation: w.generation,
        restarted_at: at.into(),
        add_annotations_map: !w.template_has_annotations,
        field_manager: FIELD_MANAGER.into(),
    }
}

fn reason(r: &ExecResult) -> String {
    match r {
        ExecResult::Error { reason, .. } => reason.clone(),
        ExecResult::Ok { .. } => "ok".into(),
        ExecResult::Forbidden { .. } => "forbidden".into(),
        ExecResult::Timeout { .. } => "timeout".into(),
        ExecResult::Indeterminate { .. } => "indeterminate".into(),
    }
}

fn ctx() -> ExecCtx {
    ExecCtx {
        action_id: Some("01KTESTKUBELANE0000000000".into()),
    }
}

async fn wait_until<F: Fn() -> bool>(what: &str, f: F) {
    for _ in 0..120 {
        if f() {
            return;
        }
        tokio::time::sleep(Duration::from_millis(500)).await;
    }
    panic!("timed out waiting for {what}");
}

#[tokio::test]
async fn snapshot_of_a_real_deployment_and_its_pod() {
    if !enabled() {
        return;
    }
    let ns = Ns::new("snap");
    create_deployment(&ns.0, "web", 2);
    let c = admin().await;

    let s = snap(&c, dep(&ns.0, "web"), true).await;
    assert_eq!(s.namespace, Some(NamespaceState::Active));
    let TargetState::Workload(w) = s.target else {
        panic!()
    };
    assert_eq!(
        w.uid,
        k(&[
            "-n",
            &ns.0,
            "get",
            "deploy",
            "web",
            "-o",
            "jsonpath={.metadata.uid}"
        ])
    );
    assert_eq!((w.desired, w.ready, w.updated, w.available), (2, 2, 2, 2));
    assert_eq!(w.available_condition, Some(true));
    assert_eq!(w.rollout, RolloutState::Complete);
    assert!(w.rollout_completed_at.is_some());
    assert_eq!(w.revision, Some(1));
    assert_eq!(w.history.len(), 1);
    assert!(w.current_template_hash.is_some());
    assert_eq!(w.problems.not_ready_pods, 0);
    assert!(!w.hpa && w.pdbs.is_empty());

    let pod = k(&[
        "-n",
        &ns.0,
        "get",
        "pod",
        "-l",
        "app=web",
        "-o",
        "jsonpath={.items[0].metadata.name}",
    ]);
    let s = snap(
        &c,
        Target {
            namespace: Some(ns.0.clone()),
            kind: TargetKind::Pod,
            name: pod,
        },
        false,
    )
    .await;
    let TargetState::Pod(p) = s.target else {
        panic!()
    };
    assert!(p.ready && p.ip.is_some());
    assert_eq!(
        p.owner,
        PodOwner::Workload {
            kind: OwnerKind::Deployment,
            name: "web".into(),
            uid: w.uid.clone()
        }
    );
    assert_eq!(p.owner_facts.map(|o| o.desired), Some(2));

    // Missing things are reported as missing, not as errors.
    let s = snap(&c, dep(&ns.0, "nope"), false).await;
    assert_eq!(s.target, TargetState::Missing);
    let s = snap(&c, dep("lane-kube-does-not-exist", "web"), false).await;
    assert_eq!(s.namespace, Some(NamespaceState::Missing));

    // Cluster identity.
    let uid = c.cluster_uid().await.expect("cluster uid");
    assert_eq!(
        uid,
        k(&["get", "ns", "kube-system", "-o", "jsonpath={.metadata.uid}"])
    );
}

#[tokio::test]
async fn stop_configmap_and_events() {
    if !enabled() {
        return;
    }
    let ns = Ns::new("stop");
    let c = KubeCluster::connect_context(None, Some(&context()), &ns.0)
        .await
        .expect("connect");
    assert_eq!(c.read_stop("guard-stop").await, StopRead::Absent);
    k(&["-n", &ns.0, "create", "configmap", "guard-stop"]);
    assert_eq!(c.read_stop("guard-stop").await, StopRead::Present);
    assert_eq!(c.read_stop("../x").await, StopRead::Unreadable);

    c.publish_event(&ns.0, "AuditHead", "seq=7 hash=abc").await;
    let reasons = k(&[
        "-n",
        &ns.0,
        "get",
        "events",
        "-o",
        "jsonpath={.items[*].reason}",
    ]);
    assert!(reasons.contains("AuditHead"), "{reasons}");
}

#[tokio::test]
async fn restart_is_pinned_and_observable() {
    if !enabled() {
        return;
    }
    let ns = Ns::new("restart");
    create_deployment(&ns.0, "web", 2);
    let c = admin().await;
    let w = workload(&c, &ns.0, "web", false).await;
    assert!(!w.template_has_annotations);
    let m = restart(&w, "2026-12-08T10:00:00Z");

    // A dry run is answered and changes nothing.
    let d = c.dry_run(&m, &ctx()).await;
    assert_eq!(d.http_status, Some(200), "{d:?}");
    assert_eq!(
        workload(&c, &ns.0, "web", false).await.generation,
        w.generation
    );

    // The patch adding to a missing annotations map does not apply while the pins hold: rejected.
    let mut no_map = m.clone();
    if let Mutation::Restart {
        add_annotations_map,
        ..
    } = &mut no_map
    {
        *add_annotations_map = false;
    }
    assert_eq!(reason(&c.execute(&no_map, &ctx()).await), "rejected");

    assert_eq!(c.execute(&m, &ctx()).await, ExecResult::Ok { attempts: 1 });
    let managers = k(&[
        "-n",
        &ns.0,
        "get",
        "deploy",
        "web",
        "-o",
        "jsonpath={.metadata.managedFields[*].manager}",
    ]);
    assert!(managers.contains("odys-guard"), "{managers}");
    let seen = c.observe_interrupted(&m).await.expect("observation");
    assert_eq!(seen["restarted_at_matches"], true, "{seen}");
    let after = workload(&c, &ns.0, "web", false).await;
    assert_eq!(after.generation, w.generation + 1);
    assert_eq!(after.restarted_at.as_deref(), Some("2026-12-08T10:00:00Z"));

    // The same mutation again: the generation pin fails at the API server.
    assert_eq!(reason(&c.execute(&m, &ctx()).await), "conflict");
    wait_rollout(&ns.0, "web");
    let done = workload(&c, &ns.0, "web", true).await;
    assert_eq!(done.revision, Some(2));
    assert_eq!(done.history.len(), 2);
    assert_eq!(done.rollout, RolloutState::Complete);
}

#[tokio::test]
async fn scale_through_the_subresource() {
    if !enabled() {
        return;
    }
    let ns = Ns::new("scale");
    create_deployment(&ns.0, "web", 2);
    let c = admin().await;
    let w = workload(&c, &ns.0, "web", false).await;
    let scale = |uid: &str, from, to| Mutation::Scale {
        namespace: ns.0.clone(),
        kind: TargetKind::Deployment,
        name: "web".into(),
        uid: uid.into(),
        from,
        to,
    };
    assert_eq!(
        c.dry_run(&scale(&w.uid, 2, 3), &ctx()).await.http_status,
        Some(200)
    );
    assert_eq!(
        c.execute(&scale(&w.uid, 2, 3), &ctx()).await,
        ExecResult::Ok { attempts: 1 }
    );
    assert_eq!(workload(&c, &ns.0, "web", false).await.desired, 3);
    // Stale replica count and wrong UID: conflicts, nothing changes.
    assert_eq!(
        reason(&c.execute(&scale(&w.uid, 2, 5), &ctx()).await),
        "conflict"
    );
    assert_eq!(
        reason(
            &c.execute(&scale("00000000-0000-0000-0000-000000000000", 3, 5), &ctx())
                .await
        ),
        "conflict"
    );
    assert_eq!(workload(&c, &ns.0, "web", false).await.desired, 3);
    let seen = c
        .observe_interrupted(&scale(&w.uid, 2, 3))
        .await
        .expect("observation");
    assert_eq!(seen["replicas_match"], true);
}

#[tokio::test]
async fn rollback_after_two_revisions() {
    if !enabled() {
        return;
    }
    let ns = Ns::new("rollback");
    create_deployment(&ns.0, "web", 1);
    k(&["-n", &ns.0, "set", "env", "deployment/web", "VERSION=2"]);
    wait_rollout(&ns.0, "web");
    let c = admin().await;
    let w = workload(&c, &ns.0, "web", true).await;
    assert_eq!(w.revision, Some(2));
    assert_eq!(w.history.len(), 2);
    let dest = w
        .history
        .iter()
        .find(|r| r.revision == 1)
        .cloned()
        .expect("revision 1");
    assert!(
        dest.template
            .pointer("/metadata/labels/pod-template-hash")
            .is_none()
    );
    let m = Mutation::Rollback {
        namespace: ns.0.clone(),
        name: "web".into(),
        uid: w.uid.clone(),
        generation: w.generation,
        from_revision: 2,
        to_revision: 1,
        to_template_hash: dest.template_hash.clone(),
        template: dest.template.clone(),
    };
    assert_eq!(c.execute(&m, &ctx()).await, ExecResult::Ok { attempts: 1 });
    wait_rollout(&ns.0, "web");
    let after = workload(&c, &ns.0, "web", true).await;
    // The controller reuses the old ReplicaSet and gives it the next revision.
    assert_eq!(after.revision, Some(3));
    assert_eq!(
        after.current_template_hash.as_deref(),
        Some(dest.template_hash.as_str())
    );
    let seen = c.observe_interrupted(&m).await.expect("observation");
    assert_eq!(seen["template_hash_matches"], true);
    // On the old generation pin, a second rollback is a conflict.
    assert_eq!(reason(&c.execute(&m, &ctx()).await), "conflict");
}

fn pdb_yaml(ns: &str, min_available: i64) -> String {
    format!(
        "apiVersion: policy/v1
kind: PodDisruptionBudget
metadata: {{name: web, namespace: {ns}}}
spec:
  minAvailable: {min_available}
  selector: {{matchLabels: {{app: web}}}}
"
    )
}

#[tokio::test]
async fn eviction_with_and_without_budget_headroom() {
    if !enabled() {
        return;
    }
    let ns = Ns::new("evict");
    create_deployment(&ns.0, "web", 2);
    apply(&pdb_yaml(&ns.0, 2));
    let allowed = |want: &str| {
        let ns = ns.0.clone();
        let want = want.to_string();
        move || {
            kubectl(
                &[
                    "-n",
                    &ns,
                    "get",
                    "pdb",
                    "web",
                    "-o",
                    "jsonpath={.status.observedGeneration}/{.status.disruptionsAllowed}",
                ],
                None,
            )
            .map(|s| s == want)
            .unwrap_or(false)
        }
    };
    wait_until("budget status", allowed("1/0")).await;
    let c = admin().await;
    let pod = k(&[
        "-n",
        &ns.0,
        "get",
        "pod",
        "-l",
        "app=web",
        "-o",
        "jsonpath={.items[0].metadata.name}",
    ]);
    let pod_target = Target {
        namespace: Some(ns.0.clone()),
        kind: TargetKind::Pod,
        name: pod.clone(),
    };
    let TargetState::Pod(p) = snap(&c, pod_target.clone(), false).await.target else {
        panic!()
    };
    assert_eq!(p.pdbs.len(), 1);
    assert!(p.pdbs[0].reliable());
    assert_eq!(p.pdbs[0].disruptions_allowed, 0);
    let evict = |uid: &str| Mutation::EvictPod {
        namespace: ns.0.clone(),
        name: pod.clone(),
        uid: uid.into(),
        grace_period_seconds: None,
        evict: true,
    };
    assert_eq!(
        reason(&c.execute(&evict(&p.uid), &ctx()).await),
        "pdb_refused"
    );

    apply(&pdb_yaml(&ns.0, 1));
    wait_until("budget headroom", allowed("2/1")).await;
    let d = c.dry_run(&evict(&p.uid), &ctx()).await;
    assert_eq!(d.http_status, Some(201), "{d:?}");
    assert_eq!(
        c.execute(&evict(&p.uid), &ctx()).await,
        ExecResult::Ok { attempts: 1 }
    );
    let seen = c
        .observe_interrupted(&evict(&p.uid))
        .await
        .expect("observation");
    assert!(
        seen["target"] == "missing" || seen["uid_matches"] == true,
        "{seen}"
    );

    // A stale UID is refused by the precondition. (The API server checks the budget first and an
    // eviction that then fails its precondition still counts against the budget for a while, so this
    // runs without a budget.)
    k(&["-n", &ns.0, "delete", "pdb", "web"]);
    let names = k(&[
        "-n",
        &ns.0,
        "get",
        "pod",
        "-l",
        "app=web",
        "-o",
        "jsonpath={.items[*].metadata.name}",
    ]);
    let other = names
        .split_whitespace()
        .find(|n| *n != pod)
        .expect("another pod")
        .to_string();
    let stale = Mutation::EvictPod {
        namespace: ns.0.clone(),
        name: other,
        uid: "00000000-0000-0000-0000-000000000000".into(),
        grace_period_seconds: None,
        evict: true,
    };
    assert_eq!(reason(&c.execute(&stale, &ctx()).await), "conflict");
}

/// A client that impersonates a ServiceAccount holding the RBAC generated for `spec`.
async fn as_service_account(spec: &RbacSpec) -> KubeCluster {
    apply(&format!(
        "apiVersion: v1\nkind: ServiceAccount\nmetadata: {{name: {}, namespace: {}}}\n",
        spec.service_account, spec.guard_namespace
    ));
    apply(&rbac::render(spec).expect("rbac"));
    let opts = kube::config::KubeConfigOptions {
        context: Some(context()),
        ..Default::default()
    };
    let mut config = kube::Config::from_kubeconfig(&opts)
        .await
        .expect("kubeconfig");
    let ns = &spec.guard_namespace;
    config.auth_info.impersonate = Some(format!(
        "system:serviceaccount:{ns}:{}",
        spec.service_account
    ));
    config.auth_info.impersonate_groups = Some(vec![
        "system:serviceaccounts".into(),
        format!("system:serviceaccounts:{ns}"),
        "system:authenticated".into(),
    ]);
    let mut c = KubeCluster::from_config(config, ns).expect("client");
    c.expected_rbac = spec.clone();
    c
}

/// Deletes the generated ClusterRole and ClusterRoleBinding when dropped.
struct ClusterRbac(String);

impl Drop for ClusterRbac {
    fn drop(&mut self) {
        let _ = kubectl(&["delete", "clusterrole", &self.0, "--wait=false"], None);
        let _ = kubectl(
            &["delete", "clusterrolebinding", &self.0, "--wait=false"],
            None,
        );
    }
}

#[tokio::test]
async fn least_privilege_service_account() {
    if !enabled() {
        return;
    }
    let guard = Ns::new("guard");
    let work = Ns::new("work");
    create_deployment(&work.0, "web", 1);
    let mut spec = RbacSpec::new(&guard.0, std::slice::from_ref(&work.0));
    spec.name = guard.0.clone();
    let _rbac = ClusterRbac(spec.name.clone());
    let c = as_service_account(&spec).await;
    // RBAC takes a moment to reach the authorizer.
    let mut clean = c.self_check(&guard.0, std::slice::from_ref(&work.0)).await;
    for _ in 0..20 {
        if clean.is_clean() {
            break;
        }
        tokio::time::sleep(Duration::from_millis(500)).await;
        clean = c.self_check(&guard.0, std::slice::from_ref(&work.0)).await;
    }
    assert!(clean.is_clean(), "{clean:?}");

    // It can read what Guard reads, and STOP.
    let w = workload(&c, &work.0, "web", true).await;
    assert_eq!(w.desired, 1);
    assert_eq!(c.read_stop("guard-stop").await, StopRead::Absent);
    // A ConfigMap its Role does not name is a 403: unreadable, which counts as STOP engaged.
    assert_eq!(c.read_stop("other").await, StopRead::Unreadable);
    // Outside the allow-list it can read nothing.
    let outside = Ns::new("outside");
    create_deployment(&outside.0, "web", 1);
    assert!(matches!(
        c.snapshot(&SnapshotRequest {
            target: dep(&outside.0, "web"),
            with_history: false,
            gitops: GitopsDetect::default(),
            database: None,
        })
        .await,
        SnapshotResult::Incomplete { .. }
    ));
}

#[tokio::test]
async fn forbidden_write_maps_to_forbidden() {
    if !enabled() {
        return;
    }
    let guard = Ns::new("guardro");
    let work = Ns::new("workro");
    create_deployment(&work.0, "web", 1);
    let mut spec = RbacSpec::new(&guard.0, std::slice::from_ref(&work.0));
    spec.name = guard.0.clone();
    spec.actions = [ActionName::Status].into_iter().collect();
    let _rbac = ClusterRbac(spec.name.clone());
    let c = as_service_account(&spec).await;
    let mut w = None;
    for _ in 0..20 {
        if let SnapshotResult::Complete { snapshot } = c
            .snapshot(&SnapshotRequest {
                target: dep(&work.0, "web"),
                with_history: false,
                gitops: GitopsDetect::default(),
                database: None,
            })
            .await
            && let TargetState::Workload(x) = snapshot.target
        {
            w = Some(*x);
            break;
        }
        tokio::time::sleep(Duration::from_millis(500)).await;
    }
    let w = w.expect("snapshot as the read-only account");
    let r = c.execute(&restart(&w, "t"), &ctx()).await;
    assert!(matches!(r, ExecResult::Forbidden { .. }), "{r:?}");
}

#[tokio::test]
async fn admin_self_check_reports_broad_permissions() {
    if !enabled() {
        return;
    }
    let c = admin().await;
    let r = c.self_check("default", &[]).await;
    assert!(!r.forbidden_allowed.is_empty());
    assert!(
        r.forbidden_allowed.iter().any(|l| l.contains("secrets")),
        "{r:?}"
    );
    assert!(r.unexpected.iter().any(|l| l.contains("wildcard")), "{r:?}");
}

/// The `guard-anchor` ConfigMap through Guard's least-privilege ServiceAccount (DESIGN.md section 7):
/// empty at first, forward only, a conflicting update by someone else re-read, labels and annotations
/// kept, an unreadable or missing ConfigMap an error.
#[tokio::test]
async fn configmap_anchor_with_least_privilege() {
    use guard_audit::AnchorHead;
    use guard_kube::Anchor;
    use guard_kube::anchor::{StoreError, write_forward};
    use guard_kube::kube_cluster::ConfigMapAnchor;
    if !enabled() {
        return;
    }
    let guard = Ns::new("anchor");
    let work = Ns::new("anchorwork");
    let mut spec = RbacSpec::new(&guard.0, std::slice::from_ref(&work.0));
    spec.name = guard.0.clone();
    let _rbac = ClusterRbac(spec.name.clone());
    apply(&format!(
        "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: guard-anchor\n  namespace: {}\n  labels: {{app: guard}}\n  annotations: {{helm.sh/resource-policy: keep}}\n",
        guard.0
    ));
    let c = as_service_account(&spec).await;
    let a = ConfigMapAnchor::new(c.client.clone(), &guard.0, "guard-anchor");
    // Hex digits only: the reader refuses any other hash.
    let h = |seq: u64, ch: char| AnchorHead {
        seq,
        hash: format!("sha256:{}", ch.to_string().repeat(64)),
    };
    // RBAC takes a moment to reach the authorizer.
    let mut first = a.read().await;
    for _ in 0..20 {
        if first.is_ok() {
            break;
        }
        tokio::time::sleep(Duration::from_millis(500)).await;
        first = a.read().await;
    }
    assert_eq!(first, Ok(None), "a new anchor is empty");
    a.write(&h(0, 'a')).await.expect("genesis");
    a.write(&h(4, 'b')).await.expect("forward");
    assert_eq!(a.read().await, Ok(Some(h(4, 'b'))));
    assert!(a.write(&h(2, 'c')).await.is_err(), "never backwards");
    assert_eq!(a.read().await, Ok(Some(h(4, 'b'))));

    // Someone else moves it (Guard's resourceVersion is stale): Guard re-reads and never goes below.
    let patch = |data: String| {
        k(&[
            "-n",
            &guard.0,
            "patch",
            "configmap",
            "guard-anchor",
            "--type=merge",
            "-p",
            &format!(r#"{{"data":{data}}}"#),
        ])
    };
    // The update lands between Guard's GET and its PUT, so the PUT carries a stale resourceVersion
    // and the API server answers 409.
    let racing = Racing {
        inner: &a,
        before_put: std::sync::Mutex::new(Some(Box::new(|| {
            patch(format!(r#"{{"seq":"9","hash":"{}"}}"#, h(9, 'd').hash));
        }))),
        puts: std::sync::Mutex::new(Vec::new()),
    };
    assert!(write_forward(&racing, &h(6, 'e')).await.is_err());
    assert_eq!(
        racing.puts.lock().unwrap().as_slice(),
        &[Err(StoreError::Conflict)],
        "the stale PUT is a conflict, and the re-read stops below the anchor"
    );
    assert_eq!(a.read().await, Ok(Some(h(9, 'd'))));
    *racing.before_put.lock().unwrap() = Some(Box::new(|| {
        patch(format!(r#"{{"seq":"9","hash":"{}"}}"#, h(9, 'c').hash));
    }));
    racing.puts.lock().unwrap().clear();
    write_forward(&racing, &h(10, 'f'))
        .await
        .expect("forward after a conflict");
    assert_eq!(
        racing.puts.lock().unwrap().as_slice(),
        &[Err(StoreError::Conflict), Ok(())],
        "a conflict re-reads and writes again"
    );
    assert_eq!(a.read().await, Ok(Some(h(10, 'f'))));
    let kept = k(&[
        "-n",
        &guard.0,
        "get",
        "configmap",
        "guard-anchor",
        "-o",
        r"jsonpath={.metadata.labels.app} {.metadata.annotations.helm\.sh/resource-policy}",
    ]);
    assert_eq!(kept, "guard keep");

    // accept-loss: replaces exactly the head it compared, also with a lower one.
    assert!(a.reset(Some(&h(9, 'd')), &h(3, '3')).await.is_err());
    a.reset(Some(&h(10, 'f')), &h(3, '3')).await.expect("reset");
    assert_eq!(a.read().await, Ok(Some(h(3, '3'))));
    a.write(&h(4, '4')).await.expect("forward from the reset");

    // Garbage is unreadable and never overwritten; a missing ConfigMap is unreadable too.
    patch(r#"{"seq":"x"}"#.to_string());
    assert!(a.read().await.is_err());
    assert!(a.write(&h(11, '5')).await.is_err());
    k(&["-n", &guard.0, "delete", "configmap", "guard-anchor"]);
    assert!(a.read().await.is_err());
    assert!(a.write(&h(12, '5')).await.is_err());
}

/// An anchor store that runs `before_put` once, between the protocol's read and its first write, and
/// records how each write ended.
struct Racing<'a> {
    inner: &'a guard_kube::kube_cluster::ConfigMapAnchor,
    before_put: std::sync::Mutex<Option<Box<dyn FnOnce() + Send + 'a>>>,
    puts: std::sync::Mutex<Vec<Result<(), guard_kube::anchor::StoreError>>>,
}

#[async_trait::async_trait]
impl guard_kube::anchor::AnchorStore for Racing<'_> {
    async fn get(&self) -> Result<guard_kube::anchor::Stored, guard_kube::anchor::StoreError> {
        self.inner.get().await
    }

    async fn replace(
        &self,
        data: std::collections::BTreeMap<String, String>,
        resource_version: &str,
    ) -> Result<String, guard_kube::anchor::StoreError> {
        let hook = self.before_put.lock().unwrap().take();
        if let Some(f) = hook {
            f();
        }
        let r = self.inner.replace(data, resource_version).await;
        self.puts
            .lock()
            .unwrap()
            .push(r.as_ref().map(|_| ()).map_err(Clone::clone));
        r
    }
}

// StatefulSets and DaemonSets (lane C). busybox:1.37 is the image the e2e fixtures load into kind.

/// A StatefulSet (Parallel, no volumes) or DaemonSet running `cmd` in busybox.
fn template_workload_yaml(kind: &str, ns: &str, name: &str, replicas: i64, cmd: &str) -> String {
    let sts = if kind == "StatefulSet" {
        format!("  serviceName: {name}\n  podManagementPolicy: Parallel\n  replicas: {replicas}\n")
    } else {
        String::new()
    };
    format!(
        "apiVersion: apps/v1
kind: {kind}
metadata: {{name: {name}, namespace: {ns}}}
spec:
{sts}  selector: {{matchLabels: {{app: {name}}}}}
  template:
    metadata: {{labels: {{app: {name}}}}}
    spec:
      terminationGracePeriodSeconds: 1
      containers:
        - name: main
          image: busybox:1.37
          imagePullPolicy: IfNotPresent
          command: [\"sh\", \"-c\", \"{cmd}\"]
"
    )
}

const RUN: &str = "trap 'exit 0' TERM; tail -f /dev/null & wait";
const CRASH: &str = "echo crashing; exit 1";

fn of_kind(ns: &str, kind: TargetKind, name: &str) -> Target {
    Target {
        namespace: Some(ns.into()),
        kind,
        name: name.into(),
    }
}

async fn facts_of(c: &KubeCluster, ns: &str, kind: TargetKind, name: &str) -> WorkloadFacts {
    match snap(c, of_kind(ns, kind, name), false).await.target {
        TargetState::Workload(w) => *w,
        other => panic!("not a workload: {other:?}"),
    }
}

fn wait_rollout_of(ns: &str, kind: &str, name: &str) {
    k(&[
        "-n",
        ns,
        "rollout",
        "status",
        &format!("{kind}/{name}"),
        "--timeout=180s",
    ]);
}

/// Snapshots of a real StatefulSet and DaemonSet, a pinned restart of each (observable, a repeat is a
/// conflict), and a StatefulSet scale through the scale subresource with its UID `test`.
#[tokio::test]
async fn statefulset_and_daemonset_read_restart_and_scale() {
    if !enabled() {
        return;
    }
    let ns = Ns::new("sts");
    apply(&template_workload_yaml("StatefulSet", &ns.0, "db", 2, RUN));
    apply(&template_workload_yaml("DaemonSet", &ns.0, "agent", 0, RUN));
    wait_rollout_of(&ns.0, "statefulset", "db");
    wait_rollout_of(&ns.0, "daemonset", "agent");
    let c = admin().await;

    let s = facts_of(&c, &ns.0, TargetKind::StatefulSet, "db").await;
    assert_eq!((s.desired, s.ready, s.updated, s.available), (2, 2, 2, 2));
    assert_eq!(s.rollout, RolloutState::Complete);
    assert!(s.rollout_completed_at.is_some());
    assert!(!s.ordered_ready && !s.on_delete && s.partition == 0);
    assert!(guard_core::health::workload_healthy(&s), "{s:?}");
    let d = facts_of(&c, &ns.0, TargetKind::DaemonSet, "agent").await;
    assert!(d.desired >= 1, "{d:?}");
    assert_eq!(d.rollout, RolloutState::Complete);
    assert!(guard_core::health::workload_healthy(&d), "{d:?}");

    // A pod of each resolves to its owner.
    let pod = k(&[
        "-n",
        &ns.0,
        "get",
        "pod",
        "db-0",
        "-o",
        "jsonpath={.metadata.name}",
    ]);
    match snap(&c, of_kind(&ns.0, TargetKind::Pod, &pod), false)
        .await
        .target
    {
        TargetState::Pod(p) => {
            assert!(matches!(
                &p.owner,
                PodOwner::Workload { kind: OwnerKind::StatefulSet, name, .. } if name == "db"
            ));
            assert_eq!(
                p.owner_facts.as_ref().map(|o| o.uid.clone()),
                Some(s.uid.clone())
            );
        }
        other => panic!("not a pod: {other:?}"),
    }

    for w in [&s, &d] {
        let mut m = restart(w, "2026-12-08T10:00:00Z");
        if let Mutation::Restart { kind, .. } = &mut m {
            *kind = w.kind;
        }
        assert_eq!(
            c.execute(&m, &ctx()).await,
            ExecResult::Ok { attempts: 1 },
            "{}",
            w.kind
        );
        let seen = c.observe_interrupted(&m).await.expect("observation");
        assert_eq!(seen["restarted_at_matches"], true, "{seen}");
        assert_eq!(
            reason(&c.execute(&m, &ctx()).await),
            "conflict",
            "{}",
            w.kind
        );
    }
    wait_rollout_of(&ns.0, "statefulset", "db");
    wait_rollout_of(&ns.0, "daemonset", "agent");
    let s = facts_of(&c, &ns.0, TargetKind::StatefulSet, "db").await;
    assert_eq!(s.rollout, RolloutState::Complete);
    assert_eq!(s.restarted_at.as_deref(), Some("2026-12-08T10:00:00Z"));

    let scale = |uid: &str, from, to| Mutation::Scale {
        namespace: ns.0.clone(),
        kind: TargetKind::StatefulSet,
        name: "db".into(),
        uid: uid.into(),
        from,
        to,
    };
    assert_eq!(
        c.execute(&scale(&s.uid, 2, 3), &ctx()).await,
        ExecResult::Ok { attempts: 1 }
    );
    assert_eq!(
        reason(
            &c.execute(&scale("00000000-0000-0000-0000-000000000000", 3, 4), &ctx())
                .await
        ),
        "conflict"
    );
    assert_eq!(
        reason(&c.execute(&scale(&s.uid, 2, 4), &ctx()).await),
        "conflict"
    );
    assert_eq!(
        facts_of(&c, &ns.0, TargetKind::StatefulSet, "db")
            .await
            .desired,
        3
    );
}

/// An update whose new pods crash-loop stalls on a real StatefulSet and DaemonSet: the pod labels
/// Guard reads the revision from (`controller-revision-hash`, `pod-template-generation`) are there.
#[tokio::test]
async fn a_crash_looping_updated_pod_stalls_the_update() {
    if !enabled() {
        return;
    }
    let ns = Ns::new("stall");
    // OrderedReady: that controller updates one pod and waits for it. A Parallel StatefulSet on
    // Kubernetes 1.37 replaced both pods at once, which is a complete rollout of crashing pods.
    let ordered = |y: String| {
        y.replace(
            "podManagementPolicy: Parallel",
            "podManagementPolicy: OrderedReady",
        )
    };
    // A container that exits at once can read Ready for an instant, which lets a controller move on;
    // a readiness probe that never passes keeps the updated pod not ready while it crash-loops.
    let never_ready = |y: String| {
        format!(
            "{y}          readinessProbe: {{exec: {{command: [\"false\"]}}, periodSeconds: 1}}\n"
        )
    };
    apply(&ordered(template_workload_yaml(
        "StatefulSet",
        &ns.0,
        "db",
        2,
        RUN,
    )));
    apply(&template_workload_yaml("DaemonSet", &ns.0, "agent", 0, RUN));
    wait_rollout_of(&ns.0, "statefulset", "db");
    wait_rollout_of(&ns.0, "daemonset", "agent");
    let c = admin().await;
    apply(&never_ready(ordered(template_workload_yaml(
        "StatefulSet",
        &ns.0,
        "db",
        2,
        CRASH,
    ))));
    apply(&never_ready(template_workload_yaml(
        "DaemonSet",
        &ns.0,
        "agent",
        0,
        CRASH,
    )));
    for kind in [TargetKind::StatefulSet, TargetKind::DaemonSet] {
        let name = if kind == TargetKind::StatefulSet {
            "db"
        } else {
            "agent"
        };
        let mut last = None;
        for _ in 0..90 {
            let w = facts_of(&c, &ns.0, kind, name).await;
            if w.rollout == RolloutState::Stalled {
                last = None;
                break;
            }
            last = Some(w);
            tokio::time::sleep(Duration::from_secs(1)).await;
        }
        assert!(last.is_none(), "{kind} never stalled: {last:?}");
    }
}

// ---- lane D: nodes ----

const NODE_ACTION: &str = "act_01KTESTKVBENANE0000000000A";
const NODE_ACTION2: &str = "act_01KTESTKVBENANE0000000000B";
const TOUCH: &str = "lane-kube.guard.odys.dev/touch";

/// A worker node of the kind cluster (no control-plane label).
fn a_worker() -> String {
    let names = k(&[
        "get",
        "nodes",
        "-l",
        "!node-role.kubernetes.io/control-plane",
        "-o",
        "jsonpath={.items[*].metadata.name}",
    ]);
    names
        .split_whitespace()
        .last()
        .expect("a worker node")
        .to_string()
}

fn reset_node(name: &str) {
    k(&["uncordon", name]);
    k(&[
        "annotate",
        "node",
        name,
        &format!("{}-", guard_core::mutation::CORDON_ANNOTATION),
        &format!("{TOUCH}-"),
    ]);
}

async fn node_facts(c: &KubeCluster, name: &str) -> guard_core::snapshot::NodeFacts {
    let t = Target {
        namespace: None,
        kind: TargetKind::Node,
        name: name.into(),
    };
    let s = snap(c, t, false).await;
    assert_eq!(s.namespace, None);
    match s.target {
        TargetState::Node(n) => *n,
        other => panic!("not a node: {other:?}"),
    }
}

fn set_unschedulable(n: &guard_core::snapshot::NodeFacts, on: bool, id: &str) -> Mutation {
    Mutation::SetUnschedulable {
        node: n.name.clone(),
        uid: n.uid.clone(),
        resource_version: n.resource_version.clone(),
        unschedulable: on,
        action_id: id.into(),
        cordoned_by: n.cordoned_by_guard.clone(),
    }
}

/// The steps of [`node_patch_is_pinned_and_retried`] on worker `w`.
async fn node_patch_steps(c: &KubeCluster, w: &str) {
    let n = node_facts(c, w).await;
    assert!(!n.unschedulable && !n.control_plane, "{n:?}");
    assert!(n.schedulable_workers >= 1, "{n:?}");

    // Dry run: 200, nothing changes.
    let d = c
        .dry_run(&set_unschedulable(&n, true, NODE_ACTION), &ctx())
        .await;
    assert_eq!(d.http_status, Some(200), "{d:?}");
    assert!(!node_facts(c, w).await.unschedulable);

    // Another UID: the API server answers 422 Invalid (`metadata.uid` cannot change); the re-read
    // shows another UID, so it is a conflict, with no second attempt.
    let mut wrong = set_unschedulable(&n, true, NODE_ACTION);
    if let Mutation::SetUnschedulable { uid, .. } = &mut wrong {
        *uid = "00000000-0000-4000-8000-000000000000".into();
    }
    let r = c.execute(&wrong, &ctx()).await;
    assert!(
        matches!(&r, ExecResult::Error { reason, http_status: Some(422), attempts: 1, .. } if reason == "conflict"),
        "{r:?}"
    );

    // A stale resourceVersion (the node changed, but not in what the patch pins): 409, re-read, sent
    // again.
    k(&["annotate", "node", w, &format!("{TOUCH}=1"), "--overwrite"]);
    let r = c
        .execute(&set_unschedulable(&n, true, NODE_ACTION), &ctx())
        .await;
    assert_eq!(r, ExecResult::Ok { attempts: 2 });
    let after = node_facts(c, w).await;
    assert!(after.unschedulable);
    assert_eq!(after.cordoned_by_guard.as_deref(), Some(NODE_ACTION));
    let v = c
        .observe_interrupted(&set_unschedulable(&n, true, NODE_ACTION))
        .await
        .expect("observable");
    assert_eq!(v["annotation_matches"], serde_json::json!(true), "{v}");

    // Someone re-marks the cordon after Guard read the node: the uncordon is not sent again.
    k(&[
        "annotate",
        "node",
        w,
        &format!("{}={NODE_ACTION2}", guard_core::mutation::CORDON_ANNOTATION),
        "--overwrite",
    ]);
    let r = c
        .execute(&set_unschedulable(&after, false, NODE_ACTION2), &ctx())
        .await;
    assert_eq!(reason(&r), "conflict", "{r:?}");
    assert!(node_facts(c, w).await.unschedulable);

    // Read fresh: the uncordon removes the annotation.
    let now = node_facts(c, w).await;
    let r = c
        .execute(&set_unschedulable(&now, false, NODE_ACTION2), &ctx())
        .await;
    assert_eq!(r, ExecResult::Ok { attempts: 1 });
    let back = node_facts(c, w).await;
    assert!(!back.unschedulable);
    assert_eq!(back.cordoned_by_guard, None);

    // `kubectl uncordon` then `kubectl cordon` over Guard's cordon: the annotation stays, but
    // `spec.unschedulable` is kubectl's now (managedFields), so the cordon is not Guard's.
    // (The node controller may still be removing the unschedulable taint: a retry is fine.)
    let r = c
        .execute(&set_unschedulable(&back, true, NODE_ACTION), &ctx())
        .await;
    assert!(matches!(r, ExecResult::Ok { .. }), "{r:?}");
    assert_eq!(
        node_facts(c, w).await.cordoned_by_guard.as_deref(),
        Some(NODE_ACTION)
    );
    k(&["uncordon", w]);
    k(&["cordon", w]);
    let human = node_facts(c, w).await;
    assert!(human.unschedulable);
    assert_eq!(human.cordoned_by_guard, None, "{human:?}");
}

/// The node patch on a real API server: a merge patch pinned by UID and resourceVersion; a stale
/// resourceVersion is answered 409 and sent again while the node is still as read; a changed
/// annotation or another UID ends in a conflict; a dry run changes nothing. The worker is reset
/// before and after, also when a step fails.
#[tokio::test]
async fn node_patch_is_pinned_and_retried() {
    if !enabled() {
        return;
    }
    let c = admin().await;
    let w = a_worker();
    reset_node(&w);
    let w2 = w.clone();
    let steps = tokio::spawn(async move { node_patch_steps(&c, &w2).await }).await;
    reset_node(&w);
    if let Err(e) = steps {
        std::panic::resume_unwind(e.into_panic());
    }
}
