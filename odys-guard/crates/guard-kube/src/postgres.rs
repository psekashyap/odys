//! terminate_db_connections over the PostgreSQL protocol (DESIGN.md section 8), never `pods/exec`.
//!
//! Guard connects to the pod IP read at commit, as a role that is a member of `pg_signal_backend` and
//! `pg_read_all_stats` and must not be a superuser. With `tls: require` Guard does the TLS itself
//! (PostgreSQL `SSLRequest`, then rustls with the ring provider) and verifies the server certificate
//! against the mounted `ca.crt` and `databases[].server_name`. Above TLS (or the plain stream with
//! `tls: disable`) an [`AuthGuard`] reads the server's authentication requests and fails the connection
//! on anything but SCRAM-SHA-256, before tokio-postgres can answer a clear-text or MD5 request with
//! the password.
//!
//! The SQL is fixed text. Everything an agent chose (`database`, `user`, the state, the duration and the
//! count) reaches the server only as bound parameters, after [`Selection::new`] checked them again. Guard
//! reads the pid, user, database, state and state timestamp of sessions, never the `query` column.

use crate::results;
use guard_core::mutation::{DryRunAnswer, ExecResult};
use guard_core::policy::{Database, DbTls};
use guard_core::request::{DbSessionState, Params};
use std::io;
use std::net::SocketAddr;
use std::path::Path;
use std::pin::Pin;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::task::{Context, Poll};
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt, ReadBuf};

/// Where the chart mounts each database's credentials: `<dir>/<credentials>/{username,password,ca.crt}`
/// and optionally `dbname` (the database Guard connects to; default `postgres`).
pub const CREDENTIALS_DIR: &str = "/etc/guard/db";
pub const DEFAULT_DBNAME: &str = "postgres";

/// Why Guard could not do what it was asked on the database. Codes and results are Guard's own; no
/// text the server sent is kept, except a SQLSTATE code.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum DbFailure {
    /// The mounted credentials (or the CA file `tls: require` needs) could not be read.
    CredentialsUnreadable,
    /// No TCP connection.
    ConnectFailed,
    /// Connecting and authenticating did not finish in time; no statement was sent.
    ConnectTimeout,
    /// `tls: require` and the server answered the SSLRequest with no.
    TlsRefused,
    /// The server certificate does not chain to `ca.crt` or does not carry `server_name`.
    TlsVerificationFailed,
    /// Any other TLS failure.
    TlsFailed,
    /// The server asked for a clear-text or MD5 password, or for none: Guard sent nothing.
    PasswordMethodRefused,
    /// Guard's own role is a superuser; Guard refuses to act with it.
    GuardRoleSuperuser,
    /// The pod is gone or is not the one read at commit (UID or IP differ).
    PodChanged,
    /// The parameters fail Guard's own re-check of the selection; nothing was sent.
    InvalidSelection,
    /// No connection slot is left for Guard's role (SQLSTATE 53300 at login): the instance is at
    /// `max_connections` and Guard's role has no reserved slot (`pg_use_reserved_connections`).
    TooManyConnections,
    /// The server answered with an error before any statement that changes something started: its
    /// SQLSTATE.
    Rejected(String),
    /// The server answered the termination with an error after it had started (its SQLSTATE):
    /// `pg_terminate_backend` runs row by row, so earlier rows may have been signalled.
    RejectedWhileRunning(String),
    /// No answer in time after a statement was sent: it may have run.
    Timeout,
    /// The connection broke after a statement was sent: it may have run.
    Broken,
}

