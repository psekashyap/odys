//! Requests to the API server: URL and body construction from validated names and typed fields, the
//! User-Agent of every request, and the classification of what came back.

use kube::Client;
use kube::client::Body;
use serde::de::DeserializeOwned;
use serde_json::Value;

/// What a request ended with, other than a success.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Failure {
    /// The API server answered with an error status.
    Status {
        code: u16,
        reason: Option<String>,
        /// `details.causes[].reason`, never a message.
        causes: Vec<String>,
        details_kind: Option<String>,
        details_name: Option<String>,
    },
    /// No connection could be opened, or the request failed before anything was sent.
    Unreachable(String),
    /// The connection broke or the body could not be read: the request may have been processed.
    Broken(String),
    /// A success whose body did not parse.
    Decode(String),
}

impl Failure {
    /// A 404 with reason `NotFound` naming the resource kind asked about (not a 404 from something that
    /// is not the API server).
    pub fn is_not_found(&self, resource: &str) -> bool {
        matches!(self, Failure::Status { code: 404, reason: Some(r), details_kind, .. }
            if r == "NotFound" && details_kind.as_deref() == Some(resource))
    }

    /// A short description without any message text from the server.
    pub fn describe(&self) -> String {
        match self {
            Failure::Status { code, reason, .. } => match reason {
                Some(r) => format!("HTTP {code} {r}"),
                None => format!("HTTP {code}"),
            },
            Failure::Unreachable(e) => format!("unreachable: {e}"),
            Failure::Broken(e) => format!("connection error: {e}"),
            Failure::Decode(e) => format!("unreadable answer: {e}"),
        }
    }
}

#[derive(serde::Deserialize, Default)]
#[serde(default)]
struct StatusBody {
    reason: String,
    details: Option<StatusDetails>,
}

#[derive(serde::Deserialize, Default)]
#[serde(default)]
struct StatusDetails {
    name: String,
    kind: String,
    causes: Vec<StatusCause>,
}

#[derive(serde::Deserialize, Default)]
#[serde(default)]
struct StatusCause {
    reason: String,
}

