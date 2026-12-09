//! The cluster objects Guard reads, reduced to the fields it uses, and the pure functions that turn them
//! into the typed facts of `guard_core::snapshot`. The real reader converts API objects into these types;
//! the fake cluster stores them directly. Both therefore build snapshots with the same code.

use guard_core::UnixMillis;
use guard_core::action::TargetKind;
use guard_core::snapshot::{
    GitopsDetect, GitopsOwner, IntOrPercent, OwnerKind, PdbFacts, PodFacts, PodOwner, PodProblems,
    RevisionInfo, RolloutState, WorkloadFacts,
};
use serde_json::Value;
use sha2::{Digest, Sha256};
use std::collections::BTreeMap;

pub const REVISION_ANNOTATION: &str = "deployment.kubernetes.io/revision";
pub const POD_TEMPLATE_HASH: &str = "pod-template-hash";
pub const ARGOCD_TRACKING_ID: &str = "argocd.argoproj.io/tracking-id";
pub const ARGOCD_MANAGER: &str = "argocd-controller";
pub const FLUX_KUSTOMIZE_LABEL: &str = "kustomize.toolkit.fluxcd.io/name";
pub const FLUX_HELM_LABEL: &str = "helm.toolkit.fluxcd.io/name";
pub const FLUX_MANAGER: &str = "kustomize-controller";

/// One `matchExpressions` entry.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum SelectorRequirement {
    In(String, Vec<String>),
    NotIn(String, Vec<String>),
    Exists(String),
    DoesNotExist(String),
}

/// A label selector. An empty selector matches everything (the `policy/v1` and `apps/v1` meaning).
#[derive(Clone, Debug, PartialEq, Eq, Default)]
pub struct Selector {
    pub match_labels: BTreeMap<String, String>,
    pub match_expressions: Vec<SelectorRequirement>,
}

impl Selector {
    pub fn labels(labels: &[(&str, &str)]) -> Self {
        Selector {
            match_labels: labels
                .iter()
                .map(|(k, v)| (k.to_string(), v.to_string()))
                .collect(),
            match_expressions: Vec::new(),
        }
    }

    pub fn matches(&self, labels: &BTreeMap<String, String>) -> bool {
        self.match_labels
            .iter()
            .all(|(k, v)| labels.get(k) == Some(v))
            && self.match_expressions.iter().all(|r| match r {
                SelectorRequirement::In(k, vs) => labels.get(k).is_some_and(|v| vs.contains(v)),
                SelectorRequirement::NotIn(k, vs) => labels.get(k).is_none_or(|v| !vs.contains(v)),
                SelectorRequirement::Exists(k) => labels.contains_key(k),
                SelectorRequirement::DoesNotExist(k) => !labels.contains_key(k),
            })
    }

