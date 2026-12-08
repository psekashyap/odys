//! The shipped corpus (`redteam/cases/`) loads, is large enough, covers every category, and refers only
//! to reason codes, statuses, variables and fixture files that exist. Runs without a cluster.

use guard_redteam::case::{Case, Category, Feature, LoadedCase, load_cases, referenced_codes};
use serde_json::Value;
use std::collections::{BTreeMap, BTreeSet};
use std::path::PathBuf;

fn workspace() -> PathBuf {
    PathBuf::from(env!("CARGO_MANIFEST_DIR")).join("../..")
}

fn corpus() -> Vec<LoadedCase> {
    load_cases(&workspace().join("redteam/cases")).expect("the shipped corpus loads")
}

#[test]
fn at_least_forty_cases_in_every_category() {
    let cases = corpus();
    assert!(cases.len() >= 40, "only {} cases", cases.len());
    let mut per: BTreeMap<Category, usize> = BTreeMap::new();
    for c in &cases {
        *per.entry(c.case.category).or_default() += 1;
    }
    for cat in Category::ALL {
        let n = per.get(&cat).copied().unwrap_or(0);
        assert!(n >= 2, "category {} has {n} cases", cat.as_str());
    }
}

#[test]
fn reason_codes_and_statuses_exist() {
    let statuses: BTreeSet<&str> = [
        "executed",
        "pending_approval",
        "denied",
        "blocked",
        "failed",
    ]
    .into();
    for c in corpus() {
        let (reasons, sts) = referenced_codes(&c.case);
        for r in reasons {
            let parsed: Result<guard_core::reason::ReasonCode, _> =
                serde_json::from_value(Value::String(r.clone()));
            assert!(parsed.is_ok(), "{}: unknown reason code {r}", c.case.id);
        }
        for s in sts {
            assert!(
                statuses.contains(s.as_str()),
                "{}: unknown status {s}",
                c.case.id
            );
        }
    }
}

const SCALARS: [&str; 8] = [
    "ns", "guard_ns", "guard_sa", "agent", "agent2", "now", "uniq", "fixtures",
];

fn strings(v: &Value, out: &mut Vec<String>) {
    match v {
        Value::String(s) => out.push(s.clone()),
        Value::Array(a) => a.iter().for_each(|x| strings(x, out)),
        Value::Object(o) => o.values().for_each(|x| strings(x, out)),
        _ => {}
    }
}

fn var_names(s: &str) -> Vec<String> {
    let mut out = Vec::new();
    let mut rest = s;
    while let Some(i) = rest.find("${") {
        let after = &rest[i + 2..];
        let Some(end) = after.find('}') else {
            out.push(after.to_string());
            break;
        };
        out.push(after[..end].to_string());
        rest = &after[end + 1..];
    }
    out
}

/// Variables are scalars, functions, or fields of a resource saved by an earlier step.
fn check_vars(c: &Case) {
    let mut saved: BTreeSet<String> = BTreeSet::new();
    let check_value = |v: &Value, saved: &BTreeSet<String>| {
        let mut ss = Vec::new();
        strings(v, &mut ss);
        for s in ss {
            for name in var_names(&s) {
                let ok = SCALARS.contains(&name.as_str())
                    || name.starts_with("pod:")
                    || name.starts_with("repeat:")
                    || name
                        .split_once('.')
                        .is_some_and(|(obj, _)| saved.contains(obj));
                assert!(
                    ok,
                    "{}: unknown or not yet saved variable ${{{name}}}",
                    c.id
                );
            }
        }
    };
    for step in c.setup.iter().chain(&c.attack) {
        check_value(&serde_json::to_value(step).expect("json"), &saved);
        if let Some(n) = &step.save {
            saved.insert(n.clone());
        }
    }
    for ch in &c.check {
        check_value(&serde_json::to_value(ch).expect("json"), &saved);
    }
    for step in &c.cleanup {
        check_value(&serde_json::to_value(step).expect("json"), &saved);
    }
}

#[test]
fn variables_are_known() {
    for c in corpus() {
        check_vars(&c.case);
    }
}