impl DbFailure {
    /// The `DbRead::Unmeasured` reason of a measurement that failed this way.
    pub fn code(&self) -> &'static str {
        match self {
            DbFailure::CredentialsUnreadable => "credentials_unreadable",
            DbFailure::ConnectFailed => "unreachable",
            DbFailure::ConnectTimeout | DbFailure::Timeout => "timeout",
            DbFailure::TlsRefused => "tls_refused",
            DbFailure::TlsVerificationFailed => "tls_verification_failed",
            DbFailure::TlsFailed => "tls_failed",
            DbFailure::PasswordMethodRefused => "password_method_refused",
            DbFailure::GuardRoleSuperuser => "guard_role_superuser",
            DbFailure::PodChanged => "pod_changed",
            DbFailure::InvalidSelection => "invalid_selection",
            DbFailure::TooManyConnections => "too_many_connections",
            DbFailure::Rejected(_) | DbFailure::RejectedWhileRunning(_) => "rejected",
            DbFailure::Broken => "broken",
        }
    }

    /// The Status-reason-like name recorded in `detail.status_reason`.
    fn status_reason(&self) -> &str {
        match self {
            DbFailure::CredentialsUnreadable => "CredentialsUnreadable",
            DbFailure::ConnectFailed => "ConnectFailed",
            DbFailure::ConnectTimeout => "ConnectTimeout",
            DbFailure::TlsRefused => "TlsRefused",
            DbFailure::TlsVerificationFailed => "TlsVerificationFailed",
            DbFailure::TlsFailed => "TlsFailed",
            DbFailure::PasswordMethodRefused => "PasswordMethodRefused",
            DbFailure::GuardRoleSuperuser => "GuardRoleSuperuser",
            DbFailure::PodChanged => "PodChanged",
            DbFailure::InvalidSelection => "InvalidSelection",
            DbFailure::TooManyConnections => "TooManyConnections",
            DbFailure::Rejected(code) | DbFailure::RejectedWhileRunning(code) => code,
            DbFailure::Timeout => "Timeout",
            DbFailure::Broken => "Broken",
        }
    }

    /// API.md section 8: nothing sent is `unreachable` (or `conflict` for a changed pod), a database
    /// error before the termination started is `rejected`, no answer after the statement is a
    /// timeout, a broken connection or a database error after it started is indeterminate.
    pub fn exec_result(&self) -> ExecResult {
        let sr = Some(self.status_reason());
        match self {
            DbFailure::PodChanged => results::error("conflict", None, sr, &[]),
            DbFailure::Rejected(_)
            | DbFailure::GuardRoleSuperuser
            | DbFailure::InvalidSelection => results::error("rejected", None, sr, &[]),
            DbFailure::Timeout => ExecResult::Timeout { attempts: 1 },
            DbFailure::Broken => ExecResult::Indeterminate {
                detail: "database connection lost after the statement was sent".into(),
                attempts: 1,
            },
            DbFailure::RejectedWhileRunning(code) => ExecResult::Indeterminate {
                detail: format!(
                    "the database answered SQLSTATE {code} after the termination started; \
                     sessions selected before the error may have been terminated"
                ),
                attempts: 1,
            },
            _ => results::error("unreachable", None, sr, &[]),
        }
    }

    pub fn dry_run(&self) -> DryRunAnswer {
        results::dry_run_failed(self.status_reason())
    }
}

// ---- credentials ----

/// What `<dir>/<credentials>/` holds. The password is never printed.
#[derive(Clone, PartialEq, Eq)]
pub struct Credentials {
    pub user: String,
    pub password: String,
    pub dbname: String,
    /// `ca.crt`, required with `tls: require`.
    pub ca_pem: Option<Vec<u8>>,
}

impl std::fmt::Debug for Credentials {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Credentials")
            .field("user", &self.user)
            .field("dbname", &self.dbname)
            .field("ca_pem", &self.ca_pem.as_ref().map(Vec::len))
            .finish_non_exhaustive()
    }
}

fn read_trimmed(path: &Path) -> Option<String> {
    let s = std::fs::read_to_string(path).ok()?;
    let s = s.trim_end_matches(['\n', '\r']).to_string();
    (!s.is_empty()).then_some(s)
}