    /// The `labelSelector` query string form.
    pub fn to_query(&self) -> String {
        let mut parts: Vec<String> = self
            .match_labels
            .iter()
            .map(|(k, v)| format!("{k}={v}"))
            .collect();
        for r in &self.match_expressions {
            parts.push(match r {
                SelectorRequirement::In(k, vs) => format!("{k} in ({})", vs.join(",")),
                SelectorRequirement::NotIn(k, vs) => format!("{k} notin ({})", vs.join(",")),
                SelectorRequirement::Exists(k) => k.clone(),
                SelectorRequirement::DoesNotExist(k) => format!("!{k}"),
            });
        }
        parts.join(",")
    }
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct OwnerRef {
    pub kind: String,
    pub name: String,
    pub uid: String,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct NamespaceObs {
    pub name: String,
    pub uid: String,
    pub terminating: bool,
}

/// The `Progressing` condition of a Deployment.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ProgressingObs {
    pub status: bool,
    pub reason: String,
    pub last_update: Option<UnixMillis>,
}

#[derive(Clone, Debug, PartialEq)]
pub struct DeploymentObs {
    pub namespace: String,
    pub name: String,
    pub uid: String,
    pub generation: i64,
    pub observed_generation: Option<i64>,
    /// `spec.replicas` (default 1).
    pub replicas: i64,
    /// `status.replicas`.
    pub status_replicas: i64,
    pub ready: i64,
    pub updated: i64,
    pub available: i64,
    pub available_condition: Option<bool>,
    pub progressing: Option<ProgressingObs>,
    pub paused: bool,
    pub revision: Option<i64>,
    pub revision_history_limit: Option<i64>,
    pub selector: Selector,
    /// `spec.template` as JSON.
    pub template: Value,
    pub labels: BTreeMap<String, String>,
    pub annotations: BTreeMap<String, String>,
    /// The `manager` of every `managedFields` entry.
    pub managers: Vec<String>,
}

impl DeploymentObs {
    pub fn template_labels(&self) -> BTreeMap<String, String> {
        string_map(self.template.pointer("/metadata/labels"))
    }
    pub fn template_annotations(&self) -> Option<BTreeMap<String, String>> {
        self.template
            .pointer("/metadata/annotations")
            .filter(|v| v.is_object())
            .map(|v| string_map(Some(v)))
    }
}

#[derive(Clone, Debug, PartialEq)]
pub struct ReplicaSetObs {
    pub namespace: String,
    pub name: String,
    pub uid: String,
    pub controller: Option<OwnerRef>,
    pub revision: Option<i64>,
    pub template_hash: Option<String>,
    /// `spec.template` without the `pod-template-hash` label.
    pub template: Value,
    /// Spec and status, used when a pod's owner is a ReplicaSet without a controller.
    pub workload: ReplicaSetWorkload,
}

/// The parts of a ReplicaSet that matter when it is a pod's top-level owner.
#[derive(Clone, Debug, PartialEq, Eq, Default)]
pub struct ReplicaSetWorkload {
    pub selector: Selector,
    pub generation: i64,
    pub observed_generation: Option<i64>,
    /// `spec.replicas` (default 1).
    pub replicas: i64,
    pub status_replicas: i64,
    pub ready: i64,
    pub available: i64,
    pub created_at: Option<UnixMillis>,
}

/// The fields of a StatefulSet or a DaemonSet that both kinds share with a Deployment.
#[derive(Clone, Debug, PartialEq)]
pub struct WorkloadMeta {
    pub namespace: String,
    pub name: String,
    pub uid: String,
    pub generation: i64,
    pub observed_generation: Option<i64>,
    pub selector: Selector,
    /// `spec.template` as JSON.
    pub template: Value,
    pub labels: BTreeMap<String, String>,
    pub annotations: BTreeMap<String, String>,
    /// The `manager` of every `managedFields` entry.
    pub managers: Vec<String>,
}

impl WorkloadMeta {
    pub fn template_labels(&self) -> BTreeMap<String, String> {
        string_map(self.template.pointer("/metadata/labels"))
    }
    pub fn template_annotations(&self) -> Option<BTreeMap<String, String>> {
        self.template
            .pointer("/metadata/annotations")
            .filter(|v| v.is_object())
            .map(|v| string_map(Some(v)))
    }
}

#[derive(Clone, Debug, PartialEq)]
pub struct StatefulSetObs {
    pub meta: WorkloadMeta,
    /// `spec.replicas` (default 1).
    pub replicas: i64,
    /// `status.replicas`: pods created, the condemned ones of a scale down included.
    pub status_replicas: i64,
    pub ready: i64,
    /// `status.updatedReplicas`: pods on the update revision, ready or not.
    pub updated: i64,
    pub available: i64,
    /// `spec.updateStrategy.type` is `OnDelete`.
    pub on_delete: bool,
    /// `spec.updateStrategy.rollingUpdate.partition` (default 0).
    pub partition: i64,
    /// `spec.podManagementPolicy` is `OrderedReady` (the default) rather than `Parallel`.
    pub ordered_ready: bool,
    /// `status.updateRevision`: the ControllerRevision the pods of the current template carry in
    /// [`REVISION_HASH_LABEL`].
    pub update_revision: Option<String>,
}

/// The label a StatefulSet pod carries with the name of its ControllerRevision.
pub const REVISION_HASH_LABEL: &str = "controller-revision-hash";
/// The label a DaemonSet pod carries with the template generation it was created from.
pub const TEMPLATE_GENERATION_LABEL: &str = "pod-template-generation";
/// The DaemonSet annotation with its current template generation (set by the API server).
pub const TEMPLATE_GENERATION_ANNOTATION: &str = "deprecated.daemonset.template.generation";

#[derive(Clone, Debug, PartialEq)]
pub struct DaemonSetObs {
    pub meta: WorkloadMeta,
    /// `status.desiredNumberScheduled`: the nodes that should run a pod.
    pub desired: i64,
    /// `status.numberReady`.
    pub ready: i64,
    /// `status.updatedNumberScheduled`: nodes running a pod of the current template, ready or not.
    pub updated: i64,
    /// `status.numberAvailable`.
    pub available: i64,
    /// `spec.updateStrategy.type` is `OnDelete`.
    pub on_delete: bool,
}

#[derive(Clone, Debug, PartialEq)]
pub struct PodObs {
    pub namespace: String,
    pub name: String,
    pub uid: String,
    pub ip: Option<String>,
    pub labels: BTreeMap<String, String>,
    pub ready: bool,
    pub controller: Option<OwnerRef>,
    pub problems: PodProblems,
    /// `metadata.creationTimestamp`: when the controller last replaced this pod.
    pub created_at: Option<UnixMillis>,
    /// `metadata.deletionTimestamp` is set: the pod is on its way out.
    pub terminating: bool,
}

#[derive(Clone, Debug, PartialEq)]
pub struct PdbObs {
    pub namespace: String,
    pub name: String,
    /// `None`: a null selector, which matches no pod.
    pub selector: Option<Selector>,
    pub min_available: Option<IntOrPercent>,
    pub max_unavailable: Option<IntOrPercent>,
    pub disruptions_allowed: i64,
    pub current_healthy: i64,
    pub desired_healthy: i64,
    pub generation: i64,
    pub observed_generation: Option<i64>,
    pub sync_failed: bool,
}

impl PdbObs {
    pub fn matches(&self, labels: &BTreeMap<String, String>) -> bool {
        self.selector.as_ref().is_some_and(|s| s.matches(labels))
    }
    pub fn facts(&self) -> PdbFacts {
        PdbFacts {
            name: self.name.clone(),
            min_available: self.min_available.clone(),
            max_unavailable: self.max_unavailable.clone(),
            disruptions_allowed: self.disruptions_allowed,
            current_healthy: self.current_healthy,
            desired_healthy: self.desired_healthy,
            generation: self.generation,
            observed_generation: self.observed_generation,
            sync_failed: self.sync_failed,
        }
    }
}

/// An autoscaler's `scaleTargetRef`.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct HpaObs {
    pub namespace: String,
    pub name: String,
    pub target_api_version: String,
    pub target_kind: String,
    pub target_name: String,
}

