//! Policies that must be refused, each with the problem paths it must produce (POLICY.md sections 1,
//! 17, 18 and 19).

use guard_core::policy::*;

const GUARD_NS: &str = "odys-guard";
const HEAD: &str = "apiVersion: guard.odys.dev/v1alpha1\nkind: Policy\n";

fn problems(yaml: &str) -> Vec<PolicyProblem> {
    match load_policy_str(yaml, GUARD_NS) {
        Ok(_) => panic!("accepted:\n{yaml}"),
        Err(PolicyError::Invalid(p)) => {
            assert!(!p.is_empty(), "refused without a problem");
            p
        }
    }
}

fn paths(yaml: &str) -> Vec<String> {
    let mut v: Vec<String> = problems(yaml).into_iter().map(|p| p.path).collect();
    v.sort();
    v
}

/// (case, body after the header, every expected problem path)
const CASES: &[(&str, &str, &[&str])] = &[
    // Closed schema.
    ("unknown top-level key", "modes: shadow\n", &["modes"]),
    (
        "unknown nested key",
        "actions:\n  scale:\n    bounds: { max_replica: 5 }\n",
        &["actions.scale.bounds.max_replica"],
    ),
    (
        "unknown key in a list entry",
        "namespaces: { allow: [shop] }\nrequesters:\n  - id: \"agent:a\"\n    role: admin\n",
        &["requesters[0].role"],
    ),
    (
        "force delete is not expressible",
        "actions:\n  delete_pod: { grace_period_seconds: 0 }\n",
        &["actions.delete_pod.grace_period_seconds"],
    ),
    (
        "auto-approval is not a key",
        "approvals: { auto_approve: true }\n",
        &["approvals.auto_approve"],
    ),
    (
        "marker with both keys",
        "gitops:\n  extra_markers:\n    - { label: a, annotation: b }\n",
        &["gitops.extra_markers[0]"],
    ),
    (
        "marker with an unknown key",
        "gitops:\n  extra_markers:\n    - { labels: a }\n",
        &["gitops.extra_markers[0]", "gitops.extra_markers[0].labels"],
    ),
    // Types.
    (
        "float",
        "approvals: { max_pending_total: 2.5 }\n",
        &["approvals.max_pending_total"],
    ),
    (
        "duration without unit",
        "approvals: { ttl: 900 }\n",
        &["approvals.ttl"],
    ),
    (
        "fractional duration",
        "approvals: { ttl: 1.5h }\n",
        &["approvals.ttl"],
    ),
    ("unknown enum value", "mode: observe\n", &["mode"]),
    (
        "yes is not a boolean",
        "rollout: { suppress: yes }\n",
        &["rollout.suppress"],
    ),
    (
        "null for a defaulted key",
        "evidence: { max_age: }\n",
        &["evidence.max_age"],
    ),
    ("null section", "approvals:\n", &["approvals"]),
    (
        "list expected",
        "namespaces: { allow: shop }\n",
        &["namespaces.allow"],
    ),
    ("mapping expected", "budgets: 5\n", &["budgets"]),
    (
        "number as namespace",
        "namespaces: { allow: [123] }\n",
        &["namespaces.allow[0]"],
    ),
    (
        "unknown kind",
        "actions:\n  restart: { kinds: [CronJob] }\n",
        &["actions.restart.kinds[0]"],
    ),
    // Envelope, section 18.
    (
        "rollback auto",
        "actions:\n  rollback: { tier: auto }\n",
        &["actions.rollback.tier"],
    ),
    (
        "terminate auto",
        "actions:\n  terminate_db_connections: { tier: auto }\n",
        &["actions.terminate_db_connections.tier"],
    ),
    (
        "status approval",
        "actions:\n  status: { tier: approval }\n",
        &["actions.status.tier"],
    ),
    (
        "list_pending approval",
        "actions:\n  list_pending: { tier: approval }\n",
        &["actions.list_pending.tier"],
    ),
    (
        "kube-system",
        "namespaces: { allow: [kube-system] }\n",
        &["namespaces.allow[0]"],
    ),
    (
        "every protected namespace",
        "namespaces: { allow: [kube-public, kube-node-lease, odys-guard, shop] }\n",
        &[
            "namespaces.allow[0]",
            "namespaces.allow[1]",
            "namespaces.allow[2]",
        ],
    ),
    (
        "namespace pattern",
        "namespaces: { allow: [\"*\"] }\n",
        &["namespaces.allow[0]"],
    ),
    (
        "namespace twice",
        "namespaces: { allow: [shop, shop] }\n",
        &["namespaces.allow[1]"],
    ),
    (
        "bad namespace name",
        "namespaces: { allow: [Shop_1] }\n",
        &["namespaces.allow[0]"],
    ),
    (
        "control plane with automatic cordon",
        "nodes: { allow_control_plane: true }\nactions:\n  cordon: { tier: auto }\n",
        &["nodes.allow_control_plane"],
    ),
    (
        "ttl too short",
        "approvals: { ttl: 30s }\n",
        &["approvals.ttl"],
    ),
    (
        "ttl too long",
        "approvals: { ttl: 2d }\n",
        &["approvals.ttl"],
    ),
    (
        "pending limits",
        "approvals: { max_pending_per_requester: 0, max_pending_total: 1001 }\n",
        &[
            "approvals.max_pending_per_requester",
            "approvals.max_pending_total",
        ],
    ),
    (
        "max_age too short",
        "evidence: { max_age: 10s }\n",
        &["evidence.max_age"],
    ),
    (
        "max_age too long",
        "evidence: { max_age: 2h }\n",
        &["evidence.max_age"],
    ),
    (
        "clock_skew too long",
        "evidence: { clock_skew: 3m }\n",
        &["evidence.clock_skew"],
    ),
    (
        "bucket bounds",
        "budgets:\n  global: { capacity: 0 }\n  per_target: { capacity: 1001, refill_every: 5s }\n",
        &[
            "budgets.global.capacity",
            "budgets.per_target.capacity",
            "budgets.per_target.refill_every",
        ],
    ),
    (
        "action bucket bounds",
        "actions:\n  restart: { budget: { capacity: 0, refill_every: 1s } }\n",
        &[
            "actions.restart.budget.capacity",
            "actions.restart.budget.refill_every",
        ],
    ),
    (
        "outcome window too short",
        "outcome: { window: 10s }\n",
        &["outcome.window"],
    ),
    (
        "action outcome window too long",
        "actions:\n  scale: { outcome: { window: 1h } }\n",
        &["actions.scale.outcome.window"],
    ),
    (
        "max_replicas out of range",
        "actions:\n  scale: { bounds: { max_replicas: 10001 } }\n",
        &["actions.scale.bounds.max_replicas"],
    ),
    (
        "min above max",
        "actions:\n  scale: { bounds: { min_replicas: 5, max_replicas: 4 } }\n",
        &["actions.scale.bounds.min_replicas"],
    ),
    (
        "max_step_percent out of range",
        "actions:\n  scale: { bounds: { max_step_percent: 0 } }\n",
        &["actions.scale.bounds.max_step_percent"],
    ),
    // Limits that would switch an action off silently, section 17.
    (
        "max_pods zero",
        "actions:\n  restart: { max_pods: 0 }\n",
        &["actions.restart.max_pods"],
    ),
    (
        "max_step zero",
        "actions:\n  scale: { bounds: { max_step: 0 } }\n",
        &["actions.scale.bounds.max_step"],
    ),
    (
        "empty kinds",
        "actions:\n  restart: { kinds: [] }\n",
        &["actions.restart.kinds"],
    ),
    (
        "kind the action does not support",
        "actions:\n  rollback: { kinds: [StatefulSet] }\n  scale: { kinds: [DaemonSet] }\n",
        &["actions.rollback.kinds[0]", "actions.scale.kinds[0]"],
    ),
    (
        "max_percent_of_owner",
        "actions:\n  delete_pod: { max_percent_of_owner: 101 }\n",
        &["actions.delete_pod.max_percent_of_owner"],
    ),
    (
        "blast radius zero",
        "blast_radius: { window: 0s, max_targets_per_namespace: 0, max_pods_per_namespace: 0 }\n",
        &[
            "blast_radius.max_pods_per_namespace",
            "blast_radius.max_targets_per_namespace",
            "blast_radius.window",
        ],
    ),
    (
        "max_cordoned zero",
        "nodes: { max_cordoned: 0 }\n",
        &["nodes.max_cordoned"],
    ),
    // Contradictions.
    (
        "min_replicas zero without allow_zero",
        "actions:\n  scale: { bounds: { min_replicas: 0 } }\n",
        &["actions.scale.bounds.min_replicas"],
    ),
    (
        "compensation for an action that has none",
        "actions:\n  restart: { outcome: { compensate: auto } }\n",
        &["actions.restart.outcome.compensate"],
    ),
    (
        "null removes an action's own outcome window",
        "actions:\n  rollback: { outcome: { window: } }\n",
        &["actions.rollback.outcome.window"],
    ),
    // Requesters.
    (
        "requester principals",
        "namespaces: { allow: [shop] }\nrequesters:\n  - id: \"operator:alice\"\n  - id: claude\n  - id: \"sa:Bad:x\"\n  - actions: [restart]\n",
        &[
            "requesters[0].id",
            "requesters[1].id",
            "requesters[2].id",
            "requesters[3].id",
        ],
    ),
    (
        "requester twice",
        "namespaces: { allow: [shop] }\nrequesters:\n  - id: \"agent:a\"\n  - id: \"agent:a\"\n",
        &["requesters[1].id"],
    ),
    (
        "requester scope",
        "namespaces: { allow: [shop] }\nrequesters:\n  - id: \"agent:a\"\n    actions: [restart, explode]\n    namespaces: [shop, other]\n  - id: \"agent:b\"\n    actions: []\n    namespaces: [\"*\", shop]\n",
        &[
            "requesters[0].actions[1]",
            "requesters[0].namespaces[1]",
            "requesters[1].actions",
            "requesters[1].namespaces",
        ],
    ),
    (
        "requester budget",
        "namespaces: { allow: [shop] }\nrequesters:\n  - id: \"agent:a\"\n    budget: { capacity: 0 }\n",
        &["requesters[0].budget.capacity"],
    ),
    // Freezes.
    (
        "freeze without a window",
        "freezes:\n  - name: x\n",
        &["freezes[0]"],
    ),
    (
        "freeze with both kinds of window",
        "freezes:\n  - name: x\n    from: \"2026-01-01T00:00:00Z\"\n    to: \"2026-01-02T00:00:00Z\"\n    weekly: { days: [mon], from: \"01:00\", to: \"02:00\", timezone: UTC }\n",
        &["freezes[0]"],
    ),
    (
        "absolute freeze bounds",
        "freezes:\n  - name: a\n    from: \"2026-01-02T00:00:00Z\"\n    to: \"2026-01-01T00:00:00Z\"\n  - name: b\n    from: \"2026-01-02T00:00:00Z\"\n  - name: c\n    from: \"yesterday\"\n    to: \"2026-01-01T00:00:00\"\n",
        &[
            "freezes[0].to",
            "freezes[1].to",
            "freezes[2].from",
            "freezes[2].to",
        ],
    ),
    (
        "weekly freeze fields",
        "freezes:\n  - name: w\n    weekly: { days: [sat, sat, funday], from: \"25:00\", to: \"7:00\", timezone: Mars/Olympus }\n",
        &[
            "freezes[0].weekly.days[2]",
            "freezes[0].weekly.from",
            "freezes[0].weekly.timezone",
            "freezes[0].weekly.to",
        ],
    ),
    (
        "weekly freeze order and duplicates",
        "freezes:\n  - name: w\n    weekly: { days: [sat, sat], from: \"22:00\", to: \"06:00\", timezone: Europe/Paris }\n  - name: w\n    weekly: { days: [], from: \"00:00\", to: \"24:00\", timezone: UTC }\n",
        &[
            "freezes[0].weekly.days[1]",
            "freezes[0].weekly.to",
            "freezes[1].name",
            "freezes[1].weekly.days",
        ],
    ),
    (
        "weekly freeze missing keys",
        "freezes:\n  - weekly: { days: [mon] }\n",
        &[
            "freezes[0].name",
            "freezes[0].weekly.from",
            "freezes[0].weekly.timezone",
            "freezes[0].weekly.to",
        ],
    ),
    (
        "freeze selectors",
        "freezes:\n  - name: f\n    from: \"2026-01-01T00:00:00Z\"\n    to: \"2026-01-02T00:00:00Z\"\n    actions: [status, nuke]\n    namespaces: []\n",
        &[
            "freezes[0].actions[0]",
            "freezes[0].actions[1]",
            "freezes[0].namespaces",
        ],
    ),
    // GitOps.
    (
        "gitops detect twice",
        "gitops: { detect: [argocd, argocd] }\n",
        &["gitops.detect[1]"],
    ),
    (
        "gitops detect and markers",
        "gitops:\n  detect: [flux, jenkins]\n  extra_markers:\n    - label: \"bad key!\"\n    - annotation: \"-x/y\"\n    - label: app\n    - label: app\n",
        &[
            "gitops.detect[1]",
            "gitops.extra_markers[0].label",
            "gitops.extra_markers[1].annotation",
            "gitops.extra_markers[3].label",
        ],
    ),
    // Databases.
    (
        "database fields",
        "namespaces: { allow: [shop] }\ndatabases:\n  - name: Orders\n    namespace: other\n    pod: orders_0\n    port: 70000\n    credentials: ../etc\n    saturation_percent: 0\n    max_terminate: 0\n    protected_users: [\"\", a, a]\n",
        &[
            "databases[0].credentials",
            "databases[0].max_terminate",
            "databases[0].name",
            "databases[0].namespace",
            "databases[0].pod",
            "databases[0].port",
            "databases[0].protected_users[0]",
            "databases[0].protected_users[2]",
            "databases[0].saturation_percent",
            "databases[0].server_name",
        ],
    ),
    (
        "database required keys and tls",
        "namespaces: { allow: [shop] }\ndatabases:\n  - name: a\n    namespace: shop\n    pod: a-0\n    credentials: a\n    tls: disable\n    server_name: a.shop.svc\n  - name: a\n    namespace: shop\n    pod: a-0\n    credentials: b\n    server_name: a.shop.svc\n  - tls: require\n",
        &[
            "databases[0].server_name",
            "databases[1].name",
            "databases[1].pod",
            "databases[2].credentials",
            "databases[2].name",
            "databases[2].namespace",
            "databases[2].pod",
            "databases[2].server_name",
        ],
    ),
    // Other names.
    (
        "names",
        "metadata: { name: \"\" }\nstop: { configmap: Guard_Stop }\n",
        &["metadata.name", "stop.configmap"],
    ),
];

