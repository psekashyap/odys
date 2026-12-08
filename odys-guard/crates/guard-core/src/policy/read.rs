//! The YAML tree to the typed policy, every default of POLICY.md section 3 filled in.
//!
//! The schema is closed at every depth: each mapping is read through [`Obj`], which remembers the keys
//! asked for and reports every other key as unknown, with a suggestion when a known key is close. A
//! value of the wrong shape is reported with its path and replaced by its default, so that reading goes
//! on and every problem in the file is found in one pass. The loader refuses the policy if any problem
//! was found, so a substituted default never takes effect.

use super::load::{DOCUMENT, PolicyProblem};
use super::*;
use serde_json::{Map, Value};

#[derive(Default)]
pub(super) struct Problems {
    pub list: Vec<PolicyProblem>,
}

impl Problems {
    pub fn push(&mut self, path: &str, problem: impl Into<String>) {
        let path = if path.is_empty() { DOCUMENT } else { path };
        self.list.push(PolicyProblem {
            path: path.to_string(),
            problem: problem.into(),
        });
    }
}

pub(super) fn join(path: &str, key: &str) -> String {
    if path.is_empty() {
        key.to_string()
    } else {
        format!("{path}.{key}")
    }
}

pub(super) fn index(path: &str, i: usize) -> String {
    format!("{path}[{i}]")
}

fn shape(v: &Value) -> &'static str {
    match v {
        Value::Null => "nothing (null)",
        Value::Bool(_) => "a boolean",
        Value::Number(n) if n.is_f64() => "a floating-point number",
        Value::Number(_) => "an integer",
        Value::String(_) => "a string",
        Value::Array(_) => "a list",
        Value::Object(_) => "a mapping",
    }
}

/// A value read from one YAML node.
trait FromYaml: Sized {
    fn from_yaml(v: &Value, path: &str, p: &mut Problems) -> Option<Self>;
}

impl FromYaml for i64 {
    fn from_yaml(v: &Value, path: &str, p: &mut Problems) -> Option<Self> {
        match v {
            Value::Number(n) => {
                if let Some(i) = n.as_i64() {
                    Some(i)
                } else if n.is_f64() {
                    p.push(
                        path,
                        "floating-point values are not allowed in a policy; write an integer",
                    );
                    None
                } else {
                    p.push(path, "integer out of range");
                    None
                }
            }
            other => {
                p.push(path, format!("expected an integer, found {}", shape(other)));
                None
            }
        }
    }
}

impl FromYaml for bool {
    fn from_yaml(v: &Value, path: &str, p: &mut Problems) -> Option<Self> {
        match v {
            Value::Bool(b) => Some(*b),
            other => {
                p.push(
                    path,
                    format!("expected true or false, found {}", shape(other)),
                );
                None
            }
        }
    }
}

impl FromYaml for String {
    fn from_yaml(v: &Value, path: &str, p: &mut Problems) -> Option<Self> {
        match v {
            Value::String(s) => Some(s.clone()),
            other => {
                p.push(
                    path,
                    format!(
                        "expected a string, found {} (quote the value if it is meant as text)",
                        shape(other)
                    ),
                );
                None
            }
        }
    }
}

impl FromYaml for Dur {
    fn from_yaml(v: &Value, path: &str, p: &mut Problems) -> Option<Self> {
        match v {
            Value::String(s) => match Dur::parse(s) {
                Ok(d) => Some(d),
                Err(_) => {
                    p.push(
                        path,
                        format!(
                            "not a duration: {s:?} (an integer and a unit, one of ms, s, m, h, d, for example 30s)"
                        ),
                    );
                    None
                }
            },
            other => {
                p.push(
                    path,
                    format!(
                        "expected a duration such as 30s or 10m, found {}",
                        shape(other)
                    ),
                );
                None
            }
        }
    }
}

impl FromYaml for UnixMillis {
    fn from_yaml(v: &Value, path: &str, p: &mut Problems) -> Option<Self> {
        let s = String::from_yaml(v, path, p)?;
        match UnixMillis::parse_rfc3339(&s) {
            Ok(t) => Some(t),
            Err(_) => {
                p.push(
                    path,
                    format!(
                        "not an RFC 3339 instant with an offset: {s:?} (for example \"2026-11-27T00:00:00Z\")"
                    ),
                );
                None
            }
        }
    }
}

