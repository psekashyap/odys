//! A mock [`GuardApi`] and helpers shared by the HTTP tests.
#![allow(
    dead_code,
    clippy::unwrap_used,
    clippy::expect_used,
    clippy::type_complexity
)]

use async_trait::async_trait;
use axum::Router;
use axum::body::Body;
use axum::extract::connect_info::MockConnectInfo;
use axum::http::{Request, Response};
use guard_audit::{AnchorHead, Dur, Record};
use guard_core::kernel::ListFilter;
use guard_core::principal::Principal;
use guard_core::reason::{Decision, Mode, Phase, Reason, ReasonCode, Status};
use guard_core::request::{ActionSel, ValidatedRequest};
use guard_core::resource::{ActionList, ActionResource, ApprovalState, ApprovalView, RequesterRef};
use guard_server::api::{ApiError, ApprovalCard, GuardApi, GuardStatus, Submitted, VersionInfo};
use guard_server::auth::{Authenticator, TokenTable};
use serde_json::{Value, json};
use std::net::SocketAddr;
use std::sync::{Arc, Mutex};
use std::time::Duration;
use tower::ServiceExt;

pub const AGENT_TOKEN: &str = "ogd_agent_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
pub const AGENT2_TOKEN: &str = "ogd_agent_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb";
pub const OP_TOKEN: &str = "ogd_op_cccccccccccccccccccccccccccccccccccccccccccccccccccc";
pub const ID1: &str = "act_01JEKM3V7Q2H8ZP0T4W6XN9RDC";
pub const ID2: &str = "act_01JEKQ1B5T9M3C7A2D8F6G4H0J";
pub const HASH1: &str = "sha256:9a3f000000000000000000000000000000000000000000000000000000000ae1";

pub fn principal(s: &str) -> Principal {
    Principal::parse(s).unwrap()
}

pub fn resource(id: &str, requester: &str, status: Status) -> ActionResource {
    ActionResource {
        id: id.into(),
        status,
        phase: if status == Status::PendingApproval {
            Phase::AwaitingApproval
        } else {
            Phase::Closed
        },
        decision: match status {
            Status::PendingApproval => Decision::RequireApproval,
            Status::Denied => Decision::Deny,
            Status::Blocked => Decision::Block,
            _ => Decision::Allow,
        },
        mode: Mode::Enforce,
        action: "restart".into(),
        target: Some(json!({"namespace": "shop", "kind": "Deployment", "name": "checkout"})),
        params: json!({}),
        requester: RequesterRef {
            id: requester.into(),
        },
        decision_ref: None,
        action_hash: HASH1.into(),
        reasons: vec![Reason::new(ReasonCode::AutoTier, "restart is tier auto")],
        approval: (status == Status::PendingApproval).then(|| ApprovalView {
            state: ApprovalState::Pending,
            requested_at: "2026-12-08T10:21:00Z".into(),
            expires_at: "2026-12-08T10:36:00Z".into(),
            decided_at: None,
            decided_by: None,
            how_to_approve: format!("guard approve {id}"),
        }),
        outcome: None,
        result: None,
        compensates: None,
        audit_ref: AnchorHead {
            seq: 7,
            hash: HASH1.into(),
        },
        retry_after_seconds: None,
        created_at: "2026-12-08T10:15:08Z".into(),
        updated_at: "2026-12-08T10:15:08Z".into(),
    }
}

pub fn card(id: &str, reason_text: &str) -> ApprovalCard {
    ApprovalCard {
        resource: resource(id, "agent:odys", Status::PendingApproval),
        verified: json!({
            "action": "rollback",
            "target": {"namespace": "shop", "kind": "Deployment", "name": "checkout", "uid": "0b0f3c1e"},
            "pins": {"from_revision": 7, "to_revision": 6},
        }),
        claimed: json!({
            "reason": reason_text,
            "decision_ref": "odys:decision:1",
            "evidence": {"summary": "3 of 4 pods crashlooping"},
        }),
        live_gates: vec![Reason::new(
            ReasonCode::CooldownActive,
            "cooldown on shop/Deployment/checkout",
        )],
    }
}

#[derive(Default)]
pub struct MockApi {
    pub not_ready: Mutex<Option<String>>,
    pub recovery: Mutex<Option<String>>,
    pub submit_error: Mutex<Option<ApiError>>,
    pub replay: Mutex<bool>,
    pub submits: Mutex<Vec<(ValidatedRequest, Option<String>)>>,
    pub rejections: Mutex<Vec<(Principal, String, usize)>>,
    pub resources: Mutex<Vec<ActionResource>>,
    pub gets: Mutex<Vec<(Principal, String, Option<Duration>)>>,
    pub lists: Mutex<Vec<(Principal, ListFilter)>>,
    pub cards: Mutex<Vec<ApprovalCard>>,
    pub decisions: Mutex<Vec<(Principal, String, bool, String, Option<String>)>>,
    pub calls: Mutex<Vec<String>>,
}

