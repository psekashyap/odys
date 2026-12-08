//! The PostgreSQL side of terminate_db_connections without a database: the selection built from typed
//! parameters only, the backends it may pick, the credentials files, and the refusal of every password
//! method other than SCRAM-SHA-256 before the password leaves Guard (a scripted server on an
//! in-memory stream). The real server is exercised on kind (tests/e2e/tests/lane_db.rs).
#![allow(clippy::unwrap_used, clippy::expect_used)]

use guard_core::mutation::ExecResult;
use guard_core::policy::{Database, DbTls};
use guard_core::request::{DbSessionState, Params};
use guard_kube::postgres::{
    self, Backend, Credentials, DbFailure, SELECT_COUNT_SQL, Selection, TERMINATE_SQL,
};
use std::time::Duration;
use tokio::io::{AsyncReadExt, AsyncWriteExt};

fn db(tls: DbTls) -> Database {
    Database {
        name: "orders".into(),
        namespace: "shop".into(),
        pod: "orders-postgres-0".into(),
        port: 5432,
        credentials: "orders".into(),
        tls,
        server_name: (tls == DbTls::Require).then(|| "orders-postgres.shop.svc".into()),
        saturation_percent: 80,
        max_terminate: 10,
        protected_users: vec!["replicator".into(), "admin".into()],
    }
}

fn params(
    database: Option<&str>,
    user: Option<&str>,
    state: DbSessionState,
    min: i64,
    max: i64,
) -> Params {
    Params::TerminateDbConnections {
        database: database.map(str::to_string),
        user: user.map(str::to_string),
        state,
        min_duration_seconds: min,
        max_connections: max,
    }
}

fn backend(pid: i32, user: &str, state: &str, secs: i64) -> Backend {
    Backend {
        pid,
        user: user.into(),
        database: "orders".into(),
        state: state.into(),
        in_state_seconds: secs,
        superuser: false,
        client: true,
    }
}

const IIT: &str = "idle in transaction";

// ---- the selection ----

#[test]
fn the_selection_carries_only_typed_values() {
    let s = Selection::new(
        &db(DbTls::Require),
        &params(
            Some("orders"),
            Some("app"),
            DbSessionState::IdleInTransaction,
            60,
            5,
        ),
    )
    .unwrap();
    assert_eq!(s.database.as_deref(), Some("orders"));
    assert_eq!(s.user.as_deref(), Some("app"));
    assert_eq!(
        s.states,
        Some(vec!["idle in transaction", "idle in transaction (aborted)"])
    );
    assert_eq!(s.min_duration_seconds, 60);
    assert_eq!(s.limit, 5);
    assert_eq!(s.protected_users, vec!["replicator", "admin"]);

    let s = Selection::new(
        &db(DbTls::Require),
        &params(None, None, DbSessionState::Idle, 0, 1),
    )
    .unwrap();
    assert_eq!(s.states, Some(vec!["idle"]));
    let s = Selection::new(
        &db(DbTls::Require),
        &params(None, None, DbSessionState::Any, 0, 1),
    )
    .unwrap();
    assert_eq!(s.states, None);
}

#[test]
fn the_selection_refuses_what_validation_should_have_refused() {
    let d = db(DbTls::Require);
    let bad = |p: Params| Selection::new(&d, &p).is_err();
    assert!(bad(params(
        Some("orders'; DROP TABLE x; --"),
        None,
        DbSessionState::Any,
        0,
        1
    )));
    assert!(bad(params(None, Some("1app"), DbSessionState::Any, 0, 1)));
    assert!(bad(params(None, Some(""), DbSessionState::Any, 0, 1)));
    assert!(bad(params(None, None, DbSessionState::Any, 0, 0)));
    assert!(bad(params(None, None, DbSessionState::Any, -1, 1)));
    // Above the registry's max_terminate, even if a check upstream let it through.
    assert!(bad(params(None, None, DbSessionState::Any, 0, 11)));
    assert!(bad(Params::Restart));
}

