//! terminate_db_connections (DESIGN.md sections 8 and 9): the registry, `max_terminate`, the
//! saturation Guard measured itself, and the mutation. Behind `experimental.terminate_db_connections`,
//! which the callers check first.

use super::evidence::{Observed, consistency};
use super::rules::unknown;
use super::{Findings, LiveFacts, Pins, ceil_percent};
use crate::action::{TargetKey, TargetKind};
use crate::mutation::Mutation;
use crate::policy::{Database, Policy};
use crate::reason::{Reason, ReasonCode};
use crate::request::{Evidence, Params, TargetSel};
use crate::snapshot::{DbRead, PodFacts};
use serde_json::json;

/// The registry entry of a pod and its index in `databases`.
fn registered<'p>(policy: &'p Policy, ns: &str, pod: &str) -> Option<(usize, &'p Database)> {
    policy
        .databases
        .iter()
        .enumerate()
        .find(|(_, d)| d.namespace == ns && d.pod == pod)
}

fn not_registered() -> Reason {
    Reason::new(
        ReasonCode::DatabaseNotRegistered,
        "the pod is not a PostgreSQL instance registered in the policy",
    )
    .rule("databases")
}

fn above_max_terminate(i: usize, db: &Database, max: i64, f: &mut Findings) {
    if max > db.max_terminate {
        f.deny.push(
            Reason::new(
                ReasonCode::ParamOutOfBounds,
                format!(
                    "max_connections {max} is above the {} the policy allows for this database",
                    db.max_terminate
                ),
            )
            .rule(format!("databases[{i}].max_terminate"))
            .detail(json!({ "max_connections": max, "limit": db.max_terminate })),
        );
    }
}

/// The connection count from which the database counts as saturated:
/// `ceil(max_connections * saturation_percent / 100)`.
pub fn saturation_threshold(max_connections: i64, saturation_percent: i64) -> i64 {
    ceil_percent(max_connections, saturation_percent)
}

/// Stage 2: the pod is registered and `max_connections` is within `max_terminate`.
pub(super) fn static_rules(policy: &Policy, target: &TargetSel, params: &Params, f: &mut Findings) {
    let Params::TerminateDbConnections {
        max_connections, ..
    } = params
    else {
        return;
    };
    let TargetSel::Known { target } = target else {
        return;
    };
    let (TargetKind::Pod, Some(ns)) = (target.kind, target.namespace.as_deref()) else {
        return;
    };
    match registered(policy, ns, &target.name) {
        None => f.deny.push(not_registered()),
        Some((i, db)) => above_max_terminate(i, db, *max_connections, f),
    }
}

/// Stage 4 on the pod snapshot, with the measurement taken for this request.
pub(super) fn live(
    policy: &Policy,
    p: &PodFacts,
    max_connections: i64,
    evidence: Option<&Evidence>,
    f: &mut Findings,
    facts: &mut LiveFacts,
) {
    *facts = LiveFacts {
        target_key: Some(TargetKey::of(Some(&p.namespace), "Pod", &p.name)),
        // No pod is disrupted: only sessions are.
        pods_affected: 0,
        owner_replicas: None,
        pins: Pins {
            uid: Some(p.uid.clone()),
            ..Pins::default()
        },
    };
    let Some((i, db)) = registered(policy, &p.namespace, &p.name) else {
        f.deny.push(not_registered());
        return;
    };
    above_max_terminate(i, db, max_connections, f);
    if p.ip.is_none() {
        f.block.push(unknown(
            "pod_ip_unknown",
            "the database pod has no IP address Guard could connect to",
        ));
    }
    let mut observed = Observed::of_pod(p);
    match &p.db {
        None => f.block.push(unknown(
            "db_unmeasured",
            "Guard did not measure the database's connections",
        )),
        Some(DbRead::Unmeasured { reason }) => f.block.push(
            Reason::new(
                ReasonCode::PreconditionUnknown,
                "Guard could not measure the database's connections",
            )
            .detail(json!({ "reason": "db_unreadable", "db": reason })),
        ),
        Some(DbRead::Measured {
            connections,
            max_connections: server_max,
        }) if *connections < 0 || *server_max <= 0 => f.block.push(unknown(
            "inconsistent_counts",
            "the database's connection counts cannot be relied on",
        )),
        Some(DbRead::Measured {
            connections,
            max_connections: server_max,
        }) => {
            let threshold = saturation_threshold(*server_max, db.saturation_percent);
            let saturated = *connections >= threshold;
            observed.saturated = Some(saturated);
            if !saturated {
                f.block.push(
                    Reason::new(
                        ReasonCode::TargetHealthy,
                        format!(
                            "the database has {connections} connections, below the threshold of \
                             {threshold}; terminate_db_connections would disrupt working sessions"
                        ),
                    )
                    .rule(format!("databases[{i}].saturation_percent"))
                    .detail(json!({
                        "connections": connections,
                        "max_connections": server_max,
                        "threshold": threshold,
                    })),
                );
            }
        }
    }
    consistency(policy, evidence, &observed, f);
}

/// The mutation: the pod UID and IP read at commit and the registry entry at commit.
pub(super) fn plan(policy: &Policy, p: &PodFacts, params: &Params) -> Result<Mutation, Reason> {
    let Some((_, db)) = registered(policy, &p.namespace, &p.name) else {
        return Err(not_registered());
    };
    let Some(ip) = &p.ip else {
        return Err(unknown(
            "pod_ip_unknown",
            "the database pod has no IP address Guard could connect to",
        ));
    };
    Ok(Mutation::TerminateDb {
        namespace: p.namespace.clone(),
        pod: p.name.clone(),
        pod_uid: p.uid.clone(),
        pod_ip: ip.clone(),
        db: db.clone(),
        params: params.clone(),
    })
}