impl HpaObs {
    fn targets(&self, kind: TargetKind, name: &str) -> bool {
        let group = self
            .target_api_version
            .split_once('/')
            .map(|(g, _)| g)
            .unwrap_or("");
        group == "apps" && self.target_kind == kind.as_str() && self.target_name == name
    }
}

/// Everything read around one workload.
#[derive(Clone, Debug, Default)]
pub struct Surroundings {
    pub replicasets: Vec<ReplicaSetObs>,
    pub pods: Vec<PodObs>,
    pub pdbs: Vec<PdbObs>,
    pub hpas: Vec<HpaObs>,
}

/// Parse an `IntOrString` budget value: an integer or `N%`.
pub fn int_or_percent(v: &Value) -> Result<IntOrPercent, String> {
    match v {
        Value::Number(n) => n
            .as_i64()
            .map(IntOrPercent::Int)
            .ok_or_else(|| "budget value is not an integer".to_string()),
        Value::String(s) => match s.strip_suffix('%') {
            Some(p) => p
                .parse::<i64>()
                .map(IntOrPercent::Percent)
                .map_err(|_| "budget percentage does not parse".to_string()),
            None => s
                .parse::<i64>()
                .map(IntOrPercent::Int)
                .map_err(|_| "budget value does not parse".to_string()),
        },
        _ => Err("budget value has an unexpected type".to_string()),
    }
}

pub fn string_map(v: Option<&Value>) -> BTreeMap<String, String> {
    v.and_then(Value::as_object)
        .map(|m| {
            m.iter()
                .filter_map(|(k, v)| v.as_str().map(|s| (k.clone(), s.to_string())))
                .collect()
        })
        .unwrap_or_default()
}

/// POLICY.md section 14: which tool owns an object, from its markers only.
#[allow(clippy::too_many_arguments)]
pub fn detect_gitops(
    detect: &GitopsDetect,
    group: &str,
    kind: &str,
    namespace: &str,
    name: &str,
    labels: &BTreeMap<String, String>,
    annotations: &BTreeMap<String, String>,
    managers: &[String],
) -> GitopsOwner {
    let flux = detect.flux
        && (labels.contains_key(FLUX_KUSTOMIZE_LABEL)
            || labels.contains_key(FLUX_HELM_LABEL)
            || managers.iter().any(|m| m == FLUX_MANAGER));
    if flux {
        return GitopsOwner::Flux;
    }
    let argocd = detect.argocd
        && (annotations
            .get(ARGOCD_TRACKING_ID)
            .is_some_and(|id| argocd_id_names(id, group, kind, namespace, name))
            || managers.iter().any(|m| m == ARGOCD_MANAGER));
    if argocd {
        return GitopsOwner::Argocd;
    }
    let marker = detect.extra_labels.iter().any(|k| labels.contains_key(k))
        || detect
            .extra_annotations
            .iter()
            .any(|k| annotations.contains_key(k));
    if marker {
        GitopsOwner::Marker
    } else {
        GitopsOwner::None
    }
}

/// Argo CD's annotation tracking id `<app>:<group>/<kind>:<namespace>/<name>`, which counts only when it
/// names the object it sits on.
fn argocd_id_names(id: &str, group: &str, kind: &str, namespace: &str, name: &str) -> bool {
    let want = format!(":{group}/{kind}:{namespace}/{name}");
    id.ends_with(&want) && id.len() > want.len()
}

fn sum_problems(pods: &[&PodObs]) -> PodProblems {
    let mut p = PodProblems::default();
    let mut uids = Vec::with_capacity(pods.len());
    for pod in pods {
        p.crashlooping += pod.problems.crashlooping;
        p.oom_killed_recent += pod.problems.oom_killed_recent;
        p.restarted_recent += pod.problems.restarted_recent;
        p.not_ready_pods += i64::from(!pod.ready);
        // A pod on its way out is left out, so that its disappearance does not move the count.
        if !pod.terminating {
            p.restarts = p.restarts.saturating_add(pod.problems.restarts);
            uids.push(pod.uid.as_str());
        }
    }
    p.pod_set = Some(pod_set(uids));
    p
}

