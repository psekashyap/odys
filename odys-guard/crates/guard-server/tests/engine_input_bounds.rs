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
    // The same for refused evidence (7.3 MiB each before its problems were bounded). Measured in this
    // test, after the first: the resident size is the whole process's, so two tests that measured it
    // at once would count each other.
    let send = || async {
        let body = evidence_with_thousands_of_bad_links(&p);
        let r = h
            .engine
            .submit(validated(&body, &p), None)
            .await
            .unwrap()
            .resource;
        assert_status(&r, Status::Denied);
    };
    send().await;
    let before = rss();
    for _ in 0..N {
        send().await;
    }
    let per_request = rss().saturating_sub(before) / N;
    assert!(
        per_request < 256 * 1024,
        "resident memory grew by {} KiB per request with refused evidence",
        per_request / 1024
    );
    // The same after a restart: the state is rebuilt from the capped records.
    let h = h.restart().await;
    let card = h.engine.show(&first.id).await.unwrap();
    assert!(json_len(&card.verified) <= 8 * 1024);
}

/// A `restart` whose `evidence` is `{"links":[0,0,0,...]}` just under the 16 KiB evidence limit: every
/// element is two bytes on the wire and, unbounded, one recorded problem.
fn evidence_with_thousands_of_bad_links(p: &Principal) -> Value {
    let n = (limits::EVIDENCE_BYTES - r#"{"links":[]}"#.len()) / 2;
    let body = json!({
        "action": "restart",
        "target": {"namespace": NS, "kind": "Deployment", "name": "web"},
        "requester": {"id": p.to_string()},
        "reason": "r",
        "evidence": {"links": vec![json!(0); n]},
    });
    assert!(json_len(&body["evidence"]) <= limits::EVIDENCE_BYTES);
    body
}

fn validated(body: &Value, p: &Principal) -> guard_core::request::ValidatedRequest {
    let parsed =
        guard_core::request::parse_strict_json(&serde_json::to_vec(body).unwrap()).unwrap();
    guard_core::request::validate(&parsed, p).unwrap()
}

/// Review finding V2-INPUT-1: the problems of refused evidence were recorded one per offending element,
/// so a 16.6 kB request was recorded as about half a megabyte.
#[tokio::test]
async fn refused_evidence_is_recorded_with_a_bounded_list_of_problems() {
    let h = H::new().await;
    let p = unlisted();
    let body = evidence_with_thousands_of_bad_links(&p);
    let sent = json_len(&body);
    let r = h
        .engine
        .submit(validated(&body, &p), None)
        .await
        .unwrap()
        .resource;
    assert_status(&r, Status::Denied);

    let rec = h
        .records()
        .into_iter()
        .find(|x| x.ty == RecordType::RequestReceived && x.action_id.as_deref() == Some(&r.id))
        .unwrap();
    let problems = rec.data["evidence"]["problems"].as_array().unwrap();
    assert!(problems.len() <= 33, "{} problems recorded", problems.len());
    assert!(
        problems
            .last()
            .is_some_and(|l| l["problem"].as_str().unwrap().contains("not listed")),
        "the list says that it was cut: {:?}",
        problems.last()
    );
    let recorded = json_len(&rec);
    assert!(
        recorded <= sent + 8 * 1024,
        "a {sent} byte request is recorded as {recorded} bytes"
    );
    assert!(
        json_len(&r) <= 8 * 1024,
        "the answer is {} bytes",
        json_len(&r)
    );
    let card = h.engine.show(&r.id).await.unwrap();
    assert!(json_len(&card.claimed) <= sent + 8 * 1024);
    h.verify().await;
}

/// A long unknown member name in evidence is cut like one in params.
#[tokio::test]
async fn a_long_unknown_evidence_member_name_is_cut_in_its_problem() {
    let h = H::new().await;
    let p = unlisted();
    let mut body = evidence_with_thousands_of_bad_links(&p);
    body["evidence"] = json!({ "k".repeat(2_000): 1 });
    let r = h
        .engine
        .submit(validated(&body, &p), None)
        .await
        .unwrap()
        .resource;
    let rec = h
        .records()
        .into_iter()
        .find(|x| x.ty == RecordType::RequestReceived && x.action_id.as_deref() == Some(&r.id))
        .unwrap();
    for pr in rec.data["evidence"]["problems"].as_array().unwrap() {
        assert!(pr["field"].as_str().unwrap().len() <= 128, "{pr}");
    }
}

/// Review finding V2-INPUT-2: a member name is the agent's text. It was cut to 64 bytes and escaped as
/// a JSON pointer BEFORE the redactor saw it, so a credential in a name (a database URL whose `@` fell
/// after the cut, or any URL, whose `/` became `~1`) reached the log in clear in the list of problems.
#[tokio::test]
async fn a_secret_in_a_member_name_is_redacted_in_the_recorded_problems() {
    let h = H::new().await;
    let p = agent();
    let password = "Tr0ub4dor-and-3-horses";
    let url = format!("postgres://app:{password}@db.internal:5432/orders");
    // Padded so that a cut at byte 64 falls right after the password, before the `@`.
    let lead = "postgres://app:".len() + password.len();
    let long_url_name = format!("{}{url}", "x".repeat(64 - lead));
    let gh_secret = "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6Q7r8";
    let gh_name = format!("{}.ghp_{gh_secret}", "y".repeat(64 - 1 - 4 - 29));
    let names = [url.clone(), long_url_name, gh_name];
    for n in &names {
        let (out, hit) = guard_audit::redact::redact_str(n);
        assert!(hit && out.contains("[REDACTED:"), "{out}");
    }

    // In params.
    let params: Map<String, Value> = names.iter().map(|n| (n.clone(), json!(1))).collect();
    let r = h
        .engine
        .submit(h.req(&p, restart(&h, &p, params)), None)
        .await
        .unwrap()
        .resource;
    assert_status(&r, Status::Denied);
    // In evidence.
    let mut body = h.body(&p, "restart", "web", json!({}));
    let ev: Map<String, Value> = names.iter().map(|n| (n.clone(), json!(1))).collect();
    body["evidence"] = Value::Object(ev);
    let r2 = h
        .engine
        .submit(validated(&body, &p), None)
        .await
        .unwrap()
        .resource;

    for id in [&r.id, &r2.id] {
        let rec = h
            .records()
            .into_iter()
            .find(|x| x.ty == RecordType::RequestReceived && x.action_id.as_deref() == Some(id))
            .unwrap();
        let text = rec.data.to_string();
        assert!(!text.contains(password), "{text}");
        assert!(!text.contains(&gh_secret[..20]), "{text}");
        assert!(text.contains("[REDACTED:"), "{text}");
    }
    for res in [&r, &r2] {
        let answer = serde_json::to_string(res).unwrap();
        assert!(!answer.contains(password), "{answer}");
    }
    let mut raw = String::new();
    for e in std::fs::read_dir(&h.dir).unwrap() {
        let path = e.unwrap().path();
        if path.is_file() {
            raw.push_str(&String::from_utf8_lossy(&std::fs::read(&path).unwrap()));
        }
    }
    assert!(
        !raw.contains(password),
        "the password is in the audit log file"
    );
    assert!(!raw.contains(&gh_secret[..20]));
}
