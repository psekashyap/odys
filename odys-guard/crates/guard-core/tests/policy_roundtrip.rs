//! Property tests: a policy that loads re-serialises (as YAML or as the canonical JSON that
//! `policy_loaded` carries) and loads again to the same policy and the same `policy_sha256`; and no
//! input makes the loader panic.

use guard_core::Dur;
use guard_core::UnixMillis;
use guard_core::action::{ActionName, TargetKind};
use guard_core::policy::*;
use guard_core::reason::Mode;
use proptest::prelude::*;
use proptest::sample::subsequence;

const GUARD_NS: &str = "odys-guard";

fn dur(min_s: i64, max_s: i64) -> impl Strategy<Value = Dur> {
    prop_oneof![
        (min_s..=max_s).prop_map(Dur::secs),
        ((min_s + 59) / 60..=max_s / 60).prop_map(Dur::mins),
    ]
}

fn bucket() -> impl Strategy<Value = Bucket> {
    (1i64..=1000, dur(10, 86_400)).prop_map(|(capacity, refill_every)| Bucket {
        capacity,
        refill_every,
    })
}

fn name() -> impl Strategy<Value = String> {
    "[a-z][a-z0-9-]{0,8}[a-z0-9]"
        .prop_filter("not protected", |n| !is_protected_namespace(n, GUARD_NS))
}

/// `own_window`: the action has a window of its own by default (rollback, cordon,
/// terminate_db_connections). A loaded policy then always holds one: a file cannot remove it, because
/// leaving the key out gives the default and a written null is refused.
fn outcome(compensable: bool, own_window: bool) -> impl Strategy<Value = OutcomeOverride> {
    let comp = if compensable {
        proptest::option::of(prop_oneof![Just(Compensate::Auto), Just(Compensate::Off)]).boxed()
    } else {
        Just(None).boxed()
    };
    let window = if own_window {
        dur(30, 1800).prop_map(Some).boxed()
    } else {
        proptest::option::of(dur(30, 1800)).boxed()
    };
    (window, comp).prop_map(|(window, compensate)| OutcomeOverride { window, compensate })
}

fn tier(choices: &'static [Tier]) -> impl Strategy<Value = Tier> {
    proptest::sample::select(choices)
}

const ALL_TIERS: &[Tier] = &[Tier::Auto, Tier::Approval, Tier::Deny];
const FLOOR_TIERS: &[Tier] = &[Tier::Approval, Tier::Deny];
const READ_TIERS: &[Tier] = &[Tier::Auto, Tier::Deny];

fn non_empty_subseq<T: Clone + std::fmt::Debug + 'static>(
    v: Vec<T>,
) -> impl Strategy<Value = Vec<T>> {
    let n = v.len();
    subsequence(v, 1..=n)
}

fn block_or_approval() -> impl Strategy<Value = BlockOrApproval> {
    prop_oneof![
        Just(BlockOrApproval::Block),
        Just(BlockOrApproval::RequireApproval)
    ]
}

fn allow_approval_deny() -> impl Strategy<Value = AllowApprovalDeny> {
    prop_oneof![
        Just(AllowApprovalDeny::Allow),
        Just(AllowApprovalDeny::RequireApproval),
        Just(AllowApprovalDeny::Deny)
    ]
}