/// A number for a set of pod UIDs: the first 48 bits of the SHA-256 of the sorted UIDs, so it is
/// exact as a JSON number. A replaced pod has a new UID and changes it.
fn pod_set(mut uids: Vec<&str>) -> i64 {
    uids.sort_unstable();
    let mut h = Sha256::new();
    for uid in uids {
        h.update(uid.as_bytes());
        h.update([0]);
    }
    h.finalize()
        .iter()
        .take(6)
        .fold(0, |n, b| (n << 8) | i64::from(*b))
}

pub fn rollout_state(d: &DeploymentObs) -> RolloutState {
    if d.progressing
        .as_ref()
        .is_some_and(|p| p.reason == "ProgressDeadlineExceeded")
    {
        return RolloutState::Stalled;
    }
    let observed = d.observed_generation.is_some_and(|o| o >= d.generation);
    // Every replica is on the new template and no old one is left. Availability then decides only
    // whether the controller still counts the rollout as moving: once it has recorded
    // NewReplicaSetAvailable, pods that crash afterwards make an unhealthy Deployment, not a rollout.
    let finished_by_controller = d
        .progressing
        .as_ref()
        .is_some_and(|p| p.status && p.reason == "NewReplicaSetAvailable");
    if observed
        && d.updated == d.replicas
        && d.status_replicas == d.updated
        && (d.available == d.updated || finished_by_controller)
    {
        RolloutState::Complete
    } else {
        RolloutState::Progressing
    }
}

/// The ReplicaSets the Deployment controls (by controller ownerReference UID).
pub fn owned_replicasets<'a>(
    d: &DeploymentObs,
    rss: &'a [ReplicaSetObs],
) -> Vec<&'a ReplicaSetObs> {
    rss.iter()
        .filter(|rs| {
            rs.namespace == d.namespace
                && rs
                    .controller
                    .as_ref()
                    .is_some_and(|o| o.kind == "Deployment" && o.uid == d.uid)
        })
        .collect()
}

/// The Deployment's facts. `Err` names what is ambiguous; the snapshot is then incomplete.
pub fn deployment_facts(
    d: &DeploymentObs,
    around: &Surroundings,
    with_history: bool,
    gitops: &GitopsDetect,
) -> Result<WorkloadFacts, String> {
    let owned = owned_replicasets(d, &around.replicasets);
    let owned_uids: Vec<&str> = owned.iter().map(|rs| rs.uid.as_str()).collect();
    let pods: Vec<&PodObs> = around
        .pods
        .iter()
        .filter(|p| {
            p.namespace == d.namespace
                && p.controller
                    .as_ref()
                    .is_some_and(|o| o.kind == "ReplicaSet" && owned_uids.contains(&o.uid.as_str()))
        })
        .collect();

    let current = match d.revision {
        Some(rev) => {
            let mut matching = owned.iter().filter(|rs| rs.revision == Some(rev));
            let first = matching.next();
            if matching.next().is_some() {
                return Err(format!(
                    "more than one ReplicaSet of {}/{} has revision {rev}",
                    d.namespace, d.name
                ));
            }
            first.copied()
        }
        None => None,
    };

    let mut history = Vec::new();
    if with_history {
        for rs in &owned {
            let Some(revision) = rs.revision else {
                continue;
            };
            let Some(hash) = rs.template_hash.clone() else {
                return Err(format!("ReplicaSet {} has no pod-template-hash", rs.name));
            };
            history.push(RevisionInfo {
                revision,
                replicaset: rs.name.clone(),
                replicaset_uid: rs.uid.clone(),
                template_hash: hash,
                template: rs.template.clone(),
            });
        }
        history.sort_by_key(|r| r.revision);
        if history.windows(2).any(|w| w[0].revision == w[1].revision) {
            return Err(format!(
                "two ReplicaSets of {}/{} share a revision",
                d.namespace, d.name
            ));
        }
    }

    let template_labels = d.template_labels();
    let pdbs: Vec<PdbFacts> = around
        .pdbs
        .iter()
        .filter(|b| {
            b.namespace == d.namespace
                && (b.matches(&template_labels) || pods.iter().any(|p| b.matches(&p.labels)))
        })
        .map(PdbObs::facts)
        .collect();

    let rollout = rollout_state(d);
    let rollout_completed_at = match (&rollout, &d.progressing) {
        (RolloutState::Complete, Some(p)) if p.status && p.reason == "NewReplicaSetAvailable" => {
            p.last_update
        }
        _ => None,
    };
    let template_annotations = d.template_annotations();

    Ok(WorkloadFacts {
        kind: TargetKind::Deployment,
        namespace: d.namespace.clone(),
        name: d.name.clone(),
        uid: d.uid.clone(),
        generation: d.generation,
        observed_generation: d.observed_generation,
        desired: d.replicas,
        ready: d.ready,
        updated: d.updated,
        available: d.available,
        available_condition: d.available_condition,
        rollout,
        rollout_completed_at,
        paused: d.paused,
        revision: d.revision,
        history,
        revision_history_limit: d.revision_history_limit,
        current_template_hash: current.and_then(|rs| rs.template_hash.clone()),
        template_has_annotations: template_annotations.is_some(),
        restarted_at: template_annotations
            .and_then(|a| a.get(guard_core::mutation::RESTARTED_AT).cloned()),
        problems: sum_problems(&pods),
        hpa: around
            .hpas
            .iter()
            .any(|h| h.namespace == d.namespace && h.targets(TargetKind::Deployment, &d.name)),
        gitops: detect_gitops(
            gitops,
            "apps",
            "Deployment",
            &d.namespace,
            &d.name,
            &d.labels,
            &d.annotations,
            &d.managers,
        ),
        pdbs,
        on_delete: false,
        partition: 0,
        ordered_ready: false,
    })
}