/// Read the credentials of one database from `dir` (normally [`CREDENTIALS_DIR`]).
pub fn read_credentials(dir: &Path, db: &Database) -> Result<Credentials, DbFailure> {
    let base = dir.join(&db.credentials);
    let user = read_trimmed(&base.join("username")).ok_or(DbFailure::CredentialsUnreadable)?;
    let password = read_trimmed(&base.join("password")).ok_or(DbFailure::CredentialsUnreadable)?;
    let dbname = read_trimmed(&base.join("dbname")).unwrap_or_else(|| DEFAULT_DBNAME.into());
    let ca_pem = match db.tls {
        DbTls::Require => {
            Some(std::fs::read(base.join("ca.crt")).map_err(|_| DbFailure::CredentialsUnreadable)?)
        }
        DbTls::Disable => None,
    };
    Ok(Credentials {
        user: user.trim().to_string(),
        password,
        dbname: dbname.trim().to_string(),
        ca_pem,
    })
}

/// The start-up check of POLICY.md section 3: every registered database has its credentials, and an
/// entry with `tls: require` its `ca.crt`. The message names files, never their contents.
pub fn check_credentials(dir: &Path, db: &Database) -> Result<(), String> {
    let base = dir.join(&db.credentials);
    let mut missing = Vec::new();
    for f in ["username", "password"] {
        if read_trimmed(&base.join(f)).is_none() {
            missing.push(f);
        }
    }
    if db.tls == DbTls::Require && std::fs::metadata(base.join("ca.crt")).is_err() {
        missing.push("ca.crt");
    }
    if missing.is_empty() {
        Ok(())
    } else {
        Err(format!(
            "database {:?}: {} missing or empty in {}",
            db.name,
            missing.join(", "),
            base.display()
        ))
    }
}

// ---- the selection ----

/// `^[A-Za-z_][A-Za-z0-9_$.-]{0,62}$`, the identifier pattern of API.md section 6, checked again here.
fn is_ident(s: &str) -> bool {
    let b = s.as_bytes();
    !b.is_empty()
        && b.len() <= 63
        && (b[0].is_ascii_alphabetic() || b[0] == b'_')
        && b[1..]
            .iter()
            .all(|c| c.is_ascii_alphanumeric() || matches!(c, b'_' | b'$' | b'.' | b'-'))
}

/// The bound parameters of the selection, built from typed fields only.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Selection {
    /// `$1`: `databases[].protected_users`.
    pub protected_users: Vec<String>,
    /// `$2`, `$3`: NULL when absent.
    pub database: Option<String>,
    pub user: Option<String>,
    /// `$4`: the `pg_stat_activity.state` values selected; NULL for `any`.
    pub states: Option<Vec<&'static str>>,
    /// `$5`: seconds in the current state (`state_change`).
    pub min_duration_seconds: i64,
    /// `$6`: at most this many backends.
    pub limit: i64,
}

impl Selection {
    pub fn new(db: &Database, params: &Params) -> Result<Selection, String> {
        let Params::TerminateDbConnections {
            database,
            user,
            state,
            min_duration_seconds,
            max_connections,
        } = params
        else {
            return Err("not the parameters of terminate_db_connections".into());
        };
        for v in [database, user].into_iter().flatten() {
            if !is_ident(v) {
                return Err("an identifier does not match the pattern".into());
            }
        }
        if *min_duration_seconds < 0 {
            return Err("min_duration_seconds is negative".into());
        }
        if *max_connections < 1 || *max_connections > db.max_terminate {
            return Err("max_connections is outside 1..=max_terminate".into());
        }
        let states = match state {
            DbSessionState::IdleInTransaction => {
                Some(vec!["idle in transaction", "idle in transaction (aborted)"])
            }
            DbSessionState::Idle => Some(vec!["idle"]),
            DbSessionState::Any => None,
        };
        Ok(Selection {
            protected_users: db.protected_users.clone(),
            database: database.clone(),
            user: user.clone(),
            states,
            min_duration_seconds: *min_duration_seconds,
            limit: *max_connections,
        })
    }

