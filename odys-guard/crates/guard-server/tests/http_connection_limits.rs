//! The bounds on the listeners' connections (`http_api::serve`, API.md section 2): a peer that has
//! no credential cannot hold connections, memory or file descriptors for as long as it likes, and
//! whatever it does to the agent listener, the admin listener still answers `guard stop`.
#![allow(clippy::unwrap_used, clippy::expect_used)]

mod http_support;

use axum::Router;
use axum::routing::get;
use guard_server::admin::{AdminState, router as admin_router};
use guard_server::http_api::{self, AgentState, ConnLimits, router as agent_router};
use http_support::*;
use std::net::SocketAddr;
use std::sync::Arc;
use std::time::{Duration, Instant};
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::{TcpListener, TcpSocket, TcpStream};

const HEAD_TIMEOUT: Duration = Duration::from_millis(400);
/// Small bounds, so that the tests are quick.
const SMALL: ConnLimits = ConnLimits {
    max_connections: 8,
    max_per_source: 8,
    head_timeout: HEAD_TIMEOUT,
    max_head_bytes: 16 * 1024,
    keep_alive: true,
};
/// A head timeout no test reaches: what closes a connection here is not the timeout.
const PATIENT: ConnLimits = ConnLimits {
    head_timeout: Duration::from_secs(120),
    ..SMALL
};

async fn agent(limits: ConnLimits) -> SocketAddr {
    let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = l.local_addr().unwrap();
    tokio::spawn(http_api::serve(
        l,
        agent_router(AgentState::new(MockApi::new(), Arc::new(authenticator()))),
        limits,
    ));
    addr
}

/// Everything the server sends until it closes the connection; `None` if it is still open after
/// `within`.
async fn until_closed(conn: &mut TcpStream, within: Duration) -> Option<String> {
    let mut buf = Vec::new();
    match tokio::time::timeout(within, conn.read_to_end(&mut buf)).await {
        Ok(_) => Some(String::from_utf8_lossy(&buf).into_owned()),
        Err(_) => None,
    }
}

async fn healthz(addr: SocketAddr, from: Option<&str>) -> std::io::Result<String> {
    let mut conn = match from {
        Some(ip) => {
            let s = TcpSocket::new_v4()?;
            s.bind(format!("{ip}:0").parse().unwrap())?;
            s.connect(addr).await?
        }
        None => TcpStream::connect(addr).await?,
    };
    conn.write_all(b"GET /healthz HTTP/1.1\r\nHost: guard\r\nConnection: close\r\n\r\n")
        .await?;
    Ok(until_closed(&mut conn, Duration::from_secs(5))
        .await
        .unwrap_or_else(|| "no answer in 5 s".into()))
}

#[tokio::test]
async fn a_connection_that_sends_nothing_is_closed_after_the_head_timeout() {
    let addr = agent(SMALL).await;
    let mut conn = TcpStream::connect(addr).await.unwrap();
    let t = Instant::now();
    let got = until_closed(&mut conn, Duration::from_secs(5)).await;
    assert!(got.is_some(), "still open after 5 s");
    assert!(t.elapsed() >= HEAD_TIMEOUT - Duration::from_millis(50));
    assert!(!got.unwrap().starts_with("HTTP/1.1 2"));
}

#[tokio::test]
async fn an_unfinished_request_head_is_closed_after_the_head_timeout() {
    let addr = agent(SMALL).await;
    let mut conn = TcpStream::connect(addr).await.unwrap();
    conn.write_all(b"GET /v1/version HTTP/1.1\r\nHost: guard\r\nX-Pad: aaaa")
        .await
        .unwrap();
    let got = until_closed(&mut conn, Duration::from_secs(5)).await;
    assert!(got.is_some(), "still open after 5 s");
    assert!(!got.unwrap().starts_with("HTTP/1.1 2"));
}

#[tokio::test]
async fn a_kept_alive_connection_is_closed_when_no_next_request_comes() {
    let addr = agent(SMALL).await;
    let mut conn = TcpStream::connect(addr).await.unwrap();
    conn.write_all(b"GET /healthz HTTP/1.1\r\nHost: guard\r\n\r\n")
        .await
        .unwrap();
    let got = until_closed(&mut conn, Duration::from_secs(5)).await;
    let got = got.expect("still open 5 s after its only request");
    assert!(got.starts_with("HTTP/1.1 200"), "{got}");
}