impl<T: FromYaml> FromYaml for Vec<T> {
    fn from_yaml(v: &Value, path: &str, p: &mut Problems) -> Option<Self> {
        let Value::Array(items) = v else {
            p.push(path, format!("expected a list, found {}", shape(v)));
            return None;
        };
        let mut out = Vec::with_capacity(items.len());
        let mut ok = true;
        for (i, item) in items.iter().enumerate() {
            match T::from_yaml(item, &index(path, i), p) {
                Some(x) => out.push(x),
                None => ok = false,
            }
        }
        ok.then_some(out)
    }
}

impl FromYaml for Selector {
    fn from_yaml(v: &Value, path: &str, p: &mut Problems) -> Option<Self> {
        Vec::<String>::from_yaml(v, path, p).map(Selector)
    }
}

/// A string enumeration with a fixed list of spellings.
macro_rules! yaml_enum {
    ($t:ty, $($name:literal => $variant:expr),+ $(,)?) => {
        impl FromYaml for $t {
            fn from_yaml(v: &Value, path: &str, p: &mut Problems) -> Option<Self> {
                let s = String::from_yaml(v, path, p)?;
                match s.as_str() {
                    $($name => Some($variant),)+
                    _ => {
                        let names: &[&str] = &[$($name),+];
                        p.push(path, format!("unknown value {s:?}; expected one of {}", names.join(", ")));
                        None
                    }
                }
            }
        }
    };
}

yaml_enum!(Mode, "enforce" => Mode::Enforce, "shadow" => Mode::Shadow, "dry_run" => Mode::DryRun);
yaml_enum!(Tier, "auto" => Tier::Auto, "approval" => Tier::Approval, "deny" => Tier::Deny);
yaml_enum!(BlockOrApproval,
    "block" => BlockOrApproval::Block,
    "require_approval" => BlockOrApproval::RequireApproval);
yaml_enum!(DenyOrApproval,
    "deny" => DenyOrApproval::Deny,
    "require_approval" => DenyOrApproval::RequireApproval);
yaml_enum!(AllowApprovalDeny,
    "allow" => AllowApprovalDeny::Allow,
    "require_approval" => AllowApprovalDeny::RequireApproval,
    "deny" => AllowApprovalDeny::Deny);
yaml_enum!(GitopsTool, "argocd" => GitopsTool::Argocd, "flux" => GitopsTool::Flux);
yaml_enum!(Weekday,
    "mon" => Weekday::Mon, "tue" => Weekday::Tue, "wed" => Weekday::Wed, "thu" => Weekday::Thu,
    "fri" => Weekday::Fri, "sat" => Weekday::Sat, "sun" => Weekday::Sun);
yaml_enum!(Compensate, "auto" => Compensate::Auto, "off" => Compensate::Off);
yaml_enum!(DbTls, "require" => DbTls::Require, "disable" => DbTls::Disable);
yaml_enum!(TargetKind,
    "Deployment" => TargetKind::Deployment,
    "StatefulSet" => TargetKind::StatefulSet,
    "DaemonSet" => TargetKind::DaemonSet,
    "Pod" => TargetKind::Pod,
    "Node" => TargetKind::Node);

/// One mapping of the file. Every key read is remembered; [`Obj::finish`] reports the others.
struct Obj<'v> {
    path: String,
    map: &'v Map<String, Value>,
    known: Vec<&'static str>,
}

