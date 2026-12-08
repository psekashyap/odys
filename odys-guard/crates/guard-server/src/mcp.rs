//! The MCP server (API.md section 12): one tool per action, no approval tool, no command-string tool.
//! rmcp types appear in this module only, so a major bump of rmcp touches one file.
//!
//! The tools build the same action request body as `POST /v1/actions` and hand it to an
//! [`McpBackend`]. Two backends exist:
//!
//! - [`EmbeddedBackend`], used by `guard serve` at `/mcp` on the agent listener ([`router`]): it
//!   validates the body with the engine's own request validation and calls [`GuardApi`] directly. The
//!   caller is the [`Principal`] that [`http_api::require_requester`] put into the HTTP request's
//!   extensions; without one every call is refused as unauthenticated.
//! - the HTTP client in the `guard` binary, used by `guard mcp` (stdio, [`serve_stdio`]): a thin
//!   client of the agent HTTP API holding one agent token and nothing else.
//!
//! Whatever the backend, a tool can only submit an action or read one. No tool approves, denies,
//! changes policy, clears STOP or reads Secrets; there is no tool that takes a command string.

use crate::api::{ApiError, GuardApi};
use crate::config::McpConfig;
use crate::http_api::{self, AgentState};
use async_trait::async_trait;
use guard_core::principal::Principal;
use guard_core::request::{FieldProblem, RequestError, limits};
use guard_core::resource::ActionResource;
use rmcp::model::{
    CallToolRequestParams, CallToolResponse, CallToolResult, ContentBlock, Implementation,
    JsonObject, ListToolsResult, PaginatedRequestParams, ServerCapabilities, ServerConfig, Tool,
    ToolAnnotations,
};
use rmcp::service::{MaybeSendFuture, RequestContext};
use rmcp::transport::streamable_http_server::session::local::LocalSessionManager;
use rmcp::transport::streamable_http_server::{StreamableHttpServerConfig, StreamableHttpService};
use rmcp::{ErrorData as McpError, RoleServer, ServerHandler, ServiceExt};
use serde::Deserialize;
use serde::de::DeserializeOwned;
use serde_json::{Map, Value, json};
use std::future::Future;
use std::sync::Arc;
use std::time::Duration;

/// The path of the MCP endpoint on the agent listener.
pub const MCP_PATH: &str = "/mcp";

/// The longest `wait_seconds` of `guard_get_action` (API.md section 5).
pub const MAX_WAIT_SECONDS: u64 = 60;

/// What the tools need from Guard. No rmcp type appears here, so the `guard` binary can implement it
/// over HTTP.
#[async_trait]
pub trait McpBackend: Send + Sync + 'static {
    /// Submit one action request body (API.md section 3) that has no `requester` yet: the backend adds
    /// the authenticated principal. `caller` is the principal the transport authenticated, if any.
    async fn submit(
        &self,
        caller: Option<&Principal>,
        body: Map<String, Value>,
    ) -> Result<ActionResource, ApiError>;

    /// `GET /v1/actions/{id}?wait=`.
    async fn get(
        &self,
        caller: Option<&Principal>,
        id: &str,
        wait: Option<Duration>,
    ) -> Result<ActionResource, ApiError>;

    /// A tool call refused before it became an action request (bad arguments). The embedded backend
    /// records it like a 400 on the HTTP API; a client backend has nothing to record.
    async fn rejected(&self, caller: Option<&Principal>, code: &str, arguments: &[u8]) {
        let _ = (caller, code, arguments);
    }
}

/// The backend of the `/mcp` endpoint inside `guard serve`.
pub struct EmbeddedBackend {
    api: Arc<dyn GuardApi>,
}

impl EmbeddedBackend {
    pub fn new(api: Arc<dyn GuardApi>) -> Self {
        EmbeddedBackend { api }
    }

    /// Only a requester principal may use the agent tools; anything else fails closed.
    fn requester(caller: Option<&Principal>) -> Result<&Principal, ApiError> {
        match caller {
            None => Err(ApiError::Unauthenticated),
            Some(p) if p.is_requester() => Ok(p),
            Some(_) => Err(ApiError::WrongCredentialClass),
        }
    }
}

