//! `guard serve`: build the engine from the configuration and serve the agent and admin listeners
//! (DESIGN.md sections 3 and 14). Configuration errors (an invalid policy, a refused `--strict-rbac`
//! self-check, an unusable listener) end start-up with an error; a damaged log starts Guard in recovery
//! mode instead, which the engine handles.

use crate::admin::{self, AdminState};
use crate::auth::{Authenticator, TokenReviewStatus, TokenReviewer};
use crate::config::{AnchorKind, ServerConfig};
use crate::engine::{Engine, EngineOptions, SystemClock};
use crate::http_api::{self, AgentState};
use crate::mcp;
use crate::notifier::{Notifier, Notify};
use async_trait::async_trait;
use guard_core::policy::Policy;
use guard_core::reason::Mode;
use guard_kube::kube_cluster::{ConfigMapAnchor, KubeCluster};
use guard_kube::rbac::RbacSpec;
use guard_kube::{Anchor, Cluster, NoAnchor};
use std::net::SocketAddr;
use std::path::PathBuf;
use std::sync::Arc;

/// The flags of `guard serve` that are not configuration file settings.
#[derive(Debug, Clone, Default)]
pub struct ServeOptions {
    pub kubeconfig: Option<PathBuf>,
    pub strict_rbac: bool,
    /// `--mode shadow|dry_run`: only ever stricter than the policy's mode.
    pub mode: Option<Mode>,
}

/// The TokenReview client for ServiceAccount authentication of agents.
struct KubeTokenReviewer {
    cluster: Arc<KubeCluster>,
}

#[async_trait]
impl TokenReviewer for KubeTokenReviewer {
    async fn review(&self, token: &str, audience: &str) -> Result<TokenReviewStatus, String> {
        let a = self
            .cluster
            .token_review(token, audience)
            .await
            .map_err(|e| e.to_string())?;
        Ok(TokenReviewStatus {
            authenticated: a.authenticated,
            username: a.username,
            audiences: a.audiences,
        })
    }
}

/// Load the policy file named by the configuration, or the built-in default.
pub fn load_policy(cfg: &ServerConfig) -> Result<(Policy, String), String> {
    match &cfg.policy_file {
        Some(path) => {
            let yaml = std::fs::read_to_string(path)
                .map_err(|e| format!("policy file {}: {e}", path.display()))?;
            let policy = guard_core::policy::load_policy_str(&yaml, &cfg.guard_namespace)
                .map_err(|e| format!("policy file {}: {e}", path.display()))?;
            Ok((policy, format!("file:{}", path.display())))
        }
        None => Ok((Policy::builtin_default(), "builtin".into())),
    }
}

fn parse_addr(what: &str, s: &str) -> Result<SocketAddr, String> {
    s.parse()
        .map_err(|e| format!("listen.{what} {s:?} is not an address:port: {e}"))
}

