//! API objects to the reduced model types. A field Guard needs that is missing or does not parse is an
//! error (the snapshot is then incomplete), never a default that could look healthy.

use crate::model::{
    self, DaemonSetObs, DeploymentObs, HpaObs, NamespaceObs, OwnerRef, PdbObs, PodObs,
    ProgressingObs, ReplicaSetObs, Selector, SelectorRequirement, StatefulSetObs, WorkloadMeta,
};
use guard_core::UnixMillis;
use guard_core::snapshot::PodProblems;
use k8s_openapi::api::apps::v1::{DaemonSet, Deployment, ReplicaSet, StatefulSet};
use k8s_openapi::api::autoscaling::v2::HorizontalPodAutoscaler;
use k8s_openapi::api::core::v1::{ContainerStatus, Namespace, Pod};
use k8s_openapi::api::policy::v1::PodDisruptionBudget;
use k8s_openapi::apimachinery::pkg::apis::meta::v1::{LabelSelector, ObjectMeta, Time};
use k8s_openapi::apimachinery::pkg::util::intstr::IntOrString;

/// The window for "recently" restarted or OOM-killed containers (DESIGN.md section 9).
pub const RECENT_MS: i64 = 10 * 60 * 1000;

fn millis(t: &Time) -> UnixMillis {
    UnixMillis(t.0.as_millisecond())
}

fn required<'a>(v: Option<&'a String>, what: &str, name: &str) -> Result<&'a String, String> {
    v.filter(|s| !s.is_empty())
        .ok_or_else(|| format!("{what} of {name} is missing"))
}

fn controller(meta: &ObjectMeta) -> Option<OwnerRef> {
    meta.owner_references
        .as_ref()?
        .iter()
        .find(|o| o.controller == Some(true))
        .map(|o| OwnerRef {
            kind: o.kind.clone(),
            name: o.name.clone(),
            uid: o.uid.clone(),
        })
}

pub fn selector(s: &LabelSelector) -> Result<Selector, String> {
    let mut out = Selector {
        match_labels: s.match_labels.clone().unwrap_or_default(),
        match_expressions: Vec::new(),
    };
    for e in s.match_expressions.iter().flatten() {
        let values = e.values.clone().unwrap_or_default();
        out.match_expressions.push(match e.operator.as_str() {
            "In" => SelectorRequirement::In(e.key.clone(), values),
            "NotIn" => SelectorRequirement::NotIn(e.key.clone(), values),
            "Exists" => SelectorRequirement::Exists(e.key.clone()),
            "DoesNotExist" => SelectorRequirement::DoesNotExist(e.key.clone()),
            other => return Err(format!("unknown selector operator {other}")),
        });
    }
    Ok(out)
}

fn revision(meta: &ObjectMeta, name: &str) -> Result<Option<i64>, String> {
    match meta
        .annotations
        .as_ref()
        .and_then(|a| a.get(model::REVISION_ANNOTATION))
    {
        None => Ok(None),
        Some(v) => v
            .parse::<i64>()
            .map(Some)
            .map_err(|_| format!("revision annotation of {name} does not parse")),
    }
}

pub fn namespace(ns: &Namespace) -> Result<NamespaceObs, String> {
    let name = ns.metadata.name.clone().unwrap_or_default();
    Ok(NamespaceObs {
        uid: required(ns.metadata.uid.as_ref(), "uid", &name)?.clone(),
        terminating: ns.metadata.deletion_timestamp.is_some()
            || ns.status.as_ref().and_then(|s| s.phase.as_deref()) == Some("Terminating"),
        name,
    })
}

