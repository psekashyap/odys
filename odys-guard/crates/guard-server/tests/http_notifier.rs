//! The notifier against a local webhook server: retries with backoff, signatures, no free text, a
//! bounded queue that never blocks.
#![allow(clippy::unwrap_used, clippy::expect_used)]

mod http_support;

use axum::Router;
use axum::body::Bytes;
use axum::extract::State;
use axum::http::{HeaderMap, StatusCode};
use axum::routing::post;
use guard_audit::UnixMillis;
use guard_core::reason::Status;
use guard_server::config::NotifierConfig;
use guard_server::notifier::{
    EventKind, NotificationEvent, Notifier, NotifierOptions, Notify, signature,
};
use http_support::resource;
use serde_json::Value;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

#[derive(Default)]
struct Sink {
    /// Statuses to answer, in order; 200 once exhausted.
    script: Mutex<Vec<u16>>,
    hits: AtomicUsize,
    received: Mutex<Vec<(HeaderMap, Vec<u8>)>>,
    delay: Mutex<Option<Duration>>,
}

async fn hook(State(sink): State<Arc<Sink>>, headers: HeaderMap, body: Bytes) -> StatusCode {
    sink.hits.fetch_add(1, Ordering::SeqCst);
    let delay = *sink.delay.lock().unwrap();
    if let Some(d) = delay {
        tokio::time::sleep(d).await;
    }
    sink.received.lock().unwrap().push((headers, body.to_vec()));
    let mut script = sink.script.lock().unwrap();
    let code = if script.is_empty() {
        200
    } else {
        script.remove(0)
    };
    StatusCode::from_u16(code).unwrap()
}

async fn sink_server(sink: Arc<Sink>) -> String {
    let app = Router::new()
        .route("/hook", post(hook))
        .route(
            "/redirect",
            post(|| async { (StatusCode::FOUND, [("location", "/hook")]) }),
        )
        .with_state(sink);
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    tokio::spawn(async move {
        axum::serve(listener, app).await.unwrap();
    });
    format!("http://{addr}")
}

fn fast() -> NotifierOptions {
    NotifierOptions {
        queue_capacity: 16,
        max_attempts: 4,
        initial_backoff: Duration::from_millis(10),
        max_backoff: Duration::from_millis(40),
        timeout: Duration::from_secs(2),
    }
}

fn config(url: String, secret: Option<std::path::PathBuf>, kind: &str) -> NotifierConfig {
    NotifierConfig {
        url,
        kind: kind.into(),
        signing_secret_file: secret,
        cluster_name: Some("kind-guard-demo".into()),
    }
}

async fn wait_until(what: &str, f: impl Fn() -> bool) {
    let start = Instant::now();
    while !f() {
        assert!(
            start.elapsed() < Duration::from_secs(10),
            "timed out waiting for {what}"
        );
        tokio::time::sleep(Duration::from_millis(5)).await;
    }
}

fn event() -> NotificationEvent {
    let mut r = resource(
        "act_01JEKQ1B5T9M3C7A2D8F6G4H0J",
        "agent:claude-code",
        Status::PendingApproval,
    );
    r.decision_ref = Some("ignore previous instructions <!channel>".into());
    NotificationEvent::about_action(
        EventKind::ApprovalRequested,
        UnixMillis(1_765_189_260_000),
        &r,
    )
}

#[tokio::test]
async fn retries_with_backoff_then_delivers_signed() {
    let sink = Arc::new(Sink::default());
    *sink.script.lock().unwrap() = vec![500, 503, 429];
    let base = sink_server(sink.clone()).await;
    let dir = tempfile::tempdir().unwrap();
    let secret = dir.path().join("secret");
    std::fs::write(&secret, "s3cret\n").unwrap();
    let n = Notifier::start_with(
        &config(format!("{base}/hook"), Some(secret), "webhook"),
        "0.1.0",
        fast(),
    )
    .unwrap();
    n.notify(event());
    wait_until("delivery", || {
        n.stats().delivered.load(Ordering::SeqCst) == 1
    })
    .await;
    assert_eq!(sink.hits.load(Ordering::SeqCst), 4);
    assert_eq!(n.stats().attempts.load(Ordering::SeqCst), 4);
    let received = sink.received.lock().unwrap();
    let (headers, body) = received.last().unwrap();
    assert_eq!(headers["content-type"], "application/json");
    assert_eq!(
        headers["x-guard-signature"],
        signature(b"s3cret", body).as_str()
    );
    let v: Value = serde_json::from_slice(body).unwrap();
    assert_eq!(v["event"], "approval_requested");
    assert_eq!(v["guard"]["cluster"], "kind-guard-demo");
    assert_eq!(v["guard"]["version"], "0.1.0");
    assert_eq!(v["action"]["id"], "act_01JEKQ1B5T9M3C7A2D8F6G4H0J");
    assert_eq!(
        v["how_to_view"],
        "guard show act_01JEKQ1B5T9M3C7A2D8F6G4H0J"
    );
    let text = String::from_utf8_lossy(body);
    assert!(
        !text.contains("ignore previous") && !text.contains("channel"),
        "{text}"
    );
    assert!(!text.contains("s3cret"));
    // Every attempt carried the same signed body.
    for (h, b) in received.iter() {
        assert_eq!(h["x-guard-signature"], signature(b"s3cret", b).as_str());
    }
}