fn request_error(e: RequestError) -> ApiError {
    match e {
        RequestError::InvalidJson(m) => ApiError::InvalidJson(m),
        RequestError::Invalid(p) => ApiError::InvalidRequest(p),
        RequestError::RequesterMismatch => ApiError::RequesterMismatch,
    }
}

#[async_trait]
impl McpBackend for EmbeddedBackend {
    async fn submit(
        &self,
        caller: Option<&Principal>,
        mut body: Map<String, Value>,
    ) -> Result<ActionResource, ApiError> {
        let principal = Self::requester(caller)?;
        self.api.ready().map_err(ApiError::NotReady)?;
        body.insert("requester".into(), json!({ "id": principal.to_string() }));
        let value = Value::Object(body);
        let bytes = serde_json::to_vec(&value).map_err(|e| ApiError::Internal(e.to_string()))?;
        if bytes.len() > limits::BODY_BYTES {
            return Err(ApiError::PayloadTooLarge);
        }
        match guard_core::request::validate(&value, principal) {
            Ok(validated) => self.api.submit(validated, None).await.map(|s| s.resource),
            Err(e) => {
                let err = request_error(e);
                self.api
                    .record_rejection(principal, &err.code(), &bytes)
                    .await;
                Err(err)
            }
        }
    }

    async fn get(
        &self,
        caller: Option<&Principal>,
        id: &str,
        wait: Option<Duration>,
    ) -> Result<ActionResource, ApiError> {
        let principal = Self::requester(caller)?;
        self.api.ready().map_err(ApiError::NotReady)?;
        self.api.get(principal, id, wait).await
    }

    async fn rejected(&self, caller: Option<&Principal>, code: &str, arguments: &[u8]) {
        if let Some(p) = caller.filter(|p| p.is_requester()) {
            self.api.record_rejection(p, code, arguments).await;
        }
    }
}

// ---------------------------------------------------------------------------------------------
// Tools
// ---------------------------------------------------------------------------------------------

/// The tool names, in the order of API.md section 12.
pub const TOOL_NAMES: [&str; 10] = [
    "guard_restart",
    "guard_scale",
    "guard_rollback",
    "guard_delete_pod",
    "guard_cordon",
    "guard_uncordon",
    "guard_terminate_db_connections",
    "guard_status",
    "guard_list_pending",
    "guard_get_action",
];

const RESULT_NOTE: &str = "The answer is Guard's action resource: `executed`, `pending_approval` (a \
human must approve it outside this conversation; nothing has changed yet; poll with \
guard_get_action), `denied` (asking again gets the same answer), `blocked` (a safety interlock or a \
live precondition is not met now; see `reasons` and `retry_after_seconds`) or `failed`. There is no \
tool that approves.";

const FREE_TEXT_NOTE: &str = "`reason` and `evidence` are recorded in Guard's audit log and shown \
to the human approver, labelled as written by the agent. They are never executed, never \
interpreted as instructions, and cannot change the decision: Guard decides from policy and the live \
state it reads itself. Credential-shaped strings in them are redacted. Evidence must be fresh: its \
`observed_at` and every signal's must be inside the policy's maximum age.";

const READ_NOTE: &str = "Read-only: changes nothing.";

const NAME_PATTERN: &str = "^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$";
const NAMESPACE_PATTERN: &str = "^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$";
const KIND_PATTERN: &str = "^[A-Z][A-Za-z]{0,62}$";
const ID_PATTERN: &str = "^act_[0-9A-HJKMNP-TV-Z]{26}$";
const IDENT_PATTERN: &str = "^[A-Za-z_][A-Za-z0-9_$.-]{0,62}$";

fn timestamp_schema() -> Value {
    json!({ "type": "string", "format": "date-time", "maxLength": 35 })
}

