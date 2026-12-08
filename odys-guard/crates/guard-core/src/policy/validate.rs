//! Semantic validation of a policy read with every default filled in: the envelope of POLICY.md
//! section 18, the ranges of sections 3 and 17, and the rules that tie keys together. Every problem is
//! reported with its path; nothing stops at the first.

use super::read::{Problems, index, join};
use super::*;
use crate::principal::Principal;
use std::collections::HashSet;

/// The envelope's duration bounds and the other fixed ranges, in one place.
mod bounds {
    use guard_audit::Dur;

    pub const TTL_MIN: Dur = Dur::mins(1);
    pub const TTL_MAX: Dur = Dur::hours(24);
    pub const PENDING_MAX: i64 = 1000;
    pub const MAX_AGE_MIN: Dur = Dur::secs(30);
    pub const MAX_AGE_MAX: Dur = Dur::hours(1);
    pub const CLOCK_SKEW_MAX: Dur = Dur::mins(2);
    pub const CAPACITY_MAX: i64 = 1000;
    pub const REFILL_MIN: Dur = Dur::secs(10);
    pub const OUTCOME_MIN: Dur = Dur::secs(30);
    pub const OUTCOME_MAX: Dur = Dur::mins(30);
    pub const MAX_REPLICAS_MAX: i64 = 10_000;
    pub const STEP_PERCENT_MAX: i64 = 1000;
    /// Not in the envelope: a blast-radius window shorter than this counts so little that it would
    /// switch the per-namespace limits off in effect.
    pub const BLAST_WINDOW_MIN: Dur = Dur::mins(1);
}

pub(super) fn policy(pol: &Policy, guard_namespace: &str, p: &mut Problems) {
    if pol.api_version != API_VERSION {
        p.push(
            "apiVersion",
            format!("must be {API_VERSION:?}, found {:?}", pol.api_version),
        );
    }
    if pol.kind != KIND {
        p.push("kind", format!("must be {KIND:?}, found {:?}", pol.kind));
    }
    if !is_label_text(&pol.metadata.name) {
        p.push(
            "metadata.name",
            "must be 1 to 253 characters of letters, digits, '.', '-' and '_'",
        );
    }
    namespaces(pol, guard_namespace, p);
    requesters(pol, p);
    evidence(&pol.evidence, p);
    approvals(&pol.approvals, p);
    bucket(p, "budgets.global", &pol.budgets.global);
    bucket(p, "budgets.per_requester", &pol.budgets.per_requester);
    bucket(p, "budgets.per_target", &pol.budgets.per_target);
    blast_radius(&pol.blast_radius, p);
    gitops(&pol.gitops, p);
    for (i, f) in pol.freezes.iter().enumerate() {
        freeze(f, &index("freezes", i), p);
    }
    unique(
        p,
        pol.freezes.iter().map(|f| f.name.as_str()),
        |i| join(&index("freezes", i), "name"),
        "freeze name",
    );
    if !is_dns_subdomain(&pol.stop.configmap) {
        p.push(
            "stop.configmap",
            "must be a valid ConfigMap name (lowercase letters, digits, '-' and '.')",
        );
    }
    dur_range(
        p,
        "outcome.window",
        pol.outcome.window,
        bounds::OUTCOME_MIN,
        bounds::OUTCOME_MAX,
    );
    nodes(pol, p);
    databases(pol, p);
    actions(&pol.actions, p);
}

fn namespaces(pol: &Policy, guard_namespace: &str, p: &mut Problems) {
    let mut seen = HashSet::new();
    for (i, ns) in pol.namespaces.allow.iter().enumerate() {
        let path = index("namespaces.allow", i);
        if ns == "*" || ns.contains('*') {
            p.push(
                &path,
                "exact namespace names only; patterns are not supported",
            );
        } else if !is_dns_label(ns) {
            p.push(&path, format!("not a valid namespace name: {ns:?}"));
        } else if is_protected_namespace(ns, guard_namespace) {
            p.push(
                &path,
                format!(
                    "{ns:?} can never be allowed: Guard does not act on kube-system, kube-public, kube-node-lease or its own namespace"
                ),
            );
        }
        if !seen.insert(ns.as_str()) {
            p.push(&path, format!("{ns:?} is listed twice"));
        }
    }
}