impl<'v> Obj<'v> {
    fn open(v: &'v Value, path: &str, p: &mut Problems) -> Option<Obj<'v>> {
        match v {
            Value::Object(map) => Some(Obj {
                path: path.to_string(),
                map,
                known: Vec::new(),
            }),
            other => {
                p.push(path, format!("expected a mapping, found {}", shape(other)));
                None
            }
        }
    }

    fn raw(&mut self, key: &'static str) -> Option<(&'v Value, String)> {
        self.known.push(key);
        self.map.get(key).map(|v| (v, join(&self.path, key)))
    }

    /// A key with a default: absent gives the default; null or a bad value is a problem.
    fn get<T: FromYaml>(&mut self, key: &'static str, default: T, p: &mut Problems) -> T {
        match self.raw(key) {
            None => default,
            Some((Value::Null, path)) => {
                p.push(
                    &path,
                    "a value is required here (leave the key out to use its default)",
                );
                default
            }
            Some((v, path)) => T::from_yaml(v, &path, p).unwrap_or(default),
        }
    }

    /// An optional key. Null stands for "not set" only where that is also the default, so that a written
    /// null can never remove a default that is set.
    fn opt<T: FromYaml>(
        &mut self,
        key: &'static str,
        default: Option<T>,
        p: &mut Problems,
    ) -> Option<T> {
        match self.raw(key) {
            None => default,
            Some((Value::Null, path)) => {
                if default.is_some() {
                    p.push(
                        &path,
                        "a value is required here (leave the key out to use its default)",
                    );
                }
                default
            }
            Some((v, path)) => match T::from_yaml(v, &path, p) {
                Some(x) => Some(x),
                None => default,
            },
        }
    }

    /// A key with no default.
    fn required<T: FromYaml>(&mut self, key: &'static str, p: &mut Problems) -> Option<T> {
        match self.raw(key) {
            None => {
                p.push(&join(&self.path, key), "required key is missing");
                None
            }
            Some((Value::Null, path)) => {
                p.push(&path, "a value is required here");
                None
            }
            Some((v, path)) => T::from_yaml(v, &path, p),
        }
    }

    /// A nested mapping: `None` when the key is absent or the value is not a mapping (reported).
    fn sub(&mut self, key: &'static str, p: &mut Problems) -> Option<Obj<'v>> {
        let (v, path) = self.raw(key)?;
        if v.is_null() {
            p.push(
                &path,
                "a value is required here (leave the key out to use its default)",
            );
            return None;
        }
        Obj::open(v, &path, p)
    }

    /// A list of entries read one by one; `None` when the key is absent or the value is not a list.
    fn list<T>(
        &mut self,
        key: &'static str,
        p: &mut Problems,
        mut entry: impl FnMut(&'v Value, &str, &mut Problems) -> Option<T>,
    ) -> Option<Vec<T>> {
        let (v, path) = self.raw(key)?;
        let Value::Array(items) = v else {
            p.push(&path, format!("expected a list, found {}", shape(v)));
            return None;
        };
        Some(
            items
                .iter()
                .enumerate()
                .filter_map(|(i, item)| entry(item, &index(&path, i), p))
                .collect(),
        )
    }

    fn finish(self, p: &mut Problems) {
        for key in self.map.keys() {
            if self.known.contains(&key.as_str()) {
                continue;
            }
            let problem = match suggest(key, &self.known) {
                Some(s) => format!("unknown key (did you mean {s}?)"),
                None => "unknown key".to_string(),
            };
            p.push(&join(&self.path, key), problem);
        }
    }
}

/// The closest known key, when it is close enough to be a likely typo.
fn suggest<'a>(key: &str, known: &[&'a str]) -> Option<&'a str> {
    let key_l = key.to_ascii_lowercase();
    known
        .iter()
        .map(|k| (edit_distance(&key_l, k), *k))
        .filter(|(d, k)| *d <= 2.max(k.len() / 4))
        .min_by_key(|(d, _)| *d)
        .map(|(_, k)| k)
}

fn edit_distance(a: &str, b: &str) -> usize {
    let b: Vec<char> = b.chars().collect();
    let mut prev: Vec<usize> = (0..=b.len()).collect();
    for (i, ca) in a.chars().enumerate() {
        let mut cur = vec![i + 1; b.len() + 1];
        for (j, cb) in b.iter().enumerate() {
            let sub = prev[j] + usize::from(ca != *cb);
            cur[j + 1] = sub.min(prev[j + 1] + 1).min(cur[j] + 1);
        }
        prev = cur;
    }
    prev[b.len()]
}