#[test]
fn the_sql_is_fixed_text_with_bound_parameters_and_never_reads_query() {
    for sql in [SELECT_COUNT_SQL, TERMINATE_SQL, postgres::MEASURE_SQL] {
        let words: Vec<&str> = sql
            .split(|c: char| !(c.is_ascii_alphanumeric() || c == '_'))
            .collect();
        assert!(!words.contains(&"query"), "{sql}");
    }
    for sql in [SELECT_COUNT_SQL, TERMINATE_SQL] {
        for n in 1..=6 {
            assert!(sql.contains(&format!("${n}::")), "${n} in {sql}");
        }
        assert!(!sql.contains("$7"));
        // Every exclusion the documents promise is in the text.
        for must in [
            "backend_type = 'client backend'",
            "pg_catalog.pg_backend_pid()",
            "rolsuper",
            "current_user",
            "ORDER BY",
            "LIMIT",
        ] {
            assert!(sql.contains(must), "{must} in {sql}");
        }
    }
    assert!(TERMINATE_SQL.contains("pg_catalog.pg_terminate_backend"));
    assert!(!SELECT_COUNT_SQL.contains("pg_terminate_backend"));
}

// ---- what the selection picks (the model the fake database uses, mirroring the SQL) ----

fn pick(p: Params, backends: &[Backend]) -> Vec<i32> {
    Selection::new(&db(DbTls::Require), &p)
        .unwrap()
        .pick(backends, "guard")
}

#[test]
fn protected_users_superusers_guard_and_non_clients_are_never_picked() {
    let mut sup = backend(2, "postgres", IIT, 900);
    sup.superuser = true;
    let mut walsender = backend(5, "app", IIT, 900);
    walsender.client = false;
    let all = vec![
        backend(1, "replicator", IIT, 900),
        sup,
        backend(3, "guard", IIT, 900),
        backend(4, "admin", IIT, 900),
        walsender,
        backend(6, "app", IIT, 900),
    ];
    assert_eq!(
        pick(params(None, None, DbSessionState::Any, 0, 10), &all),
        vec![6]
    );
}

#[test]
fn state_duration_database_and_user_filter() {
    let mut other_db = backend(4, "app", IIT, 900);
    other_db.database = "billing".into();
    let all = vec![
        backend(1, "app", IIT, 30),
        backend(2, "app", "idle in transaction (aborted)", 120),
        backend(3, "app", "idle", 900),
        other_db,
        backend(5, "batch", IIT, 900),
        backend(6, "app", "active", 900),
    ];
    assert_eq!(
        pick(
            params(None, None, DbSessionState::IdleInTransaction, 60, 10),
            &all
        ),
        vec![4, 5, 2]
    );
    assert_eq!(
        pick(
            params(
                Some("orders"),
                Some("app"),
                DbSessionState::IdleInTransaction,
                60,
                10
            ),
            &all
        ),
        vec![2]
    );
    assert_eq!(
        pick(params(None, None, DbSessionState::Idle, 60, 10), &all),
        vec![3]
    );
    assert_eq!(
        pick(params(None, Some("app"), DbSessionState::Any, 0, 10), &all),
        vec![3, 4, 6, 2, 1]
    );
}

#[test]
fn at_most_max_connections_longest_first() {
    let all: Vec<Backend> = (1..=8)
        .map(|i| backend(i, "app", IIT, i64::from(i) * 100))
        .collect();
    assert_eq!(
        pick(params(None, None, DbSessionState::Any, 0, 3), &all),
        vec![8, 7, 6]
    );
}

// ---- credentials ----

fn write(dir: &std::path::Path, files: &[(&str, &str)]) {
    std::fs::create_dir_all(dir).unwrap();
    for (n, c) in files {
        std::fs::write(dir.join(n), c).unwrap();
    }
}