fn requesters(pol: &Policy, p: &mut Problems) {
    for (i, r) in pol.requesters.iter().enumerate() {
        let path = index("requesters", i);
        match Principal::parse(&r.id) {
            Ok(pr) if pr.is_requester() => {}
            _ => p.push(
                &join(&path, "id"),
                format!(
                    "not a requester principal: {:?} (expected \"agent:<name>\" or \"sa:<namespace>:<name>\")",
                    r.id
                ),
            ),
        }
        selector(
            p,
            &join(&path, "actions"),
            &r.actions,
            |a| ActionName::parse(a).is_some(),
            "action",
        );
        selector(
            p,
            &join(&path, "namespaces"),
            &r.namespaces,
            is_dns_label,
            "namespace",
        );
        if !r.namespaces.is_all() {
            for (j, n) in r.namespaces.0.iter().enumerate() {
                if is_dns_label(n) && !pol.namespaces.allow.contains(n) {
                    p.push(
                        &index(&join(&path, "namespaces"), j),
                        format!(
                            "{n:?} is not in namespaces.allow; a requester's namespaces can only narrow that list"
                        ),
                    );
                }
            }
        }
        if let Some(b) = &r.budget {
            bucket(p, &join(&path, "budget"), b);
        }
    }
    unique(
        p,
        pol.requesters.iter().map(|r| r.id.as_str()),
        |i| join(&index("requesters", i), "id"),
        "requester",
    );
}

fn evidence(e: &EvidencePolicy, p: &mut Problems) {
    dur_range(
        p,
        "evidence.max_age",
        e.max_age,
        bounds::MAX_AGE_MIN,
        bounds::MAX_AGE_MAX,
    );
    dur_range(
        p,
        "evidence.clock_skew",
        e.clock_skew,
        Dur::ZERO,
        bounds::CLOCK_SKEW_MAX,
    );
}

fn approvals(a: &Approvals, p: &mut Problems) {
    dur_range(p, "approvals.ttl", a.ttl, bounds::TTL_MIN, bounds::TTL_MAX);
    int_range(
        p,
        "approvals.max_pending_per_requester",
        a.max_pending_per_requester,
        1,
        bounds::PENDING_MAX,
    );
    int_range(
        p,
        "approvals.max_pending_total",
        a.max_pending_total,
        1,
        bounds::PENDING_MAX,
    );
}

fn blast_radius(b: &BlastRadius, p: &mut Problems) {
    if b.window < bounds::BLAST_WINDOW_MIN {
        p.push(
            "blast_radius.window",
            format!(
                "must be at least {}; a shorter window would switch the per-namespace limits off",
                bounds::BLAST_WINDOW_MIN
            ),
        );
    }
    at_least_one(
        p,
        "blast_radius.max_targets_per_namespace",
        b.max_targets_per_namespace,
    );
    at_least_one(
        p,
        "blast_radius.max_pods_per_namespace",
        b.max_pods_per_namespace,
    );
}

fn gitops(g: &Gitops, p: &mut Problems) {
    for (i, t) in g.detect.iter().enumerate() {
        if g.detect[..i].contains(t) {
            p.push(&index("gitops.detect", i), "listed twice");
        }
    }
    let mut keys = HashSet::new();
    for (i, m) in g.extra_markers.iter().enumerate() {
        let (field, key) = match m {
            Marker::Label(k) => ("label", k),
            Marker::Annotation(k) => ("annotation", k),
        };
        let path = join(&index("gitops.extra_markers", i), field);
        if !is_qualified_key(key) {
            p.push(
                &path,
                format!("not a valid Kubernetes {field} key: {key:?}"),
            );
        }
        if !keys.insert((field, key.as_str())) {
            p.push(&path, format!("{field} {key:?} is listed twice"));
        }
    }
}