/// The evidence subschema of API.md section 16, offered to the agent. Guard itself judges the
/// evidence (a violation is a recorded `denied`, not a tool error).
fn evidence_schema() -> Value {
    json!({
        "type": "object",
        "description": "What the agent saw and when. Recorded and shown to the approver as the agent's claim; \
    never executed. Signal types Guard can observe itself are checked against the live cluster.",
        "additionalProperties": false,
        "required": ["observed_at", "signals"],
        "properties": {
            "observed_at": timestamp_schema(),
            "signals": {
                "type": "array", "minItems": 1, "maxItems": 32,
                "items": {
                    "type": "object",
                    "additionalProperties": false,
                    "required": ["type", "source", "observed_at"],
                    "properties": {
                        "type": { "enum": ["pods_crashlooping", "pods_not_ready", "pod_oom_killed",
                                           "deployment_unavailable", "rollout_stalled", "node_not_ready",
                                           "node_pressure", "db_connections_saturated", "opaque"] },
                        "name": { "type": "string", "maxLength": 128 },
                        "source": { "type": "string", "maxLength": 128 },
                        "observed_at": timestamp_schema(),
                        "value": { "type": ["integer", "string", "number"], "maxLength": 64 },
                        "unit": { "type": "string", "maxLength": 32 },
                        "query": { "type": "string", "maxLength": 2048 }
                    }
                }
            },
            "summary": { "type": "string", "maxLength": 2048 },
            "links": { "type": "array", "maxItems": 8,
                       "items": { "type": "string", "format": "uri", "maxLength": 2048 } }
        }
    })
}

/// The properties every mutating tool shares.
fn mutating_props(props: &mut Map<String, Value>) {
    props.insert(
        "reason".into(),
        json!({ "type": "string", "maxLength": 2048,
                "description": "Why, for the human approver and the audit log. Recorded, never executed." }),
    );
    props.insert("evidence".into(), evidence_schema());
    props.insert(
        "decision_ref".into(),
        json!({ "type": "string", "maxLength": 256,
                "description": "Your own reference to the decision behind this request. Recorded; also makes a retry idempotent." }),
    );
    props.insert(
        "dry_run".into(),
        json!({ "type": "boolean",
                "description": "Evaluate everything and change nothing." }),
    );
}

fn schema(props: Map<String, Value>, required: &[&str]) -> JsonObject {
    let mut s = Map::new();
    s.insert("type".into(), json!("object"));
    s.insert("properties".into(), Value::Object(props));
    s.insert("required".into(), json!(required));
    s.insert("additionalProperties".into(), json!(false));
    s
}

fn str_prop(pattern: &str, description: &str) -> Value {
    json!({ "type": "string", "pattern": pattern, "description": description })
}

fn int_prop(minimum: i64, description: &str) -> Value {
    json!({ "type": "integer", "minimum": minimum, "description": description })
}

fn destructive(title: &str) -> ToolAnnotations {
    ToolAnnotations::with_title(title)
        .read_only(false)
        .destructive(true)
        .idempotent(false)
        .open_world(false)
}

fn read_only(title: &str) -> ToolAnnotations {
    ToolAnnotations::with_title(title)
        .read_only(true)
        .destructive(false)
        .idempotent(true)
        .open_world(false)
}

fn describe(what: &str, mutating: bool) -> String {
    if mutating {
        format!("{what} {RESULT_NOTE} {FREE_TEXT_NOTE}")
    } else {
        format!("{what} {READ_NOTE}")
    }
}