/// Run Guard until SIGINT or SIGTERM.
pub async fn run(cfg: ServerConfig, opts: ServeOptions) -> Result<(), String> {
    crate::notifier::install_crypto_provider();
    if cfg.listen.agent_tls.is_some() {
        return Err(
            "listen.agent_tls: TLS on the agent listener is not available in this version (v0.2); \
             restrict access with the chart's NetworkPolicy instead"
                .into(),
        );
    }
    let agent_addr = parse_addr("agent", &cfg.listen.agent)?;
    let admin_addr = parse_addr("admin", &cfg.listen.admin)?;
    if !admin_addr.ip().is_loopback() {
        return Err(format!(
            "listen.admin {admin_addr}: the admin listener must bind to loopback (API.md section 2)"
        ));
    }

    let (policy, source) = load_policy(&cfg)?;
    for w in policy.warnings() {
        tracing::warn!(warning = %w, "policy");
    }

    // The cluster.
    let mut kube = KubeCluster::connect(opts.kubeconfig.as_deref(), &cfg.guard_namespace)
        .await
        .map_err(|e| format!("cannot reach the Kubernetes API: {e}"))?;
    let allowed: Vec<String> = policy.namespaces.allow.to_vec();
    kube.expected_rbac = expected_rbac(&cfg, &policy, &allowed);
    let kube = Arc::new(kube);
    let report = kube.self_check(&cfg.guard_namespace, &allowed).await;
    if !report.is_clean() {
        for f in &report.forbidden_allowed {
            tracing::error!(permission = %f, "self-check: Guard holds a permission it must never have");
        }
        for f in &report.unexpected {
            tracing::warn!(rule = %f, "self-check: a rule beyond what the chart grants");
        }
        for f in &report.missing {
            tracing::warn!(rule = %f, "self-check: a rule the chart should have granted is missing");
        }
        if opts.strict_rbac {
            return Err(
                "--strict-rbac: the permission self-check is not clean (see the log)".into(),
            );
        }
    }
    let cluster: Arc<dyn Cluster> = kube.clone();

    let anchor: Arc<dyn Anchor> = match cfg.audit.anchor {
        AnchorKind::None => {
            tracing::warn!(
                "audit.anchor: none — the local shape; a rolled-back or forged log cannot be detected"
            );
            Arc::new(NoAnchor)
        }
        AnchorKind::Configmap => Arc::new(ConfigMapAnchor::new(
            kube.client.clone(),
            &cfg.guard_namespace,
            &kube.expected_rbac.anchor_configmap,
        )),
    };

    let notify: Option<Arc<dyn Notify>> = match &cfg.notifier {
        Some(n) => Some(Arc::new(
            Notifier::start(n, env!("CARGO_PKG_VERSION")).map_err(|e| format!("notifier: {e}"))?,
        )),
        None => None,
    };

    let mut eopts = EngineOptions::new(cfg.state_dir.clone());
    eopts.guard_namespace = cfg.guard_namespace.clone();
    eopts.mode_floor = opts.mode.unwrap_or(Mode::Enforce);
    if let Some(i) = cfg.outcome_sample_interval {
        eopts.sample_interval = i;
    }
    eopts.admission_validation_actions = cfg.admission_validation_actions.clone();
    eopts.policy_source = source;
    let engine = Engine::start(
        eopts,
        policy,
        cluster,
        anchor,
        notify,
        Arc::new(SystemClock),
    )
    .await
    .map_err(|e| format!("engine: {e}"))?;
    if let Err(why) = crate::api::GuardApi::ready(&engine) {
        tracing::error!(reason = %why, "Guard started in recovery mode");
    }
    let api: Arc<dyn crate::api::GuardApi> = Arc::new(engine);

    let reviewer: Option<Arc<dyn TokenReviewer>> = cfg.auth.serviceaccount.enabled.then(|| {
        Arc::new(KubeTokenReviewer {
            cluster: kube.clone(),
        }) as Arc<dyn TokenReviewer>
    });
    let auth =
        Arc::new(Authenticator::from_config(&cfg, reviewer).map_err(|e| format!("tokens: {e}"))?);

    let agent_state = AgentState::new(api.clone(), auth.clone());
    let agent_router = http_api::router(agent_state.clone())
        .merge(mcp::router(agent_state, &cfg.mcp).map_err(|e| format!("mcp: {e}"))?);
    let admin_router = admin::router(AdminState::new(api, auth, admin_addr));

    let agent_l = tokio::net::TcpListener::bind(agent_addr)
        .await
        .map_err(|e| format!("listen.agent {agent_addr}: {e}"))?;
    let admin_l = tokio::net::TcpListener::bind(admin_addr)
        .await
        .map_err(|e| format!("listen.admin {admin_addr}: {e}"))?;
    tracing::info!(%agent_addr, %admin_addr, "guard is serving");

    tokio::select! {
        r = http_api::serve(agent_l, agent_router) => r.map_err(|e| format!("agent listener: {e}")),
        r = http_api::serve(admin_l, admin_router) => r.map_err(|e| format!("admin listener: {e}")),
        _ = shutdown() => {
            tracing::info!("shutting down");
            Ok(())
        }
    }
}

