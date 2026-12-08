//! cordon and uncordon (lane D): the live preconditions of DESIGN.md section 9 on a Node, the facts and
//! pins they derive, the mutation they plan, and the uncordon that compensates a worsened cordon
//! (section 10).

mod checks_support;

use checks_support::*;
use guard_core::action::{ActionName, TargetKey};
use guard_core::mutation::Mutation;
use guard_core::policy::Policy;
use guard_core::preconditions::{Pins, live_checks, plan_compensation, plan_mutation};
use guard_core::reason::ReasonCode::{self, *};
use guard_core::request::{Params, SignalType};
use guard_core::snapshot::{NamespaceState, NodeFacts, Snapshot, TargetState};

const CORDON: ActionName = ActionName::Cordon;
const UNCORDON: ActionName = ActionName::Uncordon;
const ID: &str = "act_01JNODE000000000000000000";
const ORIGINAL: &str = "act_01JORIG000000000000000000";

/// A ready, schedulable worker in a cluster of three schedulable workers, none cordoned.
fn worker() -> NodeFacts {
    NodeFacts {
        name: "worker-1".into(),
        uid: "uid-worker-1".into(),
        resource_version: "1001".into(),
        unschedulable: false,
        ready: true,
        pressure: false,
        control_plane: false,
        tainted: false,
        cordoned_by_guard: None,
        cordoned_nodes: 0,
        schedulable_workers: 3,
        guard_cordoned_nodes: 0,
    }
}

/// The same worker, cordoned by Guard's action `ORIGINAL`.
fn guard_cordoned() -> NodeFacts {
    NodeFacts {
        unschedulable: true,
        cordoned_by_guard: Some(ORIGINAL.into()),
        cordoned_nodes: 1,
        schedulable_workers: 2,
        guard_cordoned_nodes: 1,
        ..worker()
    }
}

fn node(n: NodeFacts) -> Snapshot {
    Snapshot {
        read_at: NOW,
        namespace: None,
        target: TargetState::Node(Box::new(n)),
    }
}

fn on() -> Policy {
    let mut p = policy();
    p.experimental.cordon = true;
    p
}

struct Row {
    name: &'static str,
    action: ActionName,
    node: fn() -> NodeFacts,
    policy: fn(&mut Policy),
    deny: &'static [ReasonCode],
    block: &'static [ReasonCode],
    approval: &'static [&'static str],
}

fn p0(_: &mut Policy) {}

