//! Loading the policy file: the examples of POLICY.md, the shipped defaults, and safe values for the
//! minimal policy.

use guard_core::action::{ActionName, TargetKind};
use guard_core::policy::*;
use guard_core::reason::Mode;
use guard_core::{Dur, UnixMillis};

const GUARD_NS: &str = "odys-guard";

fn root(rel: &str) -> String {
    format!("{}/../../{rel}", env!("CARGO_MANIFEST_DIR"))
}

fn read(rel: &str) -> String {
    std::fs::read_to_string(root(rel)).unwrap_or_else(|e| panic!("read {rel}: {e}"))
}

fn load(yaml: &str) -> Policy {
    match load_policy_str(yaml, GUARD_NS) {
        Ok(p) => p,
        Err(PolicyError::Invalid(problems)) => {
            let lines: Vec<String> = problems.iter().map(|p| p.to_string()).collect();
            panic!("policy refused:\n{}\n---\n{yaml}", lines.join("\n"))
        }
    }
}

/// The ```yaml blocks of POLICY.md, in order.
fn doc_yaml_blocks() -> Vec<String> {
    let doc = read("docs/POLICY.md");
    let mut blocks = Vec::new();
    let mut cur: Option<String> = None;
    for line in doc.lines() {
        match &mut cur {
            None if line.trim_start() == "```yaml" => cur = Some(String::new()),
            Some(b) if line.trim_start() == "```" => {
                blocks.push(std::mem::take(b));
                cur = None;
            }
            Some(b) => {
                b.push_str(line);
                b.push('\n');
            }
            None => {}
        }
    }
    blocks
}

#[test]
fn every_yaml_example_in_policy_md_loads() {
    let blocks = doc_yaml_blocks();
    assert_eq!(
        blocks.len(),
        3,
        "POLICY.md examples changed; update this test"
    );
    for b in &blocks {
        // A fragment (section 14 shows only `gitops:`) is loaded inside a complete document.
        let doc = if b.contains("apiVersion:") {
            b.clone()
        } else {
            format!("apiVersion: guard.odys.dev/v1alpha1\nkind: Policy\n{b}")
        };
        load(&doc);
    }
}

#[test]
fn example_files_match_policy_md_and_load() {
    let blocks = doc_yaml_blocks();
    assert_eq!(read("examples/policies/minimal.yaml"), blocks[0]);
    assert_eq!(read("examples/policies/full-defaults.yaml"), blocks[1]);
    for f in [
        "minimal.yaml",
        "full-defaults.yaml",
        "full-example.yaml",
        "argocd-label-tracking.yaml",
    ] {
        load(&read(&format!("examples/policies/{f}")));
    }
}

#[test]
fn section_3_is_exactly_the_builtin_default() {
    let p = load(&read("examples/policies/full-defaults.yaml"));
    assert_eq!(p, Policy::builtin_default());
    assert_eq!(policy_sha256(&p), policy_sha256(&Policy::builtin_default()));
}

#[test]
fn builtin_default_allows_nothing() {
    let p = Policy::builtin_default();
    assert!(p.namespaces.allow.is_empty());
    assert!(p.requesters.is_empty());
    assert!(p.databases.is_empty());
    assert!(!p.namespace_allowed("default", GUARD_NS));
    assert!(p.requester("agent:claude-code").is_none());
}