async fn shutdown() {
    #[cfg(unix)]
    {
        use tokio::signal::unix::{SignalKind, signal};
        match signal(SignalKind::terminate()) {
            Ok(mut term) => {
                tokio::select! {
                    _ = tokio::signal::ctrl_c() => {}
                    _ = term.recv() => {}
                }
            }
            Err(_) => {
                let _ = tokio::signal::ctrl_c().await;
            }
        }
    }
    #[cfg(not(unix))]
    {
        let _ = tokio::signal::ctrl_c().await;
    }
}

/// The RBAC the chart grants for this configuration (deploy/helm/odys-guard/templates/rbac.yaml): the
/// release and ServiceAccount names come from the chart's `GUARD_RBAC_NAME` and `GUARD_SERVICE_ACCOUNT`
/// (default `odys-guard`); eviction, node actions (patch on nodes only with `experimental.cordon` on
/// and a node tier not deny), the STOP ConfigMap and TokenReview access follow the policy and the
/// config, as the chart's templates do.
pub fn expected_rbac(cfg: &ServerConfig, policy: &Policy, allowed: &[String]) -> RbacSpec {
    use guard_core::action::ActionName;
    use guard_core::policy::Tier;
    let mut spec = RbacSpec::new(&cfg.guard_namespace, allowed);
    if let Ok(name) = std::env::var("GUARD_RBAC_NAME")
        && !name.is_empty()
    {
        spec.name = name;
    }
    if let Ok(sa) = std::env::var("GUARD_SERVICE_ACCOUNT")
        && !sa.is_empty()
    {
        spec.service_account = sa;
    }
    spec.evict = policy.actions.delete_pod.evict;
    spec.stop_configmap = policy.stop.configmap.clone();
    spec.serviceaccount_auth = cfg.auth.serviceaccount.enabled;
    // Node patch only while a node action can run: `experimental.cordon` on and its tier not deny.
    let nodes = policy.experimental.cordon;
    if nodes && policy.actions.cordon.tier != Tier::Deny {
        spec.actions.insert(ActionName::Cordon);
    }
    if nodes && policy.actions.uncordon.tier != Tier::Deny {
        spec.actions.insert(ActionName::Uncordon);
    }
    spec
}

#[cfg(test)]
mod tests {
    use super::*;
    use guard_core::action::ActionName;

    #[test]
    fn expected_rbac_follows_the_policy_and_config() {
        let cfg: ServerConfig = serde_saphyr::from_str(
            "state_dir: /tmp/x\nguard_namespace: odys-guard\nauth:\n  serviceaccount:\n    enabled: true\n    audience: odys-guard\n",
        )
        .unwrap();
        let policy = guard_core::policy::load_policy_str(
            "apiVersion: guard.odys.dev/v1alpha1\nkind: Policy\nnamespaces:\n  allow: [shop]\n\
             stop:\n  configmap: my-stop\nactions:\n  delete_pod:\n    evict: false\n  \
             cordon:\n    tier: approval\n  uncordon:\n    tier: deny\n",
            "odys-guard",
        )
        .unwrap();
        let spec = expected_rbac(&cfg, &policy, &["shop".to_string()]);
        assert!(!spec.evict);
        assert_eq!(spec.stop_configmap, "my-stop");
        assert!(spec.serviceaccount_auth);
        // `experimental.cordon` is off: no node action can run, so no node patch.
        assert!(!spec.actions.contains(&ActionName::Cordon));
        assert!(!spec.actions.contains(&ActionName::Uncordon));

        let mut on = policy.clone();
        on.experimental.cordon = true;
        let spec = expected_rbac(&cfg, &on, &["shop".to_string()]);
        assert!(spec.actions.contains(&ActionName::Cordon));
        assert!(!spec.actions.contains(&ActionName::Uncordon));

        // The defaults (cordon approval, uncordon auto) with the switch off: no node patch either.
        let defaults = guard_core::policy::load_policy_str(
            "apiVersion: guard.odys.dev/v1alpha1\nkind: Policy\nnamespaces:\n  allow: [shop]\n",
            "odys-guard",
        )
        .unwrap();
        let spec = expected_rbac(&cfg, &defaults, &[]);
        assert!(!spec.actions.contains(&ActionName::Cordon));
        assert!(!spec.actions.contains(&ActionName::Uncordon));
    }
}