#[tokio::test]
async fn a_request_head_over_the_limit_is_refused_without_waiting_for_the_timeout() {
    let addr = agent(PATIENT).await;
    let mut conn = TcpStream::connect(addr).await.unwrap();
    let mut head = b"GET /v1/version HTTP/1.1\r\nHost: guard\r\nX-Pad: ".to_vec();
    head.resize(100_000, b'a');
    // The server may close before everything is written.
    let _ = conn.write_all(&head).await;
    let got = until_closed(&mut conn, Duration::from_secs(5)).await;
    let got = got.expect("an unfinished 100 kB head is still being buffered after 5 s");
    assert!(got.is_empty() || got.starts_with("HTTP/1.1 431"), "{got}");
}

#[tokio::test]
async fn a_request_that_takes_longer_than_the_head_timeout_to_answer_is_answered() {
    let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = l.local_addr().unwrap();
    let slow = Router::new().route(
        "/healthz",
        get(|| async {
            tokio::time::sleep(HEAD_TIMEOUT * 3).await;
            "late"
        }),
    );
    tokio::spawn(http_api::serve(l, slow, SMALL));
    let got = healthz(addr, None).await.unwrap();
    assert!(
        got.starts_with("HTTP/1.1 200") && got.ends_with("late"),
        "{got}"
    );
}

#[tokio::test]
async fn one_source_address_cannot_take_every_connection() {
    let addr = agent(ConnLimits {
        max_per_source: 2,
        ..PATIENT
    })
    .await;
    // Two idle connections from 127.0.0.1: the source's share.
    let _a = TcpStream::connect(addr).await.unwrap();
    let _b = TcpStream::connect(addr).await.unwrap();
    tokio::time::sleep(Duration::from_millis(200)).await;
    // A third from the same address is closed at once, unanswered.
    let mut third = TcpStream::connect(addr).await.unwrap();
    let got = until_closed(&mut third, Duration::from_secs(3)).await;
    assert_eq!(got.as_deref(), Some(""), "the third connection");
    // Another address is served.
    let got = healthz(addr, Some("127.0.0.2")).await.unwrap();
    assert!(got.starts_with("HTTP/1.1 200"), "{got}");
    // And so is the first address again, once it lets one go.
    drop(_a);
    tokio::time::sleep(Duration::from_millis(200)).await;
    let got = healthz(addr, None).await.unwrap();
    assert!(got.starts_with("HTTP/1.1 200"), "{got}");
}

#[tokio::test]
async fn connections_over_the_listener_bound_wait_and_are_served_when_one_ends() {
    let addr = agent(ConnLimits {
        max_connections: 3,
        max_per_source: 3,
        ..SMALL
    })
    .await;
    // Three idle connections fill the listener; the request behind them is answered once the head
    // timeout has closed them.
    let _held: Vec<TcpStream> = [
        TcpStream::connect(addr).await.unwrap(),
        TcpStream::connect(addr).await.unwrap(),
        TcpStream::connect(addr).await.unwrap(),
    ]
    .into();
    tokio::time::sleep(Duration::from_millis(50)).await;
    let got = healthz(addr, Some("127.0.0.2")).await.unwrap();
    assert!(got.starts_with("HTTP/1.1 200"), "{got}");
}

/// Operators reach the admin listener through `kubectl port-forward`, and every connection then comes
/// from one loopback address. The forwarder may keep its side open after the client has gone, and it
/// ends the whole forward when the pod resets one connection. So the admin listener closes a
/// connection itself once it has answered, and a connection over the bound waits: none is dropped.
/// (Found in CI: four kind tests failed with `guard audit show: exit 1` after the bounds were added.)
const ADMIN_LIKE: ConnLimits = ConnLimits {
    max_connections: 4,
    max_per_source: 4,
    keep_alive: false,
    ..PATIENT
};

/// One request on a connection the client then leaves open, as a forwarder does.
async fn get_and_hold(addr: SocketAddr) -> (TcpStream, String) {
    let mut conn = TcpStream::connect(addr).await.unwrap();
    conn.write_all(b"GET /healthz HTTP/1.1\r\nHost: guard\r\n\r\n")
        .await
        .unwrap();
    let got = until_closed(&mut conn, Duration::from_secs(5))
        .await
        .unwrap_or_else(|| "still open after 5 s".into());
    (conn, got)
}

#[tokio::test]
async fn without_keep_alive_a_connection_is_closed_once_it_is_answered() {
    let addr = agent(ADMIN_LIKE).await;
    let (_conn, got) = get_and_hold(addr).await;
    assert!(got.starts_with("HTTP/1.1 200"), "{got}");
}

#[tokio::test]
async fn clients_that_never_close_do_not_use_up_a_listener_without_keep_alive() {
    let addr = agent(ADMIN_LIKE).await;
    let mut held = Vec::new();
    for i in 0..40 {
        let (conn, got) = get_and_hold(addr).await;
        assert!(got.starts_with("HTTP/1.1 200"), "request {i}: {got:?}");
        held.push(conn);
    }
}