fn bucket(o: Option<Obj<'_>>, d: Bucket, p: &mut Problems) -> Bucket {
    let Some(mut o) = o else { return d };
    let b = Bucket {
        capacity: o.get("capacity", d.capacity, p),
        refill_every: o.get("refill_every", d.refill_every, p),
    };
    o.finish(p);
    b
}

fn outcome_override(o: Option<Obj<'_>>, d: OutcomeOverride, p: &mut Problems) -> OutcomeOverride {
    let Some(mut o) = o else { return d };
    let r = OutcomeOverride {
        window: o.opt("window", d.window, p),
        compensate: o.opt("compensate", d.compensate, p),
    };
    o.finish(p);
    r
}

/// The whole file.
pub(super) fn policy(root: &Value, p: &mut Problems) -> Policy {
    let d = defaults::policy();
    let Some(mut o) = Obj::open(root, "", p) else {
        return d;
    };
    let api_version = o.required("apiVersion", p).unwrap_or(d.api_version);
    let kind = o.required("kind", p).unwrap_or(d.kind);
    let metadata = match o.sub("metadata", p) {
        Some(mut m) => {
            let r = Metadata {
                name: m.get("name", d.metadata.name.clone(), p),
            };
            m.finish(p);
            r
        }
        None => d.metadata,
    };
    let mode = o.get("mode", d.mode, p);
    let namespaces = match o.sub("namespaces", p) {
        Some(mut n) => {
            let r = Namespaces {
                allow: n.get("allow", d.namespaces.allow.clone(), p),
            };
            n.finish(p);
            r
        }
        None => d.namespaces,
    };
    let evidence = match o.sub("evidence", p) {
        Some(mut e) => {
            let de = &d.evidence;
            let r = EvidencePolicy {
                required: e.get("required", de.required, p),
                max_age: e.get("max_age", de.max_age, p),
                clock_skew: e.get("clock_skew", de.clock_skew, p),
                on_contradiction: e.get("on_contradiction", de.on_contradiction, p),
            };
            e.finish(p);
            r
        }
        None => d.evidence,
    };
    let approvals = match o.sub("approvals", p) {
        Some(mut a) => {
            let da = &d.approvals;
            let r = Approvals {
                ttl: a.get("ttl", da.ttl, p),
                max_pending_per_requester: a.get(
                    "max_pending_per_requester",
                    da.max_pending_per_requester,
                    p,
                ),
                max_pending_total: a.get("max_pending_total", da.max_pending_total, p),
            };
            a.finish(p);
            r
        }
        None => d.approvals,
    };
    let budgets = match o.sub("budgets", p) {
        Some(mut b) => {
            let db = &d.budgets;
            let r = Budgets {
                global: bucket(b.sub("global", p), db.global, p),
                per_requester: bucket(b.sub("per_requester", p), db.per_requester, p),
                per_target: bucket(b.sub("per_target", p), db.per_target, p),
            };
            b.finish(p);
            r
        }
        None => d.budgets,
    };
    // Read after `budgets`: a requester's partial `budget` takes its missing key from per_requester.
    let requesters = o
        .list("requesters", p, |v, path, p| {
            requester(v, path, budgets.per_requester, p)
        })
        .unwrap_or(d.requesters);
    let cooldowns = match o.sub("cooldowns", p) {
        Some(mut c) => {
            let r = Cooldowns {
                global: c.get("global", d.cooldowns.global, p),
                namespace: c.get("namespace", d.cooldowns.namespace, p),
            };
            c.finish(p);
            r
        }
        None => d.cooldowns,
    };
    let blast_radius = match o.sub("blast_radius", p) {
        Some(mut b) => {
            let db = &d.blast_radius;
            let r = BlastRadius {
                window: b.get("window", db.window, p),
                max_targets_per_namespace: b.get(
                    "max_targets_per_namespace",
                    db.max_targets_per_namespace,
                    p,
                ),
                max_pods_per_namespace: b.get(
                    "max_pods_per_namespace",
                    db.max_pods_per_namespace,
                    p,
                ),
            };
            b.finish(p);
            r
        }
        None => d.blast_radius,
    };
    let rollout = match o.sub("rollout", p) {
        Some(mut r) => {
            let x = Rollout {
                suppress: r.get("suppress", d.rollout.suppress, p),
                settle: r.get("settle", d.rollout.settle, p),
            };
            r.finish(p);
            x
        }
        None => d.rollout,
    };
    let gitops = match o.sub("gitops", p) {
        Some(mut g) => {
            let detect = g.get("detect", d.gitops.detect.clone(), p);
            let extra_markers = g
                .list("extra_markers", p, marker)
                .unwrap_or(d.gitops.extra_markers.clone());
            g.finish(p);
            Gitops {
                detect,
                extra_markers,
            }
        }
        None => d.gitops,
    };
    let freezes = o.list("freezes", p, freeze).unwrap_or(d.freezes);
    let stop = match o.sub("stop", p) {
        Some(mut s) => {
            let r = Stop {
                configmap: s.get("configmap", d.stop.configmap.clone(), p),
            };
            s.finish(p);
            r
        }
        None => d.stop,
    };
    let outcome = match o.sub("outcome", p) {
        Some(mut x) => {
            let r = OutcomeDefaults {
                window: x.get("window", d.outcome.window, p),
                compensate: x.get("compensate", d.outcome.compensate, p),
            };
            x.finish(p);
            r
        }
        None => d.outcome,
    };
    let nodes = match o.sub("nodes", p) {
        Some(mut n) => {
            let dn = &d.nodes;
            let r = Nodes {
                max_cordoned: n.get("max_cordoned", dn.max_cordoned, p),
                min_schedulable: n.get("min_schedulable", dn.min_schedulable, p),
                allow_control_plane: n.get("allow_control_plane", dn.allow_control_plane, p),
            };
            n.finish(p);
            r
        }
        None => d.nodes,
    };
    let databases = o.list("databases", p, database).unwrap_or(d.databases);
    let actions = actions(o.sub("actions", p), d.actions, p);
    let experimental = match o.sub("experimental", p) {
        Some(mut x) => {
            let de = &d.experimental;
            let r = Experimental {
                statefulset_daemonset: x.get("statefulset_daemonset", de.statefulset_daemonset, p),
                cordon: x.get("cordon", de.cordon, p),
                terminate_db_connections: x.get(
                    "terminate_db_connections",
                    de.terminate_db_connections,
                    p,
                ),
            };
            x.finish(p);
            r
        }
        None => d.experimental,
    };
    o.finish(p);
    Policy {
        api_version,
        kind,
        metadata,
        mode,
        namespaces,
        requesters,
        evidence,
        approvals,
        budgets,
        cooldowns,
        blast_radius,
        rollout,
        gitops,
        freezes,
        stop,
        outcome,
        nodes,
        databases,
        actions,
        experimental,
    }
}

