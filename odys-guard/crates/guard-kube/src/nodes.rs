//! Nodes for cordon and uncordon (DESIGN.md sections 8 and 9): the reduced node, the cluster-wide
//! counts of the node blast radius, the merge patch that sets `spec.unschedulable` and Guard's cordon
//! annotation, the re-check before a write answered 409 is sent again, and what an interrupted patch
//! left behind. Shared by the real cluster and the fake.

use guard_core::mutation::{CORDON_ANNOTATION, FIELD_MANAGER, Mutation};
use guard_core::snapshot::NodeFacts;
use k8s_openapi::api::core::v1::Node;
use serde_json::{Value, json};

/// The labels that mark a control-plane node (the second is the name before Kubernetes 1.24).
pub const CONTROL_PLANE_LABELS: [&str; 2] = [
    "node-role.kubernetes.io/control-plane",
    "node-role.kubernetes.io/master",
];

/// The taint effects that keep general workloads off a node.
const KEEP_OFF: [&str; 2] = ["NoSchedule", "NoExecute"];

/// The node conditions that count as pressure.
const PRESSURE: [&str; 3] = ["MemoryPressure", "DiskPressure", "PIDPressure"];

/// At most this many writes of one node patch: the first, and two after a 409 on a stale
/// resourceVersion (DESIGN.md section 8, "Attempts").
pub const MAX_ATTEMPTS: u32 = 3;

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct NodeObs {
    pub name: String,
    pub uid: String,
    pub resource_version: String,
    /// `spec.unschedulable` (absent is false).
    pub unschedulable: bool,
    /// The `Ready` condition is `True`.
    pub ready: bool,
    /// A pressure condition is `True`.
    pub pressure: bool,
    pub control_plane: bool,
    /// A `NoSchedule` or `NoExecute` taint: general workloads cannot land on the node.
    pub tainted: bool,
    /// Guard's cordon ([`guard_cordon`]): the annotation's action id while Guard's field manager alone
    /// owns `spec.unschedulable`; `None` otherwise.
    pub cordoned_by: Option<String>,
}

/// `act_` and a ULID, the only form of an action id. Anything else in the annotation is not Guard's.
pub fn guard_cordon_id(raw: Option<&str>) -> Option<String> {
    let s = raw?;
    let ok = s.len() == 30
        && s.starts_with("act_")
        && s[4..].bytes().all(|b| {
            b.is_ascii_digit()
                || (b.is_ascii_uppercase() && !matches!(b, b'I' | b'L' | b'O' | b'U'))
        });
    ok.then(|| s.to_string())
}

/// Guard's cordon of a node: the action id in Guard's annotation, counted only while Guard's field
/// manager (`odys-guard`) is the only owner of `spec.unschedulable`. `kubectl cordon` and
/// `kubectl uncordon` change the field, and with it its owner, but leave the annotation; so the
/// annotation alone does not say that the cordon now in place is Guard's.
pub fn guard_cordon(annotation: Option<&str>, unschedulable_managers: &[String]) -> Option<String> {
    let guards = !unschedulable_managers.is_empty()
        && unschedulable_managers.iter().all(|m| m == FIELD_MANAGER);
    guard_cordon_id(annotation).filter(|_| guards)
}

/// The field managers that own `spec.unschedulable`: the `managedFields` entries of the node itself
/// (not of a subresource) whose `fieldsV1` holds `f:spec` / `f:unschedulable`.
pub fn unschedulable_managers(n: &Node) -> Vec<String> {
    n.metadata
        .managed_fields
        .iter()
        .flatten()
        .filter(|e| e.subresource.as_deref().is_none_or(str::is_empty))
        .filter(|e| {
            e.fields_v1
                .as_ref()
                .is_some_and(|f| f.0.pointer("/f:spec/f:unschedulable").is_some())
        })
        .map(|e| e.manager.clone().unwrap_or_default())
        .collect()
}