impl MockApi {
    pub fn new() -> Arc<Self> {
        Arc::new(MockApi::default())
    }
    fn call(&self, name: &str) {
        self.calls.lock().unwrap().push(name.to_string());
    }
    pub fn called(&self, name: &str) -> bool {
        self.calls.lock().unwrap().iter().any(|c| c == name)
    }
}

fn status_now(m: &MockApi) -> GuardStatus {
    GuardStatus {
        ready: m.not_ready.lock().unwrap().is_none(),
        recovery_mode: m.recovery.lock().unwrap().clone(),
        recovery_detail: None,
        not_ready: None,
        anchored: None,
        stop: false,
        stop_configmap: None,
        freeze_until: None,
        mode: "enforce".into(),
        admission_validation_actions: vec!["Warn".into(), "Audit".into()],
        admission_observing_only: true,
        admission_stop: false,
        head: None,
        anchor: "none".into(),
        pending: 1,
        policy_sha256: HASH1.into(),
    }
}

#[async_trait]
impl GuardApi for MockApi {
    async fn submit(
        &self,
        req: ValidatedRequest,
        idempotency_key: Option<String>,
    ) -> Result<Submitted, ApiError> {
        self.call("submit");
        if let Some(e) = self.submit_error.lock().unwrap().clone() {
            return Err(e);
        }
        let status = match &req.action {
            ActionSel::Known { name } if name.as_str() == "scale" => Status::PendingApproval,
            ActionSel::Unknown { .. } => Status::Denied,
            _ => Status::Executed,
        };
        let r = resource(ID1, &req.principal.to_string(), status);
        self.submits.lock().unwrap().push((req, idempotency_key));
        Ok(Submitted {
            resource: r,
            replay: *self.replay.lock().unwrap(),
        })
    }
    async fn record_rejection(&self, principal: &Principal, code: &str, body: &[u8]) {
        self.rejections
            .lock()
            .unwrap()
            .push((principal.clone(), code.to_string(), body.len()));
    }
    async fn get(
        &self,
        principal: &Principal,
        id: &str,
        wait: Option<Duration>,
    ) -> Result<ActionResource, ApiError> {
        self.gets
            .lock()
            .unwrap()
            .push((principal.clone(), id.to_string(), wait));
        self.resources
            .lock()
            .unwrap()
            .iter()
            .find(|r| r.id == id && r.requester.id == principal.to_string())
            .cloned()
            .ok_or(ApiError::NotFound)
    }
    async fn list(
        &self,
        principal: &Principal,
        filter: ListFilter,
    ) -> Result<ActionList, ApiError> {
        self.lists
            .lock()
            .unwrap()
            .push((principal.clone(), filter.clone()));
        let items = self
            .resources
            .lock()
            .unwrap()
            .iter()
            .filter(|r| r.requester.id == principal.to_string())
            .filter(|r| filter.status.is_none_or(|s| s == r.status))
            .cloned()
            .collect();
        Ok(ActionList { items, next: None })
    }
    async fn policy_view(&self, principal: &Principal) -> Result<Value, ApiError> {
        Ok(
            json!({"mode": "enforce", "namespaces": ["shop"], "actions": {}, "policy_sha256": HASH1, "for": principal.to_string()}),
        )
    }
    async fn version(&self, principal: &Principal) -> Result<VersionInfo, ApiError> {
        Ok(VersionInfo {
            version: "0.1.0".into(),
            api: "v1".into(),
            policy_sha256: HASH1.into(),
            chain_id: "chain".into(),
            principal: principal.to_string(),
        })
    }
    async fn pending(&self) -> Result<Vec<ApprovalCard>, ApiError> {
        self.call("pending");
        Ok(self.cards.lock().unwrap().clone())
    }
    async fn show(&self, id: &str) -> Result<ApprovalCard, ApiError> {
        self.call("show");
        self.cards
            .lock()
            .unwrap()
            .iter()
            .find(|c| c.resource.id == id)
            .cloned()
            .ok_or(ApiError::NotFound)
    }
    async fn decide(
        &self,
        operator: &Principal,
        id: &str,
        approve: bool,
        shown_hash: &str,
        message: Option<String>,
    ) -> Result<ActionResource, ApiError> {
        self.call("decide");
        let card = self.show(id).await?;
        self.decisions.lock().unwrap().push((
            operator.clone(),
            id.to_string(),
            approve,
            shown_hash.to_string(),
            message,
        ));
        if approve && shown_hash != card.resource.action_hash {
            return Err(ApiError::Refused {
                code: "action_hash_mismatch".into(),
                message: "the hash shown is not the action's hash".into(),
            });
        }
        let mut r = card.resource;
        r.status = if approve {
            Status::Executed
        } else {
            Status::Denied
        };
        Ok(r)
    }
    async fn stop(&self, _: &Principal, _: Option<String>) -> Result<GuardStatus, ApiError> {
        self.call("stop");
        let mut s = status_now(self);
        s.stop = true;
        Ok(s)
    }
    async fn resume(&self, _: &Principal) -> Result<GuardStatus, ApiError> {
        self.call("resume");
        Ok(status_now(self))
    }
    async fn freeze(
        &self,
        _: &Principal,
        duration: Dur,
        _: Option<String>,
    ) -> Result<GuardStatus, ApiError> {
        self.call(&format!("freeze:{}", duration.0));
        let mut s = status_now(self);
        s.freeze_until = Some("2026-12-08T12:00:00Z".into());
        Ok(s)
    }
    async fn unfreeze(&self, _: &Principal) -> Result<GuardStatus, ApiError> {
        self.call("unfreeze");
        Ok(status_now(self))
    }
    async fn status(&self) -> GuardStatus {
        status_now(self)
    }
    async fn audit_head(&self) -> Option<AnchorHead> {
        Some(AnchorHead {
            seq: 42,
            hash: HASH1.into(),
        })
    }
    async fn audit_show(&self, seq: u64) -> Result<Record, ApiError> {
        if seq != 42 {
            return Err(ApiError::NotFound);
        }
        serde_json::from_value(json!({
            "v": 1, "seq": 42, "ts": "2026-12-08T10:15:08.000Z", "type": "stop_set",
            "data": {}, "prev": HASH1, "hash": HASH1
        }))
        .map_err(|e| ApiError::Internal(e.to_string()))
    }
    async fn audit_verify(&self) -> Result<Option<AnchorHead>, ApiError> {
        self.call("audit_verify");
        Ok(self.audit_head().await)
    }
    async fn accept_loss(&self, _: &Principal) -> Result<GuardStatus, ApiError> {
        self.call("accept_loss");
        Ok(status_now(self))
    }
    fn ready(&self) -> Result<(), String> {
        match self.not_ready.lock().unwrap().clone() {
            Some(why) => Err(why),
            None => Ok(()),
        }
    }
    fn metrics(&self) -> String {
        "guard_pending_approvals 1\n".into()
    }
}