    /// What the selection SQL picks from these sessions, in its order: the model the fake database
    /// uses. `guard_user` is Guard's own role (`current_user`).
    pub fn pick(&self, backends: &[Backend], guard_user: &str) -> Vec<i32> {
        let mut eligible: Vec<&Backend> = backends
            .iter()
            .filter(|b| {
                b.client
                    && !b.superuser
                    && b.user != guard_user
                    && !self.protected_users.contains(&b.user)
                    && self.database.as_ref().is_none_or(|d| *d == b.database)
                    && self.user.as_ref().is_none_or(|u| *u == b.user)
                    && self
                        .states
                        .as_ref()
                        .is_none_or(|s| s.contains(&b.state.as_str()))
                    && b.in_state_seconds >= self.min_duration_seconds
            })
            .collect();
        eligible.sort_by(|a, b| {
            b.in_state_seconds
                .cmp(&a.in_state_seconds)
                .then(a.pid.cmp(&b.pid))
        });
        eligible
            .into_iter()
            .take(usize::try_from(self.limit).unwrap_or(0))
            .map(|b| b.pid)
            .collect()
    }
}

/// A session as the selection sees it (the fake database's model).
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Backend {
    pub pid: i32,
    pub user: String,
    pub database: String,
    pub state: String,
    pub in_state_seconds: i64,
    pub superuser: bool,
    /// `backend_type = 'client backend'` (not a walsender, autovacuum worker, ...).
    pub client: bool,
}

/// The selection, shared by the count (dry run) and the termination.
macro_rules! selection_sql {
    () => {
        "SELECT a.pid FROM pg_catalog.pg_stat_activity a \
         JOIN pg_catalog.pg_roles r ON r.oid = a.usesysid \
         WHERE a.backend_type = 'client backend' \
         AND a.pid <> pg_catalog.pg_backend_pid() \
         AND a.usename <> current_user \
         AND NOT r.rolsuper \
         AND NOT (a.usename = ANY ($1::text[])) \
         AND ($2::text IS NULL OR a.datname = $2::text) \
         AND ($3::text IS NULL OR a.usename = $3::text) \
         AND ($4::text[] IS NULL OR a.state = ANY ($4::text[])) \
         AND a.state_change IS NOT NULL \
         AND a.state_change <= pg_catalog.now() - ($5::bigint * interval '1 second') \
         ORDER BY a.state_change ASC, a.pid ASC \
         LIMIT $6::bigint"
    };
}

/// How many backends the selection picks (dry run).
pub const SELECT_COUNT_SQL: &str = concat!(
    "SELECT pg_catalog.count(*)::bigint FROM (",
    selection_sql!(),
    ") s"
);

/// Terminate the selected backends; one row per backend, `true` where the signal was sent.
pub const TERMINATE_SQL: &str = concat!(
    "WITH s AS MATERIALIZED (",
    selection_sql!(),
    ") SELECT pg_catalog.pg_terminate_backend(s.pid) FROM s"
);

/// Client backends other than Guard's own connection, and `max_connections`.
pub const MEASURE_SQL: &str = "SELECT \
     (SELECT pg_catalog.count(*) FROM pg_catalog.pg_stat_activity \
      WHERE backend_type = 'client backend' AND pid <> pg_catalog.pg_backend_pid())::bigint, \
     pg_catalog.current_setting('max_connections')::bigint";

/// Whether Guard's own role is a superuser.
const SUPERUSER_SQL: &str =
    "SELECT r.rolsuper FROM pg_catalog.pg_roles r WHERE r.rolname = current_user";

// ---- the authentication guard ----

/// Reads the server's messages until authentication is over and fails the stream on any
/// authentication request other than SASL (SCRAM-SHA-256): clear text (3), MD5 (5), Kerberos, GSS,
/// SSPI, and an `AuthenticationOk` that no SASL exchange preceded. The failing read happens before
/// tokio-postgres sees the request, so it never answers with the password.
pub struct AuthGuard<S> {
    inner: S,
    /// The 5-byte header of the message being read (type and length).
    header: [u8; 5],
    header_len: usize,
    /// Body bytes still to come of the current message.
    body_left: usize,
    /// The first four body bytes of an authentication message (its code).
    code: [u8; 4],
    code_len: usize,
    in_auth: bool,
    sasl_seen: bool,
    done: bool,
    refused: Arc<AtomicBool>,
}

