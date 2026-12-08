//! The server configuration file (DESIGN.md section 14): where Guard listens and where its files are,
//! never what an agent may do. Closed schema; an invalid file makes `guard serve` exit non-zero.

use serde::{Deserialize, Serialize};
use std::path::PathBuf;

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ServerConfig {
    #[serde(default)]
    pub listen: Listen,
    pub state_dir: PathBuf,
    /// Absent: the built-in default policy (nothing can be changed).
    #[serde(default)]
    pub policy_file: Option<PathBuf>,
    #[serde(default)]
    pub tokens: Tokens,
    #[serde(default)]
    pub auth: Auth,
    #[serde(default)]
    pub audit: AuditConfig,
    #[serde(default)]
    pub mcp: McpConfig,
    #[serde(default)]
    pub notifier: Option<NotifierConfig>,
    /// Guard's own namespace (STOP and anchor ConfigMaps; always protected).
    #[serde(default = "default_namespace")]
    pub guard_namespace: String,
    /// What the chart set for `admission.validationActions`, reported by `guard status`.
    #[serde(default)]
    pub admission_validation_actions: Vec<String>,
    /// Whether the chart installed `guard-stop` (always `[Deny]`), reported by `guard status`.
    #[serde(default)]
    pub admission_stop: bool,
    /// Outcome sampling interval (default 10s). Exposed for tests; not a policy key.
    #[serde(default)]
    pub outcome_sample_interval: Option<guard_audit::Dur>,
}

fn default_namespace() -> String {
    "odys-guard".into()
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Listen {
    pub agent: String,
    pub admin: String,
    #[serde(default)]
    pub agent_tls: Option<TlsFiles>,
}

impl Default for Listen {
    fn default() -> Self {
        Listen {
            agent: "127.0.0.1:8080".into(),
            admin: "127.0.0.1:8081".into(),
            agent_tls: None,
        }
    }
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct TlsFiles {
    pub cert: PathBuf,
    pub key: PathBuf,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize, Default)]
#[serde(deny_unknown_fields)]
pub struct Tokens {
    pub agents_file: Option<PathBuf>,
    pub operators_file: Option<PathBuf>,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize, Default)]
#[serde(deny_unknown_fields)]
pub struct Auth {
    #[serde(default)]
    pub serviceaccount: ServiceAccountAuth,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ServiceAccountAuth {
    pub enabled: bool,
    pub audience: String,
}

impl Default for ServiceAccountAuth {
    fn default() -> Self {
        ServiceAccountAuth {
            enabled: false,
            audience: "odys-guard".into(),
        }
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize, Default)]
#[serde(rename_all = "snake_case")]
pub enum AnchorKind {
    #[default]
    None,
    Configmap,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize, Default)]
#[serde(deny_unknown_fields)]
pub struct AuditConfig {
    #[serde(default)]
    pub anchor: AnchorKind,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct McpConfig {
    pub allowed_hosts: Vec<String>,
}

impl Default for McpConfig {
    fn default() -> Self {
        McpConfig {
            allowed_hosts: vec!["localhost".into(), "127.0.0.1".into(), "::1".into()],
        }
    }
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct NotifierConfig {
    pub url: String,
    /// `webhook` or `slack`.
    #[serde(default = "default_notifier_kind")]
    pub kind: String,
    pub signing_secret_file: Option<PathBuf>,
    /// Cluster name shown in notifications.
    #[serde(default)]
    pub cluster_name: Option<String>,
}

fn default_notifier_kind() -> String {
    "webhook".into()
}

#[derive(Debug, thiserror::Error)]
pub enum ConfigError {
    #[error("cannot read {0}: {1}")]
    Io(PathBuf, String),
    #[error("invalid server configuration: {0}")]
    Invalid(String),
}

pub fn load_config(path: &std::path::Path) -> Result<ServerConfig, ConfigError> {
    let text = std::fs::read_to_string(path)
        .map_err(|e| ConfigError::Io(path.to_path_buf(), e.to_string()))?;
    serde_saphyr::from_str(&text).map_err(|e| ConfigError::Invalid(e.to_string()))
}
