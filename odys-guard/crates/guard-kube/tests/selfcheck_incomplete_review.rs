//! Security review (checkpoint d), area `admission`, finding ADM-8: the start-up self-check against an
//! API server whose authorizer chain holds a Webhook authorizer.
//!
//! Such a server answers every SelfSubjectRulesReview with `status.incomplete: true` (upstream
//! `WebhookAuthorizer.RulesFor` returns `incomplete = true` unconditionally; `kubectl auth can-i --list`
//! then prints "the list may be incomplete: webhook authorizer does not support user rule
//! resolution"). Guard used to count an incomplete review as an unexpected permission, so under the
//! chart's default `--strict-rbac` it refused to start although it held exactly the chart's rules.
//!
//! The fix: an incomplete review is still compared (a listed extra rule still fails), and every grant
//! Guard needs is confirmed with a SelfSubjectAccessReview, which every authorizer answers. Guard
//! starts only if all pass; a warning says that a webhook authorizer's extra grants cannot be listed.
//!
//! The fake below is a plain HTTP server that plays the two review endpoints. A
//! SelfSubjectAccessReview is allowed exactly when it asks for a grant the chart gives (cluster-wide
//! for the ClusterRole's, in the namespace for a Role's), unless the scenario denies that grant; the
//! never-list questions are therefore all denied. A SelfSubjectRulesReview lists what the chart grants
//! in that namespace, plus the scenario's extra rule, minus its unlisted grants.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

use guard_kube::Cluster;
use guard_kube::kube_cluster::KubeCluster;
use guard_kube::rbac::{Grant, RbacSpec, cluster_rules, expand, expected_grants};
use serde_json::{Value, json};
use tokio::io::{AsyncReadExt, AsyncWriteExt};

const NS: &str = "odys-guard";

/// What the fake API server answers differently from a faithful RBAC-only server.
#[derive(Clone, Default)]
struct Scenario {
    incomplete: bool,
    /// A rule listed in the rules review of this namespace beyond the chart's.
    extra: Option<(&'static str, Grant)>,
    /// A grant the chart gives that the access review denies.
    denied: Option<Grant>,
    /// Grants held but left out of the rules review (as a webhook authorizer's are).
    unlisted: Vec<Grant>,
}

fn grant(group: &str, resource: &str, verb: &str, name: Option<&str>) -> Grant {
    Grant {
        api_group: group.into(),
        resource: resource.into(),
        verb: verb.into(),
        resource_name: name.map(String::from),
    }
}

/// The grant an access review asks for, from its `resourceAttributes`.
fn asked(attrs: &Value) -> (Option<String>, Grant) {
    let s = |k: &str| attrs[k].as_str().unwrap_or("").to_string();
    let mut resource = s("resource");
    if !s("subresource").is_empty() {
        resource = format!("{resource}/{}", s("subresource"));
    }
    let ns = attrs["namespace"].as_str().map(String::from);
    let name = attrs["name"].as_str().map(String::from);
    (
        ns,
        grant(&s("group"), &resource, &s("verb"), name.as_deref()),
    )
}

fn answer(spec: &RbacSpec, sc: &Scenario, path: &str, body: &Value) -> Value {
    if path.starts_with("/apis/authorization.k8s.io/v1/selfsubjectaccessreviews") {
        let (ns, g) = asked(&body["spec"]["resourceAttributes"]);
        let granted = match &ns {
            None => expand(&cluster_rules(spec)).contains(&g),
            Some(ns) => expected_grants(spec, ns).contains(&g),
        };
        let allowed = granted && sc.denied.as_ref() != Some(&g);
        return json!({
            "apiVersion": "authorization.k8s.io/v1",
            "kind": "SelfSubjectAccessReview",
            "status": {"allowed": allowed},
        });
    }
    assert!(
        path.starts_with("/apis/authorization.k8s.io/v1/selfsubjectrulesreviews"),
        "the self-check asked for {path}"
    );
    let ns = body["spec"]["namespace"].as_str().unwrap_or("");
    let mut listed = expected_grants(spec, ns);
    for g in &sc.unlisted {
        listed.remove(g);
    }
    if let Some((in_ns, g)) = &sc.extra
        && *in_ns == ns
    {
        listed.insert(g.clone());
    }
    let rules: Vec<Value> = listed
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
    let incomplete = sc.incomplete;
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
async fn serve_connection(mut sock: tokio::net::TcpStream, spec: RbacSpec, sc: Scenario) {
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
        let out = serde_json::to_vec(&answer(&spec, &sc, &path, &body)).unwrap();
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
async fn self_check(sc: Scenario) -> guard_kube::SelfCheckReport {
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
            tokio::spawn(serve_connection(sock, served.clone(), sc.clone()));
        }
    });
    // An explicit client configuration: no kubeconfig, no proxy from the environment.
    let config = kube::Config::new(format!("http://{addr}").parse().unwrap());
    let mut kube = KubeCluster::from_config(config, NS).expect("client");
    kube.expected_rbac = spec;
    kube.self_check(NS, &allowed).await
}