#[test]
fn invalid_policies_report_every_expected_path() {
    for (case, body, want) in CASES {
        let yaml = format!("{HEAD}{body}");
        let mut want: Vec<String> = want.iter().map(|s| s.to_string()).collect();
        want.sort();
        assert_eq!(paths(&yaml), want, "case {case:?}:\n{yaml}");
    }
}

#[test]
fn header_is_required_and_checked() {
    assert_eq!(
        paths("namespaces: { allow: [shop] }\n"),
        vec!["apiVersion", "kind"]
    );
    assert_eq!(
        paths("apiVersion: guard.odys.dev/v1\nkind: Policy\n"),
        vec!["apiVersion"]
    );
    assert_eq!(
        paths("apiVersion: guard.odys.dev/v1alpha1\nkind: Config\n"),
        vec!["kind"]
    );
}

#[test]
fn every_problem_is_reported_not_only_the_first() {
    let yaml = format!(
        "{HEAD}mode: observe\nnamespaces: {{ allow: [kube-system, shop] }}\napprovals: {{ ttl: 1s }}\nactions:\n  rollback: {{ tier: auto }}\n  scale:\n    bounds: {{ max_replica: 5 }}\nbogus: 1\n"
    );
    assert_eq!(
        paths(&yaml),
        vec![
            "actions.rollback.tier",
            "actions.scale.bounds.max_replica",
            "approvals.ttl",
            "bogus",
            "mode",
            "namespaces.allow[0]",
        ]
    );
}