fn requester(v: &Value, path: &str, per_requester: Bucket, p: &mut Problems) -> Option<Requester> {
    let mut o = Obj::open(v, path, p)?;
    let id = o.required("id", p).unwrap_or_default();
    let actions = o.get("actions", Selector::all(), p);
    let namespaces = o.get("namespaces", Selector::all(), p);
    let always_require_approval = o.get("always_require_approval", false, p);
    let budget = match o.raw("budget") {
        None | Some((Value::Null, _)) => None,
        Some((v, path)) => Obj::open(v, &path, p).map(|b| bucket(Some(b), per_requester, p)),
    };
    o.finish(p);
    Some(Requester {
        id,
        actions,
        namespaces,
        always_require_approval,
        budget,
    })
}

fn marker(v: &Value, path: &str, p: &mut Problems) -> Option<Marker> {
    let mut o = Obj::open(v, path, p)?;
    let label: Option<String> = o.opt("label", None, p);
    let annotation: Option<String> = o.opt("annotation", None, p);
    o.finish(p);
    match (label, annotation) {
        (Some(l), None) => Some(Marker::Label(l)),
        (None, Some(a)) => Some(Marker::Annotation(a)),
        _ => {
            p.push(path, "a marker holds exactly one key: label or annotation");
            None
        }
    }
}

