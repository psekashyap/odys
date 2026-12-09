//! The real cluster, through kube-rs with Guard's ServiceAccount (or `--kubeconfig` in the local shape).
//!
//! Every request is built here from validated names and typed fields and carries Guard's User-Agent.
//! Reads that fail make the snapshot incomplete; writes are pinned by JSON Patch `test` operations or
//! `preconditions.uid` and are sent once, except a node patch: a merge patch pinned by `metadata.uid`
//! and `resourceVersion`, sent again after a 409 while the node is still as read (DESIGN.md section 8).

use crate::model::{self, ResolvedOwner, Surroundings};
use crate::observe::{self, ObserveTarget, SNAPSHOT_TIMED_OUT};
use crate::rbac::RbacSpec;
use crate::results;
use crate::selfcheck::{self, ReviewedRule};
use crate::wire::{self, Failure};
use crate::{Cluster, ClusterError, EXECUTOR_TIMEOUT, ExecCtx, SNAPSHOT_TIMEOUT, SelfCheckReport};
use async_trait::async_trait;
use futures::StreamExt;
use guard_core::UnixMillis;
use guard_core::action::{Target, TargetKind};
use guard_core::health::HealthSnapshot;
use guard_core::mutation::{
    DryRunAnswer, ExecResult, FIELD_MANAGER, FLUX_FIELD_MANAGER, Mutation, RESTARTED_AT,
};
use guard_core::snapshot::{
    GitopsDetect, NamespaceState, Snapshot, SnapshotRequest, SnapshotResult, StopRead, TargetState,
};
use k8s_openapi::api::apps::v1::{DaemonSet, Deployment, StatefulSet};
use k8s_openapi::api::autoscaling::v2::HorizontalPodAutoscaler;
use k8s_openapi::api::core::v1::{ConfigMap, Namespace, Node, Pod};
use k8s_openapi::api::policy::v1::PodDisruptionBudget;
use kube::core::ObjectList;
use serde::de::DeserializeOwned;
use serde_json::{Value, json};
use std::time::{Duration, SystemTime, UNIX_EPOCH};
use tokio::time::Instant;

/// The self-check's bound for all its reviews together.
const SELF_CHECK_TIMEOUT: Duration = Duration::from_secs(30);

pub struct KubeCluster {
    pub client: kube::Client,
    /// Guard's own namespace (STOP and anchor ConfigMaps, Events).
    pub guard_namespace: String,
    /// What the chart should have granted, for the self-check. `KubeCluster::connect` sets the Phase 1
    /// defaults; the server replaces it with the policy's actions.
    pub expected_rbac: RbacSpec,
    /// Where each registered database's credentials are mounted (terminate_db_connections).
    pub db_credentials_dir: std::path::PathBuf,
}

fn now() -> UnixMillis {
    let ms = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| i64::try_from(d.as_millis()).unwrap_or(i64::MAX))
        .unwrap_or(0);
    UnixMillis(ms)
}

/// Where a write goes and what it carries.
struct Write {
    request: http::Request<Vec<u8>>,
    /// A JSON Patch with `test` operations: a generic 422 then needs a re-read to tell a failed pin from
    /// a patch that did not apply.
    tested_patch: bool,
}

impl KubeCluster {
    /// Build a client with the client's automatic retries off (DESIGN.md section 13).
    pub async fn connect(
        kubeconfig: Option<&std::path::Path>,
        guard_namespace: &str,
    ) -> Result<Self, ClusterError> {
        Self::connect_context(kubeconfig, None, guard_namespace).await
    }

    /// As [`KubeCluster::connect`], with a kubeconfig context other than the current one.
    pub async fn connect_context(
        kubeconfig: Option<&std::path::Path>,
        context: Option<&str>,
        guard_namespace: &str,
    ) -> Result<Self, ClusterError> {
        let options = kube::config::KubeConfigOptions {
            context: context.map(str::to_string),
            ..Default::default()
        };
        let config = match kubeconfig {
            Some(path) => {
                let kc = kube::config::Kubeconfig::read_from(path)
                    .map_err(|e| ClusterError::Api(format!("kubeconfig: {e}")))?;
                kube::Config::from_custom_kubeconfig(kc, &options)
                    .await
                    .map_err(|e| ClusterError::Api(format!("kubeconfig: {e}")))?
            }
            None if context.is_some() => kube::Config::from_kubeconfig(&options)
                .await
                .map_err(|e| ClusterError::Api(format!("kubeconfig: {e}")))?,
            None => kube::Config::infer()
                .await
                .map_err(|e| ClusterError::Api(format!("client configuration: {e}")))?,
        };
        Self::from_config(config, guard_namespace)
    }

    /// A cluster from an explicit client configuration; retries are switched off here whatever it says.
    pub fn from_config(
        mut config: kube::Config,
        guard_namespace: &str,
    ) -> Result<Self, ClusterError> {
        config.default_retry = false;
        let client = kube::Client::try_from(config)
            .map_err(|e| ClusterError::Api(format!("client: {e}")))?;
        Ok(KubeCluster {
            client,
            guard_namespace: guard_namespace.to_string(),
            expected_rbac: RbacSpec::new(guard_namespace, &[]),
            db_credentials_dir: crate::postgres::CREDENTIALS_DIR.into(),
        })
    }

    fn ua(&self, ctx: Option<&ExecCtx>) -> String {
        crate::user_agent(ctx.and_then(|c| c.action_id.as_deref()))
    }

    async fn get<T: DeserializeOwned>(
        &self,
        path: &str,
        resource: &str,
    ) -> Result<Option<T>, Failure> {
        let req =
            wire::json_request(http::Method::GET, path, None).map_err(Failure::Unreachable)?;
        match wire::send_json(&self.client, req, &self.ua(None)).await {
            Ok(v) => Ok(Some(v)),
            Err(f) if f.is_not_found(resource) => Ok(None),
            Err(f) => Err(f),
        }
    }

    async fn list<T: DeserializeOwned + Clone>(
        &self,
        collection: &str,
        label_selector: Option<&str>,
    ) -> Result<Vec<T>, Failure> {
        let uri = match label_selector {
            Some(s) if !s.is_empty() => {
                format!("{collection}?labelSelector={}", wire::encode_query(s))
            }
            _ => collection.to_string(),
        };
        let req =
            wire::json_request(http::Method::GET, &uri, None).map_err(Failure::Unreachable)?;
        let list: ObjectList<T> = wire::send_json(&self.client, req, &self.ua(None)).await?;
        Ok(list.items)
    }

    async fn read_namespace(&self, ns: &str) -> Result<Option<model::NamespaceObs>, String> {
        let path = format!("{}/{ns}", wire::collection("v1", None, "namespaces"));
        match self.get::<Namespace>(&path, "namespaces").await {
            Ok(None) => Ok(None),
            Ok(Some(n)) => crate::convert::namespace(&n).map(Some),
            Err(f) => Err(format!("get namespace {ns}: {}", f.describe())),
        }
    }