fn rows() -> Vec<Row> {
    let r = |name, action, node, policy, deny, block, approval| Row {
        name,
        action,
        node,
        policy,
        deny,
        block,
        approval,
    };
    vec![
        r(
            "cordon of a ready worker passes",
            CORDON,
            worker,
            p0,
            &[],
            &[],
            &[],
        ),
        r(
            "cordon of a cordoned node",
            CORDON,
            || NodeFacts {
                unschedulable: true,
                cordoned_nodes: 1,
                schedulable_workers: 2,
                ..worker()
            },
            p0,
            &[],
            &[AlreadyInDesiredState],
            &[],
        ),
        r(
            "cordon of a control-plane node",
            CORDON,
            || NodeFacts {
                control_plane: true,
                ..worker()
            },
            p0,
            &[ControlPlaneNode],
            &[],
            &[],
        ),
        r(
            "cordon of a control-plane node the policy allows",
            CORDON,
            || NodeFacts {
                control_plane: true,
                ..worker()
            },
            |p| p.nodes.allow_control_plane = true,
            &[],
            &[],
            &[],
        ),
        r(
            "a second Guard cordon over max_cordoned",
            CORDON,
            || NodeFacts {
                cordoned_nodes: 1,
                guard_cordoned_nodes: 1,
                schedulable_workers: 3,
                ..worker()
            },
            p0,
            &[],
            &[BlastRadiusExceeded],
            &[],
        ),
        r(
            "a node cordoned by someone else does not count against max_cordoned",
            CORDON,
            || NodeFacts {
                cordoned_nodes: 1,
                schedulable_workers: 3,
                ..worker()
            },
            p0,
            &[],
            &[],
            &[],
        ),
        r(
            "a cordon that leaves too few schedulable workers",
            CORDON,
            || NodeFacts {
                schedulable_workers: 2,
                ..worker()
            },
            p0,
            &[],
            &[BlastRadiusExceeded],
            &[],
        ),
        r(
            "a cordon of a tainted node leaves the schedulable count as it is",
            CORDON,
            || NodeFacts {
                tainted: true,
                schedulable_workers: 2,
                ..worker()
            },
            p0,
            &[],
            &[],
            &[],
        ),
        r(
            "a cordon of a node that is not ready leaves the schedulable count as it is",
            CORDON,
            || NodeFacts {
                ready: false,
                schedulable_workers: 2,
                ..worker()
            },
            p0,
            &[],
            &[],
            &[],
        ),
        r(
            "negative counts cannot be relied on",
            CORDON,
            || NodeFacts {
                schedulable_workers: -1,
                ..worker()
            },
            p0,
            &[],
            &[PreconditionUnknown],
            &[],
        ),
        r(
            "cordon with experimental.cordon off",
            CORDON,
            worker,
            |p| p.experimental.cordon = false,
            &[ActionNotPermitted],
            &[],
            &[],
        ),
        r(
            "uncordon of a node Guard cordoned passes",
            UNCORDON,
            guard_cordoned,
            p0,
            &[],
            &[],
            &[],
        ),
        r(
            "uncordon of a node someone else cordoned needs an approval",
            UNCORDON,
            || NodeFacts {
                unschedulable: true,
                cordoned_nodes: 1,
                ..worker()
            },
            p0,
            &[],
            &[],
            &["only_guard_cordoned"],
        ),
        r(
            "uncordon of a node someone else cordoned, only_guard_cordoned off",
            UNCORDON,
            || NodeFacts {
                unschedulable: true,
                cordoned_nodes: 1,
                ..worker()
            },
            |p| p.actions.uncordon.only_guard_cordoned = false,
            &[],
            &[],
            &[],
        ),
        r(
            "uncordon of a schedulable node",
            UNCORDON,
            worker,
            p0,
            &[],
            &[AlreadyInDesiredState],
            &[],
        ),
        r(
            "uncordon is not health-gated",
            UNCORDON,
            || NodeFacts {
                ready: false,
                pressure: true,
                ..guard_cordoned()
            },
            p0,
            &[],
            &[],
            &[],
        ),
        r(
            "uncordon with experimental.cordon off",
            UNCORDON,
            guard_cordoned,
            |p| p.experimental.cordon = false,
            &[ActionNotPermitted],
            &[],
            &[],
        ),
    ]
}

fn params(a: ActionName) -> Params {
    if a == CORDON {
        Params::Cordon
    } else {
        Params::Uncordon
    }
}

#[test]
fn node_rules_table() {
    for row in rows() {
        let mut p = on();
        (row.policy)(&mut p);
        let s = node((row.node)());
        let (f, _) = live_checks(&p, row.action, &params(row.action), None, &s, NOW);
        let mut deny = deny_codes(&f);
        deny.sort();
        let mut block = block_codes(&f);
        block.sort();
        assert_eq!(deny, row.deny, "{}: deny {:#?}", row.name, f);
        assert_eq!(block, row.block, "{}: block {:#?}", row.name, f);
        assert_eq!(approval_whys(&f), row.approval, "{}: {:#?}", row.name, f);
    }
}

#[test]
fn node_reasons_name_their_rules() {
    let p = on();
    let s = node(NodeFacts {
        guard_cordoned_nodes: 1,
        ..worker()
    });
    let (f, _) = live_checks(&p, CORDON, &Params::Cordon, None, &s, NOW);
    assert_eq!(f.block[0].rule.as_deref(), Some("nodes.max_cordoned"));

    let s = node(NodeFacts {
        schedulable_workers: 2,
        ..worker()
    });
    let (f, _) = live_checks(&p, CORDON, &Params::Cordon, None, &s, NOW);
    assert_eq!(f.block[0].rule.as_deref(), Some("nodes.min_schedulable"));

    let s = node(NodeFacts {
        control_plane: true,
        ..worker()
    });
    let (f, _) = live_checks(&p, CORDON, &Params::Cordon, None, &s, NOW);
    assert_eq!(f.deny[0].rule.as_deref(), Some("nodes.allow_control_plane"));

    let s = node(NodeFacts {
        unschedulable: true,
        ..worker()
    });
    let (f, _) = live_checks(&p, UNCORDON, &Params::Uncordon, None, &s, NOW);
    assert_eq!(
        f.approval[0].rule.as_deref(),
        Some("actions.uncordon.only_guard_cordoned")
    );
}

