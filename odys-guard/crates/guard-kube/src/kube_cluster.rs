//! The real cluster, through kube-rs with Guard's ServiceAccount (or `--kubeconfig` in the local shape).

use crate::{Cluster, ClusterError, ExecCtx, SelfCheckReport};
use async_trait::async_trait;
use guard_core::action::Target;
use guard_core::health::HealthSnapshot;
use guard_core::mutation::{DryRunAnswer, ExecResult, Mutation};
use guard_core::snapshot::{SnapshotRequest, SnapshotResult, StopRead};

pub struct KubeCluster {
    pub client: kube::Client,
    /// Guard's own namespace (STOP and anchor ConfigMaps, Events).
    pub guard_namespace: String,
}

impl KubeCluster {
    /// Build a client with the client's automatic retries off for writes (DESIGN.md section 13).
    pub async fn connect(
        kubeconfig: Option<&std::path::Path>,
        guard_namespace: &str,
    ) -> Result<Self, ClusterError> {
        let _ = (kubeconfig, guard_namespace);
        unimplemented!("lane kube: connect")
    }
}

#[async_trait]
impl Cluster for KubeCluster {
    async fn cluster_uid(&self) -> Result<String, ClusterError> {
        unimplemented!("lane kube")
    }
    async fn snapshot(&self, req: &SnapshotRequest) -> SnapshotResult {
        let _ = req;
        unimplemented!("lane kube")
    }
    async fn read_stop(&self, configmap: &str) -> StopRead {
        let _ = configmap;
        unimplemented!("lane kube")
    }
    async fn execute(&self, mutation: &Mutation, ctx: &ExecCtx) -> ExecResult {
        let _ = (mutation, ctx);
        unimplemented!("lane kube")
    }
    async fn dry_run(&self, mutation: &Mutation, ctx: &ExecCtx) -> DryRunAnswer {
        let _ = (mutation, ctx);
        unimplemented!("lane kube")
    }
    async fn sample(&self, target: &Target) -> Result<Option<HealthSnapshot>, ClusterError> {
        let _ = target;
        unimplemented!("lane kube")
    }
    async fn observe_interrupted(&self, mutation: &Mutation) -> Option<serde_json::Value> {
        let _ = mutation;
        unimplemented!("lane kube")
    }
    async fn self_check(
        &self,
        guard_namespace: &str,
        allowed_namespaces: &[String],
    ) -> SelfCheckReport {
        let _ = (guard_namespace, allowed_namespaces);
        unimplemented!("lane kube")
    }
    async fn publish_event(&self, guard_namespace: &str, reason: &str, message: &str) {
        let _ = (guard_namespace, reason, message);
        unimplemented!("lane kube")
    }
}

/// The `guard-anchor` ConfigMap (Phase 2, lane A).
pub struct ConfigMapAnchor {
    pub client: kube::Client,
    pub namespace: String,
    pub name: String,
}