fn freeze(f: &Freeze, path: &str, p: &mut Problems) {
    if !is_label_text(&f.name) {
        p.push(
            &join(path, "name"),
            "must be 1 to 253 characters of letters, digits, '.', '-' and '_'",
        );
    }
    let absolute = f.from.is_some() || f.to.is_some();
    match (&f.weekly, absolute) {
        (Some(_), true) => p.push(
            path,
            "a freeze is either weekly or from/to, not both; write two freezes",
        ),
        (None, false) => p.push(path, "a freeze needs weekly, or from and to"),
        _ => {}
    }
    if absolute {
        match (f.from, f.to) {
            (Some(from), Some(to)) if from >= to => {
                p.push(&join(path, "to"), "must be later than from")
            }
            (Some(_), None) => p.push(&join(path, "to"), "required with from"),
            (None, Some(_)) => p.push(&join(path, "from"), "required with to"),
            _ => {}
        }
    }
    if let Some(w) = &f.weekly {
        weekly(w, &join(path, "weekly"), p);
    }
    selector(
        p,
        &join(path, "namespaces"),
        &f.namespaces,
        is_dns_label,
        "namespace",
    );
    selector(
        p,
        &join(path, "actions"),
        &f.actions,
        |a| ActionName::parse(a).is_some(),
        "action",
    );
    for (i, a) in f.actions.0.iter().enumerate() {
        if let Some(name) = ActionName::parse(a)
            && !name.is_mutating()
        {
            p.push(
                &index(&join(path, "actions"), i),
                format!("{a} is read-only; a freeze applies to mutating actions"),
            );
        }
    }
}

fn weekly(w: &Weekly, path: &str, p: &mut Problems) {
    if w.days.is_empty() {
        p.push(&join(path, "days"), "must name at least one day");
    }
    let mut seen = HashSet::new();
    for (i, d) in w.days.iter().enumerate() {
        if !seen.insert(*d) {
            p.push(&index(&join(path, "days"), i), "listed twice");
        }
    }
    let from = parse_hhmm(&w.from, false);
    let to = parse_hhmm(&w.to, true);
    if from.is_none() {
        p.push(
            &join(path, "from"),
            format!(
                "not a time of day: {:?} (\"HH:MM\", 00:00 to 23:59)",
                w.from
            ),
        );
    }
    if to.is_none() {
        p.push(
            &join(path, "to"),
            format!("not a time of day: {:?} (\"HH:MM\", 00:00 to 24:00)", w.to),
        );
    }
    if let (Some(a), Some(b)) = (from, to)
        && a >= b
    {
        p.push(
            &join(path, "to"),
            "must be later than from on the same day; write a window that crosses midnight as two freezes",
        );
    }
    if w.timezone.is_empty() || jiff::tz::TimeZone::get(&w.timezone).is_err() {
        p.push(
            &join(path, "timezone"),
            format!("not an IANA time zone known to Guard: {:?}", w.timezone),
        );
    }
}

/// Minutes since midnight of `HH:MM`; `24:00` only where `allow_24` is set.
fn parse_hhmm(s: &str, allow_24: bool) -> Option<u32> {
    let (h, m) = s.split_once(':')?;
    if h.len() != 2 || m.len() != 2 || !h.bytes().chain(m.bytes()).all(|b| b.is_ascii_digit()) {
        return None;
    }
    let (h, m): (u32, u32) = (h.parse().ok()?, m.parse().ok()?);
    match (h, m) {
        (24, 0) if allow_24 => Some(24 * 60),
        (0..=23, 0..=59) => Some(h * 60 + m),
        _ => None,
    }
}