pub fn authenticator() -> Authenticator {
    Authenticator::new(
        TokenTable::from_tokens([
            (principal("agent:odys"), AGENT_TOKEN),
            (principal("agent:other"), AGENT2_TOKEN),
        ]),
        TokenTable::from_tokens([(principal("operator:alice"), OP_TOKEN)]),
    )
}

/// Add a fixed peer address, as `into_make_service_with_connect_info` would.
pub fn with_peer(router: Router) -> Router {
    router.layer(MockConnectInfo(SocketAddr::from(([10, 0, 0, 1], 40000))))
}

pub async fn send(router: &Router, req: Request<Body>) -> Response<Body> {
    router.clone().oneshot(req).await.unwrap()
}

pub async fn body_bytes(resp: Response<Body>) -> Vec<u8> {
    axum::body::to_bytes(resp.into_body(), 4 * 1024 * 1024)
        .await
        .unwrap()
        .to_vec()
}

pub async fn body_json(resp: Response<Body>) -> Value {
    let b = body_bytes(resp).await;
    serde_json::from_slice(&b)
        .unwrap_or_else(|_| panic!("not JSON: {}", String::from_utf8_lossy(&b)))
}

/// Assert the `Error` body of API.md section 16 and return it.
pub async fn assert_error(resp: Response<Body>, status: u16, code: &str) -> Value {
    assert_eq!(resp.status().as_u16(), status, "status for {code}");
    let v = body_json(resp).await;
    assert_eq!(v["error"]["code"], code, "{v}");
    assert!(v["error"]["message"].is_string(), "{v}");
    assert!(
        v["error"]["request_id"]
            .as_str()
            .is_some_and(|s| s.starts_with("req_")),
        "{v}"
    );
    v
}

pub fn restart_body(requester: &str) -> Value {
    json!({
        "action": "restart",
        "target": {"namespace": "shop", "kind": "Deployment", "name": "checkout"},
        "params": {},
        "requester": {"id": requester},
        "reason": "pods are crash-looping",
        "decision_ref": "odys:decision:1"
    })
}