pub fn deployment(d: &Deployment) -> Result<DeploymentObs, String> {
    let name = d.metadata.name.clone().unwrap_or_default();
    let namespace = required(d.metadata.namespace.as_ref(), "namespace", &name)?.clone();
    let uid = required(d.metadata.uid.as_ref(), "uid", &name)?.clone();
    let generation = d
        .metadata
        .generation
        .ok_or_else(|| format!("generation of {name} is missing"))?;
    let spec = &d.spec;
    let status = d.status.clone().unwrap_or_default();
    let conditions = status.conditions.clone().unwrap_or_default();
    let condition = |t: &str| {
        conditions
            .iter()
            .find(|c| c.type_.as_deref() == Some(t))
            .cloned()
    };
    // A Deployment always has the `Available` condition once the controller has seen it; absent or
    // not `True` counts as not available.
    let available_condition =
        Some(condition("Available").is_some_and(|c| c.status.as_deref() == Some("True")));
    let progressing = condition("Progressing").map(|c| ProgressingObs {
        status: c.status.as_deref() == Some("True"),
        reason: c.reason.clone().unwrap_or_default(),
        last_update: c
            .last_update_time
            .as_ref()
            .or(c.last_transition_time.as_ref())
            .map(millis),
    });
    Ok(DeploymentObs {
        namespace,
        name: name.clone(),
        uid,
        generation,
        observed_generation: status.observed_generation,
        replicas: i64::from(spec.replicas.unwrap_or(1)),
        status_replicas: i64::from(status.replicas.unwrap_or(0)),
        ready: i64::from(status.ready_replicas.unwrap_or(0)),
        updated: i64::from(status.updated_replicas.unwrap_or(0)),
        available: i64::from(status.available_replicas.unwrap_or(0)),
        available_condition,
        progressing,
        paused: spec.paused.unwrap_or(false),
        revision: revision(&d.metadata, &name)?,
        revision_history_limit: spec.revision_history_limit.map(i64::from),
        selector: selector(&spec.selector)?,
        template: serde_json::to_value(&spec.template).map_err(|e| e.to_string())?,
        labels: d.metadata.labels.clone().unwrap_or_default(),
        annotations: d.metadata.annotations.clone().unwrap_or_default(),
        managers: d
            .metadata
            .managed_fields
            .iter()
            .flatten()
            .filter_map(|m| m.manager.clone())
            .collect(),
    })
}

/// What a StatefulSet and a DaemonSet share. `template` is the object's `spec.template`.
fn workload_meta(
    meta: &ObjectMeta,
    selector_of: &LabelSelector,
    template: &k8s_openapi::api::core::v1::PodTemplateSpec,
    observed_generation: Option<i64>,
) -> Result<WorkloadMeta, String> {
    let name = meta.name.clone().unwrap_or_default();
    Ok(WorkloadMeta {
        namespace: required(meta.namespace.as_ref(), "namespace", &name)?.clone(),
        uid: required(meta.uid.as_ref(), "uid", &name)?.clone(),
        generation: meta
            .generation
            .ok_or_else(|| format!("generation of {name} is missing"))?,
        observed_generation,
        selector: selector(selector_of)?,
        template: serde_json::to_value(template).map_err(|e| e.to_string())?,
        labels: meta.labels.clone().unwrap_or_default(),
        annotations: meta.annotations.clone().unwrap_or_default(),
        managers: meta
            .managed_fields
            .iter()
            .flatten()
            .filter_map(|m| m.manager.clone())
            .collect(),
        name,
    })
}

/// An update strategy type Guard knows: `RollingUpdate` (the default when absent) or `OnDelete`.
/// Anything else is an error: Guard cannot tell whether a template change would roll.
fn on_delete(t: Option<&str>, name: &str) -> Result<bool, String> {
    match t {
        None | Some("RollingUpdate") => Ok(false),
        Some("OnDelete") => Ok(true),
        Some(_) => Err(format!("update strategy of {name} is not known")),
    }
}