pub fn from_api(n: &Node) -> Result<NodeObs, String> {
    let name = n.metadata.name.clone().unwrap_or_default();
    let uid = n
        .metadata
        .uid
        .clone()
        .filter(|u| !u.is_empty())
        .ok_or_else(|| format!("uid of node {name} is missing"))?;
    let resource_version = n
        .metadata
        .resource_version
        .clone()
        .filter(|v| !v.is_empty())
        .ok_or_else(|| format!("resourceVersion of node {name} is missing"))?;
    let conditions = n
        .status
        .as_ref()
        .and_then(|s| s.conditions.clone())
        .unwrap_or_default();
    let is_true = |t: &str| {
        conditions
            .iter()
            .any(|c| c.type_ == t && c.status == "True")
    };
    let labels = n.metadata.labels.clone().unwrap_or_default();
    let taints = n
        .spec
        .as_ref()
        .and_then(|s| s.taints.clone())
        .unwrap_or_default();
    let keep_off: Vec<&str> = taints
        .iter()
        .filter(|t| KEEP_OFF.contains(&t.effect.as_str()))
        .map(|t| t.key.as_str())
        .collect();
    Ok(NodeObs {
        uid,
        resource_version,
        unschedulable: n
            .spec
            .as_ref()
            .and_then(|s| s.unschedulable)
            .unwrap_or(false),
        ready: is_true("Ready"),
        pressure: PRESSURE.iter().any(|p| is_true(p)),
        control_plane: CONTROL_PLANE_LABELS
            .iter()
            .any(|l| labels.contains_key(*l) || keep_off.contains(l)),
        tainted: !keep_off.is_empty(),
        cordoned_by: guard_cordon(
            n.metadata
                .annotations
                .as_ref()
                .and_then(|a| a.get(CORDON_ANNOTATION))
                .map(String::as_str),
            &unschedulable_managers(n),
        ),
        name,
    })
}

/// The facts of `target` with the cluster-wide counts over `all` (which holds `target` too):
/// cordoned nodes, schedulable workers (not control plane, ready, not cordoned, no `NoSchedule` or
/// `NoExecute` taint), and nodes cordoned by Guard ([`guard_cordon`]).
pub fn facts(target: &NodeObs, all: &[NodeObs]) -> NodeFacts {
    let count = |f: &dyn Fn(&NodeObs) -> bool| {
        i64::try_from(all.iter().filter(|n| f(n)).count()).unwrap_or(i64::MAX)
    };
    NodeFacts {
        name: target.name.clone(),
        uid: target.uid.clone(),
        resource_version: target.resource_version.clone(),
        unschedulable: target.unschedulable,
        ready: target.ready,
        pressure: target.pressure,
        control_plane: target.control_plane,
        tainted: target.tainted,
        cordoned_by_guard: target.cordoned_by.clone(),
        cordoned_nodes: count(&|n| n.unschedulable),
        schedulable_workers: count(&|n| {
            !n.control_plane && n.ready && !n.unschedulable && !n.tainted
        }),
        guard_cordoned_nodes: count(&|n| n.unschedulable && n.cordoned_by.is_some()),
    }
}

/// The merge patch of a cordon (`unschedulable` and the annotation set to the action id) or an
/// uncordon (`unschedulable` false and the annotation removed), pinned by `metadata.uid` and the
/// `metadata.resourceVersion` given. `None` for any other mutation.
pub fn patch_body(m: &Mutation, resource_version: &str) -> Option<Value> {
    let Mutation::SetUnschedulable {
        uid,
        unschedulable,
        action_id,
        ..
    } = m
    else {
        return None;
    };
    let annotation = if *unschedulable {
        json!(action_id)
    } else {
        Value::Null
    };
    Some(json!({
        "metadata": {
            "uid": uid,
            "resourceVersion": resource_version,
            "annotations": { CORDON_ANNOTATION: annotation },
        },
        "spec": { "unschedulable": unschedulable },
    }))
}

/// Whether a node read now is the node the patch pins (same name and UID). A merge patch with
/// another UID in its body is answered 422 Invalid, not 409; a re-read tells that apart from other
/// invalid patches.
pub fn same_node(m: &Mutation, now: &NodeObs) -> bool {
    matches!(m, Mutation::SetUnschedulable { node, uid, .. } if now.name == *node && now.uid == *uid)
}