fn incomplete() -> Scenario {
    Scenario {
        incomplete: true,
        ..Scenario::default()
    }
}

/// The control: the chart's exact rules with a complete review are a clean report with no warning,
/// so the fake is faithful and nothing else in it trips the check.
#[tokio::test]
async fn the_charts_exact_rules_are_a_clean_self_check() {
    let report = self_check(Scenario::default()).await;
    assert!(report.is_clean(), "{report:?}");
    assert!(report.warnings.is_empty(), "{report:?}");
}

/// ADM-8, fixed. With `incomplete: true` (every API server with a Webhook authorizer) and exactly the
/// chart's rules, the report is clean, so Guard starts under `--strict-rbac`; it carries one warning
/// per namespace that a webhook authorizer's grants cannot be enumerated.
#[tokio::test]
async fn an_incomplete_review_of_exactly_the_charts_rules_starts_with_a_warning() {
    let report = self_check(incomplete()).await;
    assert!(report.is_clean(), "{report:?}");
    assert_eq!(report.warnings.len(), 2, "{report:?}");
    for (w, ns) in report.warnings.iter().zip(["odys-guard", "shop"]) {
        assert!(
            w.starts_with(&format!("in {ns}: the rules review is incomplete")),
            "{w}"
        );
        assert!(
            w.contains("permissions granted by a webhook authorizer cannot be enumerated"),
            "{w}"
        );
        assert!(w.contains("extra grants there are not detected"), "{w}");
        assert!(w.ends_with("was confirmed with an access review"), "{w}");
    }
}

/// What a webhook authorizer grants is not listed; the access reviews confirm it, and Guard starts.
#[tokio::test]
async fn an_incomplete_review_missing_a_grant_the_access_review_confirms_starts() {
    let report = self_check(Scenario {
        unlisted: vec![grant("", "pods/eviction", "create", None)],
        ..incomplete()
    })
    .await;
    assert!(report.is_clean(), "{report:?}");
}

/// A rule listed beyond the chart's still fails an incomplete review: Guard refuses to start.
#[tokio::test]
async fn an_incomplete_review_with_a_listed_extra_rule_refuses() {
    let report = self_check(Scenario {
        extra: Some(("shop", grant("", "secrets", "get", None))),
        ..incomplete()
    })
    .await;
    assert!(!report.is_clean(), "{report:?}");
    assert_eq!(
        report.unexpected,
        vec!["in shop: get secrets.core".to_string()]
    );
    assert!(
        report.missing.is_empty() && report.forbidden_allowed.is_empty(),
        "{report:?}"
    );
}

/// An expected grant that its access review denies fails an incomplete review: Guard refuses to
/// start, although the (incomplete) rules review lists it.
#[tokio::test]
async fn an_incomplete_review_with_a_denied_access_review_refuses() {
    let report = self_check(Scenario {
        denied: Some(grant("", "pods/eviction", "create", None)),
        ..incomplete()
    })
    .await;
    assert!(!report.is_clean(), "{report:?}");
    assert_eq!(
        report.missing,
        vec![
            "create pods/eviction.core (in shop): an access review denies it, so Guard does not hold it"
                .to_string()
        ]
    );
    assert!(
        report.unexpected.is_empty() && report.forbidden_allowed.is_empty(),
        "{report:?}"
    );
    // The warning does not claim a confirmation that failed.
    assert_eq!(report.warnings.len(), 2, "{report:?}");
    for w in &report.warnings {
        assert!(!w.ends_with("was confirmed with an access review"), "{w}");
        assert!(
            w.contains("not every permission Guard needs was confirmed"),
            "{w}"
        );
    }
}

/// The same denial with a complete review is refused too: the access reviews run on every cluster.
#[tokio::test]
async fn a_complete_review_with_a_denied_access_review_refuses() {
    let report = self_check(Scenario {
        denied: Some(grant("", "namespaces", "get", None)),
        ..Scenario::default()
    })
    .await;
    assert_eq!(
        report.missing,
        vec![
            "get namespaces.core (cluster-wide): an access review denies it, so Guard does not hold it"
                .to_string()
        ]
    );
}