fn actions() -> impl Strategy<Value = Actions> {
    use TargetKind::*;
    let restart = (
        tier(ALL_TIERS),
        non_empty_subseq(vec![Deployment, StatefulSet, DaemonSet]),
        block_or_approval(),
        allow_approval_deny(),
        1i64..=100,
        dur(0, 7200),
        bucket(),
        outcome(false, false),
    )
        .prop_map(
            |(tier, kinds, when_healthy, gitops_owned, max_pods, cooldown, budget, outcome)| {
                RestartPolicy {
                    tier,
                    kinds,
                    when_healthy,
                    gitops_owned,
                    max_pods,
                    cooldown,
                    budget,
                    outcome,
                }
            },
        );
    let bounds = (
        1i64..=10_000,
        0i64..=10,
        any::<bool>(),
        1i64..=50,
        1i64..=1000,
    )
        .prop_map(
            |(max_replicas, min, allow_zero, max_step, max_step_percent)| {
                let min_replicas = min.min(max_replicas).max(i64::from(!allow_zero));
                ScaleBounds {
                    min_replicas,
                    max_replicas,
                    max_step,
                    max_step_percent,
                    allow_zero,
                }
            },
        );
    let scale = (
        tier(ALL_TIERS),
        non_empty_subseq(vec![Deployment, StatefulSet]),
        bounds,
        block_or_approval(),
        allow_approval_deny(),
        allow_approval_deny(),
        dur(0, 7200),
        bucket(),
        outcome(true, false),
    )
        .prop_map(
            |(tier, kinds, bounds, when_hpa, decrease, gitops_owned, cooldown, budget, outcome)| {
                ScalePolicy {
                    tier,
                    kinds,
                    bounds,
                    when_hpa,
                    decrease,
                    gitops_owned,
                    cooldown,
                    budget,
                    outcome,
                }
            },
        );
    let rollback = (
        tier(FLOOR_TIERS),
        allow_approval_deny(),
        1i64..=100,
        dur(0, 7200),
        bucket(),
        outcome(true, true),
    )
        .prop_map(
            |(tier, gitops_owned, max_pods, cooldown, budget, outcome)| RollbackPolicy {
                tier,
                kinds: vec![Deployment],
                gitops_owned,
                max_pods,
                cooldown,
                budget,
                outcome,
            },
        );
    let delete_pod = (
        tier(ALL_TIERS),
        block_or_approval(),
        prop_oneof![
            Just(DenyOrApproval::Deny),
            Just(DenyOrApproval::RequireApproval)
        ],
        any::<bool>(),
        1i64..=100,
        dur(0, 7200),
        bucket(),
        outcome(false, false),
    )
        .prop_map(
            |(
                tier,
                when_healthy,
                unmanaged_pods,
                evict,
                max_percent_of_owner,
                cooldown,
                budget,
                outcome,
            )| DeletePodPolicy {
                tier,
                when_healthy,
                unmanaged_pods,
                evict,
                max_percent_of_owner,
                cooldown,
                budget,
                outcome,
            },
        );
    let nodeish = (
        tier(ALL_TIERS),
        dur(0, 7200),
        bucket(),
        outcome(true, true),
        tier(ALL_TIERS),
        any::<bool>(),
        dur(0, 7200),
        bucket(),
        outcome(false, false),
    );
    let rest = (
        tier(FLOOR_TIERS),
        dur(0, 7200),
        bucket(),
        outcome(false, true),
        tier(READ_TIERS),
        tier(READ_TIERS),
    );
    (restart, scale, rollback, delete_pod, nodeish, rest).prop_map(
        |(restart, scale, rollback, delete_pod, n, r)| Actions {
            restart,
            scale,
            rollback,
            delete_pod,
            cordon: CordonPolicy {
                tier: n.0,
                cooldown: n.1,
                budget: n.2,
                outcome: n.3,
            },
            uncordon: UncordonPolicy {
                tier: n.4,
                only_guard_cordoned: n.5,
                cooldown: n.6,
                budget: n.7,
                outcome: n.8,
            },
            terminate_db_connections: DbPolicy {
                tier: r.0,
                cooldown: r.1,
                budget: r.2,
                outcome: r.3,
            },
            status: ReadPolicy { tier: r.4 },
            list_pending: ReadPolicy { tier: r.5 },
        },
    )
}

fn freeze() -> impl Strategy<Value = Freeze> {
    let weekly = (
        non_empty_subseq(vec![
            Weekday::Mon,
            Weekday::Tue,
            Weekday::Wed,
            Weekday::Thu,
            Weekday::Fri,
            Weekday::Sat,
            Weekday::Sun,
        ]),
        0u32..(24 * 60),
        proptest::sample::select(vec![
            "UTC",
            "Europe/Paris",
            "Asia/Kolkata",
            "America/New_York",
        ]),
    )
        .prop_flat_map(|(days, from, tz)| {
            ((from + 1)..=(24 * 60)).prop_map(move |to| {
                let hm = |m: u32| format!("{:02}:{:02}", m / 60, m % 60);
                (
                    Some(Weekly {
                        days: days.clone(),
                        from: hm(from),
                        to: hm(to),
                        timezone: tz.to_string(),
                    }),
                    None,
                    None,
                )
            })
        });
    let absolute = (0i64..4_000_000_000, 1i64..10_000_000).prop_map(|(from, len)| {
        (
            None,
            Some(UnixMillis(from * 1000)),
            Some(UnixMillis((from + len) * 1000)),
        )
    });
    let mutating: Vec<String> = ActionName::ALL
        .iter()
        .filter(|a| a.is_mutating())
        .map(|a| a.as_str().to_string())
        .collect();
    (
        "[a-z][a-z0-9-]{0,10}",
        prop_oneof![weekly, absolute],
        prop_oneof![
            Just(Selector::all()),
            name().prop_map(|n| Selector(vec![n]))
        ],
        prop_oneof![
            Just(Selector::all()),
            non_empty_subseq(mutating).prop_map(Selector)
        ],
        block_or_approval(),
    )
        .prop_map(
            |(name, (weekly, from, to), namespaces, actions, during)| Freeze {
                name,
                weekly,
                from,
                to,
                namespaces,
                actions,
                during,
            },
        )
}