#[test]
fn credentials_are_read_from_the_mounted_directory() {
    let root = tempfile::tempdir().unwrap();
    let d = db(DbTls::Require);
    assert_eq!(
        postgres::read_credentials(root.path(), &d).unwrap_err(),
        DbFailure::CredentialsUnreadable
    );
    assert!(postgres::check_credentials(root.path(), &d).is_err());
    let dir = root.path().join("orders");
    write(&dir, &[("username", "guard\n"), ("password", "s3cret\n")]);
    // tls: require needs ca.crt.
    let e = postgres::check_credentials(root.path(), &d).unwrap_err();
    assert!(e.contains("ca.crt"), "{e}");
    assert!(postgres::check_credentials(root.path(), &db(DbTls::Disable)).is_ok());
    write(&dir, &[("ca.crt", "-----BEGIN CERTIFICATE-----\n")]);
    assert!(postgres::check_credentials(root.path(), &d).is_ok());
    let c: Credentials = postgres::read_credentials(root.path(), &d).unwrap();
    assert_eq!(c.user, "guard");
    assert_eq!(c.password, "s3cret");
    assert_eq!(c.dbname, "postgres");
    write(&dir, &[("dbname", "orders\n")]);
    assert_eq!(
        postgres::read_credentials(root.path(), &d).unwrap().dbname,
        "orders"
    );
    // The password never shows in debug output.
    assert!(!format!("{c:?}").contains("s3cret"));
}

// ---- the password never goes to a server that asks for it in the clear ----

fn creds() -> Credentials {
    Credentials {
        user: "guard".into(),
        password: "s3cret".into(),
        dbname: "postgres".into(),
        ca_pem: None,
    }
}

/// A scripted server: reads the startup message, answers `answer`, then records everything the client
/// sends until it closes.
async fn scripted(answer: Vec<u8>) -> (Result<(), DbFailure>, Vec<u8>) {
    let (client, mut server) = tokio::io::duplex(4096);
    let srv = tokio::spawn(async move {
        let len = server.read_i32().await.unwrap();
        let mut startup = vec![0u8; usize::try_from(len - 4).unwrap()];
        server.read_exact(&mut startup).await.unwrap();
        server.write_all(&answer).await.unwrap();
        let mut rest = Vec::new();
        let _ = tokio::time::timeout(Duration::from_secs(2), server.read_to_end(&mut rest)).await;
        rest
    });
    let r = postgres::connect_stream(client, &db(DbTls::Disable), &creds())
        .await
        .map(|_| ());
    let rest = srv.await.unwrap();
    (r, rest)
}

fn auth(code: i32, extra: &[u8]) -> Vec<u8> {
    let mut m = vec![b'R'];
    m.extend_from_slice(&(8 + i32::try_from(extra.len()).unwrap()).to_be_bytes());
    m.extend_from_slice(&code.to_be_bytes());
    m.extend_from_slice(extra);
    m
}

#[tokio::test]
async fn a_clear_text_password_request_is_refused_before_the_password_is_sent() {
    let (r, rest) = scripted(auth(3, &[])).await;
    assert_eq!(r.unwrap_err(), DbFailure::PasswordMethodRefused);
    assert!(!rest.contains(&b'p'), "the client answered: {rest:?}");
    assert!(!String::from_utf8_lossy(&rest).contains("s3cret"));
}

#[tokio::test]
async fn an_md5_password_request_is_refused_before_the_password_is_sent() {
    let (r, rest) = scripted(auth(5, b"salt")).await;
    assert_eq!(r.unwrap_err(), DbFailure::PasswordMethodRefused);
    assert!(!rest.contains(&b'p'), "the client answered: {rest:?}");
}

#[tokio::test]
async fn a_server_that_asks_for_no_password_at_all_is_refused() {
    // AuthenticationOk without SCRAM: Guard did not authenticate the way the documents promise.
    let (r, _) = scripted(auth(0, &[])).await;
    assert_eq!(r.unwrap_err(), DbFailure::PasswordMethodRefused);
}

#[tokio::test]
async fn a_scram_request_is_answered() {
    // SCRAM-SHA-256 is accepted: the client answers with a SASLInitialResponse ('p'), which carries
    // a nonce and never the password.
    let (r, rest) = scripted(auth(10, b"SCRAM-SHA-256\0\0")).await;
    assert!(r.is_err(), "the scripted server never finishes");
    assert_eq!(rest.first(), Some(&b'p'));
    assert!(String::from_utf8_lossy(&rest).contains("SCRAM-SHA-256"));
    assert!(!String::from_utf8_lossy(&rest).contains("s3cret"));
}

// ---- TLS ----

/// A CA and a server certificate for `orders-postgres.shop.svc` signed by it, made with the openssl
/// command (`None` where it is not installed: the TLS tests then say so and pass).
struct Pki {
    _dir: tempfile::TempDir,
    ca: Vec<u8>,
    other_ca: Vec<u8>,
    cert: Vec<u8>,
    key: Vec<u8>,
}