    async fn read_deployment(
        &self,
        ns: &str,
        name: &str,
    ) -> Result<Option<model::DeploymentObs>, String> {
        let path = format!(
            "{}/{name}",
            wire::collection("apps/v1", Some(ns), "deployments")
        );
        match self.get::<Deployment>(&path, "deployments").await {
            Ok(None) => Ok(None),
            // A Deployment being deleted is going away: treated as missing.
            Ok(Some(d)) if d.metadata.deletion_timestamp.is_some() => Ok(None),
            Ok(Some(d)) => crate::convert::deployment(&d).map(Some),
            Err(f) => Err(format!("get deployment {ns}/{name}: {}", f.describe())),
        }
    }

    async fn read_statefulset(
        &self,
        ns: &str,
        name: &str,
    ) -> Result<Option<model::StatefulSetObs>, String> {
        let path = format!(
            "{}/{name}",
            wire::collection("apps/v1", Some(ns), "statefulsets")
        );
        match self.get::<StatefulSet>(&path, "statefulsets").await {
            Ok(None) => Ok(None),
            // Being deleted: treated as missing, as for a Deployment.
            Ok(Some(s)) if s.metadata.deletion_timestamp.is_some() => Ok(None),
            Ok(Some(s)) => crate::convert::statefulset(&s).map(Some),
            Err(f) => Err(format!("get statefulset {ns}/{name}: {}", f.describe())),
        }
    }

    async fn read_daemonset(
        &self,
        ns: &str,
        name: &str,
    ) -> Result<Option<model::DaemonSetObs>, String> {
        let path = format!(
            "{}/{name}",
            wire::collection("apps/v1", Some(ns), "daemonsets")
        );
        match self.get::<DaemonSet>(&path, "daemonsets").await {
            Ok(None) => Ok(None),
            Ok(Some(d)) if d.metadata.deletion_timestamp.is_some() => Ok(None),
            Ok(Some(d)) => crate::convert::daemonset(&d).map(Some),
            Err(f) => Err(format!("get daemonset {ns}/{name}: {}", f.describe())),
        }
    }

    /// ReplicaSets, pods (by the Deployment's selector, or all), budgets and autoscalers of a namespace.
    async fn read_surroundings(
        &self,
        ns: &str,
        pod_selector: Option<&str>,
    ) -> Result<Surroundings, String> {
        let at = now();
        let rs_path = wire::collection("apps/v1", Some(ns), "replicasets");
        let pod_path = wire::collection("v1", Some(ns), "pods");
        let pdb_path = wire::collection("policy/v1", Some(ns), "poddisruptionbudgets");
        let hpa_path = wire::collection("autoscaling/v2", Some(ns), "horizontalpodautoscalers");
        let (rss, pods, pdbs, hpas) = tokio::join!(
            // Raw JSON: the pod template is copied on rollback, and typed structs would drop any
            // field this build's Kubernetes API types do not know.
            self.list::<serde_json::Value>(&rs_path, None),
            self.list::<Pod>(&pod_path, pod_selector),
            self.list::<PodDisruptionBudget>(&pdb_path, None),
            self.list::<HorizontalPodAutoscaler>(&hpa_path, None),
        );
        let e = |what: &str, f: Failure| format!("list {what} in {ns}: {}", f.describe());
        Ok(Surroundings {
            replicasets: rss
                .map_err(|f| e("replicasets", f))?
                .iter()
                .map(crate::convert::replicaset_raw)
                .collect::<Result<_, _>>()?,
            pods: pods
                .map_err(|f| e("pods", f))?
                .iter()
                .map(|p| crate::convert::pod(p, at))
                .collect::<Result<_, _>>()?,
            pdbs: pdbs
                .map_err(|f| e("poddisruptionbudgets", f))?
                .iter()
                .map(crate::convert::pdb)
                .collect::<Result<_, _>>()?,
            hpas: hpas
                .map_err(|f| e("horizontalpodautoscalers", f))?
                .iter()
                .map(crate::convert::hpa)
                .collect::<Result<_, _>>()?,
        })
    }

    /// Every node, reduced. A node being deleted is left out (it is going away).
    async fn read_nodes(&self) -> Result<Vec<crate::nodes::NodeObs>, String> {
        let all = self
            .list::<Node>(&wire::collection("v1", None, "nodes"), None)
            .await
            .map_err(|f| format!("list nodes: {}", f.describe()))?;
        all.iter()
            .filter(|n| n.metadata.deletion_timestamp.is_none())
            .map(crate::nodes::from_api)
            .collect()
    }

    /// One node (`Ok(None)` when it is not there or is being deleted).
    async fn read_node(&self, name: &str) -> Result<Option<crate::nodes::NodeObs>, String> {
        if !wire::valid_name(name) {
            return Err("invalid target name".to_string());
        }
        let path = format!("{}/{name}", wire::collection("v1", None, "nodes"));
        match self.get::<Node>(&path, "nodes").await {
            Ok(None) => Ok(None),
            Ok(Some(n)) if n.metadata.deletion_timestamp.is_some() => Ok(None),
            Ok(Some(n)) => crate::nodes::from_api(&n).map(Some),
            Err(f) => Err(format!("get node {name}: {}", f.describe())),
        }
    }