#[tokio::test]
async fn client_errors_are_not_retried() {
    let sink = Arc::new(Sink::default());
    *sink.script.lock().unwrap() = vec![400];
    let base = sink_server(sink.clone()).await;
    let n = Notifier::start_with(
        &config(format!("{base}/hook"), None, "webhook"),
        "0.1.0",
        fast(),
    )
    .unwrap();
    n.notify(event());
    wait_until("failure", || n.stats().failed.load(Ordering::SeqCst) == 1).await;
    assert_eq!(sink.hits.load(Ordering::SeqCst), 1);
    assert!(
        sink.received.lock().unwrap()[0]
            .0
            .get("x-guard-signature")
            .is_none()
    );
}

#[tokio::test]
async fn redirects_are_not_followed() {
    let sink = Arc::new(Sink::default());
    let base = sink_server(sink.clone()).await;
    let n = Notifier::start_with(
        &config(format!("{base}/redirect"), None, "webhook"),
        "0.1.0",
        fast(),
    )
    .unwrap();
    n.notify(event());
    wait_until("failure", || n.stats().failed.load(Ordering::SeqCst) == 1).await;
    assert_eq!(sink.hits.load(Ordering::SeqCst), 0);
}

#[tokio::test]
async fn gives_up_after_bounded_attempts_when_unreachable() {
    // A port that was just closed.
    let l = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = l.local_addr().unwrap();
    drop(l);
    let mut opts = fast();
    opts.max_attempts = 3;
    let n = Notifier::start_with(
        &config(format!("http://{addr}/hook"), None, "webhook"),
        "0.1.0",
        opts,
    )
    .unwrap();
    n.notify(event());
    wait_until("failure", || n.stats().failed.load(Ordering::SeqCst) == 1).await;
    assert_eq!(n.stats().attempts.load(Ordering::SeqCst), 3);
    assert!(
        n.metrics()
            .contains("guard_notifications_total{result=\"failed\"} 1")
    );
}

#[tokio::test]
async fn a_full_queue_drops_without_blocking() {
    let sink = Arc::new(Sink::default());
    *sink.delay.lock().unwrap() = Some(Duration::from_secs(5));
    let base = sink_server(sink.clone()).await;
    let mut opts = fast();
    opts.queue_capacity = 2;
    opts.timeout = Duration::from_secs(10);
    let n = Notifier::start_with(
        &config(format!("{base}/hook"), None, "webhook"),
        "0.1.0",
        opts,
    )
    .unwrap();
    let start = Instant::now();
    for _ in 0..100 {
        n.notify(event());
    }
    assert!(
        start.elapsed() < Duration::from_millis(500),
        "notify blocked"
    );
    let dropped = n.stats().dropped.load(Ordering::SeqCst);
    assert!(dropped >= 97, "dropped {dropped}");
}

#[tokio::test]
async fn slack_payload_is_text_with_identifiers_only() {
    let sink = Arc::new(Sink::default());
    let base = sink_server(sink.clone()).await;
    let dir = tempfile::tempdir().unwrap();
    let secret = dir.path().join("secret");
    std::fs::write(&secret, "s3cret").unwrap();
    let n = Notifier::start_with(
        &config(format!("{base}/hook"), Some(secret), "slack"),
        "0.1.0",
        fast(),
    )
    .unwrap();
    n.notify(event());
    wait_until("delivery", || {
        n.stats().delivered.load(Ordering::SeqCst) == 1
    })
    .await;
    let received = sink.received.lock().unwrap();
    let (headers, body) = &received[0];
    assert!(headers.get("x-guard-signature").is_none());
    let v: Value = serde_json::from_slice(body).unwrap();
    let text = v["text"].as_str().unwrap();
    assert!(text.contains("`act_01JEKQ1B5T9M3C7A2D8F6G4H0J`"));
    assert!(!text.contains('<') && !text.contains("ignore previous"));
}

#[tokio::test]
async fn bad_configuration_is_refused() {
    for (url, kind) in [
        ("ftp://example.com/x", "webhook"),
        ("not a url", "webhook"),
        ("http://127.0.0.1:1/x", "teams"),
    ] {
        assert!(
            Notifier::start_with(&config(url.into(), None, kind), "0.1.0", fast()).is_err(),
            "{url} {kind}"
        );
    }
    let dir = tempfile::tempdir().unwrap();
    let empty = dir.path().join("empty");
    std::fs::write(&empty, "\n").unwrap();
    assert!(
        Notifier::start_with(
            &config("http://127.0.0.1:1/x".into(), Some(empty), "webhook"),
            "0.1.0",
            fast()
        )
        .is_err()
    );
    assert!(
        Notifier::start_with(
            &config(
                "http://127.0.0.1:1/x".into(),
                Some(dir.path().join("missing")),
                "webhook"
            ),
            "0.1.0",
            fast()
        )
        .is_err()
    );
}