fn freeze(v: &Value, path: &str, p: &mut Problems) -> Option<Freeze> {
    let mut o = Obj::open(v, path, p)?;
    let name = o.required("name", p).unwrap_or_default();
    let weekly = match o.raw("weekly") {
        None | Some((Value::Null, _)) => None,
        Some((v, path)) => Obj::open(v, &path, p).map(|mut w| {
            let r = Weekly {
                days: w.required("days", p).unwrap_or_default(),
                from: w.required("from", p).unwrap_or_default(),
                to: w.required("to", p).unwrap_or_default(),
                timezone: w.required("timezone", p).unwrap_or_default(),
            };
            w.finish(p);
            r
        }),
    };
    // A written but unreadable instant has been reported; a placeholder keeps validation from also
    // reporting the freeze as having no window at all. The policy is refused either way.
    let written = |o: &Obj<'_>, key: &str| o.map.get(key).is_some_and(|v| !v.is_null());
    let (from_written, to_written) = (written(&o, "from"), written(&o, "to"));
    let from = o
        .opt("from", None, p)
        .or(from_written.then_some(UnixMillis(0)));
    let to = o.opt("to", None, p).or(to_written.then_some(UnixMillis(0)));
    let namespaces = o.get("namespaces", Selector::all(), p);
    let actions = o.get("actions", Selector::all(), p);
    let during = o.get("during", BlockOrApproval::Block, p);
    o.finish(p);
    Some(Freeze {
        name,
        weekly,
        from,
        to,
        namespaces,
        actions,
        during,
    })
}

fn database(v: &Value, path: &str, p: &mut Problems) -> Option<Database> {
    let mut o = Obj::open(v, path, p)?;
    let r = Database {
        name: o.required("name", p).unwrap_or_default(),
        namespace: o.required("namespace", p).unwrap_or_default(),
        pod: o.required("pod", p).unwrap_or_default(),
        port: o.get("port", 5432, p),
        credentials: o.required("credentials", p).unwrap_or_default(),
        tls: o.get("tls", DbTls::Require, p),
        server_name: o.opt("server_name", None, p),
        saturation_percent: o.get("saturation_percent", 80, p),
        max_terminate: o.get("max_terminate", 20, p),
        protected_users: o.get("protected_users", Vec::new(), p),
    };
    o.finish(p);
    Some(r)
}