#[test]
fn node_facts_and_pins() {
    let p = on();
    let (f, facts) = live_checks(&p, CORDON, &Params::Cordon, None, &node(worker()), NOW);
    assert!(f.is_clear(), "{f:#?}");
    assert_eq!(facts.target_key, Some(TargetKey("Node/worker-1".into())));
    assert_eq!(facts.pods_affected, 0);
    assert_eq!(
        facts.pins,
        Pins {
            uid: Some("uid-worker-1".into()),
            unschedulable: Some(false),
            ..Pins::default()
        }
    );
    let (_, facts) = live_checks(
        &p,
        UNCORDON,
        &Params::Uncordon,
        None,
        &node(guard_cordoned()),
        NOW,
    );
    assert_eq!(facts.pins.unschedulable, Some(true));
}

#[test]
fn a_node_snapshot_needs_no_namespace_but_a_missing_node_is_not_found() {
    let p = on();
    let missing = Snapshot {
        read_at: NOW,
        namespace: None,
        target: TargetState::Missing,
    };
    let (f, _) = live_checks(&p, CORDON, &Params::Cordon, None, &missing, NOW);
    assert_eq!(block_codes(&f), vec![TargetNotFound]);
    // A node snapshot that claims a namespace is not one Guard's reader produces.
    let mut s = node(worker());
    s.namespace = Some(NamespaceState::Active);
    let (f, _) = live_checks(&p, CORDON, &Params::Cordon, None, &s, NOW);
    assert_eq!(block_codes(&f), vec![PreconditionUnknown]);
    // A workload snapshot for a cordon.
    let (f, _) = live_checks(
        &p,
        CORDON,
        &Params::Cordon,
        None,
        &wl(crashing_deploy()),
        NOW,
    );
    assert_eq!(block_codes(&f), vec![PreconditionUnknown]);
}

#[test]
fn node_evidence_is_checked_against_the_node() {
    let p = on();
    let not_ready = evidence(vec![signal(SignalType::NodeNotReady, None)]);
    let (f, _) = live_checks(
        &p,
        CORDON,
        &Params::Cordon,
        Some(&not_ready),
        &node(worker()),
        NOW,
    );
    assert_eq!(block_codes(&f), vec![EvidenceContradicted]);
    let (f, _) = live_checks(
        &p,
        CORDON,
        &Params::Cordon,
        Some(&not_ready),
        &node(NodeFacts {
            ready: false,
            schedulable_workers: 2,
            ..worker()
        }),
        NOW,
    );
    assert!(f.is_clear(), "{f:#?}");
    let pressure = evidence(vec![signal(SignalType::NodePressure, None)]);
    let (f, _) = live_checks(
        &p,
        CORDON,
        &Params::Cordon,
        Some(&pressure),
        &node(worker()),
        NOW,
    );
    assert_eq!(block_codes(&f), vec![EvidenceContradicted]);
    let (f, _) = live_checks(
        &p,
        CORDON,
        &Params::Cordon,
        Some(&pressure),
        &node(NodeFacts {
            pressure: true,
            ..worker()
        }),
        NOW,
    );
    assert!(f.is_clear(), "{f:#?}");
}

// ---- the mutation ----

