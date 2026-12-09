//! What one refused request may cost (review findings INPUT-1 and INPUT-2): params that fail
//! validation are recorded and kept like those of an unknown action, at most 1 KiB plus a digest, with
//! a bounded list of problems. A request under the 64 KiB body limit is never recorded as more than
//! the body, and refused requests do not grow the process by megabytes each.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

mod engine_support;

use engine_support::*;
use guard_audit::RecordType;
use guard_core::principal::Principal;
use guard_core::reason::Status;
use guard_core::request::limits;
use guard_server::api::GuardApi;
use serde_json::{Map, Value, json};

/// A principal that authenticates but is not listed in `requesters[]`.
fn unlisted() -> Principal {
    Principal::Agent("stranger".into())
}

fn json_len<T: serde::Serialize>(v: &T) -> usize {
    serde_json::to_vec(v).unwrap().len()
}

fn rss() -> usize {
    let statm = std::fs::read_to_string("/proc/self/statm").unwrap();
    let pages: usize = statm.split_whitespace().nth(1).unwrap().parse().unwrap();
    pages * 4096
}

/// A `restart` under the body limit whose `params` are `params`.
fn restart(h: &H, p: &Principal, params: Map<String, Value>) -> Value {
    let b = h.body(p, "restart", "web", Value::Object(params));
    assert!(json_len(&b) <= limits::BODY_BYTES, "{}", json_len(&b));
    b
}

/// 7,400 distinct three-character member names.
fn many_members() -> Map<String, Value> {
    const A: &[u8] = b"abcdefghijklmnopqrstuvwxyz0123456789";
    (0..7400usize)
        .map(|i| {
            let c = |d: usize| A[(i / d) % 36] as char;
            (format!("{}{}{}", c(1296), c(36), c(1)), json!(0))
        })
        .collect()
}

/// Sixteen members (the most `params` may hold) whose names are 2,000 characters long each.
fn long_member_names() -> Map<String, Value> {
    (0..16)
        .map(|i| (format!("{i:02}{}", "k".repeat(1_998)), json!(0)))
        .collect()
}

async fn request_received_len(h: &H, id: &str) -> usize {
    let rec = h
        .records()
        .into_iter()
        .find(|x| x.ty == RecordType::RequestReceived && x.action_id.as_deref() == Some(id))
        .unwrap();
    json_len(&rec)
}

#[tokio::test]
async fn refused_params_are_recorded_capped_with_a_bounded_list_of_problems() {
    for params in [many_members(), long_member_names()] {
        let h = H::new().await;
        let p = unlisted();
        let r = h
            .engine
            .submit(h.req(&p, restart(&h, &p, params)), None)
            .await
            .unwrap()
            .resource;
        assert_status(&r, Status::Denied);
        let len = request_received_len(&h, &r.id).await;
        assert!(len <= 8 * 1024, "request_received is {len} bytes");
        // What the agent is answered and what the operator is shown are bounded too.
        assert!(
            json_len(&r) <= 8 * 1024,
            "the answer is {} bytes",
            json_len(&r)
        );
        let card = h.engine.show(&r.id).await.unwrap();
        assert!(json_len(&card.verified) <= 8 * 1024);
        // The capped form names the size and the digest of what was sent.
        assert!(
            card.verified["params"]["sha256"].is_string(),
            "{}",
            card.verified["params"]
        );
        assert!(card.verified["params"]["bytes"].as_u64().unwrap() > 30_000);
        h.verify().await;
    }
}

#[tokio::test]
async fn small_refused_params_are_recorded_as_sent() {
    let h = H::new().await;
    let p = agent();
    let params: Map<String, Value> = [("replicas".to_string(), json!(3))].into_iter().collect();
    let r = h
        .engine
        .submit(h.req(&p, restart(&h, &p, params)), None)
        .await
        .unwrap()
        .resource;
    assert_status(&r, Status::Denied);
    let card = h.engine.show(&r.id).await.unwrap();
    assert_eq!(card.verified["params"], json!({"replicas": 3}));
}

#[tokio::test]
async fn refused_requests_do_not_grow_the_process_by_megabytes_each() {
    const N: usize = 20;
    let h = H::new().await;
    let p = unlisted();
    let send = || async {
        let r = h
            .engine
            .submit(h.req(&p, restart(&h, &p, many_members())), None)
            .await
            .unwrap()
            .resource;
        assert_status(&r, Status::Denied);
        r
    };
    // Warm up the allocator.
    let first = send().await;
    let before = rss();
    for _ in 0..N {
        send().await;
    }
    let per_request = rss().saturating_sub(before) / N;
    // 9.7 MiB each before the cap.
    assert!(
        per_request < 256 * 1024,
        "resident memory grew by {} KiB per refused request",
        per_request / 1024
    );
    // The same after a restart: the state is rebuilt from the capped records.
    let h = h.restart().await;
    let card = h.engine.show(&first.id).await.unwrap();
    assert!(json_len(&card.verified) <= 8 * 1024);
}