fn pki() -> Option<Pki> {
    let dir = tempfile::tempdir().unwrap();
    let d = dir.path();
    let run = |args: &[&str]| {
        std::process::Command::new("openssl")
            .args(args)
            .current_dir(d)
            .output()
            .is_ok_and(|o| o.status.success())
    };
    let ec = [
        "-newkey",
        "ec",
        "-pkeyopt",
        "ec_paramgen_curve:prime256v1",
        "-nodes",
    ];
    let self_signed = |key: &str, crt: &str, cn: &str| {
        let subj = format!("/CN={cn}");
        let mut a = vec!["req", "-x509"];
        a.extend_from_slice(&ec);
        a.extend_from_slice(&["-keyout", key, "-out", crt, "-days", "2", "-subj", &subj]);
        run(&a)
    };
    let csr = || {
        let mut a = vec!["req"];
        a.extend_from_slice(&ec);
        a.extend_from_slice(&[
            "-keyout",
            "s.key",
            "-out",
            "s.csr",
            "-subj",
            "/CN=orders-postgres",
        ]);
        run(&a)
    };
    let ok = self_signed("ca.key", "ca.crt", "test-ca")
        && self_signed("o.key", "o.crt", "other-ca")
        && csr()
        && std::fs::write(
            d.join("ext"),
            "subjectAltName=DNS:orders-postgres.shop.svc\n",
        )
        .is_ok()
        && run(&[
            "x509",
            "-req",
            "-in",
            "s.csr",
            "-CA",
            "ca.crt",
            "-CAkey",
            "ca.key",
            "-CAcreateserial",
            "-out",
            "s.crt",
            "-days",
            "2",
            "-extfile",
            "ext",
        ]);
    if !ok {
        eprintln!("openssl is not available: TLS verification is left to the kind tests");
        return None;
    }
    let read = |f: &str| std::fs::read(d.join(f)).unwrap();
    Some(Pki {
        ca: read("ca.crt"),
        other_ca: read("o.crt"),
        cert: read("s.crt"),
        key: read("s.key"),
        _dir: dir,
    })
}

fn acceptor(p: &Pki) -> tokio_rustls::TlsAcceptor {
    use rustls::pki_types::pem::PemObject;
    use rustls::pki_types::{CertificateDer, PrivateKeyDer};
    #[allow(deprecated)]
    let provider = rustls::crypto::ring::default_provider();
    let certs: Vec<CertificateDer<'static>> = CertificateDer::pem_slice_iter(&p.cert)
        .map(Result::unwrap)
        .collect();
    let key = PrivateKeyDer::from_pem_slice(&p.key).unwrap();
    let cfg = rustls::ServerConfig::builder_with_provider(std::sync::Arc::new(provider))
        .with_safe_default_protocol_versions()
        .unwrap()
        .with_no_client_auth()
        .with_single_cert(certs, key)
        .unwrap();
    tokio_rustls::TlsAcceptor::from(std::sync::Arc::new(cfg))
}

/// A server that accepts TLS, then asks for a clear-text password. Returns what the client did and
/// whether the server got past the handshake.
async fn tls_server(p: &Pki, ca: Vec<u8>, server_name: &str) -> (Result<(), DbFailure>, bool) {
    let (client, mut server) = tokio::io::duplex(65536);
    let acc = acceptor(p);
    let srv = tokio::spawn(async move {
        let mut req = [0u8; 8];
        server.read_exact(&mut req).await.unwrap();
        server.write_all(b"S").await.unwrap();
        let Ok(mut tls) = acc.accept(server).await else {
            return false;
        };
        let Ok(len) = tls.read_i32().await else {
            return false;
        };
        let mut startup = vec![0u8; usize::try_from(len - 4).unwrap()];
        tls.read_exact(&mut startup).await.unwrap();
        tls.write_all(&auth(3, &[])).await.unwrap();
        tls.flush().await.unwrap();
        let mut rest = Vec::new();
        let _ = tokio::time::timeout(Duration::from_secs(2), tls.read_to_end(&mut rest)).await;
        assert!(!rest.contains(&b'p'), "the password went out over TLS");
        true
    });
    let mut d = db(DbTls::Require);
    d.server_name = Some(server_name.into());
    let mut c = creds();
    c.ca_pem = Some(ca);
    let r = postgres::connect_stream(client, &d, &c).await.map(|_| ());
    (r, srv.await.unwrap())
}

