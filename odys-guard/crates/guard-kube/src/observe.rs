//! Outcome samples and what can be observed about an interrupted mutation (DESIGN.md sections 10, 11).
//! Shared by the real cluster and the fake.

use crate::ClusterError;
use guard_core::action::{Target, TargetKind};
use guard_core::health::HealthSnapshot;
use guard_core::mutation::Mutation;
use guard_core::snapshot::{NamespaceState, SnapshotResult, TargetState};
use serde_json::{Value, json};

/// The `what` of a snapshot that ran out of time.
pub const SNAPSHOT_TIMED_OUT: &str = "snapshot timed out";

/// One outcome sample from a snapshot: `Ok(None)` when the target (or its namespace) is gone.
pub fn sample_of(result: SnapshotResult) -> Result<Option<HealthSnapshot>, ClusterError> {
    match result {
        SnapshotResult::Incomplete { what } if what == SNAPSHOT_TIMED_OUT => {
            Err(ClusterError::Timeout)
        }
        SnapshotResult::Incomplete { what } => Err(ClusterError::Api(what)),
        SnapshotResult::Complete { snapshot } => {
            if snapshot.namespace == Some(NamespaceState::Missing) {
                return Ok(None);
            }
            Ok(guard_core::health::snapshot_of(&snapshot.target))
        }
    }
}

pub enum ObserveTarget {
    Workload(Target),
    Pod {
        namespace: String,
        name: String,
    },
    /// A node, read whole (see [`crate::nodes::describe`]).
    Node {
        name: String,
    },
}

/// What to read for an interrupted mutation; `None` when there is nothing Guard could observe.
pub fn target_of(m: &Mutation) -> Option<ObserveTarget> {
    match m {
        Mutation::Restart {
            namespace,
            kind,
            name,
            ..
        }
        | Mutation::Scale {
            namespace,
            kind,
            name,
            ..
        } => Some(ObserveTarget::Workload(Target {
            namespace: Some(namespace.clone()),
            kind: *kind,
            name: name.clone(),
        })),
        Mutation::Rollback {
            namespace, name, ..
        } => Some(ObserveTarget::Workload(Target {
            namespace: Some(namespace.clone()),
            kind: TargetKind::Deployment,
            name: name.clone(),
        })),
        Mutation::EvictPod {
            namespace, name, ..
        } => Some(ObserveTarget::Pod {
            namespace: namespace.clone(),
            name: name.clone(),
        }),
        Mutation::SetUnschedulable { node, .. } => Some(ObserveTarget::Node { name: node.clone() }),
        Mutation::TerminateDb { .. } => None,
    }
}

/// An interrupted `terminate_db_connections`: terminated sessions leave nothing Guard can read back.
pub fn database_unobservable() -> Value {
    json!({"target": "database", "observable": false})
}

/// A database sample from a measurement, against the threshold of `saturation_percent` (the entry
/// recorded in the mutation): `Err` when Guard could not measure.
pub fn database_sample(
    read: &guard_core::snapshot::DbRead,
    saturation_percent: i64,
) -> Result<HealthSnapshot, ClusterError> {
    match read {
        guard_core::snapshot::DbRead::Measured { .. } => {
            guard_core::health::db_snapshot(read, saturation_percent)
                .ok_or_else(|| ClusterError::Api("database not measured".into()))
        }
        guard_core::snapshot::DbRead::Unmeasured { reason } => Err(ClusterError::Api(format!(
            "database not measured: {reason}"
        ))),
    }
}

pub fn unreadable(what: &str) -> Value {
    json!({"target": "unreadable", "what": what})
}

/// The fact a workload mutation would have changed, read from a snapshot of its target.
pub fn describe(m: &Mutation, result: &SnapshotResult) -> Value {
    let w = match result {
        SnapshotResult::Incomplete { what } => return unreadable(what),
        SnapshotResult::Complete { snapshot } => match &snapshot.target {
            TargetState::Workload(w) => w,
            _ => return json!({"target": "missing"}),
        },
    };
    match m {
        Mutation::Restart {
            uid, restarted_at, ..
        } => json!({
            "target": "present",
            "uid_matches": &w.uid == uid,
            "generation": w.generation,
            "restarted_at": w.restarted_at,
            "restarted_at_matches": w.restarted_at.as_deref() == Some(restarted_at.as_str()),
        }),
        Mutation::Scale { uid, to, .. } => json!({
            "target": "present",
            "uid_matches": &w.uid == uid,
            "replicas": w.desired,
            "replicas_match": w.desired == *to,
        }),
        Mutation::Rollback {
            uid,
            to_template_hash,
            ..
        } => json!({
            "target": "present",
            "uid_matches": &w.uid == uid,
            "revision": w.revision,
            "template_hash": w.current_template_hash,
            "template_hash_matches":
                w.current_template_hash.as_deref() == Some(to_template_hash.as_str()),
        }),
        _ => json!({"target": "present"}),
    }
}

/// For an eviction: whether the pod is still there (`Ok(Some(uid))`), gone, or could not be read.
pub fn describe_pod(m: &Mutation, current_uid: Result<Option<&str>, String>) -> Value {
    let Mutation::EvictPod { uid, .. } = m else {
        return Value::Null;
    };
    match current_uid {
        Err(what) => unreadable(&what),
        Ok(None) => json!({"target": "missing"}),
        Ok(Some(cur)) => json!({"target": "present", "uid_matches": cur == uid}),
    }
}