fn actions(o: Option<Obj<'_>>, d: Actions, p: &mut Problems) -> Actions {
    let Some(mut o) = o else { return d };
    let restart = match o.sub("restart", p) {
        Some(mut a) => {
            let d = &d.restart;
            let r = RestartPolicy {
                tier: a.get("tier", d.tier, p),
                kinds: a.get("kinds", d.kinds.clone(), p),
                when_healthy: a.get("when_healthy", d.when_healthy, p),
                gitops_owned: a.get("gitops_owned", d.gitops_owned, p),
                max_pods: a.get("max_pods", d.max_pods, p),
                cooldown: a.get("cooldown", d.cooldown, p),
                budget: bucket(a.sub("budget", p), d.budget, p),
                outcome: outcome_override(a.sub("outcome", p), d.outcome.clone(), p),
            };
            a.finish(p);
            r
        }
        None => d.restart,
    };
    let scale = match o.sub("scale", p) {
        Some(mut a) => {
            let d = &d.scale;
            let bounds = match a.sub("bounds", p) {
                Some(mut b) => {
                    let db = &d.bounds;
                    let r = ScaleBounds {
                        min_replicas: b.get("min_replicas", db.min_replicas, p),
                        max_replicas: b.get("max_replicas", db.max_replicas, p),
                        max_step: b.get("max_step", db.max_step, p),
                        max_step_percent: b.get("max_step_percent", db.max_step_percent, p),
                        allow_zero: b.get("allow_zero", db.allow_zero, p),
                    };
                    b.finish(p);
                    r
                }
                None => d.bounds.clone(),
            };
            let r = ScalePolicy {
                tier: a.get("tier", d.tier, p),
                kinds: a.get("kinds", d.kinds.clone(), p),
                bounds,
                when_hpa: a.get("when_hpa", d.when_hpa, p),
                decrease: a.get("decrease", d.decrease, p),
                gitops_owned: a.get("gitops_owned", d.gitops_owned, p),
                cooldown: a.get("cooldown", d.cooldown, p),
                budget: bucket(a.sub("budget", p), d.budget, p),
                outcome: outcome_override(a.sub("outcome", p), d.outcome.clone(), p),
            };
            a.finish(p);
            r
        }
        None => d.scale,
    };
    let rollback = match o.sub("rollback", p) {
        Some(mut a) => {
            let d = &d.rollback;
            let r = RollbackPolicy {
                tier: a.get("tier", d.tier, p),
                kinds: a.get("kinds", d.kinds.clone(), p),
                gitops_owned: a.get("gitops_owned", d.gitops_owned, p),
                max_pods: a.get("max_pods", d.max_pods, p),
                cooldown: a.get("cooldown", d.cooldown, p),
                budget: bucket(a.sub("budget", p), d.budget, p),
                outcome: outcome_override(a.sub("outcome", p), d.outcome.clone(), p),
            };
            a.finish(p);
            r
        }
        None => d.rollback,
    };
    let delete_pod = match o.sub("delete_pod", p) {
        Some(mut a) => {
            let d = &d.delete_pod;
            let r = DeletePodPolicy {
                tier: a.get("tier", d.tier, p),
                when_healthy: a.get("when_healthy", d.when_healthy, p),
                unmanaged_pods: a.get("unmanaged_pods", d.unmanaged_pods, p),
                evict: a.get("evict", d.evict, p),
                max_percent_of_owner: a.get("max_percent_of_owner", d.max_percent_of_owner, p),
                cooldown: a.get("cooldown", d.cooldown, p),
                budget: bucket(a.sub("budget", p), d.budget, p),
                outcome: outcome_override(a.sub("outcome", p), d.outcome.clone(), p),
            };
            a.finish(p);
            r
        }
        None => d.delete_pod,
    };
    let cordon = match o.sub("cordon", p) {
        Some(mut a) => {
            let d = &d.cordon;
            let r = CordonPolicy {
                tier: a.get("tier", d.tier, p),
                cooldown: a.get("cooldown", d.cooldown, p),
                budget: bucket(a.sub("budget", p), d.budget, p),
                outcome: outcome_override(a.sub("outcome", p), d.outcome.clone(), p),
            };
            a.finish(p);
            r
        }
        None => d.cordon,
    };
    let uncordon = match o.sub("uncordon", p) {
        Some(mut a) => {
            let d = &d.uncordon;
            let r = UncordonPolicy {
                tier: a.get("tier", d.tier, p),
                only_guard_cordoned: a.get("only_guard_cordoned", d.only_guard_cordoned, p),
                cooldown: a.get("cooldown", d.cooldown, p),
                budget: bucket(a.sub("budget", p), d.budget, p),
                outcome: outcome_override(a.sub("outcome", p), d.outcome.clone(), p),
            };
            a.finish(p);
            r
        }
        None => d.uncordon,
    };
    let terminate_db_connections = match o.sub("terminate_db_connections", p) {
        Some(mut a) => {
            let d = &d.terminate_db_connections;
            let r = DbPolicy {
                tier: a.get("tier", d.tier, p),
                cooldown: a.get("cooldown", d.cooldown, p),
                budget: bucket(a.sub("budget", p), d.budget, p),
                outcome: outcome_override(a.sub("outcome", p), d.outcome.clone(), p),
            };
            a.finish(p);
            r
        }
        None => d.terminate_db_connections,
    };
    let status = read_action(o.sub("status", p), d.status, p);
    let list_pending = read_action(o.sub("list_pending", p), d.list_pending, p);
    o.finish(p);
    Actions {
        restart,
        scale,
        rollback,
        delete_pod,
        cordon,
        uncordon,
        terminate_db_connections,
        status,
        list_pending,
    }
}

fn read_action(o: Option<Obj<'_>>, d: ReadPolicy, p: &mut Problems) -> ReadPolicy {
    let Some(mut o) = o else { return d };
    let r = ReadPolicy {
        tier: o.get("tier", d.tier, p),
    };
    o.finish(p);
    r
}