pub fn statefulset(st: &StatefulSet) -> Result<StatefulSetObs, String> {
    let name = st.metadata.name.clone().unwrap_or_default();
    let spec = &st.spec;
    let status = st.status.clone().unwrap_or_default();
    let strategy = spec.update_strategy.as_ref();
    let partition = strategy
        .and_then(|u| u.rolling_update.as_ref())
        .and_then(|r| r.partition)
        .unwrap_or(0);
    let ordered_ready = match spec.pod_management_policy.as_deref() {
        None | Some("OrderedReady") => true,
        Some("Parallel") => false,
        Some(_) => return Err(format!("pod management policy of {name} is not known")),
    };
    Ok(StatefulSetObs {
        meta: workload_meta(
            &st.metadata,
            &spec.selector,
            &spec.template,
            status.observed_generation,
        )?,
        replicas: i64::from(spec.replicas.unwrap_or(1)),
        status_replicas: i64::from(status.replicas),
        ready: i64::from(status.ready_replicas.unwrap_or(0)),
        updated: i64::from(status.updated_replicas.unwrap_or(0)),
        available: i64::from(status.available_replicas.unwrap_or(0)),
        on_delete: on_delete(strategy.and_then(|u| u.type_.as_deref()), &name)?,
        partition: i64::from(partition),
        ordered_ready,
        update_revision: status.update_revision.clone(),
    })
}

pub fn daemonset(ds: &DaemonSet) -> Result<DaemonSetObs, String> {
    let name = ds.metadata.name.clone().unwrap_or_default();
    let spec = &ds.spec;
    let status = ds.status.clone().unwrap_or_default();
    Ok(DaemonSetObs {
        meta: workload_meta(
            &ds.metadata,
            &spec.selector,
            &spec.template,
            status.observed_generation,
        )?,
        desired: i64::from(status.desired_number_scheduled),
        ready: i64::from(status.number_ready),
        updated: i64::from(status.updated_number_scheduled.unwrap_or(0)),
        available: i64::from(status.number_available.unwrap_or(0)),
        on_delete: on_delete(
            spec.update_strategy
                .as_ref()
                .and_then(|u| u.type_.as_deref()),
            &name,
        )?,
    })
}

/// A ReplicaSet read as raw JSON: the facts through the typed struct, the pod template verbatim (a
/// rollback writes it back, so no field the API server knows may be lost on the way).
pub fn replicaset_raw(v: &serde_json::Value) -> Result<ReplicaSetObs, String> {
    let rs: ReplicaSet =
        serde_json::from_value(v.clone()).map_err(|e| format!("replicaset: {e}"))?;
    let mut obs = replicaset(&rs)?;
    obs.template = model::strip_template_hash(
        v.pointer("/spec/template")
            .cloned()
            .unwrap_or(serde_json::Value::Null),
    );
    Ok(obs)
}

pub fn replicaset(rs: &ReplicaSet) -> Result<ReplicaSetObs, String> {
    let name = rs.metadata.name.clone().unwrap_or_default();
    let template = rs
        .spec
        .template
        .as_ref()
        .map(serde_json::to_value)
        .transpose()
        .map_err(|e| e.to_string())?
        .unwrap_or(serde_json::Value::Null);
    Ok(ReplicaSetObs {
        namespace: required(rs.metadata.namespace.as_ref(), "namespace", &name)?.clone(),
        uid: required(rs.metadata.uid.as_ref(), "uid", &name)?.clone(),
        controller: controller(&rs.metadata),
        revision: revision(&rs.metadata, &name)?,
        template_hash: rs
            .metadata
            .labels
            .as_ref()
            .and_then(|l| l.get(model::POD_TEMPLATE_HASH))
            .cloned(),
        template: model::strip_template_hash(template),
        workload: model::ReplicaSetWorkload {
            selector: selector(&rs.spec.selector)?,
            generation: rs
                .metadata
                .generation
                .ok_or_else(|| format!("generation of {name} is missing"))?,
            observed_generation: rs.status.as_ref().and_then(|s| s.observed_generation),
            replicas: i64::from(rs.spec.replicas.unwrap_or(1)),
            status_replicas: i64::from(rs.status.as_ref().map(|s| s.replicas).unwrap_or(0)),
            ready: i64::from(
                rs.status
                    .as_ref()
                    .and_then(|s| s.ready_replicas)
                    .unwrap_or(0),
            ),
            available: i64::from(
                rs.status
                    .as_ref()
                    .and_then(|s| s.available_replicas)
                    .unwrap_or(0),
            ),
            created_at: rs.metadata.creation_timestamp.as_ref().map(millis),
        },
        name,
    })
}