#[tokio::test]
async fn tls_verifies_the_chain_and_the_name_and_the_guard_sits_above_it() {
    let Some(p) = pki() else { return };
    // The right CA and name: the handshake completes, and the clear-text request inside TLS is
    // refused as it is without TLS.
    let (r, started) = tls_server(&p, p.ca.clone(), "orders-postgres.shop.svc").await;
    assert!(started);
    assert_eq!(r.unwrap_err(), DbFailure::PasswordMethodRefused);
    // Another name: refused before the startup message.
    let (r, started) = tls_server(&p, p.ca.clone(), "billing-postgres.shop.svc").await;
    assert_eq!(r.unwrap_err(), DbFailure::TlsVerificationFailed);
    assert!(!started);
    // A CA that did not sign the server certificate.
    let (r, started) = tls_server(&p, p.other_ca.clone(), "orders-postgres.shop.svc").await;
    assert_eq!(r.unwrap_err(), DbFailure::TlsVerificationFailed);
    assert!(!started);
}

#[tokio::test]
async fn tls_require_refuses_a_server_without_tls() {
    let Some(p) = pki() else { return };
    let (client, mut server) = tokio::io::duplex(4096);
    let srv = tokio::spawn(async move {
        let mut req = [0u8; 8];
        server.read_exact(&mut req).await.unwrap();
        server.write_all(b"N").await.unwrap();
        let mut rest = Vec::new();
        let _ = tokio::time::timeout(Duration::from_secs(2), server.read_to_end(&mut rest)).await;
        (req, rest)
    });
    let mut c = creds();
    c.ca_pem = Some(p.ca.clone());
    let r = postgres::connect_stream(client, &db(DbTls::Require), &c).await;
    assert_eq!(r.err(), Some(DbFailure::TlsRefused));
    let (req, rest) = srv.await.unwrap();
    // The SSLRequest code, then nothing: no startup message, no password.
    assert_eq!(req, [0, 0, 0, 8, 0x04, 0xd2, 0x16, 0x2f]);
    assert!(rest.is_empty(), "{rest:?}");
}

#[tokio::test]
async fn an_unusable_ca_file_is_refused_before_connecting() {
    let (client, _server) = tokio::io::duplex(64);
    let mut c = creds();
    c.ca_pem = Some(b"not a certificate".to_vec());
    let r = postgres::connect_stream(client, &db(DbTls::Require), &c).await;
    assert_eq!(r.err(), Some(DbFailure::CredentialsUnreadable));
}

// ---- results ----

#[test]
fn failures_map_to_the_documented_results() {
    let reason = |f: DbFailure| match f.exec_result() {
        ExecResult::Error {
            reason,
            status_reason,
            ..
        } => format!("{reason}/{}", status_reason.unwrap_or_default()),
        ExecResult::Timeout { .. } => "timeout".into(),
        ExecResult::Indeterminate { .. } => "indeterminate".into(),
        other => format!("{other:?}"),
    };
    assert_eq!(
        reason(DbFailure::PasswordMethodRefused),
        "unreachable/PasswordMethodRefused"
    );
    assert_eq!(
        reason(DbFailure::TlsVerificationFailed),
        "unreachable/TlsVerificationFailed"
    );
    assert_eq!(
        reason(DbFailure::ConnectTimeout),
        "unreachable/ConnectTimeout"
    );
    assert_eq!(
        reason(DbFailure::Rejected("42501".into())),
        "rejected/42501"
    );
    assert_eq!(reason(DbFailure::PodChanged), "conflict/PodChanged");
    assert_eq!(reason(DbFailure::Timeout), "timeout");
    assert_eq!(reason(DbFailure::Broken), "indeterminate");
    assert_eq!(
        DbFailure::TlsVerificationFailed.code(),
        "tls_verification_failed"
    );
    assert_eq!(DbFailure::Rejected("28P01".into()).code(), "rejected");
}