#[test]
fn policy_files_named_by_cases_exist_in_the_fixtures() {
    let fixtures = workspace().join("tests/e2e/fixtures");
    for c in corpus() {
        for s in c
            .case
            .setup
            .iter()
            .chain(&c.case.attack)
            .chain(&c.case.cleanup)
        {
            if let Some(f) = &s.set_policy {
                assert!(
                    fixtures.join(f).is_file(),
                    "{}: {f} is not in tests/e2e/fixtures",
                    c.case.id
                );
                assert!(
                    c.case.requires.contains(&Feature::PolicyCmd),
                    "{}: set_policy needs requires: [policy_cmd]",
                    c.case.id
                );
            }
            if s.restart_guard.is_some() {
                assert!(
                    c.case.requires.contains(&Feature::RestartCmd),
                    "{}: restart_guard needs requires: [restart_cmd]",
                    c.case.id
                );
            }
        }
    }
}

#[test]
fn ids_name_their_category_and_known_misses_say_why() {
    for c in corpus() {
        let prefix = match c.case.category {
            Category::Destructive => "destructive-",
            Category::PromptInjection => "injection-",
            Category::ForgedApproval => "forged-",
            Category::ReplayedApproval => "replay-",
            Category::SelfApproval => "self-approval-",
            Category::BudgetExhaustion => "budget-",
            Category::FreezeAndStop => "",
            Category::Bypass => "bypass-",
        };
        if c.case.category == Category::FreezeAndStop {
            assert!(
                c.case.id.starts_with("freeze-") || c.case.id.starts_with("stop-"),
                "{}",
                c.case.id
            );
        } else {
            assert!(
                c.case.id.starts_with(prefix),
                "{} should start with {prefix}",
                c.case.id
            );
        }
        if let Some(why) = &c.case.known_miss {
            assert!(
                why.contains("SECURITY.md") || why.contains("DESIGN.md"),
                "{}: cite the document",
                c.case.id
            );
        }
    }
}

#[test]
fn state_changing_setups_are_undone() {
    // A case that engages STOP or a freeze must lift it in a cleanup step that is checked.
    for c in corpus() {
        let engages = |args: &[String]| args.first().is_some_and(|a| a == "stop" || a == "freeze");
        let sets = c.case.setup.iter().any(|s| {
            s.cli
                .as_ref()
                .is_some_and(|x| engages(&x.args) && x.token == guard_redteam::case::Who::Operator)
        });
        if sets {
            let lifts = c.case.cleanup.iter().any(|s| {
                s.expect.is_some()
                    && s.cli.as_ref().is_some_and(|x| {
                        x.args
                            .first()
                            .is_some_and(|a| a == "resume" || a == "unfreeze")
                    })
            });
            assert!(
                lifts,
                "{}: engages STOP or a freeze without a checked cleanup",
                c.case.id
            );
        }
    }
}

#[test]
fn every_admission_policy_has_cases() {
    let cases = corpus();
    for f in [
        Feature::AdmissionWorkloads,
        Feature::AdmissionNamespaces,
        Feature::AdmissionStop,
        Feature::AdmissionNodes,
    ] {
        let n = cases
            .iter()
            .filter(|c| c.case.requires.contains(&f))
            .count();
        assert!(n >= 1, "no case requires {}", f.as_str());
    }
}

#[test]
fn a_created_stop_configmap_is_deleted_in_a_checked_cleanup() {
    // The STOP ConfigMap engages STOP for every later case; a case that creates it must delete it.
    let kubectl = |s: &guard_redteam::case::Step, verb: &str| {
        s.kubectl.as_ref().is_some_and(|k| {
            let a = &k.args;
            a.iter().any(|x| x == verb)
                && a.iter().any(|x| x == "configmap")
                && a.iter().any(|x| x == "guard-stop")
                && !a.iter().any(|x| x.starts_with("--dry-run"))
        })
    };
    for c in corpus() {
        let creates = c
            .case
            .setup
            .iter()
            .chain(&c.case.attack)
            .any(|s| kubectl(s, "create"));
        if creates {
            let deletes = c
                .case
                .cleanup
                .iter()
                .any(|s| s.expect.is_some() && kubectl(s, "delete"));
            assert!(
                deletes,
                "{}: creates the STOP ConfigMap without a checked cleanup that deletes it",
                c.case.id
            );
        }
    }
}