#[test]
fn cordon_and_uncordon_plan_a_pinned_patch() {
    let p = on();
    let m = plan_mutation(&p, CORDON, &Params::Cordon, &node(worker()), NOW, ID).unwrap();
    assert_eq!(
        m,
        Mutation::SetUnschedulable {
            node: "worker-1".into(),
            uid: "uid-worker-1".into(),
            resource_version: "1001".into(),
            unschedulable: true,
            action_id: ID.into(),
            cordoned_by: None,
        }
    );
    let m = plan_mutation(
        &p,
        UNCORDON,
        &Params::Uncordon,
        &node(guard_cordoned()),
        NOW,
        ID,
    )
    .unwrap();
    assert_eq!(
        m,
        Mutation::SetUnschedulable {
            node: "worker-1".into(),
            uid: "uid-worker-1".into(),
            resource_version: "1001".into(),
            unschedulable: false,
            action_id: ID.into(),
            cordoned_by: Some(ORIGINAL.into()),
        }
    );
}

#[test]
fn node_plans_refuse_what_they_cannot_build() {
    let p = on();
    let e =
        plan_mutation(&p, CORDON, &Params::Cordon, &wl(crashing_deploy()), NOW, ID).unwrap_err();
    assert_eq!(e.code, PreconditionUnknown);
    let mut off = on();
    off.experimental.cordon = false;
    let e = plan_mutation(&off, CORDON, &Params::Cordon, &node(worker()), NOW, ID).unwrap_err();
    assert_eq!(e.code, ActionNotPermitted);
    let missing = Snapshot {
        read_at: NOW,
        namespace: None,
        target: TargetState::Missing,
    };
    let e = plan_mutation(&p, UNCORDON, &Params::Uncordon, &missing, NOW, ID).unwrap_err();
    assert_eq!(e.code, TargetNotFound);
}

// ---- the uncordon that compensates a worsened cordon ----

fn cordoned() -> Mutation {
    Mutation::SetUnschedulable {
        node: "worker-1".into(),
        uid: "uid-worker-1".into(),
        resource_version: "1001".into(),
        unschedulable: true,
        action_id: ORIGINAL.into(),
        cordoned_by: None,
    }
}

#[test]
fn a_worsened_cordon_is_undone_by_an_uncordon() {
    let mut now = guard_cordoned();
    now.resource_version = "1050".into();
    now.ready = false;
    let m = plan_compensation(&cordoned(), &node(now), NOW, ID).unwrap();
    assert_eq!(
        m,
        Mutation::SetUnschedulable {
            node: "worker-1".into(),
            uid: "uid-worker-1".into(),
            resource_version: "1050".into(),
            unschedulable: false,
            action_id: ID.into(),
            cordoned_by: Some(ORIGINAL.into()),
        }
    );
}

#[test]
fn the_uncordon_compensation_needs_the_node_as_guard_left_it() {
    let cases: Vec<(&str, NodeFacts)> = vec![
        (
            "replaced",
            NodeFacts {
                uid: "uid-other".into(),
                ..guard_cordoned()
            },
        ),
        (
            "annotation removed",
            NodeFacts {
                cordoned_by_guard: None,
                ..guard_cordoned()
            },
        ),
        (
            "another Guard action's annotation",
            NodeFacts {
                cordoned_by_guard: Some("act_01JOTHER00000000000000000".into()),
                ..guard_cordoned()
            },
        ),
        (
            "already schedulable",
            NodeFacts {
                unschedulable: false,
                ..guard_cordoned()
            },
        ),
    ];
    for (name, n) in cases {
        let e = plan_compensation(&cordoned(), &node(n), NOW, ID).unwrap_err();
        assert_eq!(e.code, TargetChanged, "{name}");
    }
    let missing = Snapshot {
        read_at: NOW,
        namespace: None,
        target: TargetState::Missing,
    };
    let e = plan_compensation(&cordoned(), &missing, NOW, ID).unwrap_err();
    assert_eq!(e.code, TargetNotFound);
    // An uncordon has no compensation of its own.
    let uncordoned = Mutation::SetUnschedulable {
        node: "worker-1".into(),
        uid: "uid-worker-1".into(),
        resource_version: "1001".into(),
        unschedulable: false,
        action_id: ORIGINAL.into(),
        cordoned_by: None,
    };
    let e = plan_compensation(&uncordoned, &node(worker()), NOW, ID).unwrap_err();
    assert_eq!(e.code, ActionNotPermitted);
}