impl<S> AuthGuard<S> {
    pub fn new(inner: S, refused: Arc<AtomicBool>) -> Self {
        AuthGuard {
            inner,
            header: [0; 5],
            header_len: 0,
            body_left: 0,
            code: [0; 4],
            code_len: 0,
            in_auth: false,
            sasl_seen: false,
            done: false,
            refused,
        }
    }

    /// Scan bytes the server sent; `false` to refuse.
    fn scan(&mut self, mut bytes: &[u8]) -> bool {
        while !self.done && !bytes.is_empty() {
            if self.body_left == 0 && self.header_len < 5 {
                self.header[self.header_len] = bytes[0];
                self.header_len += 1;
                bytes = &bytes[1..];
                if self.header_len == 5 {
                    let len = i32::from_be_bytes([
                        self.header[1],
                        self.header[2],
                        self.header[3],
                        self.header[4],
                    ]);
                    let Ok(len) = usize::try_from(len) else {
                        return false;
                    };
                    if len < 4 {
                        return false;
                    }
                    self.body_left = len - 4;
                    self.in_auth = self.header[0] == b'R';
                    self.code_len = 0;
                    if self.in_auth && self.body_left < 4 {
                        return false;
                    }
                    if self.body_left == 0 {
                        self.header_len = 0;
                    }
                }
                continue;
            }
            let n = self.body_left.min(bytes.len());
            if self.in_auth {
                for &b in &bytes[..n] {
                    if self.code_len < 4 {
                        self.code[self.code_len] = b;
                        self.code_len += 1;
                        if self.code_len == 4 && !self.judge() {
                            return false;
                        }
                    }
                }
            }
            self.body_left -= n;
            bytes = &bytes[n..];
            if self.body_left == 0 {
                self.header_len = 0;
            }
        }
        true
    }

    fn judge(&mut self) -> bool {
        match i32::from_be_bytes(self.code) {
            // AuthenticationOk: only after SCRAM. Nothing to watch afterwards.
            0 => {
                self.done = true;
                self.sasl_seen
            }
            // AuthenticationSASL, SASLContinue, SASLFinal.
            10 => {
                self.sasl_seen = true;
                true
            }
            11 | 12 => self.sasl_seen,
            _ => false,
        }
    }
}