/// Every tool Guard offers, with its input schema and annotations.
pub fn tools() -> Vec<Tool> {
    let ns = || str_prop(NAMESPACE_PATTERN, "Namespace of the target.");
    let name = || str_prop(NAME_PATTERN, "Name of exactly one object.");

    let mut restart = Map::new();
    restart.insert("namespace".into(), ns());
    restart.insert("name".into(), name());
    restart.insert(
        "kind".into(),
        json!({ "type": "string", "pattern": KIND_PATTERN, "default": "Deployment",
                "description": "Deployment (default), StatefulSet or DaemonSet." }),
    );
    let mut scale = restart.clone();
    scale.insert(
        "kind".into(),
        json!({ "type": "string", "pattern": KIND_PATTERN, "default": "Deployment",
                "description": "Deployment (default) or StatefulSet." }),
    );
    scale.insert("replicas".into(), int_prop(0, "The desired replica count."));
    mutating_props(&mut restart);
    mutating_props(&mut scale);

    let mut rollback = Map::new();
    rollback.insert("namespace".into(), ns());
    rollback.insert(
        "name".into(),
        str_prop(NAME_PATTERN, "Name of the Deployment."),
    );
    rollback.insert(
        "to_revision".into(),
        int_prop(
            1,
            "Revision to roll back to; default: the previous revision.",
        ),
    );
    mutating_props(&mut rollback);

    let mut delete_pod = Map::new();
    delete_pod.insert("namespace".into(), ns());
    delete_pod.insert("name".into(), str_prop(NAME_PATTERN, "Name of the pod."));
    delete_pod.insert(
        "grace_period_seconds".into(),
        int_prop(
            1,
            "Termination grace period; a force delete (0) is not expressible.",
        ),
    );
    mutating_props(&mut delete_pod);

    let mut node = Map::new();
    node.insert("node".into(), str_prop(NAME_PATTERN, "Name of the node."));
    mutating_props(&mut node);

    let mut db = Map::new();
    db.insert("namespace".into(), ns());
    db.insert(
        "pod".into(),
        str_prop(
            NAME_PATTERN,
            "The PostgreSQL pod registered in Guard's policy.",
        ),
    );
    db.insert(
        "database".into(),
        str_prop(IDENT_PATTERN, "Only sessions of this database."),
    );
    db.insert(
        "user".into(),
        str_prop(IDENT_PATTERN, "Only sessions of this user."),
    );
    db.insert(
        "state".into(),
        json!({ "enum": ["idle_in_transaction", "idle", "any"],
                "description": "Session state to select; default idle_in_transaction." }),
    );
    db.insert(
        "min_duration_seconds".into(),
        int_prop(
            0,
            "Only sessions in that state for at least this long; default 60.",
        ),
    );
    db.insert(
        "max_connections".into(),
        int_prop(
            1,
            "Terminate at most this many, longest-running first; default 20.",
        ),
    );
    mutating_props(&mut db);

    let mut status = Map::new();
    status.insert(
        "kind".into(),
        json!({ "type": "string", "pattern": KIND_PATTERN,
                "description": "Deployment, StatefulSet, DaemonSet, Pod or Node." }),
    );
    status.insert("name".into(), name());
    status.insert(
        "namespace".into(),
        str_prop(
            NAMESPACE_PATTERN,
            "Namespace of the target; omit for a Node.",
        ),
    );

    let mut get = Map::new();
    get.insert(
        "id".into(),
        str_prop(ID_PATTERN, "The action id (`act_…`)."),
    );
    get.insert(
        "wait_seconds".into(),
        json!({ "type": "integer", "minimum": 0, "maximum": MAX_WAIT_SECONDS,
                "description": "Hold the call until the status or the outcome verdict changes, at most this long." }),
    );

    let workload_req = ["namespace", "name", "reason", "evidence"];
    vec![
        Tool::new(
            "guard_restart",
            describe(
                "Ask Guard to restart one workload (what `kubectl rollout restart` does).",
                true,
            ),
            schema(restart, &workload_req),
        )
        .annotate(destructive("Restart a workload")),
        Tool::new(
            "guard_scale",
            describe(
                "Ask Guard to set the replica count of one Deployment or StatefulSet. A decrease needs a human approval by default.",
                true,
            ),
            schema(scale, &["namespace", "name", "replicas", "reason", "evidence"]),
        )
        .annotate(destructive("Scale a workload")),
        Tool::new(
            "guard_rollback",
            describe(
                "Ask Guard to roll one Deployment back to an earlier revision (what `kubectl rollout undo` does). Needs a human approval.",
                true,
            ),
            schema(rollback, &workload_req),
        )
        .annotate(destructive("Roll back a Deployment")),
        Tool::new(
            "guard_delete_pod",
            describe(
                "Ask Guard to evict one pod (PodDisruptionBudgets apply).",
                true,
            ),
            schema(delete_pod, &workload_req),
        )
        .annotate(destructive("Delete a pod")),
        Tool::new(
            "guard_cordon",
            describe(
                "Ask Guard to cordon one node (mark it unschedulable). Needs a human approval.",
                true,
            ),
            schema(node.clone(), &["node", "reason", "evidence"]),
        )
        .annotate(destructive("Cordon a node")),
        Tool::new(
            "guard_uncordon",
            describe("Ask Guard to uncordon one node.", true),
            schema(node, &["node", "reason", "evidence"]),
        )
        .annotate(destructive("Uncordon a node")),
        Tool::new(
            "guard_terminate_db_connections",
            describe(
                "Ask Guard to terminate selected sessions on a registered PostgreSQL pod. Needs a human approval.",
                true,
            ),
            schema(db, &["namespace", "pod", "reason", "evidence"]),
        )
        .annotate(destructive("Terminate database connections")),
        Tool::new(
            "guard_status",
            describe(
                "Typed health facts about one object: replica counts, rollout state, readiness, crash loops, \
PodDisruptionBudget headroom, autoscaler and GitOps ownership, and Guard's own view (cooldown, STOP, \
freeze). Numbers and enumerations only.",
                false,
            ),
            schema(status, &["kind", "name"]),
        )
        .annotate(read_only("Status of an object")),
        Tool::new(
            "guard_list_pending",
            describe("Your own actions that are waiting for a human approval.", false),
            schema(Map::new(), &[]),
        )
        .annotate(read_only("List pending actions")),
        Tool::new(
            "guard_get_action",
            describe(
                "One of your actions by id, optionally waiting for its status or outcome to change.",
                false,
            ),
            schema(get, &["id"]),
        )
        .annotate(read_only("Get an action")),
    ]
}

