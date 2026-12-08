//! The policy file (POLICY.md). Types carry the shipped defaults; [`load_policy_str`] parses YAML with a
//! closed schema (unknown or duplicate keys at any depth are errors), applies defaults and checks the
//! envelope. The types are the effective policy: what `policy_loaded` records carry and what
//! [`policy_sha256`] hashes.

mod load;
mod read;
mod validate;

pub use load::{MAX_POLICY_BYTES, PolicyError, PolicyProblem, load_policy_str, policy_sha256};

use crate::action::{ActionName, TargetKind};
use crate::reason::Mode;
use crate::snapshot::GitopsDetect;
use guard_audit::{Dur, UnixMillis};
use serde::{Deserialize, Serialize};

pub const API_VERSION: &str = "guard.odys.dev/v1alpha1";
pub const KIND: &str = "Policy";

/// The system namespaces no policy can allow (POLICY.md section 18). Guard's own namespace is the fourth,
/// known only at run time.
pub const SYSTEM_NAMESPACES: [&str; 3] = ["kube-system", "kube-public", "kube-node-lease"];

/// Whether `namespace` is one Guard never acts on, whatever the policy lists: a system namespace or
/// Guard's own.
pub fn is_protected_namespace(namespace: &str, guard_namespace: &str) -> bool {
    namespace == guard_namespace || SYSTEM_NAMESPACES.contains(&namespace)
}

/// The effective policy, every default filled in.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields, rename_all = "snake_case")]
pub struct Policy {
    #[serde(rename = "apiVersion")]
    pub api_version: String,
    pub kind: String,
    pub metadata: Metadata,
    pub mode: Mode,
    pub namespaces: Namespaces,
    pub requesters: Vec<Requester>,
    pub evidence: EvidencePolicy,
    pub approvals: Approvals,
    pub budgets: Budgets,
    pub cooldowns: Cooldowns,
    pub blast_radius: BlastRadius,
    pub rollout: Rollout,
    pub gitops: Gitops,
    pub freezes: Vec<Freeze>,
    pub stop: Stop,
    pub outcome: OutcomeDefaults,
    pub nodes: Nodes,
    pub databases: Vec<Database>,
    pub actions: Actions,
    /// Switches for Phase 2 features (POLICY.md section 21). Left out of the record when every switch
    /// has its default.
    #[serde(default, skip_serializing_if = "Experimental::is_default")]
    pub experimental: Experimental,
}

/// Switches for Phase 2 features. A feature whose end-to-end and failure tests pass in CI defaults to
/// on; one that has not passed them yet defaults to off (DESIGN.md section 16.1, safety valve).
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields, default)]
pub struct Experimental {
    /// restart, scale and delete_pod on StatefulSets and DaemonSets (lane C). On by default.
    pub statefulset_daemonset: bool,
    /// cordon and uncordon (lane D).
    pub cordon: bool,
    /// terminate_db_connections (lane D).
    pub terminate_db_connections: bool,
}

impl Default for Experimental {
    fn default() -> Self {
        Experimental {
            statefulset_daemonset: true,
            cordon: false,
            terminate_db_connections: false,
        }
    }
}

impl Experimental {
    pub fn is_default(&self) -> bool {
        *self == Experimental::default()
    }

    /// The switch an action needs, by name, and whether it is on. `None` for an action no switch
    /// gates (StatefulSet and DaemonSet targets are gated by kind, `statefulset_daemonset`).
    pub fn switch_for(&self, action: ActionName) -> Option<(&'static str, bool)> {
        match action {
            ActionName::Cordon | ActionName::Uncordon => Some(("cordon", self.cordon)),
            ActionName::TerminateDbConnections => {
                Some(("terminate_db_connections", self.terminate_db_connections))
            }
            _ => None,
        }
    }
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Metadata {
    pub name: String,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize, Default)]
#[serde(deny_unknown_fields)]
pub struct Namespaces {
    pub allow: Vec<String>,
}

/// `["*"]` or an explicit list.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(transparent)]
pub struct Selector(pub Vec<String>);