fn nodes(pol: &Policy, p: &mut Problems) {
    let n = &pol.nodes;
    at_least_one(p, "nodes.max_cordoned", n.max_cordoned);
    if n.min_schedulable < 0 {
        p.push("nodes.min_schedulable", "must not be negative");
    }
    if n.allow_control_plane && pol.actions.cordon.tier == Tier::Auto {
        p.push(
            "nodes.allow_control_plane",
            "true requires actions.cordon.tier: approval (or deny)",
        );
    }
}

fn databases(pol: &Policy, p: &mut Problems) {
    for (i, d) in pol.databases.iter().enumerate() {
        let path = index("databases", i);
        if !is_dns_label(&d.name) {
            p.push(
                &join(&path, "name"),
                "must be a DNS label (lowercase letters, digits and '-')",
            );
        }
        if !is_dns_label(&d.namespace) {
            p.push(&join(&path, "namespace"), "not a valid namespace name");
        } else if !pol.namespaces.allow.contains(&d.namespace) {
            p.push(
                &join(&path, "namespace"),
                format!("{:?} is not in namespaces.allow", d.namespace),
            );
        }
        if !is_dns_subdomain(&d.pod) {
            p.push(&join(&path, "pod"), "not a valid pod name");
        }
        int_range(p, &join(&path, "port"), d.port, 1, 65535);
        if !is_dns_label(&d.credentials) {
            p.push(
                &join(&path, "credentials"),
                "must be a DNS label: it names the directory /etc/guard/db/<credentials>",
            );
        }
        match (d.tls, &d.server_name) {
            (DbTls::Require, None) => p.push(
                &join(&path, "server_name"),
                "required with tls: require (the name the server certificate must carry)",
            ),
            (DbTls::Require, Some(s)) if !is_dns_subdomain(s) => p.push(
                &join(&path, "server_name"),
                format!("not a valid DNS name: {s:?}"),
            ),
            (DbTls::Disable, Some(_)) => p.push(
                &join(&path, "server_name"),
                "has no effect with tls: disable; remove it or set tls: require",
            ),
            _ => {}
        }
        int_range(
            p,
            &join(&path, "saturation_percent"),
            d.saturation_percent,
            1,
            100,
        );
        at_least_one(p, &join(&path, "max_terminate"), d.max_terminate);
        let mut seen = HashSet::new();
        for (j, u) in d.protected_users.iter().enumerate() {
            let up = index(&join(&path, "protected_users"), j);
            if u.is_empty() || u.len() > 63 || u.chars().any(char::is_control) {
                p.push(&up, "not a PostgreSQL role name (1 to 63 characters)");
            }
            if !seen.insert(u.as_str()) {
                p.push(&up, "listed twice");
            }
        }
    }
    unique(
        p,
        pol.databases.iter().map(|d| d.name.as_str()),
        |i| join(&index("databases", i), "name"),
        "database name",
    );
    let pods: Vec<String> = pol
        .databases
        .iter()
        .map(|d| format!("{}/{}", d.namespace, d.pod))
        .collect();
    unique(
        p,
        pods.iter().map(String::as_str),
        |i| join(&index("databases", i), "pod"),
        "database pod",
    );
}