fn policy() -> impl Strategy<Value = Policy> {
    let header = (
        "[a-z][a-z0-9.-]{0,20}",
        prop_oneof![Just(Mode::Enforce), Just(Mode::Shadow), Just(Mode::DryRun)],
        proptest::collection::btree_set(name(), 0..4),
    );
    let gates = (
        (
            any::<bool>(),
            dur(30, 3600),
            dur(0, 120),
            block_or_approval(),
        ),
        (dur(60, 86_400), 1i64..=1000, 1i64..=1000),
        (bucket(), bucket(), bucket()),
        (dur(0, 3600), dur(0, 3600)),
        (dur(60, 86_400), 1i64..=100, 1i64..=1000),
        (any::<bool>(), dur(0, 3600)),
    );
    let more = (
        subsequence(vec![GitopsTool::Argocd, GitopsTool::Flux], 0..=2),
        proptest::collection::btree_set(
            (
                "[a-z]{1,8}(\\.[a-z]{1,8})?/[a-z][a-z0-9_.-]{0,10}[a-z0-9]",
                any::<bool>(),
            ),
            0..3,
        ),
        proptest::collection::vec(freeze(), 0..3),
        "[a-z]([a-z0-9-]{0,9}[a-z0-9])?",
        (
            dur(30, 1800),
            prop_oneof![Just(Compensate::Auto), Just(Compensate::Off)],
        ),
        (1i64..=5, 0i64..=5, any::<bool>()),
    );
    (header, gates, more, actions())
        .prop_flat_map(|(h, g, m, actions)| {
            let namespaces: Vec<String> = h.2.iter().cloned().collect();
            let ns_for_requesters = namespaces.clone();
            let requesters = proptest::collection::btree_map(
                "(agent:[a-z][a-z0-9-]{0,8}|sa:[a-z]{1,8}:[a-z][a-z0-9.-]{0,8})",
                (
                    prop_oneof![
                        Just(Selector::all()),
                        non_empty_subseq(
                            ActionName::ALL
                                .iter()
                                .map(|a| a.as_str().to_string())
                                .collect()
                        )
                        .prop_map(Selector)
                    ],
                    if ns_for_requesters.is_empty() {
                        Just(Selector::all()).boxed()
                    } else {
                        prop_oneof![
                            Just(Selector::all()),
                            non_empty_subseq(ns_for_requesters.clone()).prop_map(Selector)
                        ]
                        .boxed()
                    },
                    any::<bool>(),
                    proptest::option::of(bucket()),
                ),
                0..3,
            );
            let databases = if namespaces.is_empty() {
                Just(Vec::new()).boxed()
            } else {
                proptest::collection::btree_map(
                    "[a-z]([a-z0-9-]{0,7}[a-z0-9])?",
                    (
                        proptest::sample::select(namespaces.clone()),
                        1i64..=65535,
                        any::<bool>(),
                        1i64..=100,
                        1i64..=100,
                        proptest::collection::btree_set("[a-z_]{1,10}", 0..3),
                    ),
                    0..3,
                )
                .prop_map(|dbs| {
                    dbs.into_iter()
                        .map(|(name, (namespace, port, tls, sat, max, users))| Database {
                            pod: format!("{name}-0"),
                            credentials: name.clone(),
                            server_name: tls.then(|| format!("{name}.{namespace}.svc")),
                            tls: if tls { DbTls::Require } else { DbTls::Disable },
                            name,
                            namespace,
                            port,
                            saturation_percent: sat,
                            max_terminate: max,
                            protected_users: users.into_iter().collect(),
                        })
                        .collect()
                })
                .boxed()
            };
            (Just((h, g, m, actions, namespaces)), requesters, databases)
        })
        .prop_map(
            |((h, g, m, mut actions, namespaces), requesters, databases)| {
                let (allow_control_plane, mut freezes) = (m.5.2, m.2);
                if allow_control_plane && actions.cordon.tier == Tier::Auto {
                    actions.cordon.tier = Tier::Approval;
                }
                for (i, f) in freezes.iter_mut().enumerate() {
                    f.name = format!("{}-{i}", f.name);
                }
                let experimental = Experimental {
                    statefulset_daemonset: freezes.len() % 2 == 1,
                    cordon: allow_control_plane,
                    terminate_db_connections: requesters.len() % 2 == 1,
                };
                Policy {
                    experimental,
                    api_version: API_VERSION.into(),
                    kind: KIND.into(),
                    metadata: Metadata { name: h.0 },
                    mode: h.1,
                    namespaces: Namespaces { allow: namespaces },
                    requesters: requesters
                        .into_iter()
                        .map(|(id, (actions, namespaces, always, budget))| Requester {
                            id,
                            actions,
                            namespaces,
                            always_require_approval: always,
                            budget,
                        })
                        .collect(),
                    evidence: EvidencePolicy {
                        required: g.0.0,
                        max_age: g.0.1,
                        clock_skew: g.0.2,
                        on_contradiction: g.0.3,
                    },
                    approvals: Approvals {
                        ttl: g.1.0,
                        max_pending_per_requester: g.1.1,
                        max_pending_total: g.1.2,
                    },
                    budgets: Budgets {
                        global: g.2.0,
                        per_requester: g.2.1,
                        per_target: g.2.2,
                    },
                    cooldowns: Cooldowns {
                        global: g.3.0,
                        namespace: g.3.1,
                    },
                    blast_radius: BlastRadius {
                        window: g.4.0,
                        max_targets_per_namespace: g.4.1,
                        max_pods_per_namespace: g.4.2,
                    },
                    rollout: Rollout {
                        suppress: g.5.0,
                        settle: g.5.1,
                    },
                    gitops: Gitops {
                        detect: m.0,
                        extra_markers: m
                            .1
                            .into_iter()
                            .map(|(k, label)| {
                                if label {
                                    Marker::Label(k)
                                } else {
                                    Marker::Annotation(k)
                                }
                            })
                            .collect(),
                    },
                    freezes,
                    stop: Stop { configmap: m.3 },
                    outcome: OutcomeDefaults {
                        window: m.4.0,
                        compensate: m.4.1,
                    },
                    nodes: Nodes {
                        max_cordoned: m.5.0,
                        min_schedulable: m.5.1,
                        allow_control_plane,
                    },
                    databases,
                    actions,
                }
            },
        )
}

