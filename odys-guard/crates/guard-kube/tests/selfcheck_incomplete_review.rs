//! Security review (checkpoint d), area `admission`, finding ADM-8: the start-up self-check against an
//! API server whose authorizer chain holds a Webhook authorizer.
//!
//! Such a server answers every SelfSubjectRulesReview with `status.incomplete: true` (upstream
//! `WebhookAuthorizer.RulesFor` returns `incomplete = true` unconditionally; `kubectl auth can-i --list`
//! then prints "the list may be incomplete: webhook authorizer does not support user rule
//! resolution"). Guard counts an incomplete review as an unexpected permission, and the chart passes
//! `--strict-rbac` by default, so there Guard exits at start although it holds exactly the chart's
//! rules.
//!
//! The fake below is a plain HTTP server that plays the two review endpoints: every
//! SelfSubjectAccessReview answers `allowed: false`, and every SelfSubjectRulesReview lists exactly
//! what the chart grants in that namespace. The two cases differ only in `incomplete`.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

use guard_kube::Cluster;
use guard_kube::kube_cluster::KubeCluster;
use guard_kube::rbac::{RbacSpec, expected_grants};
use serde_json::{Value, json};
use tokio::io::{AsyncReadExt, AsyncWriteExt};

const NS: &str = "odys-guard";

fn answer(spec: &RbacSpec, incomplete: bool, path: &str, body: &Value) -> Value {
    if path.starts_with("/apis/authorization.k8s.io/v1/selfsubjectaccessreviews") {
        return json!({
            "apiVersion": "authorization.k8s.io/v1",
            "kind": "SelfSubjectAccessReview",
            "status": {"allowed": false},
        });
    }
    assert!(
        path.starts_with("/apis/authorization.k8s.io/v1/selfsubjectrulesreviews"),
        "the self-check asked for {path}"
    );
    let ns = body["spec"]["namespace"].as_str().unwrap_or("");
    let rules: Vec<Value> = expected_grants(spec, ns)
        .into_iter()
        .map(|g| {
            let mut r = json!({
                "apiGroups": [g.api_group],
                "resources": [g.resource],
                "verbs": [g.verb],
            });
            if let Some(n) = g.resource_name {
                r["resourceNames"] = json!([n]);
            }
            r
        })
        .collect();
    let mut status = json!({
        "resourceRules": rules,
        "nonResourceRules": [],
        "incomplete": incomplete,
    });
    if incomplete {
        status["evaluationError"] =
            json!("webhook authorizer does not support user rule resolution");
    }
    json!({
        "apiVersion": "authorization.k8s.io/v1",
        "kind": "SelfSubjectRulesReview",
        "status": status,
    })
}

/// Serve HTTP/1.1 requests with a Content-Length body on one connection until the peer closes it.
async fn serve_connection(mut sock: tokio::net::TcpStream, spec: RbacSpec, incomplete: bool) {
    let mut buf: Vec<u8> = Vec::new();
    loop {
        // Read the head.
        let head_end = loop {
            if let Some(i) = buf.windows(4).position(|w| w == b"\r\n\r\n") {
                break i + 4;
            }
            let mut chunk = [0u8; 4096];
            match sock.read(&mut chunk).await {
                Ok(0) | Err(_) => return,
                Ok(n) => buf.extend_from_slice(&chunk[..n]),
            }
        };
        let head = String::from_utf8_lossy(&buf[..head_end]).into_owned();
        let path = head
            .lines()
            .next()
            .and_then(|l| l.split_whitespace().nth(1))
            .unwrap_or("")
            .to_string();
        let len: usize = head
            .lines()
            .find_map(|l| {
                let (k, v) = l.split_once(':')?;
                k.eq_ignore_ascii_case("content-length")
                    .then(|| v.trim().parse().ok())?
            })
            .unwrap_or(0);
        while buf.len() < head_end + len {
            let mut chunk = [0u8; 4096];
            match sock.read(&mut chunk).await {
                Ok(0) | Err(_) => return,
                Ok(n) => buf.extend_from_slice(&chunk[..n]),
            }
        }
        let body: Value =
            serde_json::from_slice(&buf[head_end..head_end + len]).unwrap_or(Value::Null);
        buf.drain(..head_end + len);
        let out = serde_json::to_vec(&answer(&spec, incomplete, &path, &body)).unwrap();
        let head = format!(
            "HTTP/1.1 201 Created\r\ncontent-type: application/json\r\ncontent-length: {}\r\n\r\n",
            out.len()
        );
        if sock.write_all(head.as_bytes()).await.is_err() || sock.write_all(&out).await.is_err() {
            return;
        }
    }
}

/// Run Guard's self-check against the fake and return the report.
async fn self_check(incomplete: bool) -> guard_kube::SelfCheckReport {
    let allowed = vec!["shop".to_string()];
    let spec = RbacSpec::new(NS, &allowed);
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let served = spec.clone();
    tokio::spawn(async move {
        loop {
            let Ok((sock, _)) = listener.accept().await else {
                return;
            };
            tokio::spawn(serve_connection(sock, served.clone(), incomplete));
        }
    });
    // An explicit client configuration: no kubeconfig, no proxy from the environment.
    let config = kube::Config::new(format!("http://{addr}").parse().unwrap());
    let mut kube = KubeCluster::from_config(config, NS).expect("client");
    kube.expected_rbac = spec;
    kube.self_check(NS, &allowed).await
}

/// The control: the same rules with `incomplete: false` are a clean report, so the fake is faithful
/// and nothing else in it trips the check.
#[tokio::test]
async fn the_charts_exact_rules_are_a_clean_self_check() {
    let report = self_check(false).await;
    assert!(report.is_clean(), "{report:?}");
}

/// ADM-8. With `incomplete: true` (every API server with a Webhook authorizer) the report is not
/// clean, and the only lines in it are the incomplete-review ones: Guard holds exactly the chart's
/// rules and nothing on the never-list. `serve` turns a report that is not clean into a start-up
/// error under `--strict-rbac` (guard-server serve.rs, "the permission self-check is not clean"),
/// which the chart passes by default (`server.strictRbac: true`).
#[tokio::test]
async fn finding_an_incomplete_rules_review_alone_fails_the_strict_self_check() {
    let report = self_check(true).await;
    assert!(report.forbidden_allowed.is_empty(), "{report:?}");
    assert!(report.missing.is_empty(), "{report:?}");
    assert_eq!(
        report.unexpected,
        vec![
            "in odys-guard: the rules review is incomplete, so the permissions cannot be verified"
                .to_string(),
            "in shop: the rules review is incomplete, so the permissions cannot be verified"
                .to_string(),
        ],
        "the report changed: ADM-8 may be closed"
    );
    assert!(
        !report.is_clean(),
        "an incomplete review no longer fails the check: ADM-8 is closed"
    );
}
