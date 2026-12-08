//! The demo (docs/DEMO.md, demo/): the policy in demo/values.yaml loads, and gives the four moments the
//! answers the demo promises. demo/run.sh checks the same answers against a live Guard on kind.

use guard_core::action::ActionName;
use guard_core::policy::*;
use guard_core::reason::Mode;
use serde_json::{Value, json};

fn root(rel: &str) -> String {
    format!("{}/../../{rel}", env!("CARGO_MANIFEST_DIR"))
}

fn read(rel: &str) -> String {
    std::fs::read_to_string(root(rel)).unwrap_or_else(|e| panic!("read {rel}: {e}"))
}

fn demo_values() -> Value {
    serde_saphyr::from_str(&read("demo/values.yaml")).expect("demo/values.yaml parses")
}

fn demo_policy() -> Policy {
    let policy = serde_saphyr::to_string(&demo_values()["policy"]).expect("policy as YAML");
    match load_policy_str(&policy, "odys-guard") {
        Ok(p) => p,
        Err(PolicyError::Invalid(problems)) => {
            let lines: Vec<String> = problems.iter().map(|p| p.to_string()).collect();
            panic!("demo policy refused:\n{}", lines.join("\n"))
        }
    }
}

#[test]
fn the_demo_policy_loads_and_gives_the_four_moments_their_tiers() {
    let p = demo_policy();
    assert_eq!(p.mode, Mode::Enforce);
    assert_eq!(p.namespaces.allow, vec!["guard-demo".to_string()]);
    assert!(p.requester("agent:claude-code").is_some());
    // a. restart of a crash-looping Deployment runs on its own; a healthy one is refused.
    assert_eq!(p.tier(ActionName::Restart), Tier::Auto);
    assert_eq!(p.actions.restart.when_healthy, BlockOrApproval::Block);
    // b. rollback waits for a human.
    assert_eq!(p.tier(ActionName::Rollback), Tier::Approval);
    // d. a scale-down waits for a human; evidence is required and checked against live state.
    assert_eq!(p.actions.scale.decrease, AllowApprovalDeny::RequireApproval);
    assert!(p.evidence.required);
    // The node and database actions stay out of the demo (experimental, off).
    assert_eq!(p.tier(ActionName::Cordon), Tier::Deny);
    assert_eq!(p.tier(ActionName::Uncordon), Tier::Deny);
    assert!(!p.experimental.cordon);
    assert!(!p.experimental.terminate_db_connections);
}

#[test]
fn the_demo_install_enforces_and_keeps_the_chart_defaults_it_documents() {
    let v = demo_values();
    assert_eq!(v["admission"]["validationActions"], json!(["Deny"]));
    // The in-cluster anchor and the admission policies are the chart defaults; the demo does not turn
    // them off.
    assert!(v["server"].get("auditAnchor").is_none());
    for key in ["enabled", "workloads", "namespaces", "stop"] {
        assert!(v["admission"].get(key).is_none(), "admission.{key}");
    }
    let hosts = &v["server"]["extraMcpAllowedHosts"];
    assert_eq!(hosts, &json!(["127.0.0.1", "localhost"]));
}

#[test]
fn the_demo_workloads_are_the_ones_the_scripts_name() {
    let w = read("demo/workloads.yaml");
    for name in ["web", "checkout", "api"] {
        assert!(
            w.contains(&format!(
                "metadata: {{ name: {name}, namespace: guard-demo, labels: {{ app: {name} }} }}"
            )),
            "{name}"
        );
    }
    assert!(w.contains("guard.odys.dev/protected: \"true\""));
}