fn load(yaml: &str) -> Result<Policy, Vec<String>> {
    load_policy_str(yaml, GUARD_NS)
        .map_err(|PolicyError::Invalid(p)| p.iter().map(ToString::to_string).collect())
}

proptest! {
    #![proptest_config(ProptestConfig::with_cases(256))]

    /// A valid policy written as YAML loads back to itself, so its hash is stable.
    #[test]
    fn valid_policy_round_trips_through_yaml(p in policy()) {
        let yaml = serde_saphyr::to_string(&p).expect("yaml");
        let back = load(&yaml);
        prop_assert_eq!(back.as_ref(), Ok(&p), "{}", yaml);
        prop_assert_eq!(policy_sha256(&p), policy_sha256(&back.expect("checked")));
    }

    /// The canonical JSON a `policy_loaded` record carries is itself a policy file that loads to the
    /// same policy.
    #[test]
    fn canonical_json_round_trips(p in policy()) {
        let json = guard_audit::canonical::to_canonical(&p).expect("integers only");
        let back = load(&json).expect("canonical JSON loads");
        prop_assert_eq!(&back, &p);
        prop_assert_eq!(policy_sha256(&back), policy_sha256(&p));
    }

    /// Any edit of a valid file either loads or is refused with problems; it never panics. Whatever
    /// loads, re-serialised, loads again to the same hash.
    #[test]
    fn edited_files_never_panic_and_what_loads_is_stable(
        p in policy(),
        edits in proptest::collection::vec((any::<proptest::sample::Index>(), any::<u8>(), 0u8..3), 1..4),
    ) {
        let mut bytes = serde_saphyr::to_string(&p).expect("yaml").into_bytes();
        for (at, byte, op) in edits {
            if bytes.is_empty() { break; }
            let i = at.index(bytes.len());
            match op {
                0 => { bytes.remove(i); }
                1 => bytes.insert(i, byte % 128),
                _ => bytes[i] = byte % 128,
            }
        }
        let text = String::from_utf8_lossy(&bytes).into_owned();
        if let Ok(q) = load(&text) {
            let again = load(&serde_saphyr::to_string(&q).expect("yaml")).expect("reloads");
            prop_assert_eq!(policy_sha256(&again), policy_sha256(&q));
        }
    }
}