/// The facts of a ReplicaSet that has no controller, as the owner of a pod (for rollout suppression and
/// the blast radius of `delete_pod`). `WorkloadFacts::kind` has no ReplicaSet value, so it says
/// `Deployment`; the owner's real kind is in `PodOwner::Workload`. A ReplicaSet has no rollouts: its
/// "rollout" is complete when every replica is ready and available at the observed generation, and it
/// completed when the ReplicaSet was created.
pub fn replicaset_facts(rs: &ReplicaSetObs, around: &Surroundings) -> WorkloadFacts {
    let w = &rs.workload;
    let pods: Vec<&PodObs> = around
        .pods
        .iter()
        .filter(|p| {
            p.namespace == rs.namespace
                && p.controller
                    .as_ref()
                    .is_some_and(|o| o.kind == "ReplicaSet" && o.uid == rs.uid)
        })
        .collect();
    let template_labels = string_map(rs.template.pointer("/metadata/labels"));
    let observed = w.observed_generation.is_some_and(|o| o >= w.generation);
    let complete = observed
        && w.status_replicas == w.replicas
        && w.ready == w.replicas
        && w.available == w.replicas;
    let annotations = rs
        .template
        .pointer("/metadata/annotations")
        .filter(|v| v.is_object());
    WorkloadFacts {
        kind: TargetKind::Deployment,
        namespace: rs.namespace.clone(),
        name: rs.name.clone(),
        uid: rs.uid.clone(),
        generation: w.generation,
        observed_generation: w.observed_generation,
        desired: w.replicas,
        ready: w.ready,
        updated: w.status_replicas,
        available: w.available,
        available_condition: None,
        rollout: if complete {
            RolloutState::Complete
        } else {
            RolloutState::Progressing
        },
        rollout_completed_at: if complete { w.created_at } else { None },
        paused: false,
        revision: None,
        history: Vec::new(),
        revision_history_limit: None,
        current_template_hash: rs.template_hash.clone(),
        template_has_annotations: annotations.is_some(),
        restarted_at: None,
        problems: sum_problems(&pods),
        hpa: around.hpas.iter().any(|h| {
            h.namespace == rs.namespace && h.target_kind == "ReplicaSet" && h.target_name == rs.name
        }),
        gitops: GitopsOwner::None,
        pdbs: around
            .pdbs
            .iter()
            .filter(|b| {
                b.namespace == rs.namespace
                    && (b.matches(&template_labels) || pods.iter().any(|p| b.matches(&p.labels)))
            })
            .map(PdbObs::facts)
            .collect(),
        on_delete: false,
        partition: 0,
        ordered_ready: false,
    }
}

/// The pods a StatefulSet or DaemonSet controls (by controller ownerReference kind and UID).
fn controlled_pods<'a>(kind: &str, m: &WorkloadMeta, around: &'a Surroundings) -> Vec<&'a PodObs> {
    around
        .pods
        .iter()
        .filter(|p| {
            p.namespace == m.namespace
                && p.controller
                    .as_ref()
                    .is_some_and(|o| o.kind == kind && o.uid == m.uid)
        })
        .collect()
}

/// Rollout state of a StatefulSet or DaemonSet, which have no `Progressing` condition and no deadline
/// (DESIGN.md section 9). Readiness is not part of it, so that a workload whose pods crash after
/// every pod was replaced is unhealthy, not "in progress" forever: the rollout is complete once the
/// controller observed the spec and every pod it would update carries the current template.
/// `OnDelete` rolls nothing by itself and is always complete.
///
/// An update still pending is stalled when a pod the controller waits for crash-loops: one on the
/// update revision (both kinds wait for an updated pod to become ready, without limit), or with
/// OrderedReady any pod (that controller rolls nothing while a pod is not ready). An old-revision pod
/// crash-looping does not stall a Parallel StatefulSet or a DaemonSet: their controllers replace it.
/// A pod whose revision Guard cannot tell does not count as updated.
fn template_rollout(
    pending: bool,
    observed: bool,
    waits_for_any: bool,
    pods: &[&PodObs],
    on_update: impl Fn(&PodObs) -> bool,
) -> RolloutState {
    if !observed {
        RolloutState::Progressing
    } else if !pending {
        RolloutState::Complete
    } else if pods
        .iter()
        .any(|p| p.problems.crashlooping > 0 && (waits_for_any || on_update(p)))
    {
        RolloutState::Stalled
    } else {
        RolloutState::Progressing
    }
}