fn actions(a: &Actions, p: &mut Problems) {
    // restart
    kinds(p, ActionName::Restart, &a.restart.kinds);
    at_least_one(p, "actions.restart.max_pods", a.restart.max_pods);
    mutating(p, "restart", &a.restart.budget, &a.restart.outcome, false);
    // scale
    kinds(p, ActionName::Scale, &a.scale.kinds);
    scale_bounds(&a.scale.bounds, p);
    mutating(p, "scale", &a.scale.budget, &a.scale.outcome, true);
    // rollback
    if a.rollback.tier == Tier::Auto {
        p.push(
            "actions.rollback.tier",
            "rollback can never be automatic: approval or deny",
        );
    }
    kinds(p, ActionName::Rollback, &a.rollback.kinds);
    at_least_one(p, "actions.rollback.max_pods", a.rollback.max_pods);
    mutating(p, "rollback", &a.rollback.budget, &a.rollback.outcome, true);
    // delete_pod
    int_range(
        p,
        "actions.delete_pod.max_percent_of_owner",
        a.delete_pod.max_percent_of_owner,
        1,
        100,
    );
    mutating(
        p,
        "delete_pod",
        &a.delete_pod.budget,
        &a.delete_pod.outcome,
        false,
    );
    // cordon, uncordon
    mutating(p, "cordon", &a.cordon.budget, &a.cordon.outcome, true);
    mutating(
        p,
        "uncordon",
        &a.uncordon.budget,
        &a.uncordon.outcome,
        false,
    );
    // terminate_db_connections
    if a.terminate_db_connections.tier == Tier::Auto {
        p.push(
            "actions.terminate_db_connections.tier",
            "terminate_db_connections can never be automatic: approval or deny",
        );
    }
    mutating(
        p,
        "terminate_db_connections",
        &a.terminate_db_connections.budget,
        &a.terminate_db_connections.outcome,
        false,
    );
    // reads
    for (name, r) in [("status", &a.status), ("list_pending", &a.list_pending)] {
        if r.tier == Tier::Approval {
            p.push(
                &format!("actions.{name}.tier"),
                "a read has nothing to approve: auto or deny",
            );
        }
    }
}

/// The settings every mutating action has: its bucket and its outcome override.
fn mutating(p: &mut Problems, name: &str, b: &Bucket, o: &OutcomeOverride, compensable: bool) {
    let path = format!("actions.{name}");
    bucket(p, &join(&path, "budget"), b);
    if let Some(w) = o.window {
        dur_range(
            p,
            &join(&path, "outcome.window"),
            w,
            bounds::OUTCOME_MIN,
            bounds::OUTCOME_MAX,
        );
    }
    if o.compensate.is_some() && !compensable {
        p.push(
            &join(&path, "outcome.compensate"),
            format!("{name} has no compensating action; only scale, rollback and cordon have one"),
        );
    }
}

fn scale_bounds(b: &ScaleBounds, p: &mut Problems) {
    let path = "actions.scale.bounds";
    int_range(
        p,
        &join(path, "max_replicas"),
        b.max_replicas,
        1,
        bounds::MAX_REPLICAS_MAX,
    );
    if b.min_replicas < 0 {
        p.push(&join(path, "min_replicas"), "must not be negative");
    } else if b.min_replicas > b.max_replicas {
        p.push(
            &join(path, "min_replicas"),
            "must not be greater than max_replicas",
        );
    } else if b.min_replicas == 0 && !b.allow_zero {
        p.push(
            &join(path, "min_replicas"),
            "0 contradicts allow_zero: false; set min_replicas to 1 or more, or allow_zero: true",
        );
    }
    at_least_one(p, &join(path, "max_step"), b.max_step);
    int_range(
        p,
        &join(path, "max_step_percent"),
        b.max_step_percent,
        1,
        bounds::STEP_PERCENT_MAX,
    );
}

fn kinds(p: &mut Problems, action: ActionName, kinds: &[TargetKind]) {
    let path = &format!("actions.{action}.kinds");
    let supported = action.supported_kinds();
    if kinds.is_empty() {
        p.push(
            path,
            "must name at least one kind; to switch the action off, set its tier to deny",
        );
    }
    let mut seen = HashSet::new();
    for (i, k) in kinds.iter().enumerate() {
        if !supported.contains(k) {
            let names: Vec<&str> = supported.iter().map(|k| k.as_str()).collect();
            p.push(
                &index(path, i),
                format!(
                    "{k} is not supported by this action; supported: {}",
                    names.join(", ")
                ),
            );
        }
        if !seen.insert(*k) {
            p.push(&index(path, i), "listed twice");
        }
    }
}