impl Selector {
    pub fn all() -> Self {
        Selector(vec!["*".to_string()])
    }
    pub fn matches(&self, item: &str) -> bool {
        self.0.iter().any(|s| s == "*" || s == item)
    }
    /// `["*"]`.
    pub fn is_all(&self) -> bool {
        self.0.iter().any(|s| s == "*")
    }
}

impl Requester {
    /// Whether this requester's own scope covers the action, and the namespace when the target has one.
    /// It narrows what the policy allows and never widens it: the namespace must also be on
    /// `namespaces.allow`, and the action's tier still applies. A node action acts on a cluster-scoped
    /// object, so it is in scope only for a requester whose `namespaces` is `["*"]`.
    pub fn allows(&self, action: ActionName, namespace: Option<&str>) -> bool {
        let in_scope = if matches!(action, ActionName::Cordon | ActionName::Uncordon) {
            self.namespaces.is_all()
        } else {
            namespace.is_none_or(|n| self.namespaces.matches(n))
        };
        self.actions.matches(action.as_str()) && in_scope
    }
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Requester {
    pub id: String,
    pub actions: Selector,
    pub namespaces: Selector,
    pub always_require_approval: bool,
    pub budget: Option<Bucket>,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum BlockOrApproval {
    Block,
    RequireApproval,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum DenyOrApproval {
    Deny,
    RequireApproval,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum AllowApprovalDeny {
    Allow,
    RequireApproval,
    Deny,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Tier {
    Auto,
    Approval,
    Deny,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct EvidencePolicy {
    pub required: bool,
    pub max_age: Dur,
    pub clock_skew: Dur,
    pub on_contradiction: BlockOrApproval,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Approvals {
    pub ttl: Dur,
    pub max_pending_per_requester: i64,
    pub max_pending_total: i64,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Bucket {
    pub capacity: i64,
    pub refill_every: Dur,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Budgets {
    pub global: Bucket,
    pub per_requester: Bucket,
    pub per_target: Bucket,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Cooldowns {
    pub global: Dur,
    pub namespace: Dur,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct BlastRadius {
    pub window: Dur,
    pub max_targets_per_namespace: i64,
    pub max_pods_per_namespace: i64,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Rollout {
    pub suppress: bool,
    pub settle: Dur,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum GitopsTool {
    Argocd,
    Flux,
}

/// One extra marker: exactly one of `label` or `annotation`.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields, rename_all = "snake_case")]
pub enum Marker {
    Label(String),
    Annotation(String),
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Gitops {
    pub detect: Vec<GitopsTool>,
    pub extra_markers: Vec<Marker>,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Weekday {
    Mon,
    Tue,
    Wed,
    Thu,
    Fri,
    Sat,
    Sun,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Weekly {
    pub days: Vec<Weekday>,
    /// `HH:MM`, local time.
    pub from: String,
    /// `HH:MM` or `24:00`, local time.
    pub to: String,
    /// IANA name, resolved against the tz database compiled into the binary.
    pub timezone: String,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Freeze {
    pub name: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub weekly: Option<Weekly>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub from: Option<UnixMillis>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub to: Option<UnixMillis>,
    pub namespaces: Selector,
    pub actions: Selector,
    pub during: BlockOrApproval,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Stop {
    pub configmap: String,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Compensate {
    Auto,
    Off,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct OutcomeDefaults {
    pub window: Dur,
    pub compensate: Compensate,
}

/// A per-action override: either key may be absent and is then inherited.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize, Default)]
#[serde(deny_unknown_fields)]
pub struct OutcomeOverride {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub window: Option<Dur>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub compensate: Option<Compensate>,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Nodes {
    pub max_cordoned: i64,
    pub min_schedulable: i64,
    pub allow_control_plane: bool,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum DbTls {
    Require,
    Disable,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Database {
    pub name: String,
    pub namespace: String,
    pub pod: String,
    pub port: i64,
    pub credentials: String,
    pub tls: DbTls,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub server_name: Option<String>,
    pub saturation_percent: i64,
    pub max_terminate: i64,
    pub protected_users: Vec<String>,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ScaleBounds {
    pub min_replicas: i64,
    pub max_replicas: i64,
    pub max_step: i64,
    pub max_step_percent: i64,
    pub allow_zero: bool,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct RestartPolicy {
    pub tier: Tier,
    pub kinds: Vec<TargetKind>,
    pub when_healthy: BlockOrApproval,
    pub gitops_owned: AllowApprovalDeny,
    pub max_pods: i64,
    pub cooldown: Dur,
    pub budget: Bucket,
    pub outcome: OutcomeOverride,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ScalePolicy {
    pub tier: Tier,
    pub kinds: Vec<TargetKind>,
    pub bounds: ScaleBounds,
    pub when_hpa: BlockOrApproval,
    pub decrease: AllowApprovalDeny,
    pub gitops_owned: AllowApprovalDeny,
    pub cooldown: Dur,
    pub budget: Bucket,
    pub outcome: OutcomeOverride,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct RollbackPolicy {
    pub tier: Tier,
    pub kinds: Vec<TargetKind>,
    pub gitops_owned: AllowApprovalDeny,
    pub max_pods: i64,
    pub cooldown: Dur,
    pub budget: Bucket,
    pub outcome: OutcomeOverride,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct DeletePodPolicy {
    pub tier: Tier,
    pub when_healthy: BlockOrApproval,
    pub unmanaged_pods: DenyOrApproval,
    pub evict: bool,
    pub max_percent_of_owner: i64,
    pub cooldown: Dur,
    pub budget: Bucket,
    pub outcome: OutcomeOverride,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct CordonPolicy {
    pub tier: Tier,
    pub cooldown: Dur,
    pub budget: Bucket,
    pub outcome: OutcomeOverride,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct UncordonPolicy {
    pub tier: Tier,
    pub only_guard_cordoned: bool,
    pub cooldown: Dur,
    pub budget: Bucket,
    pub outcome: OutcomeOverride,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct DbPolicy {
    pub tier: Tier,
    pub cooldown: Dur,
    pub budget: Bucket,
    pub outcome: OutcomeOverride,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ReadPolicy {
    pub tier: Tier,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Actions {
    pub restart: RestartPolicy,
    pub scale: ScalePolicy,
    pub rollback: RollbackPolicy,
    pub delete_pod: DeletePodPolicy,
    pub cordon: CordonPolicy,
    pub uncordon: UncordonPolicy,
    pub terminate_db_connections: DbPolicy,
    pub status: ReadPolicy,
    pub list_pending: ReadPolicy,
}

/// The settings every mutating action has, looked up by name.
#[derive(Clone, Debug, PartialEq)]
pub struct CommonActionSettings {
    pub tier: Tier,
    pub cooldown: Dur,
    pub budget: Option<Bucket>,
    pub outcome_window: Dur,
    pub compensate: Compensate,
}

impl Policy {
    /// The policy with no file: nothing can be changed (POLICY.md section 1).
    pub fn builtin_default() -> Policy {
        defaults::policy()
    }

    pub fn tier(&self, action: ActionName) -> Tier {
        self.common(action).tier
    }

    /// Tier, cooldown, budget and the resolved outcome settings of one action.
    pub fn common(&self, action: ActionName) -> CommonActionSettings {
        let a = &self.actions;
        let (tier, cooldown, budget, outcome) = match action {
            ActionName::Restart => (
                a.restart.tier,
                a.restart.cooldown,
                Some(a.restart.budget),
                &a.restart.outcome,
            ),
            ActionName::Scale => (
                a.scale.tier,
                a.scale.cooldown,
                Some(a.scale.budget),
                &a.scale.outcome,
            ),
            ActionName::Rollback => (
                a.rollback.tier,
                a.rollback.cooldown,
                Some(a.rollback.budget),
                &a.rollback.outcome,
            ),
            ActionName::DeletePod => (
                a.delete_pod.tier,
                a.delete_pod.cooldown,
                Some(a.delete_pod.budget),
                &a.delete_pod.outcome,
            ),
            ActionName::Cordon => (
                a.cordon.tier,
                a.cordon.cooldown,
                Some(a.cordon.budget),
                &a.cordon.outcome,
            ),
            ActionName::Uncordon => (
                a.uncordon.tier,
                a.uncordon.cooldown,
                Some(a.uncordon.budget),
                &a.uncordon.outcome,
            ),
            ActionName::TerminateDbConnections => (
                a.terminate_db_connections.tier,
                a.terminate_db_connections.cooldown,
                Some(a.terminate_db_connections.budget),
                &a.terminate_db_connections.outcome,
            ),
            ActionName::Status => return read_settings(a.status.tier, &self.outcome),
            ActionName::ListPending => return read_settings(a.list_pending.tier, &self.outcome),
        };
        CommonActionSettings {
            tier,
            cooldown,
            budget,
            outcome_window: outcome.window.unwrap_or(self.outcome.window),
            compensate: outcome.compensate.unwrap_or(self.outcome.compensate),
        }
    }

    pub fn requester(&self, principal: &str) -> Option<&Requester> {
        self.requesters.iter().find(|r| r.id == principal)
    }

    pub fn database_for_pod(&self, namespace: &str, pod: &str) -> Option<&Database> {
        self.databases
            .iter()
            .find(|d| d.namespace == namespace && d.pod == pod)
    }

    /// Whether `namespace` is on `namespaces.allow` and is not protected (POLICY.md section 5). A loaded
    /// policy never lists a protected namespace; the second test keeps the answer right for a policy built
    /// in code.
    pub fn namespace_allowed(&self, namespace: &str, guard_namespace: &str) -> bool {
        !is_protected_namespace(namespace, guard_namespace)
            && self.namespaces.allow.iter().any(|n| n == namespace)
    }

    /// The bucket of one requester: its own `budget`, or `budgets.per_requester`.
    pub fn requester_budget(&self, requester: &Requester) -> Bucket {
        requester.budget.unwrap_or(self.budgets.per_requester)
    }

    /// The GitOps markers the cluster reader looks for (POLICY.md section 14).
    pub fn gitops_detect(&self) -> GitopsDetect {
        let mut d = GitopsDetect {
            argocd: self.gitops.detect.contains(&GitopsTool::Argocd),
            flux: self.gitops.detect.contains(&GitopsTool::Flux),
            ..GitopsDetect::default()
        };
        for m in &self.gitops.extra_markers {
            match m {
                Marker::Label(k) => d.extra_labels.push(k.clone()),
                Marker::Annotation(k) => d.extra_annotations.push(k.clone()),
            }
        }
        d
    }

    /// Settings that load but deserve a warning in the log (POLICY.md section 3: `tls: disable`).
    pub fn warnings(&self) -> Vec<PolicyProblem> {
        self.databases
            .iter()
            .enumerate()
            .filter(|(_, d)| d.tls == DbTls::Disable)
            .map(|(i, d)| PolicyProblem {
                path: format!("databases[{i}].tls"),
                problem: format!(
                    "TLS is disabled for database {:?}: credentials and queries cross the network in clear text",
                    d.name
                ),
            })
            .collect()
    }
}

fn read_settings(tier: Tier, outcome: &OutcomeDefaults) -> CommonActionSettings {
    CommonActionSettings {
        tier,
        cooldown: Dur::ZERO,
        budget: None,
        outcome_window: outcome.window,
        compensate: Compensate::Off,
    }
}

/// The shipped defaults of POLICY.md section 3.
pub mod defaults {
    use super::*;

    fn b(capacity: i64, refill: Dur) -> Bucket {
        Bucket {
            capacity,
            refill_every: refill,
        }
    }

    pub fn policy() -> Policy {
        use TargetKind::*;
        Policy {
            api_version: API_VERSION.into(),
            kind: KIND.into(),
            metadata: Metadata {
                name: "default".into(),
            },
            mode: Mode::Enforce,
            namespaces: Namespaces { allow: vec![] },
            requesters: vec![],
            evidence: EvidencePolicy {
                required: true,
                max_age: Dur::mins(5),
                clock_skew: Dur::secs(30),
                on_contradiction: BlockOrApproval::Block,
            },
            approvals: Approvals {
                ttl: Dur::mins(15),
                max_pending_per_requester: 3,
                max_pending_total: 20,
            },
            budgets: Budgets {
                global: b(10, Dur::mins(6)),
                per_requester: b(5, Dur::mins(10)),
                per_target: b(2, Dur::mins(30)),
            },
            cooldowns: Cooldowns {
                global: Dur::ZERO,
                namespace: Dur::mins(1),
            },
            blast_radius: BlastRadius {
                window: Dur::hours(1),
                max_targets_per_namespace: 3,
                max_pods_per_namespace: 30,
            },
            rollout: Rollout {
                suppress: true,
                settle: Dur::mins(2),
            },
            gitops: Gitops {
                detect: vec![GitopsTool::Argocd, GitopsTool::Flux],
                extra_markers: vec![],
            },
            freezes: vec![],
            stop: Stop {
                configmap: "guard-stop".into(),
            },
            outcome: OutcomeDefaults {
                window: Dur::mins(3),
                compensate: Compensate::Auto,
            },
            nodes: Nodes {
                max_cordoned: 1,
                min_schedulable: 2,
                allow_control_plane: false,
            },
            databases: vec![],
            experimental: Experimental::default(),
            actions: Actions {
                restart: RestartPolicy {
                    tier: Tier::Auto,
                    kinds: vec![Deployment, StatefulSet, DaemonSet],
                    when_healthy: BlockOrApproval::Block,
                    gitops_owned: AllowApprovalDeny::Allow,
                    max_pods: 20,
                    cooldown: Dur::mins(10),
                    budget: b(3, Dur::mins(10)),
                    outcome: OutcomeOverride::default(),
                },
                scale: ScalePolicy {
                    tier: Tier::Auto,
                    kinds: vec![Deployment, StatefulSet],
                    bounds: ScaleBounds {
                        min_replicas: 1,
                        max_replicas: 20,
                        max_step: 5,
                        max_step_percent: 100,
                        allow_zero: false,
                    },
                    when_hpa: BlockOrApproval::Block,
                    decrease: AllowApprovalDeny::RequireApproval,
                    gitops_owned: AllowApprovalDeny::Deny,
                    cooldown: Dur::mins(5),
                    budget: b(3, Dur::mins(10)),
                    outcome: OutcomeOverride::default(),
                },
                rollback: RollbackPolicy {
                    tier: Tier::Approval,
                    kinds: vec![Deployment],
                    gitops_owned: AllowApprovalDeny::Deny,
                    max_pods: 30,
                    cooldown: Dur::mins(30),
                    budget: b(1, Dur::mins(30)),
                    outcome: OutcomeOverride {
                        window: Some(Dur::mins(5)),
                        compensate: None,
                    },
                },
                delete_pod: DeletePodPolicy {
                    tier: Tier::Auto,
                    when_healthy: BlockOrApproval::Block,
                    unmanaged_pods: DenyOrApproval::Deny,
                    evict: true,
                    max_percent_of_owner: 34,
                    cooldown: Dur::mins(2),
                    budget: b(5, Dur::mins(5)),
                    outcome: OutcomeOverride::default(),
                },
                cordon: CordonPolicy {
                    tier: Tier::Approval,
                    cooldown: Dur::ZERO,
                    budget: b(2, Dur::mins(30)),
                    outcome: OutcomeOverride {
                        window: Some(Dur::mins(2)),
                        compensate: None,
                    },
                },
                uncordon: UncordonPolicy {
                    tier: Tier::Auto,
                    only_guard_cordoned: true,
                    cooldown: Dur::ZERO,
                    budget: b(2, Dur::mins(30)),
                    outcome: OutcomeOverride::default(),
                },
                terminate_db_connections: DbPolicy {
                    tier: Tier::Approval,
                    cooldown: Dur::mins(15),
                    budget: b(1, Dur::mins(30)),
                    outcome: OutcomeOverride {
                        window: Some(Dur::mins(2)),
                        compensate: None,
                    },
                },
                status: ReadPolicy { tier: Tier::Auto },
                list_pending: ReadPolicy { tier: Tier::Auto },
            },
        }
    }
}