pub fn statefulset_rollout_state(s: &StatefulSetObs, pods: &[&PodObs]) -> RolloutState {
    let m = &s.meta;
    let to_update = s.replicas.saturating_sub(s.partition.max(0)).max(0);
    let pending = !s.on_delete && (s.updated < to_update || s.status_replicas > s.replicas);
    template_rollout(
        pending,
        m.observed_generation.is_some_and(|o| o >= m.generation),
        s.ordered_ready,
        pods,
        |p| {
            s.update_revision
                .as_ref()
                .is_some_and(|r| p.labels.get(REVISION_HASH_LABEL) == Some(r))
        },
    )
}

pub fn daemonset_rollout_state(d: &DaemonSetObs, pods: &[&PodObs]) -> RolloutState {
    let m = &d.meta;
    let current = m.annotations.get(TEMPLATE_GENERATION_ANNOTATION);
    template_rollout(
        !d.on_delete && d.updated < d.desired,
        m.observed_generation.is_some_and(|o| o >= m.generation),
        false,
        pods,
        |p| current.is_some_and(|g| p.labels.get(TEMPLATE_GENERATION_LABEL) == Some(g)),
    )
}

/// The facts a StatefulSet and a DaemonSet share. `rollout_completed_at` is the creation time of the
/// newest pod, the last thing a rollout does being to replace a pod: neither kind records when a
/// rollout completed. A workload that wants no pod and has none has nothing to settle (the epoch);
/// one that wants pods and has none has an unknown completion time.
fn template_workload_facts(
    kind: TargetKind,
    m: &WorkloadMeta,
    pods: &[&PodObs],
    counts: (i64, i64, i64, i64),
    rollout: RolloutState,
    around: &Surroundings,
    gitops: &GitopsDetect,
) -> WorkloadFacts {
    let (desired, ready, updated, available) = counts;
    let template_labels = m.template_labels();
    let template_annotations = m.template_annotations();
    let rollout_completed_at = match rollout {
        RolloutState::Complete if pods.is_empty() && counts == (0, 0, 0, 0) => Some(UnixMillis(0)),
        RolloutState::Complete => pods.iter().filter_map(|p| p.created_at).max(),
        _ => None,
    };
    WorkloadFacts {
        kind,
        namespace: m.namespace.clone(),
        name: m.name.clone(),
        uid: m.uid.clone(),
        generation: m.generation,
        observed_generation: m.observed_generation,
        desired,
        ready,
        updated,
        available,
        available_condition: None,
        rollout,
        rollout_completed_at,
        paused: false,
        revision: None,
        history: Vec::new(),
        revision_history_limit: None,
        current_template_hash: None,
        template_has_annotations: template_annotations.is_some(),
        restarted_at: template_annotations
            .and_then(|a| a.get(guard_core::mutation::RESTARTED_AT).cloned()),
        problems: sum_problems(pods),
        hpa: around
            .hpas
            .iter()
            .any(|h| h.namespace == m.namespace && h.targets(kind, &m.name)),
        gitops: detect_gitops(
            gitops,
            "apps",
            kind.as_str(),
            &m.namespace,
            &m.name,
            &m.labels,
            &m.annotations,
            &m.managers,
        ),
        pdbs: around
            .pdbs
            .iter()
            .filter(|b| {
                b.namespace == m.namespace
                    && (b.matches(&template_labels) || pods.iter().any(|p| b.matches(&p.labels)))
            })
            .map(PdbObs::facts)
            .collect(),
        on_delete: false,
        partition: 0,
        ordered_ready: false,
    }
}

pub fn statefulset_facts(
    s: &StatefulSetObs,
    around: &Surroundings,
    gitops: &GitopsDetect,
) -> WorkloadFacts {
    let pods = controlled_pods("StatefulSet", &s.meta, around);
    let rollout = statefulset_rollout_state(s, &pods);
    let mut w = template_workload_facts(
        TargetKind::StatefulSet,
        &s.meta,
        &pods,
        (s.replicas, s.ready, s.updated, s.available),
        rollout,
        around,
        gitops,
    );
    w.on_delete = s.on_delete;
    w.partition = s.partition.max(0);
    w.ordered_ready = s.ordered_ready;
    w
}

pub fn daemonset_facts(
    d: &DaemonSetObs,
    around: &Surroundings,
    gitops: &GitopsDetect,
) -> WorkloadFacts {
    let pods = controlled_pods("DaemonSet", &d.meta, around);
    let rollout = daemonset_rollout_state(d, &pods);
    let mut w = template_workload_facts(
        TargetKind::DaemonSet,
        &d.meta,
        &pods,
        (d.desired, d.ready, d.updated, d.available),
        rollout,
        around,
        gitops,
    );
    w.on_delete = d.on_delete;
    w
}

/// How a pod is owned, as far as the reader could resolve it.
#[derive(Clone, Debug, PartialEq)]
pub enum ResolvedOwner {
    /// Through a ReplicaSet to a Deployment.
    Deployment(Box<DeploymentObs>),
    /// A ReplicaSet without a controller of its own.
    BareReplicaSet(Box<ReplicaSetObs>),
    StatefulSet(Box<StatefulSetObs>),
    DaemonSet(Box<DaemonSetObs>),
    Unmanaged,
}