/// After a 409: whether the node is still as Guard read it at commit (same UID, still in the state
/// the patch changes, Guard's annotation unchanged), so that the patch may be sent again with the
/// new resourceVersion.
pub fn still_as_read(m: &Mutation, now: &NodeObs) -> bool {
    let Mutation::SetUnschedulable {
        node,
        uid,
        unschedulable,
        cordoned_by,
        ..
    } = m
    else {
        return false;
    };
    now.name == *node
        && now.uid == *uid
        && now.unschedulable != *unschedulable
        && now.cordoned_by == *cordoned_by
}

/// What can be observed about an interrupted node patch: whether the node holds the state and the
/// annotation the patch would have left (for a cordon, Guard's annotation with this action's id; for an
/// uncordon, no Guard annotation).
pub fn describe(m: &Mutation, now: Result<Option<&NodeObs>, String>) -> Value {
    let Mutation::SetUnschedulable {
        uid,
        unschedulable,
        action_id,
        ..
    } = m
    else {
        return Value::Null;
    };
    match now {
        Err(what) => crate::observe::unreadable(&what),
        Ok(None) => json!({"target": "missing"}),
        Ok(Some(n)) => {
            let annotation_matches = if *unschedulable {
                n.cordoned_by.as_deref() == Some(action_id.as_str())
            } else {
                n.cordoned_by.is_none()
            };
            json!({
                "target": "present",
                "uid_matches": n.uid == *uid,
                "unschedulable": n.unschedulable,
                "unschedulable_matches": n.unschedulable == *unschedulable,
                "annotation_matches": annotation_matches,
            })
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use k8s_openapi::api::core::v1::{NodeCondition, NodeSpec, NodeStatus, Taint};
    use k8s_openapi::apimachinery::pkg::apis::meta::v1::{
        FieldsV1, ManagedFieldsEntry, ObjectMeta,
    };
    use std::collections::BTreeMap;

    const ID: &str = "act_01JABCDEFGHJKMNPQRSTVWXYZ0";

    fn api_node(name: &str, labels: &[&str], annotation: Option<&str>) -> Node {
        let cond = |t: &str, s: &str| NodeCondition {
            type_: t.into(),
            status: s.into(),
            ..NodeCondition::default()
        };
        Node {
            metadata: ObjectMeta {
                name: Some(name.into()),
                uid: Some(format!("uid-{name}")),
                resource_version: Some("42".into()),
                labels: Some(
                    labels
                        .iter()
                        .map(|l| (l.to_string(), String::new()))
                        .collect(),
                ),
                annotations: annotation
                    .map(|a| BTreeMap::from([(CORDON_ANNOTATION.to_string(), a.to_string())])),
                ..ObjectMeta::default()
            },
            spec: Some(NodeSpec::default()),
            status: Some(NodeStatus {
                conditions: Some(vec![
                    cond("Ready", "True"),
                    cond("MemoryPressure", "False"),
                    cond("DiskPressure", "False"),
                ]),
                ..NodeStatus::default()
            }),
        }
    }

    /// `node` with one `managedFields` entry per `(manager, subresource)`, each owning
    /// `spec.unschedulable`.
    fn managed_by(mut node: Node, managers: &[(&str, Option<&str>)]) -> Node {
        node.metadata.managed_fields = Some(
            managers
                .iter()
                .map(|(m, sub)| ManagedFieldsEntry {
                    manager: Some(m.to_string()),
                    operation: Some("Update".into()),
                    subresource: sub.map(str::to_string),
                    fields_type: Some("FieldsV1".into()),
                    fields_v1: Some(FieldsV1(json!({"f:spec": {"f:unschedulable": {}}}))),
                    ..ManagedFieldsEntry::default()
                })
                .collect(),
        );
        node
    }

    fn obs(name: &str) -> NodeObs {
        NodeObs {
            name: name.into(),
            uid: format!("uid-{name}"),
            resource_version: "42".into(),
            unschedulable: false,
            ready: true,
            pressure: false,
            control_plane: false,
            tainted: false,
            cordoned_by: None,
        }
    }

    fn cordon(cordoned_by: Option<&str>) -> Mutation {
        Mutation::SetUnschedulable {
            node: "w1".into(),
            uid: "uid-w1".into(),
            resource_version: "42".into(),
            unschedulable: true,
            action_id: ID.into(),
            cordoned_by: cordoned_by.map(str::to_string),
        }
    }

    #[test]
    fn a_node_is_reduced_to_what_guard_needs() {
        let n = from_api(&managed_by(
            api_node("w1", &[], Some(ID)),
            &[(FIELD_MANAGER, None)],
        ))
        .expect("node");
        assert_eq!(
            n,
            NodeObs {
                cordoned_by: Some(ID.into()),
                ..obs("w1")
            }
        );
        let cp = from_api(&api_node("cp", &[CONTROL_PLANE_LABELS[0]], None)).expect("cp");
        assert!(cp.control_plane);
        let mut sick = api_node("w2", &[], None);
        if let Some(s) = sick.status.as_mut() {
            s.conditions = Some(vec![
                NodeCondition {
                    type_: "Ready".into(),
                    status: "Unknown".into(),
                    ..NodeCondition::default()
                },
                NodeCondition {
                    type_: "DiskPressure".into(),
                    status: "True".into(),
                    ..NodeCondition::default()
                },
            ]);
        }
        if let Some(s) = sick.spec.as_mut() {
            s.unschedulable = Some(true);
        }
        let sick = from_api(&sick).expect("w2");
        assert!(!sick.ready && sick.pressure && sick.unschedulable);
        let mut no_rv = api_node("w3", &[], None);
        no_rv.metadata.resource_version = None;
        assert!(from_api(&no_rv).is_err());
    }

    #[test]
    fn only_an_action_id_counts_as_guards_annotation() {
        assert_eq!(guard_cordon_id(Some(ID)), Some(ID.into()));
        for other in ["", "kubectl", "act_short", "act_01jnode0000000000000000000"] {
            assert_eq!(guard_cordon_id(Some(other)), None, "{other}");
        }
        assert_eq!(guard_cordon_id(None), None);
    }

    #[test]
    fn a_cordon_is_guards_only_while_guard_alone_owns_the_field() {
        let read = |managers: &[(&str, Option<&str>)]| {
            from_api(&managed_by(api_node("w1", &[], Some(ID)), managers))
                .expect("node")
                .cordoned_by
        };
        assert_eq!(read(&[(FIELD_MANAGER, None)]), Some(ID.into()));
        // `kubectl uncordon` then `kubectl cordon`: the field is kubectl's, the old id stays.
        assert_eq!(read(&[("kubectl-cordon", None)]), None);
        assert_eq!(read(&[]), None, "nobody owns the field");
        assert_eq!(
            read(&[(FIELD_MANAGER, None), ("kubectl-edit", None)]),
            None,
            "owned together with someone else"
        );
        // An entry of a subresource does not own the node's spec.
        assert_eq!(
            read(&[(FIELD_MANAGER, None), ("kubelet", Some("status"))]),
            Some(ID.into())
        );
        assert_eq!(guard_cordon(Some("kubectl"), &[FIELD_MANAGER.into()]), None);
    }

    #[test]
    fn taints_that_keep_workloads_off_are_read() {
        let taint = |key: &str, effect: &str| Taint {
            key: key.into(),
            effect: effect.into(),
            ..Taint::default()
        };
        let with = |taints: Vec<Taint>| {
            let mut n = api_node("w1", &[], None);
            n.spec = Some(NodeSpec {
                taints: Some(taints),
                ..NodeSpec::default()
            });
            from_api(&n).expect("node")
        };
        assert!(!with(vec![]).tainted);
        assert!(with(vec![taint("dedicated", "NoSchedule")]).tainted);
        assert!(with(vec![taint("dedicated", "NoExecute")]).tainted);
        assert!(!with(vec![taint("dedicated", "PreferNoSchedule")]).tainted);
        // The control-plane taint marks a control-plane node, label or not.
        let cp = with(vec![taint(CONTROL_PLANE_LABELS[0], "NoSchedule")]);
        assert!(cp.control_plane && cp.tainted);
    }

    #[test]
    fn the_counts_cover_the_whole_cluster() {
        let cp = NodeObs {
            control_plane: true,
            ..obs("cp")
        };
        let guard = NodeObs {
            unschedulable: true,
            cordoned_by: Some(ID.into()),
            ..obs("w2")
        };
        let someone = NodeObs {
            unschedulable: true,
            ..obs("w3")
        };
        let down = NodeObs {
            ready: false,
            ..obs("w4")
        };
        let gpu = NodeObs {
            tainted: true,
            ..obs("w5")
        };
        let all = vec![cp, obs("w1"), guard, someone, down, gpu];
        let f = facts(&all[1], &all);
        assert_eq!(f.name, "w1");
        assert_eq!(f.cordoned_nodes, 2);
        assert_eq!(f.schedulable_workers, 1);
        assert!(facts(&all[5], &all).tainted);
        assert_eq!(f.guard_cordoned_nodes, 1);
        assert_eq!(facts(&all[2], &all).cordoned_by_guard.as_deref(), Some(ID));
    }

    #[test]
    fn the_patch_sets_or_removes_the_annotation_and_carries_the_pins() {
        let b = patch_body(&cordon(None), "42").expect("cordon");
        assert_eq!(b["spec"]["unschedulable"], json!(true));
        assert_eq!(b["metadata"]["annotations"][CORDON_ANNOTATION], json!(ID));
        assert_eq!(b["metadata"]["uid"], json!("uid-w1"));
        assert_eq!(b["metadata"]["resourceVersion"], json!("42"));
        let mut un = cordon(Some(ID));
        if let Mutation::SetUnschedulable { unschedulable, .. } = &mut un {
            *unschedulable = false;
        }
        let b = patch_body(&un, "43").expect("uncordon");
        assert_eq!(b["spec"]["unschedulable"], json!(false));
        assert_eq!(b["metadata"]["annotations"][CORDON_ANNOTATION], Value::Null);
        assert_eq!(b["metadata"]["resourceVersion"], json!("43"));
        let other = Mutation::EvictPod {
            namespace: "n".into(),
            name: "p".into(),
            uid: "u".into(),
            grace_period_seconds: None,
            evict: true,
        };
        assert_eq!(patch_body(&other, "1"), None);
    }

    #[test]
    fn a_retry_needs_the_node_as_read_at_commit() {
        let m = cordon(None);
        let mut now = obs("w1");
        now.resource_version = "50".into();
        assert!(still_as_read(&m, &now), "only the resourceVersion moved");
        let replaced = NodeObs {
            uid: "uid-new".into(),
            ..now.clone()
        };
        assert!(!still_as_read(&m, &replaced));
        let cordoned = NodeObs {
            unschedulable: true,
            ..now.clone()
        };
        assert!(!still_as_read(&m, &cordoned));
        let annotated = NodeObs {
            cordoned_by: Some(ID.into()),
            ..now
        };
        assert!(!still_as_read(&m, &annotated));
    }

    #[test]
    fn an_interrupted_patch_reports_what_it_left() {
        let m = cordon(None);
        let landed = NodeObs {
            unschedulable: true,
            cordoned_by: Some(ID.into()),
            ..obs("w1")
        };
        let v = describe(&m, Ok(Some(&landed)));
        assert_eq!(v["annotation_matches"], json!(true));
        assert_eq!(v["unschedulable_matches"], json!(true));
        let v = describe(&m, Ok(Some(&obs("w1"))));
        assert_eq!(v["annotation_matches"], json!(false));
        assert_eq!(describe(&m, Ok(None))["target"], json!("missing"));
        assert_eq!(
            describe(&m, Err("timed out".into()))["target"],
            json!("unreadable")
        );
    }
}