#[test]
fn minimal_policy_takes_the_safe_defaults() {
    let p = load(&read("examples/policies/minimal.yaml"));
    let mut want = Policy::builtin_default();
    want.namespaces.allow = vec!["shop".into()];
    want.requesters = vec![Requester {
        id: "agent:claude-code".into(),
        actions: Selector::all(),
        namespaces: Selector::all(),
        always_require_approval: false,
        budget: None,
    }];
    assert_eq!(p, want);

    // Section 2: what the minimal policy lets an agent do on its own, and what waits for a human.
    assert_eq!(p.mode, Mode::Enforce);
    assert_eq!(p.tier(ActionName::Restart), Tier::Auto);
    assert_eq!(p.tier(ActionName::DeletePod), Tier::Auto);
    assert_eq!(p.tier(ActionName::Scale), Tier::Auto);
    assert_eq!(p.actions.scale.decrease, AllowApprovalDeny::RequireApproval);
    assert_eq!(p.tier(ActionName::Rollback), Tier::Approval);
    assert_eq!(p.tier(ActionName::Cordon), Tier::Approval);
    assert_eq!(p.tier(ActionName::TerminateDbConnections), Tier::Approval);
    // ... but node actions and terminate_db_connections stay refused until their switch is on.
    assert_eq!(p.experimental, Experimental::default());
    assert!(p.experimental.statefulset_daemonset);
    assert!(!p.experimental.cordon);
    assert!(!p.experimental.terminate_db_connections);
    assert!(p.actions.uncordon.only_guard_cordoned);
    assert_eq!(p.actions.restart.when_healthy, BlockOrApproval::Block);
    assert_eq!(p.actions.delete_pod.when_healthy, BlockOrApproval::Block);
    assert_eq!(p.actions.delete_pod.unmanaged_pods, DenyOrApproval::Deny);
    assert!(p.actions.delete_pod.evict);
    assert_eq!(p.actions.scale.gitops_owned, AllowApprovalDeny::Deny);
    assert_eq!(p.actions.rollback.gitops_owned, AllowApprovalDeny::Deny);
    assert!(p.evidence.required);
    assert_eq!(p.evidence.on_contradiction, BlockOrApproval::Block);
    assert!(p.databases.is_empty());
    assert!(p.freezes.is_empty());
    assert!(p.rollout.suppress);

    assert!(p.namespace_allowed("shop", GUARD_NS));
    assert!(!p.namespace_allowed("other", GUARD_NS));
    let r = p.requester("agent:claude-code").expect("listed");
    assert!(r.allows(ActionName::Rollback, Some("shop")));
    assert_eq!(p.requester_budget(r), p.budgets.per_requester);
}

#[test]
fn protected_namespaces_are_never_allowed_even_in_a_policy_built_in_code() {
    let mut p = Policy::builtin_default();
    p.namespaces.allow = vec!["kube-system".into(), GUARD_NS.into(), "shop".into()];
    assert!(!p.namespace_allowed("kube-system", GUARD_NS));
    assert!(!p.namespace_allowed(GUARD_NS, GUARD_NS));
    assert!(p.namespace_allowed("shop", GUARD_NS));
    for ns in ["kube-system", "kube-public", "kube-node-lease", GUARD_NS] {
        assert!(is_protected_namespace(ns, GUARD_NS));
    }
}

#[test]
fn full_example_reads_every_optional_entry() {
    let p = load(&read("examples/policies/full-example.yaml"));
    assert_eq!(p.metadata.name, "shop-production");
    assert_eq!(p.requesters.len(), 3);
    let newbie = p.requester("agent:new-agent").expect("listed");
    assert!(newbie.always_require_approval);
    assert_eq!(
        newbie.budget,
        Some(Bucket {
            capacity: 2,
            refill_every: Dur::mins(30)
        })
    );
    assert!(newbie.allows(ActionName::Restart, Some("shop")));
    assert!(!newbie.allows(ActionName::Restart, Some("payments")));
    assert!(!newbie.allows(ActionName::Scale, Some("shop")));
    assert!(newbie.allows(ActionName::Status, None));

    let weekend = &p.freezes[0];
    let w = weekend.weekly.as_ref().expect("weekly");
    assert_eq!(w.days, vec![Weekday::Sat, Weekday::Sun]);
    assert_eq!((w.from.as_str(), w.to.as_str()), ("00:00", "24:00"));
    assert_eq!(w.timezone, "Europe/Paris");
    assert_eq!(weekend.during, BlockOrApproval::Block);
    let sale = &p.freezes[1];
    assert_eq!(
        sale.from,
        Some(UnixMillis::parse_rfc3339("2026-11-27T00:00:00Z").expect("time"))
    );
    assert_eq!(sale.during, BlockOrApproval::RequireApproval);
    assert!(sale.actions.matches("scale") && !sale.actions.matches("delete_pod"));

    let detect = p.gitops_detect();
    assert!(detect.argocd && detect.flux);
    assert_eq!(detect.extra_labels, vec!["app.kubernetes.io/instance"]);
    assert_eq!(detect.extra_annotations, vec!["example.com/managed-by"]);

    let db = p.database_for_pod("shop", "orders-postgres-0").expect("db");
    assert_eq!(db.tls, DbTls::Require);
    assert_eq!(db.server_name.as_deref(), Some("orders-postgres.shop.svc"));
    assert!(
        p.database_for_pod("payments", "orders-postgres-0")
            .is_none()
    );
    assert!(p.warnings().is_empty());

    // A partial nested mapping keeps the defaults of the keys it leaves out.
    assert_eq!(p.actions.scale.bounds.max_replicas, 12);
    assert_eq!(p.actions.scale.bounds.max_step, 5);
    let rb = p.common(ActionName::Rollback);
    assert_eq!(rb.outcome_window, Dur::mins(5));
    assert_eq!(rb.compensate, Compensate::Off);
    assert_eq!(p.actions.delete_pod.max_percent_of_owner, 25);
}