    async fn read_snapshot(&self, req: &SnapshotRequest) -> Result<Snapshot, String> {
        let t = &req.target;
        if t.kind == TargetKind::Node {
            if t.namespace.is_some() {
                return Err("a node target has no namespace".to_string());
            }
            if !wire::valid_name(&t.name) {
                return Err("invalid target name".to_string());
            }
            // One list: the target and the cluster-wide counts come from the same read.
            let all = self.read_nodes().await?;
            let target = match all.iter().find(|n| n.name == t.name) {
                Some(n) => TargetState::Node(Box::new(crate::nodes::facts(n, &all))),
                None => TargetState::Missing,
            };
            return Ok(Snapshot {
                read_at: now(),
                namespace: None,
                target,
            });
        }
        if !matches!(
            t.kind,
            TargetKind::Deployment
                | TargetKind::StatefulSet
                | TargetKind::DaemonSet
                | TargetKind::Pod
        ) {
            return Err(format!("{} targets are not supported yet", t.kind));
        }
        let ns = t
            .namespace
            .as_deref()
            .ok_or_else(|| format!("{} target without a namespace", t.kind))?;
        if !wire::valid_namespace(ns) || !wire::valid_name(&t.name) {
            return Err("invalid target name".to_string());
        }
        let Some(nso) = self.read_namespace(ns).await? else {
            return Ok(Snapshot {
                read_at: now(),
                namespace: Some(NamespaceState::Missing),
                target: TargetState::Missing,
            });
        };
        let target = match t.kind {
            TargetKind::Deployment => self.read_deployment_target(ns, &t.name, req).await?,
            TargetKind::StatefulSet => match self.read_statefulset(ns, &t.name).await? {
                None => TargetState::Missing,
                Some(st) => {
                    let around = self
                        .read_surroundings(ns, Some(&st.meta.selector.to_query()))
                        .await?;
                    TargetState::Workload(Box::new(model::statefulset_facts(
                        &st,
                        &around,
                        &req.gitops,
                    )))
                }
            },
            TargetKind::DaemonSet => match self.read_daemonset(ns, &t.name).await? {
                None => TargetState::Missing,
                Some(d) => {
                    let around = self
                        .read_surroundings(ns, Some(&d.meta.selector.to_query()))
                        .await?;
                    TargetState::Workload(Box::new(model::daemonset_facts(
                        &d,
                        &around,
                        &req.gitops,
                    )))
                }
            },
            _ if req.targets_database() => {
                self.read_db_pod_target(ns, &t.name, &req.gitops).await?
            }
            _ => self.read_pod_target(ns, &t.name, &req.gitops).await?,
        };
        // terminate_db_connections: measure the registered database the pod runs.
        let target = match (target, &req.database) {
            (TargetState::Pod(mut p), Some(db))
                if db.namespace == p.namespace && db.pod == p.name =>
            {
                if let Some(ip) = p.ip.clone() {
                    p.db = Some(self.measure_db(db, &ip).await);
                }
                TargetState::Pod(p)
            }
            (other, _) => other,
        };
        Ok(Snapshot {
            read_at: now(),
            namespace: Some(if nso.terminating {
                NamespaceState::Terminating
            } else {
                NamespaceState::Active
            }),
            target,
        })
    }

    async fn read_deployment_target(
        &self,
        ns: &str,
        name: &str,
        req: &SnapshotRequest,
    ) -> Result<TargetState, String> {
        let Some(d) = self.read_deployment(ns, name).await? else {
            return Ok(TargetState::Missing);
        };
        let around = self
            .read_surroundings(ns, Some(&d.selector.to_query()))
            .await?;
        Ok(TargetState::Workload(Box::new(model::deployment_facts(
            &d,
            &around,
            req.with_history,
            &req.gitops,
        )?)))
    }

    /// terminate_db_connections acts on sessions, not on the pod or its controller: the registered
    /// database pod is read without resolving its owner (an operator's custom kind, or an owner that
    /// cannot be read, does not block it) and without its budgets.
    async fn read_db_pod_target(
        &self,
        ns: &str,
        name: &str,
        gitops: &GitopsDetect,
    ) -> Result<TargetState, String> {
        let path = format!("{}/{name}", wire::collection("v1", Some(ns), "pods"));
        let pod = match self.get::<Pod>(&path, "pods").await {
            Ok(None) => return Ok(TargetState::Missing),
            Ok(Some(p)) => crate::convert::pod(&p, now())?,
            Err(f) => return Err(format!("get pod {ns}/{name}: {}", f.describe())),
        };
        Ok(TargetState::Pod(Box::new(model::pod_facts(
            &pod,
            &ResolvedOwner::Unmanaged,
            None,
            &[],
            gitops,
        )?)))
    }

    async fn read_pod_target(
        &self,
        ns: &str,
        name: &str,
        gitops: &GitopsDetect,
    ) -> Result<TargetState, String> {
        let path = format!("{}/{name}", wire::collection("v1", Some(ns), "pods"));
        let pod = match self.get::<Pod>(&path, "pods").await {
            Ok(None) => return Ok(TargetState::Missing),
            Ok(Some(p)) => crate::convert::pod(&p, now())?,
            Err(f) => return Err(format!("get pod {ns}/{name}: {}", f.describe())),
        };
        // Budgets and ReplicaSets of the namespace. No pods: the selector names a label key no pod
        // carries; the owner's pods are read below with the owner's own selector.
        let base = self
            .read_surroundings(ns, Some("odys-guard.invalid/none"))
            .await?;
        let step = model::resolve_owner(&pod, &base.replicasets)?;
        let (owner, around) = match step {
            model::OwnerStep::Unmanaged => (ResolvedOwner::Unmanaged, None),
            model::OwnerStep::BareReplicaSet(rs) => {
                let rs = rs.clone();
                let around = self
                    .read_surroundings(ns, Some(&rs.workload.selector.to_query()))
                    .await?;
                (ResolvedOwner::BareReplicaSet(Box::new(rs)), Some(around))
            }
            model::OwnerStep::Deployment { name: dname, uid } => {
                let d = self
                    .read_deployment(ns, &dname)
                    .await?
                    .filter(|d| d.uid == uid)
                    .ok_or_else(|| format!("the Deployment that owns pod {name} was not found"))?;
                let around = self
                    .read_surroundings(ns, Some(&d.selector.to_query()))
                    .await?;
                (ResolvedOwner::Deployment(Box::new(d)), Some(around))
            }
            model::OwnerStep::StatefulSet { name: sname, uid } => {
                let st = self
                    .read_statefulset(ns, &sname)
                    .await?
                    .filter(|s| s.meta.uid == uid)
                    .ok_or_else(|| format!("the StatefulSet that owns pod {name} was not found"))?;
                let around = self
                    .read_surroundings(ns, Some(&st.meta.selector.to_query()))
                    .await?;
                (ResolvedOwner::StatefulSet(Box::new(st)), Some(around))
            }
            model::OwnerStep::DaemonSet { name: dname, uid } => {
                let d = self
                    .read_daemonset(ns, &dname)
                    .await?
                    .filter(|d| d.meta.uid == uid)
                    .ok_or_else(|| format!("the DaemonSet that owns pod {name} was not found"))?;
                let around = self
                    .read_surroundings(ns, Some(&d.meta.selector.to_query()))
                    .await?;
                (ResolvedOwner::DaemonSet(Box::new(d)), Some(around))
            }
        };
        Ok(TargetState::Pod(Box::new(model::pod_facts(
            &pod,
            &owner,
            around.as_ref(),
            &base.pdbs,
            gitops,
        )?)))
    }