fn recent(t: Option<&Time>, now: UnixMillis) -> bool {
    t.is_some_and(|t| now.0.saturating_sub(millis(t).0) <= RECENT_MS)
}

/// Container problems of one pod at `now`.
pub fn pod_problems(statuses: &[ContainerStatus], now: UnixMillis) -> PodProblems {
    let mut p = PodProblems::default();
    for cs in statuses {
        let state = cs.state.as_ref();
        let last = cs.last_state.as_ref().and_then(|s| s.terminated.as_ref());
        let backoff = state
            .and_then(|s| s.waiting.as_ref())
            .and_then(|w| w.reason.as_deref())
            == Some("CrashLoopBackOff");
        // Between back-offs the container is terminated or briefly running again: it is crash-looping
        // when it has restarted at least twice and its latest exit was a recent failure.
        let failed_recently = |t: &k8s_openapi::api::core::v1::ContainerStateTerminated| {
            t.exit_code != 0 && recent(t.finished_at.as_ref(), now)
        };
        let failing = cs.restart_count >= 2
            && (state
                .and_then(|s| s.terminated.as_ref())
                .is_some_and(failed_recently)
                || (state.and_then(|s| s.terminated.as_ref()).is_none()
                    && last.is_some_and(failed_recently)));
        if backoff || failing {
            p.crashlooping += 1;
        }
        let oom_now = state.and_then(|s| s.terminated.as_ref()).is_some_and(|t| {
            t.reason.as_deref() == Some("OOMKilled") && recent(t.finished_at.as_ref(), now)
        });
        let oom_last = last.is_some_and(|t| {
            t.reason.as_deref() == Some("OOMKilled") && recent(t.finished_at.as_ref(), now)
        });
        if oom_now || oom_last {
            p.oom_killed_recent += 1;
        }
        let started_recently = state
            .and_then(|s| s.running.as_ref())
            .is_some_and(|r| recent(r.started_at.as_ref(), now));
        let terminated_recently = last.is_some_and(|t| recent(t.finished_at.as_ref(), now));
        if cs.restart_count > 0 && (started_recently || terminated_recently) {
            p.restarted_recent += 1;
        }
        p.restarts = p
            .restarts
            .saturating_add(i64::from(cs.restart_count.max(0)));
    }
    p
}

pub fn pod(pod: &Pod, now: UnixMillis) -> Result<PodObs, String> {
    let name = pod.metadata.name.clone().unwrap_or_default();
    let status = pod.status.clone().unwrap_or_default();
    let ready = status
        .conditions
        .iter()
        .flatten()
        .any(|c| c.type_ == "Ready" && c.status == "True");
    let mut statuses = status.container_statuses.clone().unwrap_or_default();
    statuses.extend(status.init_container_statuses.clone().unwrap_or_default());
    Ok(PodObs {
        namespace: required(pod.metadata.namespace.as_ref(), "namespace", &name)?.clone(),
        uid: required(pod.metadata.uid.as_ref(), "uid", &name)?.clone(),
        ip: status.pod_ip.clone().filter(|s| !s.is_empty()),
        labels: pod.metadata.labels.clone().unwrap_or_default(),
        ready,
        controller: controller(&pod.metadata),
        problems: pod_problems(&statuses, now),
        created_at: pod.metadata.creation_timestamp.as_ref().map(millis),
        terminating: pod.metadata.deletion_timestamp.is_some(),
        name,
    })
}