#[test]
fn unknown_key_suggests_the_close_one() {
    let p = problems(&format!(
        "{HEAD}actions:\n  scale:\n    bounds: {{ max_replica: 5 }}\n"
    ));
    assert_eq!(
        p[0].to_string(),
        "actions.scale.bounds.max_replica: unknown key (did you mean max_replicas?)"
    );
    let p = problems(&format!("{HEAD}zzzzzz: 1\n"));
    assert_eq!(p[0].to_string(), "zzzzzz: unknown key");
}

#[test]
fn document_level_refusals() {
    let cases: &[(&str, &str)] = &[
        ("duplicate key", "mode: enforce\nmode: shadow\n"),
        (
            "nested duplicate key",
            "actions:\n  scale: { tier: auto, tier: deny }\n",
        ),
        ("anchor", "cooldowns: &c { global: 0s }\n"),
        (
            "alias",
            "budgets:\n  global: &b { capacity: 1, refill_every: 1m }\n  per_target: *b\n",
        ),
        (
            "merge key",
            "budgets:\n  global: { <<: { capacity: 1 }, refill_every: 1m }\n",
        ),
        ("application tag", "mode: !mode enforce\n"),
        ("two documents", "mode: enforce\n---\nmode: shadow\n"),
        ("not YAML", "mode: [enforce\n"),
        (
            "non-finite float",
            "approvals: { max_pending_total: .inf }\n",
        ),
    ];
    for (case, body) in cases {
        let p = problems(&format!("{HEAD}{body}"));
        assert_eq!(p.len(), 1, "{case}: {p:?}");
        assert_eq!(p[0].path, "<document>", "{case}: {p:?}");
    }
    let p = problems("mode: enforce\nmode: shadow\n");
    assert!(p[0].problem.starts_with("duplicate key \"mode\""), "{p:?}");
    let p = problems(&format!("{HEAD}cooldowns: &c {{ global: 0s }}\n"));
    assert!(p[0].problem.contains("anchors and aliases"), "{p:?}");

    for empty in ["", "# nothing\n", "[]\n", "42\n"] {
        let p = problems(empty);
        assert_eq!(p[0].path, "<document>", "{empty:?}: {p:?}");
    }
}

#[test]
fn a_tag_cannot_select_an_enum_variant_or_a_marker() {
    for body in [
        "actions:\n  restart: { tier: !auto x }\n",
        "gitops:\n  extra_markers:\n    - !label app\n",
    ] {
        let p = problems(&format!("{HEAD}{body}"));
        assert_eq!(p[0].path, "<document>", "{p:?}");
    }
}

#[test]
fn input_size_is_limited() {
    let padding = "#".repeat(MAX_POLICY_BYTES);
    let p = problems(&format!("{HEAD}{padding}\n"));
    assert_eq!(p.len(), 1);
    assert_eq!(p[0].path, "<document>");
    assert!(p[0].problem.contains("at most"), "{p:?}");
}

#[test]
fn deep_nesting_is_refused() {
    let deep = format!("{HEAD}metadata: {}{}\n", "[".repeat(200), "]".repeat(200));
    let p = problems(&deep);
    assert_eq!(p[0].path, "<document>", "{p:?}");
}