    /// The request for a mutation, or the result that ends it before anything is sent.
    fn build_write(&self, m: &Mutation, dry_run: bool) -> Result<Write, ExecResult> {
        let invalid = || results::error("rejected", None, Some("InvalidTarget"), &[]);
        let check = |ns: &str, name: &str| {
            if wire::valid_namespace(ns) && wire::valid_name(name) {
                Ok(())
            } else {
                Err(invalid())
            }
        };
        match m {
            Mutation::Restart {
                namespace,
                kind,
                name,
                uid,
                generation,
                restarted_at,
                add_annotations_map,
                field_manager,
            } => {
                check(namespace, name)?;
                if field_manager != FIELD_MANAGER && field_manager != FLUX_FIELD_MANAGER {
                    return Err(results::error(
                        "rejected",
                        None,
                        Some("InvalidFieldManager"),
                        &[],
                    ));
                }
                let plural = match kind {
                    TargetKind::Deployment => "deployments",
                    TargetKind::StatefulSet => "statefulsets",
                    TargetKind::DaemonSet => "daemonsets",
                    _ => return Err(results::unsupported()),
                };
                let add = if *add_annotations_map {
                    json!({"op": "add", "path": "/spec/template/metadata/annotations",
                           "value": {RESTARTED_AT: restarted_at}})
                } else {
                    json!({"op": "add",
                           "path": format!("/spec/template/metadata/annotations/{}",
                                           wire::pointer_token(RESTARTED_AT)),
                           "value": restarted_at})
                };
                let ops = json!([
                    {"op": "test", "path": "/metadata/uid", "value": uid},
                    {"op": "test", "path": "/metadata/generation", "value": generation},
                    add,
                ]);
                let path = format!(
                    "{}/{name}",
                    wire::collection("apps/v1", Some(namespace), plural)
                );
                Ok(Write {
                    request: wire::json_patch_request(&path, field_manager, dry_run, &ops)
                        .map_err(|_| invalid())?,
                    tested_patch: true,
                })
            }
            Mutation::Scale {
                namespace,
                kind,
                name,
                uid,
                from,
                to,
            } => {
                check(namespace, name)?;
                let plural = match kind {
                    TargetKind::Deployment => "deployments",
                    TargetKind::StatefulSet => "statefulsets",
                    _ => return Err(results::unsupported()),
                };
                if *to < 0 {
                    return Err(invalid());
                }
                // The scale subresource accepts `test` (confirmed on kind, Kubernetes 1.37).
                let ops = json!([
                    {"op": "test", "path": "/metadata/uid", "value": uid},
                    {"op": "test", "path": "/spec/replicas", "value": from},
                    {"op": "replace", "path": "/spec/replicas", "value": to},
                ]);
                let path = format!(
                    "{}/{name}/scale",
                    wire::collection("apps/v1", Some(namespace), plural)
                );
                Ok(Write {
                    request: wire::json_patch_request(&path, FIELD_MANAGER, dry_run, &ops)
                        .map_err(|_| invalid())?,
                    tested_patch: true,
                })
            }
            Mutation::Rollback {
                namespace,
                name,
                uid,
                generation,
                template,
                ..
            } => {
                check(namespace, name)?;
                if !template.is_object() {
                    return Err(invalid());
                }
                let template = model::strip_template_hash(template.clone());
                let ops = json!([
                    {"op": "test", "path": "/metadata/uid", "value": uid},
                    {"op": "test", "path": "/metadata/generation", "value": generation},
                    {"op": "replace", "path": "/spec/template", "value": template},
                ]);
                let path = format!(
                    "{}/{name}",
                    wire::collection("apps/v1", Some(namespace), "deployments")
                );
                Ok(Write {
                    request: wire::json_patch_request(&path, FIELD_MANAGER, dry_run, &ops)
                        .map_err(|_| invalid())?,
                    tested_patch: true,
                })
            }
            Mutation::EvictPod {
                namespace,
                name,
                uid,
                grace_period_seconds,
                evict,
            } => {
                check(namespace, name)?;
                let mut options = json!({"preconditions": {"uid": uid}});
                if let Some(g) = grace_period_seconds {
                    options["gracePeriodSeconds"] = json!(g);
                }
                if dry_run {
                    options["dryRun"] = json!(["All"]);
                }
                let pod_path =
                    format!("{}/{name}", wire::collection("v1", Some(namespace), "pods"));
                let dry = if dry_run { "&dryRun=All" } else { "" };
                let request = if *evict {
                    let body = json!({
                        "apiVersion": "policy/v1",
                        "kind": "Eviction",
                        "metadata": {"name": name, "namespace": namespace},
                        "deleteOptions": options,
                    });
                    wire::json_request(
                        http::Method::POST,
                        &format!("{pod_path}/eviction?fieldManager={FIELD_MANAGER}{dry}"),
                        Some(&body),
                    )
                } else {
                    let dry = if dry_run { "?dryRun=All" } else { "" };
                    wire::json_request(
                        http::Method::DELETE,
                        &format!("{pod_path}{dry}"),
                        Some(&options),
                    )
                }
                .map_err(|_| invalid())?;
                Ok(Write {
                    request,
                    tested_patch: false,
                })
            }
            Mutation::SetUnschedulable {
                node,
                resource_version,
                ..
            } => self.node_write(m, node, resource_version, dry_run),
            Mutation::TerminateDb { .. } => Err(results::unsupported()),
        }
    }

    /// The pinned merge patch of a node, with the resourceVersion to pin.
    fn node_write(
        &self,
        m: &Mutation,
        node: &str,
        resource_version: &str,
        dry_run: bool,
    ) -> Result<Write, ExecResult> {
        let invalid = || results::error("rejected", None, Some("InvalidTarget"), &[]);
        if !wire::valid_name(node) {
            return Err(invalid());
        }
        let body = crate::nodes::patch_body(m, resource_version).ok_or_else(invalid)?;
        let path = format!("{}/{node}", wire::collection("v1", None, "nodes"));
        let request = wire::merge_patch_request(&path, FIELD_MANAGER, dry_run, &body)
            .map_err(|_| invalid())?;
        Ok(Write {
            request,
            tested_patch: false,
        })
    }

    /// A node patch: sent with the resourceVersion read at commit; after a 409, the node is read again
    /// and, while it is still as read (same UID, not yet in the target state, Guard's annotation
    /// unchanged), sent again with the new resourceVersion. At most [`crate::nodes::MAX_ATTEMPTS`]
    /// writes, all within the executor deadline.
    async fn run_node(&self, m: &Mutation, ctx: &ExecCtx, deadline: Instant) -> ExecResult {
        let Mutation::SetUnschedulable {
            node,
            resource_version,
            ..
        } = m
        else {
            return results::unsupported();
        };
        let mut rv = resource_version.clone();
        let mut attempt = 1;
        loop {
            let write = match self.node_write(m, node, &rv, false) {
                Ok(w) => w,
                Err(r) => return r,
            };
            let mut r = self.send_write(write, m, ctx, deadline).await;
            // Another UID in the body is answered 422 (`metadata.uid` cannot change; confirmed on
            // kind, Kubernetes 1.37), like any invalid patch; a re-read tells them apart.
            if let ExecResult::Error {
                http_status: Some(422),
                status_reason,
                causes,
                ..
            } = &r
            {
                let reread = tokio::time::timeout_at(deadline, self.read_node(node)).await;
                let replaced = match reread {
                    Ok(Ok(None)) => true,
                    Ok(Ok(Some(now))) => !crate::nodes::same_node(m, &now),
                    _ => false,
                };
                if replaced {
                    let causes: Vec<&str> = causes.iter().map(String::as_str).collect();
                    r = results::from_status(422, status_reason.as_deref(), &causes, true);
                }
            }
            let conflict = matches!(
                &r,
                ExecResult::Error {
                    http_status: Some(409),
                    ..
                }
            );
            if !conflict || attempt >= crate::nodes::MAX_ATTEMPTS {
                return results::with_attempts(r, attempt);
            }
            let reread = tokio::time::timeout_at(deadline, self.read_node(node)).await;
            match reread {
                Ok(Ok(Some(now))) if crate::nodes::still_as_read(m, &now) => {
                    rv = now.resource_version;
                    attempt += 1;
                }
                // Changed by someone else, gone, unreadable or out of time: the 409 stands.
                _ => return results::with_attempts(r, attempt),
            }
        }
    }