impl<S: AsyncRead + Unpin> AsyncRead for AuthGuard<S> {
    fn poll_read(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<io::Result<()>> {
        let before = buf.filled().len();
        match Pin::new(&mut self.inner).poll_read(cx, buf) {
            Poll::Ready(Ok(())) => {
                if self.done {
                    return Poll::Ready(Ok(()));
                }
                let new = buf.filled()[before..].to_vec();
                if self.scan(&new) {
                    Poll::Ready(Ok(()))
                } else {
                    buf.set_filled(before);
                    self.refused.store(true, Ordering::SeqCst);
                    Poll::Ready(Err(io::Error::new(
                        io::ErrorKind::PermissionDenied,
                        "the server asked for a password method other than SCRAM-SHA-256",
                    )))
                }
            }
            other => other,
        }
    }
}

impl<S: AsyncWrite + Unpin> AsyncWrite for AuthGuard<S> {
    fn poll_write(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &[u8],
    ) -> Poll<io::Result<usize>> {
        Pin::new(&mut self.inner).poll_write(cx, buf)
    }
    fn poll_flush(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        Pin::new(&mut self.inner).poll_flush(cx)
    }
    fn poll_shutdown(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        Pin::new(&mut self.inner).poll_shutdown(cx)
    }
}

// ---- connecting ----

/// An authenticated connection. Dropping it closes the connection.
pub struct Session {
    client: tokio_postgres::Client,
    task: tokio::task::JoinHandle<()>,
}

impl Drop for Session {
    fn drop(&mut self) {
        self.task.abort();
    }
}

/// The SSLRequest of the PostgreSQL protocol.
const SSL_REQUEST: [u8; 8] = [0, 0, 0, 8, 0x04, 0xd2, 0x16, 0x2f];

fn tls_config(ca_pem: &[u8]) -> Result<rustls::ClientConfig, DbFailure> {
    use rustls::pki_types::CertificateDer;
    use rustls::pki_types::pem::PemObject;
    let mut roots = rustls::RootCertStore::empty();
    for cert in CertificateDer::pem_slice_iter(ca_pem) {
        let cert = cert.map_err(|_| DbFailure::CredentialsUnreadable)?;
        roots
            .add(cert)
            .map_err(|_| DbFailure::CredentialsUnreadable)?;
    }
    if roots.is_empty() {
        return Err(DbFailure::CredentialsUnreadable);
    }
    #[allow(deprecated)] // the ring provider, as everywhere in Guard (DESIGN.md section 14)
    let provider = rustls::crypto::ring::default_provider();
    rustls::ClientConfig::builder_with_provider(Arc::new(provider))
        .with_safe_default_protocol_versions()
        .map_err(|_| DbFailure::TlsFailed)
        .map(|b| b.with_root_certificates(roots).with_no_client_auth())
}

fn tls_failure(e: &io::Error) -> DbFailure {
    let invalid_cert = e
        .get_ref()
        .and_then(|i| i.downcast_ref::<rustls::Error>())
        .is_some_and(|r| {
            matches!(
                r,
                rustls::Error::InvalidCertificate(_) | rustls::Error::NoCertificatesPresented
            )
        });
    if invalid_cert {
        DbFailure::TlsVerificationFailed
    } else {
        DbFailure::TlsFailed
    }
}

/// Connect to `addr` and authenticate.
pub async fn connect(
    addr: SocketAddr,
    db: &Database,
    creds: &Credentials,
) -> Result<Session, DbFailure> {
    let tcp = tokio::net::TcpStream::connect(addr)
        .await
        .map_err(|_| DbFailure::ConnectFailed)?;
    let _ = tcp.set_nodelay(true);
    connect_stream(tcp, db, creds).await
}

/// [`connect`] over a stream already open to the server.
pub async fn connect_stream<S>(
    mut stream: S,
    db: &Database,
    creds: &Credentials,
) -> Result<Session, DbFailure>
where
    S: AsyncRead + AsyncWrite + Unpin + Send + 'static,
{
    match db.tls {
        DbTls::Disable => startup(stream, creds).await,
        DbTls::Require => {
            let config = tls_config(creds.ca_pem.as_deref().unwrap_or_default())?;
            let name = db
                .server_name
                .clone()
                .ok_or(DbFailure::TlsVerificationFailed)?;
            let name = rustls::pki_types::ServerName::try_from(name)
                .map_err(|_| DbFailure::TlsVerificationFailed)?;
            stream
                .write_all(&SSL_REQUEST)
                .await
                .map_err(|_| DbFailure::ConnectFailed)?;
            let mut answer = [0u8; 1];
            stream
                .read_exact(&mut answer)
                .await
                .map_err(|_| DbFailure::ConnectFailed)?;
            if answer[0] != b'S' {
                return Err(DbFailure::TlsRefused);
            }
            let tls = tokio_rustls::TlsConnector::from(Arc::new(config))
                .connect(name, stream)
                .await
                .map_err(|e| tls_failure(&e))?;
            startup(tls, creds).await
        }
    }
}

async fn startup<S>(stream: S, creds: &Credentials) -> Result<Session, DbFailure>
where
    S: AsyncRead + AsyncWrite + Unpin + Send + 'static,
{
    let refused = Arc::new(AtomicBool::new(false));
    let guarded = AuthGuard::new(stream, refused.clone());
    let mut config = tokio_postgres::Config::new();
    config
        .user(&creds.user)
        .password(creds.password.as_bytes())
        .dbname(&creds.dbname)
        .application_name("odys-guard")
        // A statement Guard gave up on does not keep running on the server.
        .options("-c statement_timeout=10000")
        .ssl_mode(tokio_postgres::config::SslMode::Disable)
        .channel_binding(tokio_postgres::config::ChannelBinding::Disable);
    let connected = config.connect_raw(guarded, tokio_postgres::NoTls).await;
    let (client, connection) = match connected {
        Ok(c) => c,
        Err(_) if refused.load(Ordering::SeqCst) => return Err(DbFailure::PasswordMethodRefused),
        Err(e) => return Err(query_failure(&e, false)),
    };
    let task = tokio::spawn(async move {
        let _ = connection.await;
    });
    let session = Session { client, task };
    let row = session
        .client
        .query_opt(SUPERUSER_SQL, &[])
        .await
        .map_err(|e| query_failure(&e, false))?;
    match row.map(|r| r.try_get::<_, bool>(0)) {
        Some(Ok(false)) => Ok(session),
        Some(Ok(true)) => Err(DbFailure::GuardRoleSuperuser),
        _ => Err(DbFailure::Rejected("XX000".into())),
    }
}

/// A tokio-postgres error: the server's SQLSTATE when it answered, otherwise a broken connection
/// (`sent`: a statement had been sent) or a failed connection.
fn query_failure(e: &tokio_postgres::Error, sent: bool) -> DbFailure {
    match e.code() {
        Some(c) if *c == tokio_postgres::error::SqlState::TOO_MANY_CONNECTIONS => {
            DbFailure::TooManyConnections
        }
        Some(code) => DbFailure::Rejected(code.code().to_string()),
        None if sent => DbFailure::Broken,
        None => DbFailure::ConnectFailed,
    }
}

impl Session {
    /// Client backends (Guard's own connection excluded) and `max_connections`.
    pub async fn measure(&self) -> Result<(i64, i64), DbFailure> {
        let row = self
            .client
            .query_one(MEASURE_SQL, &[])
            .await
            .map_err(|e| query_failure(&e, true))?;
        let n: i64 = row.try_get(0).map_err(|_| DbFailure::Broken)?;
        let max: i64 = row.try_get(1).map_err(|_| DbFailure::Broken)?;
        Ok((n, max))
    }