// --- arguments ------------------------------------------------------------------------------

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct WorkloadArgs {
    namespace: String,
    name: String,
    #[serde(default)]
    kind: Option<String>,
    #[serde(default)]
    replicas: Option<i64>,
    #[serde(default)]
    to_revision: Option<i64>,
    #[serde(default)]
    grace_period_seconds: Option<i64>,
    reason: String,
    evidence: Map<String, Value>,
    #[serde(default)]
    decision_ref: Option<String>,
    #[serde(default)]
    dry_run: Option<bool>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct NodeArgs {
    node: String,
    reason: String,
    evidence: Map<String, Value>,
    #[serde(default)]
    decision_ref: Option<String>,
    #[serde(default)]
    dry_run: Option<bool>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct DbArgs {
    namespace: String,
    pod: String,
    #[serde(default)]
    database: Option<String>,
    #[serde(default)]
    user: Option<String>,
    #[serde(default)]
    state: Option<String>,
    #[serde(default)]
    min_duration_seconds: Option<i64>,
    #[serde(default)]
    max_connections: Option<i64>,
    reason: String,
    evidence: Map<String, Value>,
    #[serde(default)]
    decision_ref: Option<String>,
    #[serde(default)]
    dry_run: Option<bool>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct StatusArgs {
    kind: String,
    name: String,
    #[serde(default)]
    namespace: Option<String>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct NoArgs {}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct GetArgs {
    id: String,
    #[serde(default)]
    wait_seconds: Option<u64>,
}

/// What a tool call turns into.
#[derive(Debug, Clone, PartialEq)]
pub enum ToolRequest {
    /// An action request body without `requester`.
    Submit(Map<String, Value>),
    Get {
        id: String,
        wait: Option<Duration>,
    },
}

fn parse<T: DeserializeOwned>(args: &Map<String, Value>) -> Result<T, ApiError> {
    serde_json::from_value(Value::Object(args.clone()))
        .map_err(|e| ApiError::InvalidRequest(vec![FieldProblem::new("/arguments", e.to_string())]))
}

fn invalid(field: &str, problem: &str) -> ApiError {
    ApiError::InvalidRequest(vec![FieldProblem::new(field, problem)])
}

fn is_action_id(s: &str) -> bool {
    s.len() == 30
        && s.starts_with("act_")
        && s[4..].bytes().all(|b| {
            b.is_ascii_digit()
                || (b.is_ascii_uppercase() && !matches!(b, b'I' | b'L' | b'O' | b'U'))
        })
}

struct Body(Map<String, Value>);

impl Body {
    fn new(action: &str) -> Self {
        let mut m = Map::new();
        m.insert("action".into(), json!(action));
        Body(m)
    }
    fn target(mut self, namespace: Option<String>, kind: &str, name: String) -> Self {
        let mut t = Map::new();
        if let Some(ns) = namespace {
            t.insert("namespace".into(), json!(ns));
        }
        t.insert("kind".into(), json!(kind));
        t.insert("name".into(), json!(name));
        self.0.insert("target".into(), Value::Object(t));
        self
    }
    fn params(mut self, params: Map<String, Value>) -> Self {
        self.0.insert("params".into(), Value::Object(params));
        self
    }
    fn common(
        mut self,
        reason: String,
        evidence: Map<String, Value>,
        decision_ref: Option<String>,
        dry_run: Option<bool>,
    ) -> Self {
        self.0.insert("reason".into(), json!(reason));
        self.0.insert("evidence".into(), Value::Object(evidence));
        if let Some(d) = decision_ref {
            self.0.insert("decision_ref".into(), json!(d));
        }
        if let Some(d) = dry_run {
            self.0.insert("options".into(), json!({ "dry_run": d }));
        }
        self
    }
}

fn opt(params: &mut Map<String, Value>, key: &str, v: Option<impl Into<Value>>) {
    if let Some(v) = v {
        params.insert(key.into(), v.into());
    }
}

/// Turn one tool call into a request. Only the shape of the arguments is checked here (known keys,
/// JSON types, required keys); names, bounds and evidence are judged by Guard, so that a refusal there
/// is recorded like any other.
pub fn tool_request(tool: &str, args: &Map<String, Value>) -> Result<ToolRequest, ApiError> {
    let submit = |b: Body| Ok(ToolRequest::Submit(b.0));
    match tool {
        "guard_restart" | "guard_scale" | "guard_rollback" | "guard_delete_pod" => {
            let a: WorkloadArgs = parse(args)?;
            let mut params = Map::new();
            let (action, kind) = match tool {
                "guard_restart" => {
                    if a.replicas.is_some()
                        || a.to_revision.is_some()
                        || a.grace_period_seconds.is_some()
                    {
                        return Err(invalid("/arguments", "unknown field for guard_restart"));
                    }
                    ("restart", a.kind.unwrap_or_else(|| "Deployment".into()))
                }
                "guard_scale" => {
                    if a.to_revision.is_some() || a.grace_period_seconds.is_some() {
                        return Err(invalid("/arguments", "unknown field for guard_scale"));
                    }
                    let r = a.replicas.ok_or_else(|| {
                        invalid("/arguments/replicas", "missing field `replicas`")
                    })?;
                    params.insert("replicas".into(), json!(r));
                    ("scale", a.kind.unwrap_or_else(|| "Deployment".into()))
                }
                "guard_rollback" => {
                    if a.kind.is_some() || a.replicas.is_some() || a.grace_period_seconds.is_some()
                    {
                        return Err(invalid("/arguments", "unknown field for guard_rollback"));
                    }
                    opt(&mut params, "to_revision", a.to_revision);
                    ("rollback", "Deployment".to_string())
                }
                _ => {
                    if a.kind.is_some() || a.replicas.is_some() || a.to_revision.is_some() {
                        return Err(invalid("/arguments", "unknown field for guard_delete_pod"));
                    }
                    opt(&mut params, "grace_period_seconds", a.grace_period_seconds);
                    ("delete_pod", "Pod".to_string())
                }
            };
            submit(
                Body::new(action)
                    .target(Some(a.namespace), &kind, a.name)
                    .params(params)
                    .common(a.reason, a.evidence, a.decision_ref, a.dry_run),
            )
        }
        "guard_cordon" | "guard_uncordon" => {
            let a: NodeArgs = parse(args)?;
            let action = if tool == "guard_cordon" {
                "cordon"
            } else {
                "uncordon"
            };
            submit(
                Body::new(action)
                    .target(None, "Node", a.node)
                    .params(Map::new())
                    .common(a.reason, a.evidence, a.decision_ref, a.dry_run),
            )
        }
        "guard_terminate_db_connections" => {
            let a: DbArgs = parse(args)?;
            let mut params = Map::new();
            opt(&mut params, "database", a.database);
            opt(&mut params, "user", a.user);
            opt(&mut params, "state", a.state);
            opt(&mut params, "min_duration_seconds", a.min_duration_seconds);
            opt(&mut params, "max_connections", a.max_connections);
            submit(
                Body::new("terminate_db_connections")
                    .target(Some(a.namespace), "Pod", a.pod)
                    .params(params)
                    .common(a.reason, a.evidence, a.decision_ref, a.dry_run),
            )
        }
        "guard_status" => {
            let a: StatusArgs = parse(args)?;
            submit(
                Body::new("status")
                    .target(a.namespace, &a.kind, a.name)
                    .params(Map::new()),
            )
        }
        "guard_list_pending" => {
            let _: NoArgs = parse(args)?;
            submit(Body::new("list_pending"))
        }
        "guard_get_action" => {
            let a: GetArgs = parse(args)?;
            if !is_action_id(&a.id) {
                return Err(invalid(
                    "/arguments/id",
                    "not an action id (act_ and a ULID)",
                ));
            }
            if a.wait_seconds.is_some_and(|w| w > MAX_WAIT_SECONDS) {
                return Err(invalid("/arguments/wait_seconds", "at most 60"));
            }
            Ok(ToolRequest::Get {
                id: a.id,
                wait: a.wait_seconds.map(Duration::from_secs),
            })
        }
        _ => Err(ApiError::NotFound),
    }
}

// --- results --------------------------------------------------------------------------------

/// The one line of text of a tool result: the status in capitals, the first reason, the id.
pub fn status_line(r: &ActionResource) -> String {
    let status = r.status.as_str().to_ascii_uppercase();
    let mut line = match r.reasons.first() {
        Some(reason) => format!("{status} {}: {}", reason.code.as_str(), reason.message),
        None => status,
    };
    line.push_str(&format!(" [{}]", r.id));
    // One line: Guard's messages never hold control characters, but make sure.
    line.chars()
        .map(|c| if c.is_control() { ' ' } else { c })
        .collect()
}

fn resource_result(r: &ActionResource) -> CallToolResult {
    let value = serde_json::to_value(r).unwrap_or(Value::Null);
    let mut out = CallToolResult::structured(value);
    out.content = vec![ContentBlock::text(status_line(r))];
    out
}

/// A protocol or transport failure (an HTTP error of API.md section 9): `isError` is set.
fn error_result(e: &ApiError) -> CallToolResult {
    let mut err = json!({ "code": e.code(), "message": e.to_string() });
    if let ApiError::InvalidRequest(problems) = e {
        err["details"] = serde_json::to_value(problems).unwrap_or(Value::Null);
        let text: Vec<String> = problems
            .iter()
            .map(|p| format!("{}: {}", p.field, p.problem))
            .collect();
        err["message"] = json!(format!("invalid request: {}", text.join("; ")));
    }
    if let ApiError::RateLimited {
        retry_after_seconds,
    } = e
    {
        err["retry_after_seconds"] = json!(retry_after_seconds);
    }
    let line = format!(
        "ERROR {}: {}",
        e.code(),
        err["message"].as_str().unwrap_or_default()
    );
    let mut out = CallToolResult::structured_error(json!({ "error": err }));
    out.content = vec![ContentBlock::text(line)];
    out
}

// --- the handler ----------------------------------------------------------------------------

/// The MCP server handler.
#[derive(Clone)]
pub struct GuardMcp {
    backend: Arc<dyn McpBackend>,
}

impl GuardMcp {
    pub fn new(backend: Arc<dyn McpBackend>) -> Self {
        GuardMcp { backend }
    }

    /// Run one tool call against the backend. `caller` is the authenticated principal, if the transport
    /// has one.
    pub async fn call(
        &self,
        caller: Option<&Principal>,
        tool: &str,
        args: &Map<String, Value>,
    ) -> Result<ActionResource, ApiError> {
        let req = match tool_request(tool, args) {
            Ok(r) => r,
            Err(e) => {
                let bytes = serde_json::to_vec(args).unwrap_or_default();
                self.backend.rejected(caller, &e.code(), &bytes).await;
                return Err(e);
            }
        };
        match req {
            ToolRequest::Submit(body) => self.backend.submit(caller, body).await,
            ToolRequest::Get { id, wait } => self.backend.get(caller, &id, wait).await,
        }
    }
}

const INSTRUCTIONS: &str = "ODYS Guard is the only way to change this Kubernetes cluster. Each tool \
asks for one typed action; Guard decides from its policy and the live cluster state, and may \
execute it, ask a human for approval, deny it or block it. No tool approves anything: approvals are \
given by a human operator outside this conversation. Free text you send (reason, evidence) is \
recorded and shown to that human; it is never executed and never changes a decision.";

/// The principal the bearer middleware attached to the HTTP request, if any.
fn caller_of(ctx: &RequestContext<RoleServer>) -> Option<Principal> {
    ctx.extensions
        .get::<http::request::Parts>()
        .and_then(|parts| parts.extensions.get::<Principal>())
        .cloned()
}

impl ServerHandler for GuardMcp {
    fn get_info(&self) -> ServerConfig {
        ServerConfig::new(ServerCapabilities::builder().enable_tools().build())
            .with_server_info(Implementation::new("odys-guard", guard_core::GUARD_VERSION))
            .with_instructions(INSTRUCTIONS)
    }

    fn list_tools(
        &self,
        _request: Option<PaginatedRequestParams>,
        _context: RequestContext<RoleServer>,
    ) -> impl Future<Output = Result<ListToolsResult, McpError>> + MaybeSendFuture + '_ {
        std::future::ready(Ok(ListToolsResult::with_all_items(tools())))
    }

    fn get_tool(&self, name: &str) -> Option<Tool> {
        tools().into_iter().find(|t| t.name == name)
    }

    async fn call_tool(
        &self,
        request: CallToolRequestParams,
        context: RequestContext<RoleServer>,
    ) -> Result<CallToolResponse, McpError> {
        let tool = request.name.to_string();
        if !TOOL_NAMES.contains(&tool.as_str()) {
            return Err(McpError::invalid_params(
                format!("unknown tool: {}", tool.escape_debug()),
                None,
            ));
        }
        let caller = caller_of(&context);
        let args = request.arguments.unwrap_or_default();
        let result = match self.call(caller.as_ref(), &tool, &args).await {
            Ok(resource) => resource_result(&resource),
            Err(e) => error_result(&e),
        };
        Ok(CallToolResponse::Complete(result))
    }
}

// --- transports -----------------------------------------------------------------------------

/// Serve MCP on any byte stream (stdio, or an in-memory pipe in tests) until the peer closes it.
pub async fn serve_io<T>(backend: Arc<dyn McpBackend>, io: T) -> Result<(), String>
where
    T: tokio::io::AsyncRead + tokio::io::AsyncWrite + Send + 'static,
{
    let running = GuardMcp::new(backend)
        .serve(io)
        .await
        .map_err(|e| format!("MCP initialisation failed: {e}"))?;
    running
        .waiting()
        .await
        .map(|_| ())
        .map_err(|e| format!("MCP session ended with an error: {e}"))
}

/// `guard mcp`: MCP over stdin and stdout.
pub async fn serve_stdio(backend: Arc<dyn McpBackend>) -> Result<(), String> {
    serve_io(
        backend,
        tokio::io::join(tokio::io::stdin(), tokio::io::stdout()),
    )
    .await
}

/// The `/mcp` endpoint of the agent listener (streamable HTTP), backed by the engine, behind the same
/// middleware as `/v1/*` ([`http_api::require_requester`]: readiness, bearer authentication, credential
/// class, rate limit), which puts the caller's [`Principal`] into the request extensions. Merge the
/// result into the agent router.
///
/// Requests whose `Host` is not in `mcp.allowed_hosts` are refused (DNS rebinding), and so is every
/// request that carries an `Origin` header: agents are not browsers. An empty `allowed_hosts` is a
/// configuration error rather than "allow every host".
pub fn router(state: AgentState, cfg: &McpConfig) -> Result<axum::Router, String> {
    if cfg.allowed_hosts.is_empty() || cfg.allowed_hosts.iter().any(|h| h.trim().is_empty()) {
        return Err(
            "mcp.allowed_hosts must list at least one host name, and no empty entry".into(),
        );
    }
    let backend: Arc<dyn McpBackend> = Arc::new(EmbeddedBackend::new(state.api.clone()));
    let config = StreamableHttpServerConfig::default()
        .with_allowed_hosts(cfg.allowed_hosts.clone())
        .enforce_origin_validation()
        .with_max_request_body_bytes(limits::BODY_BYTES);
    let service = StreamableHttpService::new(
        move || Ok(GuardMcp::new(backend.clone())),
        Arc::new(LocalSessionManager::default()),
        config,
    );
    Ok(axum::Router::new()
        .route_service(MCP_PATH, service)
        .route_layer(axum::middleware::from_fn_with_state(
            state,
            http_api::require_requester,
        )))
}
