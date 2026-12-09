//! Security review (area `auth`), finding AUTH-4: the `guard` client honours `HTTP_PROXY` for the
//! loopback admin listener, so an operator token is handed to the proxy in clear text.
#![allow(clippy::unwrap_used, clippy::expect_used)]

use std::io::{Read, Write};
use std::net::TcpListener;
use std::process::{Command, Stdio};
use std::time::Duration;

const OP_TOKEN: &str = "ogd_op_cccccccccccccccccccccccccccccccccccccccccccccccccccc";

/// `guard --server http://127.0.0.1:<admin port> stop` with `HTTP_PROXY` set and no `NO_PROXY` (a
/// common shell environment behind a corporate proxy): the request for the loopback admin listener
/// is not sent to loopback. It goes to the proxy, absolute-form, with `Authorization: Bearer
/// ogd_op_...` in clear text. SECURITY.md section 4 and 7: the operator token is used on the
/// loopback admin listener only.
#[test]
fn finding_operator_token_is_sent_to_http_proxy_for_the_loopback_admin_listener() {
    // The "proxy": any host the operator's environment names. Here a local socket that records
    // what it is sent and answers 502.
    let proxy = TcpListener::bind("127.0.0.1:0").unwrap();
    let proxy_addr = proxy.local_addr().unwrap();
    // The admin listener the operator means to reach: a loopback port (nothing needs to listen).
    let admin = TcpListener::bind("127.0.0.1:0").unwrap();
    let admin_addr = admin.local_addr().unwrap();
    admin.set_nonblocking(true).unwrap();

    let recorder = std::thread::spawn(move || {
        proxy.set_nonblocking(false).unwrap();
        let (mut conn, _) = proxy.accept().unwrap();
        conn.set_read_timeout(Some(Duration::from_secs(5))).unwrap();
        let mut seen = Vec::new();
        let mut buf = [0u8; 4096];
        while !seen.windows(4).any(|w| w == b"\r\n\r\n") {
            match conn.read(&mut buf) {
                Ok(0) | Err(_) => break,
                Ok(n) => seen.extend_from_slice(&buf[..n]),
            }
        }
        let _ = conn.write_all(
            b"HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\nConnection: close\r\n\r\n",
        );
        String::from_utf8_lossy(&seen).into_owned()
    });

    let dir = tempfile::tempdir().unwrap();
    let token_file = dir.path().join("operator.token");
    std::fs::write(&token_file, format!("{OP_TOKEN}\n")).unwrap();
    let out = Command::new(env!("CARGO_BIN_EXE_guard"))
        .args([
            "--server",
            &format!("http://{admin_addr}"),
            "--token-file",
            token_file.to_str().unwrap(),
            "stop",
        ])
        .env_remove("GUARD_SERVER")
        .env_remove("GUARD_TOKEN_FILE")
        .env_remove("NO_PROXY")
        .env_remove("no_proxy")
        .env_remove("ALL_PROXY")
        .env_remove("all_proxy")
        .env_remove("http_proxy")
        .env("HTTP_PROXY", format!("http://{proxy_addr}"))
        .stdin(Stdio::null())
        .output()
        .unwrap();
    let seen = recorder.join().unwrap();
    println!("the proxy received:\n{seen}");
    println!(
        "guard stop: exit {:?}, stderr: {}",
        out.status.code(),
        String::from_utf8_lossy(&out.stderr)
    );

    // The proxy was sent the operator's request for the loopback listener, token included.
    assert!(
        seen.starts_with(&format!("POST http://{admin_addr}/admin/v1/stop HTTP/1.1")),
        "{seen}"
    );
    assert!(
        seen.to_ascii_lowercase()
            .contains(&format!("authorization: bearer {OP_TOKEN}")),
        "{seen}"
    );
    // Nothing reached the loopback admin port itself.
    assert!(admin.accept().is_err());
    // The command failed, after the token had left.
    assert!(!out.status.success());
}