    /// After a generic 422 on a tested patch: do the pins still hold? `Some(false)` means a pin failed
    /// (a conflict); `Some(true)` that the patch failed for another reason; `None` that it is unknown.
    async fn pins_hold(&self, m: &Mutation) -> Option<bool> {
        let (namespace, kind, name) = match m {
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
            } => (namespace, *kind, name),
            Mutation::Rollback {
                namespace, name, ..
            } => (namespace, TargetKind::Deployment, name),
            _ => return None,
        };
        let plural = match kind {
            TargetKind::Deployment => "deployments",
            TargetKind::StatefulSet => "statefulsets",
            TargetKind::DaemonSet => "daemonsets",
            _ => return None,
        };
        let path = format!(
            "{}/{name}",
            wire::collection("apps/v1", Some(namespace), plural)
        );
        let obj: Value = match self.get::<Value>(&path, plural).await {
            Ok(Some(v)) => v,
            Ok(None) => return Some(false),
            Err(_) => return None,
        };
        let uid = obj.pointer("/metadata/uid").and_then(Value::as_str);
        let generation = obj.pointer("/metadata/generation").and_then(Value::as_i64);
        Some(match m {
            Mutation::Restart {
                uid: u,
                generation: g,
                ..
            }
            | Mutation::Rollback {
                uid: u,
                generation: g,
                ..
            } => uid == Some(u.as_str()) && generation == Some(*g),
            Mutation::Scale { uid: u, from, .. } => {
                let replicas = obj.pointer("/spec/replicas").and_then(Value::as_i64);
                uid == Some(u.as_str()) && replicas == Some(*from)
            }
            _ => return None,
        })
    }

    async fn run(&self, m: &Mutation, ctx: &ExecCtx, deadline: Instant) -> ExecResult {
        if let Mutation::SetUnschedulable { .. } = m {
            return self.run_node(m, ctx, deadline).await;
        }
        let write = match self.build_write(m, false) {
            Ok(w) => w,
            Err(r) => return r,
        };
        self.send_write(write, m, ctx, deadline).await
    }

    /// Send one write and map the answer (DESIGN.md section 8, "Results").
    async fn send_write(
        &self,
        write: Write,
        m: &Mutation,
        ctx: &ExecCtx,
        deadline: Instant,
    ) -> ExecResult {
        let sent = tokio::time::timeout_at(
            deadline,
            wire::send(&self.client, write.request, &self.ua(Some(ctx))),
        )
        .await;
        match sent {
            Err(_) => ExecResult::Timeout { attempts: 1 },
            Ok(Ok(_)) => ExecResult::Ok { attempts: 1 },
            Ok(Err(Failure::Unreachable(_))) => results::unreachable(),
            Ok(Err(f @ (Failure::Broken(_) | Failure::Decode(_)))) => ExecResult::Indeterminate {
                detail: f.describe(),
                attempts: 1,
            },
            Ok(Err(Failure::Status {
                code,
                reason,
                causes,
                ..
            })) => {
                let causes: Vec<&str> = causes.iter().map(String::as_str).collect();
                // A failed `test` answers 422 `Invalid` with no causes, exactly like a patch that does
                // not apply (confirmed on kind, Kubernetes 1.37); a re-read tells them apart.
                let test_failed = code == 422
                    && write.tested_patch
                    && causes.is_empty()
                    && matches!(
                        tokio::time::timeout_at(deadline, self.pins_hold(m)).await,
                        Ok(Some(false))
                    );
                results::from_status(code, reason.as_deref(), &causes, test_failed)
            }
        }
    }

    async fn observe_workload(&self, m: &Mutation, target: Target) -> Value {
        let req = SnapshotRequest {
            target,
            with_history: false,
            gitops: GitopsDetect::default(),
            database: None,
        };
        observe::describe(m, &self.snapshot(&req).await)
    }

    async fn observe_pod(&self, m: &Mutation, ns: &str, name: &str) -> Value {
        if !wire::valid_namespace(ns) || !wire::valid_name(name) {
            return observe::unreadable("invalid target name");
        }
        let path = format!("{}/{name}", wire::collection("v1", Some(ns), "pods"));
        let read = tokio::time::timeout(SNAPSHOT_TIMEOUT, self.get::<Pod>(&path, "pods")).await;
        let uid = match &read {
            Err(_) => Err("timed out".to_string()),
            Ok(Err(f)) => Err(f.describe()),
            Ok(Ok(None)) => Ok(None),
            Ok(Ok(Some(p))) => Ok(p.metadata.uid.as_deref()),
        };
        observe::describe_pod(m, uid)
    }

    async fn access_review(
        &self,
        namespace: Option<&str>,
        q: &selfcheck::Never,
    ) -> Result<bool, Failure> {
        self.access_review_of(&selfcheck::AccessQuestion {
            namespace: namespace.map(String::from),
            group: q.group.to_string(),
            resource: q.resource.to_string(),
            subresource: q.subresource.to_string(),
            verb: q.verb.to_string(),
            name: None,
        })
        .await
    }

    async fn access_review_of(&self, q: &selfcheck::AccessQuestion) -> Result<bool, Failure> {
        let mut attrs = json!({"group": q.group, "resource": q.resource, "verb": q.verb});
        if !q.subresource.is_empty() {
            attrs["subresource"] = json!(q.subresource);
        }
        if let Some(ns) = &q.namespace {
            attrs["namespace"] = json!(ns);
        }
        if let Some(name) = &q.name {
            attrs["name"] = json!(name);
        }
        let body = json!({
            "apiVersion": "authorization.k8s.io/v1",
            "kind": "SelfSubjectAccessReview",
            "spec": {"resourceAttributes": attrs},
        });
        let req = wire::json_request(
            http::Method::POST,
            &wire::collection("authorization.k8s.io/v1", None, "selfsubjectaccessreviews"),
            Some(&body),
        )
        .map_err(Failure::Unreachable)?;
        let v: Value = wire::send_json(&self.client, req, &self.ua(None)).await?;
        Ok(v.pointer("/status/allowed").and_then(Value::as_bool) == Some(true))
    }

    async fn rules_review(
        &self,
        namespace: &str,
    ) -> Result<(Vec<ReviewedRule>, bool, bool), Failure> {
        let body = json!({
            "apiVersion": "authorization.k8s.io/v1",
            "kind": "SelfSubjectRulesReview",
            "spec": {"namespace": namespace},
        });
        let req = wire::json_request(
            http::Method::POST,
            &wire::collection("authorization.k8s.io/v1", None, "selfsubjectrulesreviews"),
            Some(&body),
        )
        .map_err(Failure::Unreachable)?;
        let v: Value = wire::send_json(&self.client, req, &self.ua(None)).await?;
        let strings = |r: &Value, k: &str| -> Vec<String> {
            r.get(k)
                .and_then(Value::as_array)
                .map(|a| {
                    a.iter()
                        .filter_map(|s| s.as_str().map(String::from))
                        .collect()
                })
                .unwrap_or_default()
        };
        let rules = v
            .pointer("/status/resourceRules")
            .and_then(Value::as_array)
            .map(|a| {
                a.iter()
                    .map(|r| ReviewedRule {
                        api_groups: strings(r, "apiGroups"),
                        resources: strings(r, "resources"),
                        verbs: strings(r, "verbs"),
                        resource_names: strings(r, "resourceNames"),
                    })
                    .collect()
            })
            .unwrap_or_default();
        let non_resource_wild = v
            .pointer("/status/nonResourceRules")
            .and_then(Value::as_array)
            .is_some_and(|a| {
                a.iter().any(|r| {
                    strings(r, "verbs").iter().any(|s| s == "*")
                        && strings(r, "nonResourceURLs").iter().any(|s| s == "*")
                })
            });
        let incomplete = v.pointer("/status/incomplete").and_then(Value::as_bool) == Some(true);
        Ok((rules, non_resource_wild, incomplete))
    }

    async fn run_self_check(&self, guard_namespace: &str, allowed: &[String]) -> SelfCheckReport {
        let mut report = SelfCheckReport::default();
        let mut spec = self.expected_rbac.clone();
        spec.guard_namespace = guard_namespace.to_string();
        spec.allowed_namespaces = allowed.iter().cloned().collect();

        // The never-list, cluster-wide and in every namespace Guard knows.
        let mut scopes: Vec<Option<String>> = vec![None, Some(guard_namespace.to_string())];
        scopes.extend(allowed.iter().cloned().map(Some));
        let mut questions = Vec::new();
        for scope in &scopes {
            for q in selfcheck::never_list() {
                // Guard holds `delete pods` in allowed namespaces only with `evict: false`; that is
                // checked by the rules comparison below, not here.
                questions.push((scope.clone(), q));
            }
        }
        let answers: Vec<_> = futures::stream::iter(questions)
            .map(|(scope, q)| async move {
                let r = self.access_review(scope.as_deref(), &q).await;
                (scope, q, r)
            })
            .buffer_unordered(16)
            .collect()
            .await;
        let mut lines: Vec<(String, bool)> = answers
            .into_iter()
            .map(|(scope, q, r)| {
                let place = match &scope {
                    None => "cluster-wide".to_string(),
                    Some(ns) => format!("in {ns}"),
                };
                match r {
                    Ok(true) => (format!("{q} ({place})"), true),
                    Ok(false) => (String::new(), false),
                    Err(f) => (
                        format!("could not ask about {q} ({place}): {}", f.describe()),
                        false,
                    ),
                }
            })
            .filter(|(l, _)| !l.is_empty())
            .collect();
        lines.sort();
        for (line, allowed_now) in lines {
            if allowed_now {
                report.forbidden_allowed.push(line);
            } else {
                report.unexpected.push(line);
            }
        }

        let mut namespaces = vec![guard_namespace.to_string()];
        namespaces.extend(allowed.iter().cloned());
        let mut incomplete_in = Vec::new();
        for ns in &namespaces {
            match self.rules_review(ns).await {
                Ok((rules, wild, incomplete)) => {
                    let (u, m) = selfcheck::compare(&spec, ns, &rules, wild, incomplete);
                    report.unexpected.extend(u);
                    report.missing.extend(m);
                    if incomplete {
                        incomplete_in.push(ns.clone());
                    }
                }
                Err(f) => report.unexpected.push(format!(
                    "could not review the rules in {ns}: {}",
                    f.describe()
                )),
            }
        }

        // Every grant Guard needs, confirmed with an access review (ADM-8). A rules review that an
        // authorizer cannot complete (a webhook) does not list what that authorizer grants, while an
        // access review goes through every authorizer. Asked on every cluster, so that a complete
        // review and the authorizers' answers must agree too.
        let questions: Vec<_> = selfcheck::confirmations(&spec, &namespaces)
            .into_iter()
            .map(|(ns, g)| selfcheck::AccessQuestion::of(ns.as_deref(), &g))
            .collect();
        let answers: Vec<_> = futures::stream::iter(questions)
            .map(|q| async move {
                let r = self.access_review_of(&q).await;
                (q, r)
            })
            .buffer_unordered(16)
            .collect()
            .await;
        let mut denied = Vec::new();
        let mut failed = Vec::new();
        for (q, r) in answers {
            match r {
                Ok(true) => {}
                Ok(false) => denied.push(format!(
                    "{q}: an access review denies it, so Guard does not hold it"
                )),
                Err(f) => failed.push(format!("could not confirm {q}: {}", f.describe())),
            }
        }
        denied.sort();
        failed.sort();
        let confirmed = denied.is_empty() && failed.is_empty();
        report.missing.extend(denied);
        report.unexpected.extend(failed);
        report.warnings = incomplete_in
            .iter()
            .map(|ns| selfcheck::incomplete_warning(ns, confirmed))
            .collect();
        report
    }
}