fn budget(v: Option<&IntOrString>) -> Result<Option<guard_core::snapshot::IntOrPercent>, String> {
    v.map(|v| match v {
        IntOrString::Int(i) => Ok(guard_core::snapshot::IntOrPercent::Int(i64::from(*i))),
        IntOrString::String(s) => model::int_or_percent(&serde_json::Value::String(s.clone())),
    })
    .transpose()
}

pub fn pdb(b: &PodDisruptionBudget) -> Result<PdbObs, String> {
    let name = b.metadata.name.clone().unwrap_or_default();
    let spec = b.spec.clone().unwrap_or_default();
    let status = b.status.clone().unwrap_or_default();
    let sync_failed =
        status.conditions.iter().flatten().any(|c| {
            c.type_ == "DisruptionAllowed" && c.status == "False" && c.reason == "SyncFailed"
        });
    Ok(PdbObs {
        namespace: required(b.metadata.namespace.as_ref(), "namespace", &name)?.clone(),
        selector: spec.selector.as_ref().map(selector).transpose()?,
        min_available: budget(spec.min_available.as_ref())?,
        max_unavailable: budget(spec.max_unavailable.as_ref())?,
        disruptions_allowed: i64::from(status.disruptions_allowed.unwrap_or(0)),
        current_healthy: i64::from(status.current_healthy.unwrap_or(0)),
        desired_healthy: i64::from(status.desired_healthy.unwrap_or(0)),
        generation: b
            .metadata
            .generation
            .ok_or_else(|| format!("generation of budget {name} is missing"))?,
        observed_generation: status.observed_generation,
        sync_failed,
        name,
    })
}

