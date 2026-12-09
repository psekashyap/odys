//! Review finding V2-LISTENER-1: the listener bounds covered the request head only. Once a whole head
//! had arrived, the connection's slot was held for as long as the body took, and a caller that sent
//! a head promising a body and then stalled held the slot without end. A body now has
//! `BODY_READ_TIMEOUT` to arrive.
#![allow(clippy::unwrap_used, clippy::expect_used, clippy::panic)]

mod http_support;

use guard_server::http_api::{self, AgentState, ConnLimits, router as agent_router};
use http_support::*;
use std::net::SocketAddr;
use std::sync::Arc;
use std::time::Duration;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::{TcpSocket, TcpStream};

/// Head timeout short enough that, if the body were covered by *any* timeout, the connection would
/// close quickly. It is 300 ms here; the tests wait seconds.
const HEAD_TIMEOUT: Duration = Duration::from_millis(300);

fn limits(max_connections: usize, max_per_source: usize) -> ConnLimits {
    ConnLimits {
        max_connections,
        max_per_source,
        head_timeout: HEAD_TIMEOUT,
        max_head_bytes: 16 * 1024,
        keep_alive: true,
    }
}

async fn agent(limits: ConnLimits) -> SocketAddr {
    let l = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = l.local_addr().unwrap();
    tokio::spawn(http_api::serve(
        l,
        agent_router(AgentState::new(MockApi::new(), Arc::new(authenticator()))),
        limits,
    ));
    addr
}

/// Open a connection (optionally from a chosen loopback source address), send a complete, valid
/// POST /v1/actions head with a real agent token that promises `content_length` body bytes, then
/// send only `sent` of them and stall. The head is finished (blank line), so the head timeout has
/// done its job; what is left is the body.
async fn slow_body(
    addr: SocketAddr,
    from: Option<&str>,
    content_length: usize,
    sent: usize,
) -> TcpStream {
    let mut conn = match from {
        Some(ip) => {
            let s = TcpSocket::new_v4().unwrap();
            s.bind(format!("{ip}:0").parse().unwrap()).unwrap();
            s.connect(addr).await.unwrap()
        }
        None => TcpStream::connect(addr).await.unwrap(),
    };
    let head = format!(
        "POST /v1/actions HTTP/1.1\r\nHost: guard\r\nAuthorization: Bearer {AGENT_TOKEN}\r\n\
         Content-Type: application/json\r\nContent-Length: {content_length}\r\n\r\n"
    );
    conn.write_all(head.as_bytes()).await.unwrap();
    // A valid-looking opening of a JSON body, but far short of content_length.
    let body = &b"{\"action\":\"restart\","[..sent.min(19)];
    conn.write_all(body).await.unwrap();
    conn.flush().await.unwrap();
    conn
}

async fn healthz_from(addr: SocketAddr, from: &str, within: Duration) -> Option<String> {
    let s = TcpSocket::new_v4().unwrap();
    s.bind(format!("{from}:0").parse().unwrap()).unwrap();
    let mut conn = match tokio::time::timeout(within, s.connect(addr)).await {
        Ok(Ok(c)) => c,
        _ => return None,
    };
    conn.write_all(b"GET /healthz HTTP/1.1\r\nHost: guard\r\nConnection: close\r\n\r\n")
        .await
        .ok()?;
    let mut buf = Vec::new();
    match tokio::time::timeout(within, conn.read_to_end(&mut buf)).await {
        Ok(Ok(_)) => Some(String::from_utf8_lossy(&buf).into_owned()),
        _ => None,
    }
}

/// Every slot of the listener is taken by an upload that sends a whole head and then stalls in its
/// body. After the body timeout each is refused and closed, and an agent from another address is
/// served again.
#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn a_request_body_that_stalls_is_refused_after_the_body_timeout() {
    let addr = agent(limits(4, 4)).await;
    let mut held = Vec::new();
    for _ in 0..4 {
        held.push(slow_body(addr, Some("127.0.0.1"), 4000, 19).await);
    }
    tokio::time::sleep(Duration::from_millis(500)).await;
    // While they stall the listener is full.
    let during = healthz_from(addr, "127.0.0.3", Duration::from_secs(1)).await;
    assert!(during.is_none(), "{during:?}");

    let wait = http_api::BODY_READ_TIMEOUT + Duration::from_secs(3);
    let mut buf = Vec::new();
    let closed = tokio::time::timeout(wait, held[0].read_to_end(&mut buf)).await;
    assert!(
        closed.is_ok(),
        "a stalled upload is still open after {wait:?}"
    );
    let answer = String::from_utf8_lossy(&buf);
    assert!(answer.starts_with("HTTP/1.1 408"), "{answer}");

    let after = healthz_from(addr, "127.0.0.3", Duration::from_secs(3)).await;
    assert!(
        after
            .as_deref()
            .is_some_and(|s| s.starts_with("HTTP/1.1 200")),
        "{after:?}"
    );
}