/// A burst over the bound from one address: every request is answered, none is reset. The share of
/// a source address is given back before the listener's slot, so the connection that takes the
/// freed slot always finds room in the share.
#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn a_burst_over_the_bound_from_one_address_is_served_whole() {
    let addr = agent(ADMIN_LIKE).await;
    let mut tasks = Vec::new();
    for _ in 0..400 {
        tasks.push(tokio::spawn(async move { get_and_hold(addr).await.1 }));
    }
    let mut bad = Vec::new();
    for t in tasks {
        let got = t.await.unwrap();
        if !got.starts_with("HTTP/1.1 200") {
            bad.push(got);
        }
    }
    assert!(
        bad.is_empty(),
        "{} of 400 unanswered: {:?}",
        bad.len(),
        bad.first()
    );
}

#[test]
fn the_shipped_bounds() {
    let bounds = [ConnLimits::AGENT, ConnLimits::ADMIN];
    let mut connections = 0;
    let mut worst_head_bytes = 0;
    for l in bounds {
        assert!(l.head_timeout <= Duration::from_secs(30));
        // A bearer is at most 8 KiB (API.md section 2); the head must hold it.
        assert!((16 * 1024..=128 * 1024).contains(&l.max_head_bytes));
        assert!(l.max_per_source <= l.max_connections);
        connections += l.max_connections;
        worst_head_bytes += l.max_connections * l.max_head_bytes;
    }
    // Both listeners together stay well under a soft descriptor limit of 1024, and the worst case
    // of buffered request heads far under the chart's 256Mi.
    assert!(connections <= 512, "{connections}");
    assert!(worst_head_bytes <= 32 * 1024 * 1024, "{worst_head_bytes}");
}

// ------------------------------------------------------------------------------------------------
// Descriptors: the agent listener cannot use up what `guard stop` needs
// ------------------------------------------------------------------------------------------------

const FD_CHILD: &str = "GUARD_CONN_LIMITS_FD_CHILD";
const FD_TEST: &str = "idle_connections_to_the_agent_listener_do_not_block_guard_stop";
/// Idle connections the peer opens to the agent listener. With the client in the same process each
/// costs one descriptor here and, if the server accepts it, a second one: 2 x 150 is more than the
/// 256 the child process has.
const FD_CONNS: usize = 150;

/// A peer with no token opens 150 connections to the agent listener and sends nothing. The process
/// has 256 descriptors (`ulimit -n 256`, in a child process running this same test). The agent
/// listener serves only its bound of them, so the admin listener can still accept: `POST
/// /admin/v1/stop` with an operator token is answered while every connection is still held.
#[test]
fn idle_connections_to_the_agent_listener_do_not_block_guard_stop() {
    if std::env::var_os(FD_CHILD).is_none() {
        let exe = std::env::current_exe().unwrap();
        let out = std::process::Command::new("sh")
            .arg("-c")
            .arg(format!(
                "ulimit -n 256 && exec \"$0\" --exact {FD_TEST} --nocapture --test-threads=1"
            ))
            .arg(&exe)
            .env(FD_CHILD, "1")
            .output()
            .unwrap();
        let stdout = String::from_utf8_lossy(&out.stdout);
        let stderr = String::from_utf8_lossy(&out.stderr);
        assert!(
            out.status.success(),
            "child failed\nstdout:\n{stdout}\nstderr:\n{stderr}"
        );
        return;
    }
    tokio::runtime::Builder::new_current_thread()
        .enable_all()
        .build()
        .unwrap()
        .block_on(fd_scenario());
}

async fn stop_request(mut conn: TcpStream) -> std::io::Result<String> {
    let req = format!(
        "POST /admin/v1/stop HTTP/1.1\r\nHost: 127.0.0.1\r\nAuthorization: Bearer {OP_TOKEN}\r\n\
         Content-Length: 0\r\nConnection: close\r\n\r\n"
    );
    conn.write_all(req.as_bytes()).await?;
    let mut buf = Vec::new();
    conn.read_to_end(&mut buf).await?;
    Ok(String::from_utf8_lossy(&buf)
        .lines()
        .next()
        .unwrap_or_default()
        .to_string())
}