#[async_trait]
impl Cluster for KubeCluster {
    async fn cluster_uid(&self) -> Result<String, ClusterError> {
        let read = tokio::time::timeout(SNAPSHOT_TIMEOUT, self.read_namespace("kube-system")).await;
        match read {
            Err(_) => Err(ClusterError::Timeout),
            Ok(Err(e)) => Err(ClusterError::Api(e)),
            Ok(Ok(None)) => Err(ClusterError::Api("namespace kube-system not found".into())),
            Ok(Ok(Some(ns))) => Ok(ns.uid),
        }
    }

    async fn snapshot(&self, req: &SnapshotRequest) -> SnapshotResult {
        match tokio::time::timeout(SNAPSHOT_TIMEOUT, self.read_snapshot(req)).await {
            Err(_) => SnapshotResult::Incomplete {
                what: SNAPSHOT_TIMED_OUT.to_string(),
            },
            Ok(Err(what)) => SnapshotResult::Incomplete { what },
            Ok(Ok(snapshot)) => SnapshotResult::Complete { snapshot },
        }
    }

    async fn read_stop(&self, configmap: &str) -> StopRead {
        if !wire::valid_name(configmap) || !wire::valid_namespace(&self.guard_namespace) {
            return StopRead::Unreadable;
        }
        let path = format!(
            "{}/{configmap}",
            wire::collection("v1", Some(&self.guard_namespace), "configmaps")
        );
        match tokio::time::timeout(SNAPSHOT_TIMEOUT, self.get::<ConfigMap>(&path, "configmaps"))
            .await
        {
            Ok(Ok(Some(cm))) if cm.metadata.name.as_deref() == Some(configmap) => StopRead::Present,
            // A 404 counts as absent only with the API server's NotFound naming configmaps.
            Ok(Ok(None)) => StopRead::Absent,
            _ => StopRead::Unreadable,
        }
    }