fn bucket(p: &mut Problems, path: &str, b: &Bucket) {
    int_range(
        p,
        &join(path, "capacity"),
        b.capacity,
        1,
        bounds::CAPACITY_MAX,
    );
    if b.refill_every < bounds::REFILL_MIN {
        p.push(
            &join(path, "refill_every"),
            format!("must be at least {}", bounds::REFILL_MIN),
        );
    }
}

/// `["*"]` alone, or a non-empty list of distinct valid names.
fn selector(p: &mut Problems, path: &str, s: &Selector, valid: impl Fn(&str) -> bool, what: &str) {
    if s.0.is_empty() {
        p.push(
            path,
            "an empty list matches nothing; list names, or [\"*\"] for all",
        );
        return;
    }
    if s.is_all() && s.0.len() > 1 {
        p.push(path, "\"*\" must be the only entry when it is used");
    }
    let mut seen = HashSet::new();
    for (i, item) in s.0.iter().enumerate() {
        if item != "*" && !valid(item) {
            p.push(&index(path, i), format!("not a known {what}: {item:?}"));
        }
        if !seen.insert(item.as_str()) {
            p.push(&index(path, i), "listed twice");
        }
    }
}

/// Reports the second and later occurrences of a repeated, non-empty name.
fn unique<'a>(
    p: &mut Problems,
    names: impl Iterator<Item = &'a str>,
    path_of: impl Fn(usize) -> String,
    what: &str,
) {
    let mut seen = HashSet::new();
    for (i, n) in names.enumerate() {
        if !n.is_empty() && !seen.insert(n) {
            p.push(&path_of(i), format!("duplicate {what} {n:?}"));
        }
    }
}

fn dur_range(p: &mut Problems, path: &str, d: Dur, min: Dur, max: Dur) {
    if d < min || d > max {
        p.push(path, format!("must be between {min} and {max}, found {d}"));
    }
}

fn int_range(p: &mut Problems, path: &str, v: i64, min: i64, max: i64) {
    if v < min || v > max {
        p.push(path, format!("must be between {min} and {max}, found {v}"));
    }
}

fn at_least_one(p: &mut Problems, path: &str, v: i64) {
    if v < 1 {
        p.push(
            path,
            format!(
                "must be at least 1, found {v}; a zero limit would switch the action off silently (set its tier to deny instead)"
            ),
        );
    }
}

/// An RFC 1123 label: a namespace name, among others.
pub(super) fn is_dns_label(s: &str) -> bool {
    !s.is_empty()
        && s.len() <= 63
        && s.bytes()
            .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-')
        && !s.starts_with('-')
        && !s.ends_with('-')
}

/// An RFC 1123 subdomain: most Kubernetes object names.
fn is_dns_subdomain(s: &str) -> bool {
    !s.is_empty() && s.len() <= 253 && s.split('.').all(is_dns_label)
}

/// A label or annotation key: an optional DNS subdomain prefix and `/`, then a name of at most 63
/// characters of letters, digits, `-`, `_` and `.`, starting and ending with a letter or digit.
fn is_qualified_key(s: &str) -> bool {
    let (prefix, name) = match s.split_once('/') {
        Some((pre, name)) => (Some(pre), name),
        None => (None, s),
    };
    let name_ok = !name.is_empty()
        && name.len() <= 63
        && name
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'_' || b == b'.')
        && name
            .bytes()
            .next()
            .is_some_and(|b| b.is_ascii_alphanumeric())
        && name
            .bytes()
            .last()
            .is_some_and(|b| b.is_ascii_alphanumeric());
    name_ok && prefix.is_none_or(is_dns_subdomain)
}

/// Text used as a label in the audit log and in messages.
fn is_label_text(s: &str) -> bool {
    !s.is_empty()
        && s.len() <= 253
        && s.bytes()
            .all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'_' || b == b'.')
}