/// Resolve a pod's controller chain. `Err` for references that point at nothing or through an
/// unsupported kind, so that the snapshot is incomplete rather than a guess.
pub fn resolve_owner<'a>(
    pod: &PodObs,
    replicasets: &'a [ReplicaSetObs],
) -> Result<OwnerStep<'a>, String> {
    let Some(ctrl) = &pod.controller else {
        return Ok(OwnerStep::Unmanaged);
    };
    match ctrl.kind.as_str() {
        "ReplicaSet" => {
            let rs = replicasets
                .iter()
                .find(|rs| rs.namespace == pod.namespace && rs.uid == ctrl.uid)
                .ok_or_else(|| {
                    format!("the ReplicaSet that owns pod {} was not found", pod.name)
                })?;
            match &rs.controller {
                None => Ok(OwnerStep::BareReplicaSet(rs)),
                Some(o) if o.kind == "Deployment" => Ok(OwnerStep::Deployment {
                    name: o.name.clone(),
                    uid: o.uid.clone(),
                }),
                Some(o) => Err(format!(
                    "ReplicaSet {} is controlled by an unsupported kind {}",
                    rs.name, o.kind
                )),
            }
        }
        "StatefulSet" => Ok(OwnerStep::StatefulSet {
            name: ctrl.name.clone(),
            uid: ctrl.uid.clone(),
        }),
        "DaemonSet" => Ok(OwnerStep::DaemonSet {
            name: ctrl.name.clone(),
            uid: ctrl.uid.clone(),
        }),
        _ => Ok(OwnerStep::Unmanaged),
    }
}

/// The first step of a pod's owner chain; a Deployment, StatefulSet or DaemonSet still has to be read
/// by name, and must carry the UID the reference names.
#[derive(Debug)]
pub enum OwnerStep<'a> {
    Deployment { name: String, uid: String },
    StatefulSet { name: String, uid: String },
    DaemonSet { name: String, uid: String },
    BareReplicaSet(&'a ReplicaSetObs),
    Unmanaged,
}

pub fn pod_facts(
    pod: &PodObs,
    owner: &ResolvedOwner,
    owner_around: Option<&Surroundings>,
    pdbs: &[PdbObs],
    gitops: &GitopsDetect,
) -> Result<PodFacts, String> {
    let (owner_ref, owner_facts) = match owner {
        ResolvedOwner::Deployment(d) => {
            let empty = Surroundings::default();
            let facts = deployment_facts(d, owner_around.unwrap_or(&empty), false, gitops)?;
            (
                PodOwner::Workload {
                    kind: OwnerKind::Deployment,
                    name: d.name.clone(),
                    uid: d.uid.clone(),
                },
                Some(Box::new(facts)),
            )
        }
        ResolvedOwner::BareReplicaSet(rs) => {
            let empty = Surroundings::default();
            let facts = replicaset_facts(rs, owner_around.unwrap_or(&empty));
            (
                PodOwner::Workload {
                    kind: OwnerKind::ReplicaSet,
                    name: rs.name.clone(),
                    uid: rs.uid.clone(),
                },
                Some(Box::new(facts)),
            )
        }
        ResolvedOwner::StatefulSet(st) => {
            let empty = Surroundings::default();
            let facts = statefulset_facts(st, owner_around.unwrap_or(&empty), gitops);
            (
                PodOwner::Workload {
                    kind: OwnerKind::StatefulSet,
                    name: st.meta.name.clone(),
                    uid: st.meta.uid.clone(),
                },
                Some(Box::new(facts)),
            )
        }
        ResolvedOwner::DaemonSet(ds) => {
            let empty = Surroundings::default();
            let facts = daemonset_facts(ds, owner_around.unwrap_or(&empty), gitops);
            (
                PodOwner::Workload {
                    kind: OwnerKind::DaemonSet,
                    name: ds.meta.name.clone(),
                    uid: ds.meta.uid.clone(),
                },
                Some(Box::new(facts)),
            )
        }
        ResolvedOwner::Unmanaged => (PodOwner::Unmanaged, None),
    };
    Ok(PodFacts {
        namespace: pod.namespace.clone(),
        name: pod.name.clone(),
        uid: pod.uid.clone(),
        ip: pod.ip.clone(),
        ready: pod.ready,
        problems: sum_problems(&[pod]),
        owner: owner_ref,
        owner_facts,
        pdbs: pdbs
            .iter()
            .filter(|b| b.namespace == pod.namespace && b.matches(&pod.labels))
            .map(PdbObs::facts)
            .collect(),
        db: None,
    })
}