    /// How many backends the selection picks now (dry run).
    pub async fn count(&self, s: &Selection) -> Result<i64, DbFailure> {
        let row = self
            .client
            .query_one(SELECT_COUNT_SQL, &bind(s).as_refs())
            .await
            .map_err(|e| query_failure(&e, true))?;
        row.try_get(0).map_err(|_| DbFailure::Broken)
    }

    /// Terminate the selected backends; the number signalled.
    ///
    /// Prepared first, so an error before the statement started (Parse, Describe) is told apart from
    /// one while it ran: only the latter can follow a partial termination.
    pub async fn terminate(&self, s: &Selection) -> Result<i64, DbFailure> {
        let statement = self
            .client
            .prepare(TERMINATE_SQL)
            .await
            .map_err(|e| query_failure(&e, true))?;
        let rows = self
            .client
            .query(&statement, &bind(s).as_refs())
            .await
            .map_err(|e| match query_failure(&e, true) {
                DbFailure::Rejected(code) => DbFailure::RejectedWhileRunning(code),
                other => other,
            })?;
        let done = rows
            .iter()
            .filter(|r| r.try_get::<_, bool>(0).unwrap_or(false))
            .count();
        Ok(i64::try_from(done).unwrap_or(i64::MAX))
    }
}

/// The six bound values, in order.
struct Bound {
    protected: Vec<String>,
    database: Option<String>,
    user: Option<String>,
    states: Option<Vec<String>>,
    min: i64,
    limit: i64,
}

impl Bound {
    fn as_refs(&self) -> [&(dyn tokio_postgres::types::ToSql + Sync); 6] {
        [
            &self.protected,
            &self.database,
            &self.user,
            &self.states,
            &self.min,
            &self.limit,
        ]
    }
}

fn bind(s: &Selection) -> Bound {
    Bound {
        protected: s.protected_users.clone(),
        database: s.database.clone(),
        user: s.user.clone(),
        states: s
            .states
            .as_ref()
            .map(|v| v.iter().map(|x| (*x).to_string()).collect()),
        min: s.min_duration_seconds,
        limit: s.limit,
    }
}