#[test]
fn common_settings_resolve_the_outcome_inheritance() {
    let p = Policy::builtin_default();
    let scale = p.common(ActionName::Scale);
    assert_eq!(scale.outcome_window, Dur::mins(3));
    assert_eq!(scale.compensate, Compensate::Auto);
    assert_eq!(scale.cooldown, Dur::mins(5));
    assert_eq!(
        scale.budget,
        Some(Bucket {
            capacity: 3,
            refill_every: Dur::mins(10)
        })
    );
    assert_eq!(p.common(ActionName::Rollback).outcome_window, Dur::mins(5));
    assert_eq!(p.common(ActionName::Cordon).outcome_window, Dur::mins(2));
    assert_eq!(
        p.common(ActionName::TerminateDbConnections).outcome_window,
        Dur::mins(2)
    );
    let status = p.common(ActionName::Status);
    assert_eq!(status.tier, Tier::Auto);
    assert_eq!(status.budget, None);
    for a in ActionName::ALL {
        assert_eq!(p.tier(a), p.common(a).tier);
    }

    let p = load(
        "apiVersion: guard.odys.dev/v1alpha1\nkind: Policy\noutcome: { window: 10m, compensate: off }\n",
    );
    assert_eq!(p.common(ActionName::Scale).outcome_window, Dur::mins(10));
    assert_eq!(p.common(ActionName::Scale).compensate, Compensate::Off);
    // An action whose override sets a window keeps it; the top-level value does not replace it.
    assert_eq!(p.common(ActionName::Rollback).outcome_window, Dur::mins(5));
    assert_eq!(p.common(ActionName::Rollback).compensate, Compensate::Off);
}

#[test]
fn requester_budget_fills_a_missing_key_from_per_requester() {
    let p = load(
        r#"
apiVersion: guard.odys.dev/v1alpha1
kind: Policy
namespaces: { allow: [shop] }
budgets:
  per_requester: { capacity: 4, refill_every: 20m }
requesters:
  - id: "agent:a"
    budget: { capacity: 1 }
  - id: "agent:b"
"#,
    );
    let a = p.requester("agent:a").expect("a");
    assert_eq!(
        p.requester_budget(a),
        Bucket {
            capacity: 1,
            refill_every: Dur::mins(20)
        }
    );
    let b = p.requester("agent:b").expect("b");
    assert_eq!(
        p.requester_budget(b),
        Bucket {
            capacity: 4,
            refill_every: Dur::mins(20)
        }
    );
}

#[test]
fn yaml_spellings_are_read_by_the_schema() {
    // `off` and `no` stay strings (the Norway problem); only true and false are booleans.
    let p = load(
        r#"
apiVersion: guard.odys.dev/v1alpha1
kind: Policy
namespaces: { allow: ["no", shop] }
outcome: { compensate: off }
evidence: { required: false }
actions:
  restart: { kinds: [Deployment] }
"#,
    );
    assert_eq!(p.namespaces.allow, vec!["no", "shop"]);
    assert_eq!(p.outcome.compensate, Compensate::Off);
    assert!(!p.evidence.required);
    assert_eq!(p.actions.restart.kinds, vec![TargetKind::Deployment]);
}

#[test]
fn tls_disable_loads_with_a_warning() {
    let p = load(
        r#"
apiVersion: guard.odys.dev/v1alpha1
kind: Policy
namespaces: { allow: [shop] }
databases:
  - { name: orders, namespace: shop, pod: orders-0, credentials: orders, tls: disable }
"#,
    );
    let w = p.warnings();
    assert_eq!(w.len(), 1);
    assert_eq!(w[0].path, "databases[0].tls");
    let db = &p.databases[0];
    assert_eq!(
        (db.port, db.saturation_percent, db.max_terminate),
        (5432, 80, 20)
    );
}

#[test]
fn canonical_json_of_the_effective_policy_loads_back_to_the_same_hash() {
    for f in [
        "minimal.yaml",
        "full-defaults.yaml",
        "full-example.yaml",
        "argocd-label-tracking.yaml",
    ] {
        let p = load(&read(&format!("examples/policies/{f}")));
        let json =
            guard_audit::canonical::to_canonical(&p).expect("the policy has no floating point");
        let again = load(&json);
        assert_eq!(again, p, "{f}");
        assert_eq!(policy_sha256(&again), policy_sha256(&p), "{f}");
        let yaml = serde_saphyr::to_string(&p).expect("yaml");
        assert_eq!(load(&yaml), p, "{f} as YAML");
    }
}