async fn fd_scenario() {
    let api = MockApi::new();
    let auth = Arc::new(authenticator());
    let agent_l = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let admin_l = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let agent_addr = agent_l.local_addr().unwrap();
    let admin_addr: SocketAddr = admin_l.local_addr().unwrap();
    // What `serve::run` does with the two listeners, with a head timeout the test never reaches
    // (so that the bound on connections is what is tested) and a bound of 32.
    tokio::spawn(http_api::serve(
        agent_l,
        agent_router(AgentState::new(api.clone(), auth.clone())),
        ConnLimits {
            max_connections: 32,
            max_per_source: 32,
            head_timeout: Duration::from_secs(120),
            ..ConnLimits::AGENT
        },
    ));
    tokio::spawn(http_api::serve(
        admin_l,
        admin_router(AdminState::new(api.clone(), auth, admin_addr)),
        ConnLimits::ADMIN,
    ));

    let mut held = Vec::new();
    for _ in 0..FD_CONNS {
        match tokio::time::timeout(Duration::from_millis(500), TcpStream::connect(agent_addr)).await
        {
            Ok(Ok(c)) => held.push(c),
            // Out of descriptors, or the accept queue is full: the peer has done what it can.
            _ => break,
        }
        tokio::task::yield_now().await;
    }
    assert!(held.len() >= 100, "only {} connections", held.len());
    tokio::time::sleep(Duration::from_millis(500)).await;

    let op = TcpStream::connect(admin_addr).await.unwrap();
    let line = tokio::time::timeout(Duration::from_secs(4), stop_request(op))
        .await
        .unwrap_or_else(|_| {
            panic!(
                "POST /admin/v1/stop got no answer in 4 s with {} idle connections held",
                held.len()
            )
        })
        .unwrap();
    assert!(line.starts_with("HTTP/1.1 200"), "{line}");
    assert!(api.called("stop"));
    drop(held);
}

// ------------------------------------------------------------------------------------------------
// Memory: unfinished request heads
// ------------------------------------------------------------------------------------------------

const MEM_CHILD: &str = "GUARD_CONN_LIMITS_MEM_CHILD";
const MEM_TEST: &str = "unfinished_request_heads_do_not_pin_memory";
const MEM_CONNS: usize = 200;
const MEM_HEAD_BYTES: usize = 400_000;

fn rss_kib() -> u64 {
    let status = std::fs::read_to_string("/proc/self/status").unwrap();
    status
        .lines()
        .find_map(|l| l.strip_prefix("VmRSS:"))
        .and_then(|v| v.trim().trim_end_matches("kB").trim().parse().ok())
        .unwrap()
}

/// 200 connections each send 400 kB of a request head that never ends, with the shipped bounds of
/// the agent listener. Before the bounds the process held about 403 KiB for each (80 MiB in all);
/// now each is refused at the head limit. Runs in a child process so that the resident set is this
/// scenario's.
#[test]
fn unfinished_request_heads_do_not_pin_memory() {
    if std::env::var_os(MEM_CHILD).is_none() {
        let exe = std::env::current_exe().unwrap();
        let out = std::process::Command::new(&exe)
            .args(["--exact", MEM_TEST, "--nocapture", "--test-threads=1"])
            .env(MEM_CHILD, "1")
            .output()
            .unwrap();
        let stdout = String::from_utf8_lossy(&out.stdout);
        let stderr = String::from_utf8_lossy(&out.stderr);
        assert!(
            out.status.success(),
            "child failed\nstdout:\n{stdout}\nstderr:\n{stderr}"
        );
        return;
    }
    tokio::runtime::Builder::new_current_thread()
        .enable_all()
        .build()
        .unwrap()
        .block_on(mem_scenario());
}

async fn mem_scenario() {
    let addr = agent(ConnLimits::AGENT).await;
    let mut head = b"GET /v1/version HTTP/1.1\r\nHost: guard\r\nX-Pad: ".to_vec();
    head.resize(MEM_HEAD_BYTES, b'a');

    assert!(
        healthz(addr, None)
            .await
            .unwrap()
            .starts_with("HTTP/1.1 200")
    );
    let before = rss_kib();
    let mut held = Vec::new();
    for _ in 0..MEM_CONNS {
        let mut c = TcpStream::connect(addr).await.unwrap();
        let _ = tokio::time::timeout(Duration::from_secs(2), c.write_all(&head)).await;
        held.push(c);
    }
    tokio::time::sleep(Duration::from_secs(1)).await;
    let grown = rss_kib().saturating_sub(before);
    // 200 x 403 KiB = 80,600 KiB without the bounds.
    assert!(grown < 30_000, "the resident set grew by {grown} KiB");
    // And Guard still answers.
    drop(held);
    assert!(
        healthz(addr, None)
            .await
            .unwrap()
            .starts_with("HTTP/1.1 200")
    );
}
