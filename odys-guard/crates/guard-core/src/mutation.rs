//! The exact mutation Guard sends, built by the kernel from typed fields and the commit snapshot
//! (DESIGN.md section 8). Recorded in `execution_started`; executed by guard-kube.

use crate::action::TargetKind;
use serde::{Deserialize, Serialize};

/// The field manager of every write, except a restart of a Flux-owned target.
pub const FIELD_MANAGER: &str = "odys-guard";
pub const FLUX_FIELD_MANAGER: &str = "flux-client-side-apply";
pub const RESTARTED_AT: &str = "kubectl.kubernetes.io/restartedAt";
pub const CORDON_ANNOTATION: &str = "guard.odys.dev/cordoned-by";

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case", tag = "op")]
pub enum Mutation {
    /// JSON Patch: `test` /metadata/uid, `test` /metadata/generation, then add the restartedAt
    /// annotation (adding the annotations map when the template has none).
    Restart {
        namespace: String,
        kind: TargetKind,
        name: String,
        uid: String,
        generation: i64,
        restarted_at: String,
        add_annotations_map: bool,
        field_manager: String,
    },
    /// Write the `scale` subresource, pinned by UID and the replica count read at commit (JSON Patch
    /// `test` where accepted, else `resourceVersion`).
    Scale {
        namespace: String,
        kind: TargetKind,
        name: String,
        uid: String,
        from: i64,
        to: i64,
    },
    /// JSON Patch: `test` uid, `test` generation, `replace` /spec/template with the destination
    /// ReplicaSet's template (without `pod-template-hash`).
    Rollback {
        namespace: String,
        name: String,
        uid: String,
        generation: i64,
        from_revision: i64,
        to_revision: i64,
        to_template_hash: String,
        template: serde_json::Value,
    },
    /// Create an Eviction with `preconditions.uid` (or delete with it when `evict` is false).
    EvictPod {
        namespace: String,
        name: String,
        uid: String,
        grace_period_seconds: Option<i64>,
        evict: bool,
    },
    /// Merge patch of `spec.unschedulable` and Guard's cordon annotation (set to `action_id` on a cordon,
    /// removed on an uncordon), pinned by `metadata.uid` and `metadata.resourceVersion`.
    SetUnschedulable {
        node: String,
        uid: String,
        resource_version: String,
        unschedulable: bool,
        action_id: String,
        /// Guard's cordon annotation as read at commit (an action id, or none). A write answered 409 is
        /// sent again only if the node still has the uid, the schedulable state and this annotation.
        #[serde(default, skip_serializing_if = "Option::is_none")]
        cordoned_by: Option<String>,
    },
    /// `pg_terminate_backend` on the selected backends of a registered database, connecting to the
    /// pod IP read at commit. `db` is the registry entry at commit, so a later policy change cannot
    /// redirect an execution that has started.
    TerminateDb {
        namespace: String,
        pod: String,
        pod_uid: String,
        pod_ip: String,
        db: crate::policy::Database,
        params: crate::request::Params,
    },
}

impl Mutation {
    pub fn namespace(&self) -> Option<&str> {
        match self {
            Mutation::Restart { namespace, .. }
            | Mutation::Scale { namespace, .. }
            | Mutation::Rollback { namespace, .. }
            | Mutation::EvictPod { namespace, .. }
            | Mutation::TerminateDb { namespace, .. } => Some(namespace),
            Mutation::SetUnschedulable { .. } => None,
        }
    }

    /// The registry entry a `terminate_db_connections` recorded (`None` for every other mutation).
    pub fn database(&self) -> Option<&crate::policy::Database> {
        match self {
            Mutation::TerminateDb { db, .. } => Some(db),
            _ => None,
        }
    }
}

/// How an execution ended (DESIGN.md section 8, "Results").
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case", tag = "result")]
pub enum ExecResult {
    Ok {
        attempts: u32,
    },
    /// Definitely not applied: `detail.reason` is `conflict`, `pdb_refused`, `rate_limited`, `rejected`,
    /// `unreachable` or `anchor_unavailable`.
    Error {
        reason: String,
        http_status: Option<u16>,
        status_reason: Option<String>,
        causes: Vec<String>,
        attempts: u32,
    },
    /// 403: not applied.
    Forbidden {
        status_reason: Option<String>,
        attempts: u32,
    },
    /// No answer within the executor timeout: may have landed.
    Timeout {
        attempts: u32,
    },
    /// 5xx or a connection broken after sending: may have landed.
    Indeterminate {
        detail: String,
        attempts: u32,
    },
}

/// The answer of a server-side dry run (`dryRun=All`): status, reason and causes only.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct DryRunAnswer {
    pub http_status: Option<u16>,
    pub status_reason: Option<String>,
    pub causes: Vec<String>,
    /// For `terminate_db_connections`: how many backends would be terminated.
    pub would_select: Option<i64>,
}