/// Strip the `pod-template-hash` label from a pod template.
pub fn strip_template_hash(mut template: Value) -> Value {
    if let Some(labels) = template
        .pointer_mut("/metadata/labels")
        .and_then(Value::as_object_mut)
    {
        labels.remove(POD_TEMPLATE_HASH);
    }
    template
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn labels(pairs: &[(&str, &str)]) -> BTreeMap<String, String> {
        pairs
            .iter()
            .map(|(k, v)| (k.to_string(), v.to_string()))
            .collect()
    }

    /// The controller finished the rollout (every replica updated, no old ones, Progressing True with
    /// NewReplicaSetAvailable) but the pods crash: that is a stable, unhealthy Deployment, not a rollout
    /// in progress. Restarting it is the main use of `restart`.
    #[test]
    fn finished_rollout_with_crashing_pods_is_complete() {
        let mut st = crate::fake::FakeState::default();
        st.add_namespace("shop");
        st.add_deployment("shop", "web", 1);
        let mut d = st.deployment("shop", "web").cloned().unwrap();
        d.available = 0;
        d.ready = 0;
        d.progressing = Some(ProgressingObs {
            status: true,
            reason: "NewReplicaSetAvailable".into(),
            last_update: None,
        });
        assert_eq!(rollout_state(&d), RolloutState::Complete);
        // Still updating replicas: in progress.
        d.progressing = Some(ProgressingObs {
            status: true,
            reason: "ReplicaSetUpdated".into(),
            last_update: None,
        });
        assert_eq!(rollout_state(&d), RolloutState::Progressing);
        // Old replicas still around: in progress whatever the condition says.
        d.progressing = Some(ProgressingObs {
            status: true,
            reason: "NewReplicaSetAvailable".into(),
            last_update: None,
        });
        d.status_replicas = d.updated + 1;
        assert_eq!(rollout_state(&d), RolloutState::Progressing);
    }

    #[test]
    fn selector_semantics() {
        let l = labels(&[("app", "web"), ("tier", "front")]);
        assert!(Selector::default().matches(&l));
        assert!(Selector::labels(&[("app", "web")]).matches(&l));
        assert!(!Selector::labels(&[("app", "db")]).matches(&l));
        let s = Selector {
            match_labels: BTreeMap::new(),
            match_expressions: vec![
                SelectorRequirement::In("tier".into(), vec!["front".into(), "x".into()]),
                SelectorRequirement::NotIn("app".into(), vec!["db".into()]),
                SelectorRequirement::Exists("app".into()),
                SelectorRequirement::DoesNotExist("canary".into()),
            ],
        };
        assert!(s.matches(&l));
        assert_eq!(s.to_query(), "tier in (front,x),app notin (db),app,!canary");
    }

    #[test]
    fn budget_values() {
        assert_eq!(int_or_percent(&json!(2)), Ok(IntOrPercent::Int(2)));
        assert_eq!(int_or_percent(&json!("50%")), Ok(IntOrPercent::Percent(50)));
        assert_eq!(int_or_percent(&json!("3")), Ok(IntOrPercent::Int(3)));
        assert!(int_or_percent(&json!("half")).is_err());
        assert!(int_or_percent(&json!(true)).is_err());
    }

    #[test]
    fn gitops_markers() {
        let all = GitopsDetect {
            argocd: true,
            flux: true,
            extra_labels: vec!["app.kubernetes.io/instance".into()],
            extra_annotations: vec![],
        };
        let none = BTreeMap::new();
        let det = |l: &BTreeMap<String, String>, a: &BTreeMap<String, String>, m: &[String]| {
            detect_gitops(&all, "apps", "Deployment", "shop", "web", l, a, m)
        };
        assert_eq!(det(&none, &none, &[]), GitopsOwner::None);
        let own = labels(&[(ARGOCD_TRACKING_ID, "shop-app:apps/Deployment:shop/web")]);
        assert_eq!(det(&none, &own, &[]), GitopsOwner::Argocd);
        // A copied tracking id naming another object does not count.
        let copied = labels(&[(ARGOCD_TRACKING_ID, "shop-app:apps/Deployment:shop/api")]);
        assert_eq!(det(&none, &copied, &[]), GitopsOwner::None);
        assert_eq!(
            det(&none, &none, &["argocd-controller".to_string()]),
            GitopsOwner::Argocd
        );
        assert_eq!(
            det(&labels(&[(FLUX_HELM_LABEL, "web")]), &none, &[]),
            GitopsOwner::Flux
        );
        assert_eq!(
            det(&none, &none, &["kustomize-controller".to_string()]),
            GitopsOwner::Flux
        );
        assert_eq!(
            det(
                &labels(&[("app.kubernetes.io/instance", "web")]),
                &none,
                &[]
            ),
            GitopsOwner::Marker
        );
        // Detection off for a tool: its signals do not count.
        let off = GitopsDetect::default();
        assert_eq!(
            detect_gitops(
                &off,
                "apps",
                "Deployment",
                "shop",
                "web",
                &labels(&[(FLUX_HELM_LABEL, "web")]),
                &own,
                &[]
            ),
            GitopsOwner::None
        );
    }

    #[test]
    fn strip_hash() {
        let t = json!({"metadata": {"labels": {"app": "web", "pod-template-hash": "abc"}}});
        assert_eq!(
            strip_template_hash(t),
            json!({"metadata": {"labels": {"app": "web"}}})
        );
    }
}