    async fn execute(&self, mutation: &Mutation, ctx: &ExecCtx) -> ExecResult {
        let deadline = Instant::now() + EXECUTOR_TIMEOUT;
        if let Mutation::TerminateDb { .. } = mutation {
            return match self.run_db(mutation, deadline, true).await {
                Ok(n) => {
                    tracing::info!(action = ?ctx.action_id, terminated = n, "database sessions terminated");
                    ExecResult::Ok { attempts: 1 }
                }
                Err(f) => f.exec_result(),
            };
        }
        self.run(mutation, ctx, deadline).await
    }

    async fn dry_run(&self, mutation: &Mutation, ctx: &ExecCtx) -> DryRunAnswer {
        if let Mutation::TerminateDb { .. } = mutation {
            let deadline = Instant::now() + EXECUTOR_TIMEOUT;
            return match self.run_db(mutation, deadline, false).await {
                Ok(n) => DryRunAnswer {
                    http_status: None,
                    status_reason: None,
                    causes: vec![],
                    would_select: Some(n),
                },
                Err(f) => f.dry_run(),
            };
        }
        let write = match self.build_write(mutation, true) {
            Ok(w) => w,
            Err(ExecResult::Error { status_reason, .. }) => {
                return results::dry_run_failed(status_reason.as_deref().unwrap_or("Rejected"));
            }
            Err(_) => return results::dry_run_failed("Rejected"),
        };
        let sent = tokio::time::timeout(
            EXECUTOR_TIMEOUT,
            wire::send(&self.client, write.request, &self.ua(Some(ctx))),
        )
        .await;
        match sent {
            Err(_) => results::dry_run_failed("Timeout"),
            Ok(Ok((code, _))) => DryRunAnswer {
                http_status: Some(code),
                status_reason: None,
                causes: vec![],
                would_select: None,
            },
            Ok(Err(Failure::Status {
                code,
                reason,
                causes,
                ..
            })) => DryRunAnswer {
                http_status: Some(code),
                status_reason: reason,
                causes,
                would_select: None,
            },
            Ok(Err(Failure::Unreachable(_))) => results::dry_run_failed("Unreachable"),
            Ok(Err(_)) => results::dry_run_failed("Indeterminate"),
        }
    }

    async fn sample(&self, target: &Target) -> Result<Option<HealthSnapshot>, ClusterError> {
        let req = SnapshotRequest {
            target: target.clone(),
            with_history: false,
            gitops: GitopsDetect::default(),
            database: None,
        };
        observe::sample_of(self.snapshot(&req).await)
    }

    async fn sample_database(
        &self,
        mutation: &Mutation,
    ) -> Result<Option<HealthSnapshot>, ClusterError> {
        let Mutation::TerminateDb {
            namespace,
            pod,
            pod_uid,
            db,
            ..
        } = mutation
        else {
            return Err(ClusterError::Api("not a database mutation".into()));
        };
        let deadline = Instant::now() + SNAPSHOT_TIMEOUT;
        let ip = match self.read_db_pod(namespace, pod, deadline).await {
            Err(crate::postgres::DbFailure::PodChanged) => return Ok(None),
            Err(crate::postgres::DbFailure::ConnectTimeout) => return Err(ClusterError::Timeout),
            Err(f) => return Err(ClusterError::Api(f.code().to_string())),
            Ok((uid, _)) if uid != *pod_uid => return Ok(None),
            Ok((_, None)) => return Ok(None),
            Ok((_, Some(ip))) => ip,
        };
        observe::database_sample(&self.measure_db(db, &ip).await, db.saturation_percent).map(Some)
    }

    async fn observe_interrupted(&self, mutation: &Mutation) -> Option<Value> {
        if let Mutation::TerminateDb { .. } = mutation {
            return Some(observe::database_unobservable());
        }
        match observe::target_of(mutation)? {
            ObserveTarget::Workload(t) => Some(self.observe_workload(mutation, t).await),
            ObserveTarget::Pod { namespace, name } => {
                Some(self.observe_pod(mutation, &namespace, &name).await)
            }
            ObserveTarget::Node { name } => {
                let read = tokio::time::timeout(SNAPSHOT_TIMEOUT, self.read_node(&name)).await;
                let node = match read {
                    Err(_) => Err("timed out".to_string()),
                    Ok(r) => r,
                };
                Some(crate::nodes::describe(
                    mutation,
                    node.as_ref().map(Option::as_ref).map_err(Clone::clone),
                ))
            }
        }
    }

    async fn self_check(
        &self,
        guard_namespace: &str,
        allowed_namespaces: &[String],
    ) -> SelfCheckReport {
        match tokio::time::timeout(
            SELF_CHECK_TIMEOUT,
            self.run_self_check(guard_namespace, allowed_namespaces),
        )
        .await
        {
            Ok(r) => r,
            Err(_) => SelfCheckReport {
                unexpected: vec!["the permission self-check timed out".to_string()],
                ..SelfCheckReport::default()
            },
        }
    }

    async fn publish_event(&self, guard_namespace: &str, reason: &str, message: &str) {
        if !wire::valid_namespace(guard_namespace) {
            tracing::warn!("event not published: invalid namespace");
            return;
        }
        let at = now();
        let ts = at.to_rfc3339();
        let reason: String = reason
            .chars()
            .filter(|c| c.is_ascii_alphanumeric())
            .take(128)
            .collect();
        let message: String = message.chars().take(1024).collect();
        let body = json!({
            "apiVersion": "v1",
            "kind": "Event",
            "metadata": {"generateName": "odys-guard.", "namespace": guard_namespace},
            "involvedObject": {
                "apiVersion": "v1",
                "kind": "ConfigMap",
                "namespace": guard_namespace,
                "name": self.expected_rbac.anchor_configmap,
            },
            "reason": reason,
            "message": message,
            "type": "Normal",
            "source": {"component": "odys-guard"},
            "reportingComponent": "odys-guard",
            "reportingInstance": "odys-guard",
            "firstTimestamp": ts,
            "lastTimestamp": ts,
            "count": 1,
        });
        let path = wire::collection("v1", Some(guard_namespace), "events");
        let Ok(req) = wire::json_request(http::Method::POST, &path, Some(&body)) else {
            return;
        };
        let sent = tokio::time::timeout(
            SNAPSHOT_TIMEOUT,
            wire::send(&self.client, req, &self.ua(None)),
        )
        .await;
        match sent {
            Ok(Ok(_)) => {}
            Ok(Err(f)) => tracing::warn!("event not published: {}", f.describe()),
            Err(_) => tracing::warn!("event not published: timed out"),
        }
    }
}