pub fn hpa(h: &HorizontalPodAutoscaler) -> Result<HpaObs, String> {
    let name = h.metadata.name.clone().unwrap_or_default();
    let target = h.spec.scale_target_ref.clone();
    Ok(HpaObs {
        namespace: required(h.metadata.namespace.as_ref(), "namespace", &name)?.clone(),
        target_api_version: target.api_version.unwrap_or_default(),
        target_kind: target.kind,
        target_name: target.name,
        name,
    })
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn a_replicaset_template_keeps_fields_this_build_does_not_know() {
        let v = json!({
            "metadata": {
                "name": "web-7c9", "namespace": "shop", "uid": "rs-1", "generation": 1,
                "labels": {"pod-template-hash": "7c9"},
                "annotations": {"deployment.kubernetes.io/revision": "2"}
            },
            "spec": {
                "replicas": 1,
                "selector": {"matchLabels": {"app": "web"}},
                "template": {
                    "metadata": {"labels": {"app": "web", "pod-template-hash": "7c9"}},
                    "spec": {
                        "containers": [{"name": "web", "image": "web:2", "futureField": {"x": 1}}],
                        "futurePodField": true
                    }
                }
            }
        });
        let obs = replicaset_raw(&v).unwrap();
        assert_eq!(obs.template["spec"]["futurePodField"], json!(true));
        assert_eq!(
            obs.template["spec"]["containers"][0]["futureField"],
            json!({"x": 1})
        );
        assert!(
            obs.template["metadata"]["labels"]
                .get("pod-template-hash")
                .is_none()
        );
    }

    fn status(v: serde_json::Value) -> ContainerStatus {
        serde_json::from_value(v).unwrap()
    }

    #[test]
    fn container_problems() {
        let now = UnixMillis::parse_rfc3339("2026-12-08T10:00:00Z").unwrap();
        let base =
            json!({"name": "c", "image": "i", "imageID": "", "ready": false, "restartCount": 3});
        let mut crash = base.clone();
        crash["state"] = json!({"waiting": {"reason": "CrashLoopBackOff"}});
        crash["lastState"] = json!({"terminated": {"exitCode": 137, "reason": "OOMKilled",
            "finishedAt": "2026-12-08T09:58:00Z"}});
        let mut old = base.clone();
        old["state"] = json!({"running": {"startedAt": "2026-12-08T08:00:00Z"}});
        old["lastState"] = json!({"terminated": {"exitCode": 1, "reason": "Error",
            "finishedAt": "2026-12-08T07:59:00Z"}});
        let mut fresh = base.clone();
        fresh["state"] = json!({"running": {"startedAt": "2026-12-08T09:55:00Z"}});
        let mut pull = base;
        pull["restartCount"] = json!(0);
        pull["state"] = json!({"waiting": {"reason": "ImagePullBackOff"}});
        let p = pod_problems(
            &[status(crash), status(old), status(fresh), status(pull)],
            now,
        );
        assert_eq!(p.crashlooping, 1);
        assert_eq!(p.oom_killed_recent, 1);
        assert_eq!(p.restarted_recent, 2);
    }

    /// The restart count of a pod is the sum over its containers, whatever state they are in now:
    /// a container that crashed and is running and ready again still shows in it.
    #[test]
    fn restart_counts_add_up() {
        let now = UnixMillis::parse_rfc3339("2026-12-08T10:00:00Z").unwrap();
        let running = |restarts: i64| {
            status(
                json!({"name": "c", "image": "i", "imageID": "", "ready": true,
                "restartCount": restarts,
                "state": {"running": {"startedAt": "2026-12-08T09:59:58Z"}}}),
            )
        };
        assert_eq!(pod_problems(&[running(0)], now).restarts, 0);
        assert_eq!(pod_problems(&[running(1), running(4)], now).restarts, 5);
    }

    #[test]
    fn a_pod_being_deleted_is_terminating() {
        let now = UnixMillis::parse_rfc3339("2026-12-08T10:00:00Z").unwrap();
        let mut v = json!({"metadata": {"name": "p", "namespace": "shop", "uid": "u1"}});
        let p: Pod = serde_json::from_value(v.clone()).unwrap();
        assert!(!pod(&p, now).unwrap().terminating);
        v["metadata"]["deletionTimestamp"] = json!("2026-12-08T09:59:58Z");
        let p: Pod = serde_json::from_value(v).unwrap();
        assert!(pod(&p, now).unwrap().terminating);
    }

    /// Between back-offs a crash-looping container shows as terminated (kubectl: `Error`) or briefly
    /// running; it is crash-looping all the same when it keeps failing.
    #[test]
    fn repeated_recent_failures_count_as_crashlooping() {
        let now = UnixMillis::parse_rfc3339("2026-12-08T10:00:00Z").unwrap();
        let base =
            json!({"name": "c", "image": "i", "imageID": "", "ready": false, "restartCount": 5});
        let mut terminated = base.clone();
        terminated["state"] = json!({"terminated": {"exitCode": 1, "reason": "Error",
            "finishedAt": "2026-12-08T09:59:50Z"}});
        let mut between = base.clone();
        between["state"] = json!({"running": {"startedAt": "2026-12-08T09:59:58Z"}});
        between["lastState"] = json!({"terminated": {"exitCode": 1, "reason": "Error",
            "finishedAt": "2026-12-08T09:59:57Z"}});
        let mut once = base.clone();
        once["restartCount"] = json!(1);
        once["state"] = json!({"running": {"startedAt": "2026-12-08T09:59:00Z"}});
        once["lastState"] = json!({"terminated": {"exitCode": 1, "reason": "Error",
            "finishedAt": "2026-12-08T09:58:59Z"}});
        let mut clean_exit = base;
        clean_exit["state"] = json!({"running": {"startedAt": "2026-12-08T09:59:00Z"}});
        clean_exit["lastState"] = json!({"terminated": {"exitCode": 0, "reason": "Completed",
            "finishedAt": "2026-12-08T09:58:59Z"}});
        let p = pod_problems(
            &[
                status(terminated),
                status(between),
                status(once),
                status(clean_exit),
            ],
            now,
        );
        assert_eq!(p.crashlooping, 2);
    }

    #[test]
    fn deployment_without_uid_is_an_error() {
        let d: Deployment = serde_json::from_value(json!({
            "metadata": {"name": "web", "namespace": "shop", "generation": 1},
            "spec": {"selector": {"matchLabels": {"app": "web"}}, "template": {}}
        }))
        .unwrap();
        assert!(deployment(&d).is_err());
    }

    #[test]
    fn statefulset_fields() {
        let st: StatefulSet = serde_json::from_value(json!({
            "metadata": {"name": "db", "namespace": "shop", "uid": "u1", "generation": 3},
            "spec": {
                "replicas": 3, "serviceName": "db",
                "selector": {"matchLabels": {"app": "db"}},
                "template": {"metadata": {"labels": {"app": "db"}}},
                "podManagementPolicy": "Parallel",
                "updateStrategy": {"type": "RollingUpdate", "rollingUpdate": {"partition": 1}}
            },
            "status": {"observedGeneration": 3, "replicas": 3, "readyReplicas": 2,
                       "updatedReplicas": 1, "availableReplicas": 2,
                       "currentRevision": "db-1", "updateRevision": "db-2"}
        }))
        .unwrap();
        let o = statefulset(&st).unwrap();
        assert_eq!(
            (
                o.replicas,
                o.status_replicas,
                o.ready,
                o.updated,
                o.available
            ),
            (3, 3, 2, 1, 2)
        );
        assert_eq!(
            (o.partition, o.on_delete, o.ordered_ready),
            (1, false, false)
        );
        assert_eq!(o.meta.observed_generation, Some(3));
        // Defaults: one replica, RollingUpdate, OrderedReady.
        let st: StatefulSet = serde_json::from_value(json!({
            "metadata": {"name": "db", "namespace": "shop", "uid": "u1", "generation": 1},
            "spec": {"serviceName": "db", "selector": {"matchLabels": {"app": "db"}},
                     "template": {}}
        }))
        .unwrap();
        let o = statefulset(&st).unwrap();
        assert_eq!(
            (o.replicas, o.partition, o.on_delete, o.ordered_ready),
            (1, 0, false, true)
        );
        let mut v = serde_json::to_value(&st).unwrap();
        v["spec"]["updateStrategy"] = json!({"type": "OnDelete"});
        let st: StatefulSet = serde_json::from_value(v.clone()).unwrap();
        assert!(statefulset(&st).unwrap().on_delete);
        v["spec"]["updateStrategy"] = json!({"type": "Sideways"});
        let st: StatefulSet = serde_json::from_value(v).unwrap();
        assert!(statefulset(&st).is_err());
    }

    #[test]
    fn daemonset_desired_comes_from_status() {
        let ds: DaemonSet = serde_json::from_value(json!({
            "metadata": {"name": "agent", "namespace": "mon", "uid": "u2", "generation": 2},
            "spec": {"selector": {"matchLabels": {"app": "agent"}}, "template": {},
                     "updateStrategy": {"type": "OnDelete"}},
            "status": {"observedGeneration": 2, "desiredNumberScheduled": 3,
                       "currentNumberScheduled": 3, "numberMisscheduled": 0, "numberReady": 1,
                       "updatedNumberScheduled": 2, "numberAvailable": 1}
        }))
        .unwrap();
        let o = daemonset(&ds).unwrap();
        assert_eq!((o.desired, o.ready, o.updated, o.available), (3, 1, 2, 1));
        assert!(o.on_delete);
    }

    #[test]
    fn unknown_selector_operator_is_an_error() {
        let s: LabelSelector = serde_json::from_value(json!({
            "matchExpressions": [{"key": "a", "operator": "Near"}]
        }))
        .unwrap();
        assert!(selector(&s).is_err());
    }
}