/// Whether an error from the client stack means the request never left (connect failure, auth layer).
fn never_sent(e: &kube::Error) -> bool {
    match e {
        kube::Error::Auth(_) | kube::Error::BuildRequest(_) | kube::Error::HttpError(_) => true,
        kube::Error::Service(_) | kube::Error::HyperError(_) => {
            let mut src: Option<&(dyn std::error::Error + 'static)> = Some(e);
            while let Some(s) = src {
                // hyper-util's legacy client reports a failed connect as `client error (Connect)`; any
                // other transport error might have happened after the request was written.
                if s.to_string() == "client error (Connect)" {
                    return true;
                }
                src = s.source();
            }
            false
        }
        _ => false,
    }
}

/// Send one request with Guard's User-Agent. `Ok` carries the status code and body of a 2xx answer.
pub async fn send(
    client: &Client,
    mut req: http::Request<Vec<u8>>,
    user_agent: &str,
) -> Result<(u16, Vec<u8>), Failure> {
    let ua = http::HeaderValue::from_str(user_agent)
        .map_err(|_| Failure::Unreachable("invalid user agent".to_string()))?;
    req.headers_mut().insert(http::header::USER_AGENT, ua);
    let res = match client.send(req.map(Body::from)).await {
        Ok(r) => r,
        Err(e) if never_sent(&e) => return Err(Failure::Unreachable(e.to_string())),
        Err(e) => return Err(Failure::Broken(e.to_string())),
    };
    let code = res.status().as_u16();
    let body = res
        .into_body()
        .collect_bytes()
        .await
        .map_err(|e| Failure::Broken(e.to_string()))?
        .to_vec();
    if (200..300).contains(&code) {
        return Ok((code, body));
    }
    let status: StatusBody = serde_json::from_slice(&body).unwrap_or_default();
    let details = status.details.unwrap_or_default();
    Err(Failure::Status {
        code,
        reason: Some(status.reason).filter(|r| !r.is_empty()),
        causes: details
            .causes
            .into_iter()
            .map(|c| c.reason)
            .filter(|r| !r.is_empty())
            .collect(),
        details_kind: Some(details.kind).filter(|k| !k.is_empty()),
        details_name: Some(details.name).filter(|k| !k.is_empty()),
    })
}

pub async fn send_json<T: DeserializeOwned>(
    client: &Client,
    req: http::Request<Vec<u8>>,
    user_agent: &str,
) -> Result<T, Failure> {
    let (_, body) = send(client, req, user_agent).await?;
    serde_json::from_slice(&body).map_err(|e| Failure::Decode(e.to_string()))
}

/// A Kubernetes object name (DNS-1123 subdomain): what may appear in a URL path segment.
pub fn valid_name(s: &str) -> bool {
    !s.is_empty()
        && s.len() <= 253
        && s.split('.').all(|part| {
            !part.is_empty()
                && part
                    .bytes()
                    .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-')
                && !part.starts_with('-')
                && !part.ends_with('-')
        })
}

/// A namespace name (DNS-1123 label).
pub fn valid_namespace(s: &str) -> bool {
    s.len() <= 63 && !s.contains('.') && valid_name(s)
}

/// Escape one JSON Pointer reference token.
pub fn pointer_token(s: &str) -> String {
    s.replace('~', "~0").replace('/', "~1")
}

pub fn json_patch_request(
    path: &str,
    field_manager: &str,
    dry_run: bool,
    ops: &Value,
) -> Result<http::Request<Vec<u8>>, String> {
    let mut uri = format!("{path}?fieldManager={field_manager}");
    if dry_run {
        uri.push_str("&dryRun=All");
    }
    http::Request::builder()
        .method(http::Method::PATCH)
        .uri(uri)
        .header(http::header::CONTENT_TYPE, "application/json-patch+json")
        .header(http::header::ACCEPT, "application/json")
        .body(serde_json::to_vec(ops).map_err(|e| e.to_string())?)
        .map_err(|e| e.to_string())
}

/// A JSON merge patch (RFC 7386): used for nodes, whose `spec.unschedulable` may be absent and so
/// cannot be pinned with a JSON Patch `test`; the body pins `metadata.uid` and `resourceVersion`.
pub fn merge_patch_request(
    path: &str,
    field_manager: &str,
    dry_run: bool,
    body: &Value,
) -> Result<http::Request<Vec<u8>>, String> {
    let mut uri = format!("{path}?fieldManager={field_manager}");
    if dry_run {
        uri.push_str("&dryRun=All");
    }
    http::Request::builder()
        .method(http::Method::PATCH)
        .uri(uri)
        .header(http::header::CONTENT_TYPE, "application/merge-patch+json")
        .header(http::header::ACCEPT, "application/json")
        .body(serde_json::to_vec(body).map_err(|e| e.to_string())?)
        .map_err(|e| e.to_string())
}

pub fn json_request(
    method: http::Method,
    uri: &str,
    body: Option<&Value>,
) -> Result<http::Request<Vec<u8>>, String> {
    let bytes = match body {
        Some(b) => serde_json::to_vec(b).map_err(|e| e.to_string())?,
        None => Vec::new(),
    };
    let mut b = http::Request::builder()
        .method(method)
        .uri(uri)
        .header(http::header::ACCEPT, "application/json");
    if body.is_some() {
        b = b.header(http::header::CONTENT_TYPE, "application/json");
    }
    b.body(bytes).map_err(|e| e.to_string())
}

/// `/api/v1` or `/apis/<group>/<version>`, then the namespace and the plural resource.
pub fn collection(group_version: &str, namespace: Option<&str>, plural: &str) -> String {
    let base = if group_version == "v1" {
        "/api/v1".to_string()
    } else {
        format!("/apis/{group_version}")
    };
    match namespace {
        Some(ns) => format!("{base}/namespaces/{ns}/{plural}"),
        None => format!("{base}/{plural}"),
    }
}

/// A label selector, percent-encoded for a query string.
pub fn encode_query(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    for b in s.bytes() {
        if b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_' | b'.' | b'~') {
            out.push(b as char);
        } else {
            out.push_str(&format!("%{b:02X}"));
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn names() {
        assert!(valid_name("web-1.example"));
        assert!(!valid_name("../secrets"));
        assert!(!valid_name("a/b"));
        assert!(!valid_name("Web"));
        assert!(!valid_name(""));
        assert!(!valid_name("-a"));
        assert!(valid_namespace("lane-kube-1"));
        assert!(!valid_namespace("a.b"));
    }

    #[test]
    fn pointer_and_query() {
        assert_eq!(
            pointer_token("kubectl.kubernetes.io/restartedAt"),
            "kubectl.kubernetes.io~1restartedAt"
        );
        assert_eq!(
            encode_query("app=web,tier in (a,b)"),
            "app%3Dweb%2Ctier%20in%20%28a%2Cb%29"
        );
        assert_eq!(
            collection("apps/v1", Some("shop"), "deployments"),
            "/apis/apps/v1/namespaces/shop/deployments"
        );
        assert_eq!(collection("v1", None, "namespaces"), "/api/v1/namespaces");
    }

    #[test]
    fn not_found_needs_the_api_server_shape() {
        let nf = |reason: Option<&str>, kind: Option<&str>| Failure::Status {
            code: 404,
            reason: reason.map(String::from),
            causes: vec![],
            details_kind: kind.map(String::from),
            details_name: None,
        };
        assert!(nf(Some("NotFound"), Some("configmaps")).is_not_found("configmaps"));
        assert!(!nf(Some("NotFound"), Some("pods")).is_not_found("configmaps"));
        assert!(!nf(None, None).is_not_found("configmaps"));
        assert!(!nf(Some("NotFound"), None).is_not_found("configmaps"));
    }
}