/// terminate_db_connections over the PostgreSQL protocol ([`crate::postgres`]).
impl KubeCluster {
    /// The pod's UID and IP as the API server has them now; `PodChanged` when it is gone.
    async fn read_db_pod(
        &self,
        ns: &str,
        name: &str,
        deadline: Instant,
    ) -> Result<(String, Option<String>), crate::postgres::DbFailure> {
        use crate::postgres::DbFailure;
        if !wire::valid_namespace(ns) || !wire::valid_name(name) {
            return Err(DbFailure::InvalidSelection);
        }
        let path = format!("{}/{name}", wire::collection("v1", Some(ns), "pods"));
        match tokio::time::timeout_at(deadline, self.get::<Pod>(&path, "pods")).await {
            Err(_) => Err(DbFailure::ConnectTimeout),
            Ok(Err(_)) => Err(DbFailure::ConnectFailed),
            Ok(Ok(None)) => Err(DbFailure::PodChanged),
            Ok(Ok(Some(p))) if p.metadata.deletion_timestamp.is_some() => {
                Err(DbFailure::PodChanged)
            }
            Ok(Ok(Some(p))) => Ok((
                p.metadata.uid.unwrap_or_default(),
                p.status.and_then(|s| s.pod_ip),
            )),
        }
    }

    /// Connect to the database at `ip` and authenticate, before `deadline`.
    async fn db_session(
        &self,
        db: &guard_core::policy::Database,
        ip: &str,
        deadline: Instant,
    ) -> Result<crate::postgres::Session, crate::postgres::DbFailure> {
        use crate::postgres::{self, DbFailure};
        let creds = postgres::read_credentials(&self.db_credentials_dir, db)?;
        let port = u16::try_from(db.port).map_err(|_| DbFailure::ConnectFailed)?;
        let ip: std::net::IpAddr = ip.parse().map_err(|_| DbFailure::ConnectFailed)?;
        let addr = std::net::SocketAddr::new(ip, port);
        tokio::time::timeout_at(deadline, postgres::connect(addr, db, &creds))
            .await
            .map_err(|_| DbFailure::ConnectTimeout)?
    }

    /// The measurement a snapshot carries: client backends and `max_connections`, within a part of
    /// the snapshot timeout.
    async fn measure_db(
        &self,
        db: &guard_core::policy::Database,
        ip: &str,
    ) -> guard_core::snapshot::DbRead {
        use guard_core::snapshot::DbRead;
        let deadline = Instant::now() + DB_MEASURE_TIMEOUT;
        let measured = async {
            let session = self.db_session(db, ip, deadline).await?;
            tokio::time::timeout_at(deadline, session.measure())
                .await
                .map_err(|_| crate::postgres::DbFailure::Timeout)?
        };
        match measured.await {
            Ok((connections, max_connections)) => DbRead::Measured {
                connections,
                max_connections,
            },
            Err(f) => DbRead::Unmeasured {
                reason: f.code().to_string(),
            },
        }
    }

    /// Check the pod pins, connect, then terminate the selection (`apply`) or count it (dry run).
    async fn run_db(
        &self,
        m: &Mutation,
        deadline: Instant,
        apply: bool,
    ) -> Result<i64, crate::postgres::DbFailure> {
        use crate::postgres::{DbFailure, Selection};
        let Mutation::TerminateDb {
            namespace,
            pod,
            pod_uid,
            pod_ip,
            db,
            params,
        } = m
        else {
            return Err(DbFailure::InvalidSelection);
        };
        if db.namespace != *namespace || db.pod != *pod {
            return Err(DbFailure::InvalidSelection);
        }
        let selection = Selection::new(db, params).map_err(|_| DbFailure::InvalidSelection)?;
        let (uid, ip) = self.read_db_pod(namespace, pod, deadline).await?;
        if uid != *pod_uid || ip.as_deref() != Some(pod_ip.as_str()) {
            return Err(DbFailure::PodChanged);
        }
        let session = self.db_session(db, pod_ip, deadline).await?;
        let sent = if apply {
            tokio::time::timeout_at(deadline, session.terminate(&selection)).await
        } else {
            tokio::time::timeout_at(deadline, session.count(&selection)).await
        };
        sent.map_err(|_| DbFailure::Timeout)?
    }
}

/// The share of [`SNAPSHOT_TIMEOUT`] a database measurement may take.
const DB_MEASURE_TIMEOUT: Duration = Duration::from_secs(3);

/// The `guard-anchor` ConfigMap; its protocol lives in [`crate::anchor`].
pub use crate::anchor::ConfigMapAnchor;

/// The answer of a TokenReview: whether the token is valid, for whom, and for which audiences.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct TokenReviewAnswer {
    pub authenticated: bool,
    pub username: Option<String>,
    pub audiences: Vec<String>,
}

impl KubeCluster {
    /// Validate an agent's ServiceAccount token with a TokenReview for `audience` (API.md section 2).
    /// Any failure is an error: the caller answers 401.
    pub async fn token_review(
        &self,
        token: &str,
        audience: &str,
    ) -> Result<TokenReviewAnswer, ClusterError> {
        use k8s_openapi::api::authentication::v1::{TokenReview, TokenReviewSpec};
        let review = TokenReview {
            spec: TokenReviewSpec {
                token: token.to_string(),
                audiences: Some(vec![audience.to_string()]),
            },
            ..Default::default()
        };
        let api: kube::Api<TokenReview> = kube::Api::all(self.client.clone());
        let answer = tokio::time::timeout(
            crate::SNAPSHOT_TIMEOUT,
            api.create(&kube::api::PostParams::default(), &review),
        )
        .await
        .map_err(|_| ClusterError::Timeout)?
        .map_err(|e| ClusterError::Api(format!("tokenreview: {e}")))?;
        let status = answer.status.unwrap_or_default();
        Ok(TokenReviewAnswer {
            authenticated: status.authenticated.unwrap_or(false),
            username: status.user.and_then(|u| u.username),
            audiences: status.audiences.unwrap_or_default(),
        })
    }
}
