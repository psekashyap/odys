//! The gates of POLICY.md section 20, stages 2 to 5, judged against the kernel state. Used at submit
//! (`evaluate`) and again at commit (`commit`); the commit-only checks (approval, pins) are in
//! `steps.rs`.

use super::buckets::{buckets_for, level_at, wait_for_token};
use super::freeze_covers;
use super::state::State;
use crate::action::{ActionName, SYSTEM_NAMESPACES, Target, TargetKey};
use crate::policy::{BlockOrApproval, Policy, Tier};
use crate::preconditions::{Findings, LiveFacts, live_checks, static_checks};
use crate::reason::{Reason, ReasonCode as C};
use crate::request::{ActionSel, EvidenceCheck, TargetSel, ValidatedRequest};
use crate::snapshot::{Snapshot, SnapshotResult, StopRead, TargetState};
use guard_audit::{Dur, UnixMillis};
use serde_json::json;

/// What a full evaluation found.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Outcome {
    Deny,
    Block,
    RequireApproval,
    Allow,
}

#[derive(Clone, Debug)]
pub struct Judgement {
    pub outcome: Outcome,
    /// Deny / Block: every reason of the first stage that refuses. RequireApproval: the
    /// `approval_required` reasons. Allow: empty.
    pub reasons: Vec<Reason>,
    /// The `approval_required` reasons of every rule that raised the tier (also on Deny / Block).
    pub approval: Vec<Reason>,
    pub live: Option<LiveFacts>,
    pub target_key: Option<TargetKey>,
    pub retry_after: Option<i64>,
}

pub struct Gates<'a> {
    pub st: &'a State,
    pub policy: &'a Policy,
    pub now: UnixMillis,
    pub guard_ns: &'a str,
}

fn ensure(list: &mut Vec<Reason>, r: Reason) {
    if !list.iter().any(|x| x.code == r.code) {
        list.push(r);
    }
}

fn secs(d: Dur) -> i64 {
    d.as_secs_ceil().max(0)
}

pub fn snapshot_matches(target: &Target, s: &Snapshot) -> bool {
    match &s.target {
        TargetState::Missing => true,
        TargetState::Workload(w) => {
            w.kind == target.kind
                && target.namespace.as_deref() == Some(w.namespace.as_str())
                && w.name == target.name
        }
        TargetState::Pod(p) => {
            target.kind == crate::action::TargetKind::Pod
                && target.namespace.as_deref() == Some(p.namespace.as_str())
                && p.name == target.name
        }
        TargetState::Node(n) => {
            target.kind == crate::action::TargetKind::Node
                && target.namespace.is_none()
                && n.name == target.name
        }
    }
}

impl Gates<'_> {
    /// Stage 2, with the kernel's own second line behind `static_checks`: the principal class, the
    /// tiers, kind, namespace, requester scope, params and evidence presence. All refusals `denied`.
    pub fn stage2(&self, req: &ValidatedRequest) -> Findings {
        let p = self.policy;
        let mut f = static_checks(p, req, self.guard_ns);
        if !req.principal.is_requester() {
            ensure(
                &mut f.deny,
                Reason::new(
                    C::RequesterNotPermitted,
                    format!("{} is not a requester principal", req.principal),
                ),
            );
        }
        let name = match &req.action {
            ActionSel::Unknown { name } => {
                ensure(
                    &mut f.deny,
                    Reason::new(
                        C::UnknownAction,
                        format!("{name} is not an action Guard knows"),
                    ),
                );
                return f;
            }
            ActionSel::Known { name } => *name,
        };
        if name.is_read() {
            ensure(
                &mut f.deny,
                Reason::new(
                    C::ActionNotPermitted,
                    format!("{name} is a read and is not evaluated as a change"),
                ),
            );
        }
        match p.tier(name) {
            Tier::Deny => ensure(
                &mut f.deny,
                Reason::new(C::ActionNotPermitted, format!("{name} is tier deny"))
                    .rule(format!("actions.{name}.tier")),
            ),
            Tier::Approval if f.approval.is_empty() => f.approval.push(
                Reason::new(C::ApprovalRequired, format!("{name} is tier approval"))
                    .rule(format!("actions.{name}.tier"))
                    .detail(json!({"why": "tier"})),
            ),
            _ => {}
        }
        let mut namespace = None;
        match &req.target {
            TargetSel::Known { target } => {
                if !name.supported_kinds().contains(&target.kind) {
                    ensure(
                        &mut f.deny,
                        Reason::new(
                            C::KindNotSupported,
                            format!("{name} does not apply to {}", target.kind),
                        ),
                    );
                }
                namespace = target.namespace.clone();
            }
            TargetSel::UnsupportedKind { kind, .. } => ensure(
                &mut f.deny,
                Reason::new(C::KindNotSupported, format!("Guard does not act on {kind}")),
            ),
            TargetSel::None => ensure(
                &mut f.deny,
                Reason::new(C::KindNotSupported, format!("{name} needs a target")),
            ),
        }
        if let Some(ns) = &namespace {
            if SYSTEM_NAMESPACES.contains(&ns.as_str()) || ns == self.guard_ns {
                ensure(
                    &mut f.deny,
                    Reason::new(
                        C::NamespaceProtected,
                        format!("namespace {ns} is protected"),
                    ),
                );
            } else if !p.namespaces.allow.iter().any(|a| a == ns) {
                ensure(
                    &mut f.deny,
                    Reason::new(
                        C::NamespaceNotAllowed,
                        format!("namespace {ns} is not on the allow-list"),
                    )
                    .rule("namespaces.allow"),
                );
            }
        }
        let principal = req.principal.to_string();
        match p.requester(&principal) {
            None => ensure(
                &mut f.deny,
                Reason::new(
                    C::RequesterNotPermitted,
                    format!("{principal} is not a listed requester"),
                )
                .rule("requesters"),
            ),
            Some(r) => {
                let ns_out = namespace
                    .as_deref()
                    .is_some_and(|n| !r.namespaces.matches(n));
                if !r.actions.matches(name.as_str()) || ns_out {
                    ensure(
                        &mut f.deny,
                        Reason::new(
                            C::RequesterNotPermitted,
                            format!("{principal} may not ask for {name} here"),
                        )
                        .rule("requesters"),
                    );
                }
                if r.always_require_approval
                    && !f.approval.iter().any(|a| {
                        a.detail.as_ref().and_then(|d| d.get("why"))
                            == Some(&json!("always_require_approval"))
                    })
                {
                    f.approval.push(
                        Reason::new(
                            C::ApprovalRequired,
                            format!("{principal} always requires approval"),
                        )
                        .rule("requesters.always_require_approval")
                        .detail(json!({"why": "always_require_approval"})),
                    );
                }
            }
        }
        if req.params.is_err() {
            ensure(
                &mut f.deny,
                Reason::new(C::InvalidParams, "the params are invalid"),
            );
        }
        if p.evidence.required {
            match &req.evidence {
                EvidenceCheck::Missing => ensure(
                    &mut f.deny,
                    Reason::new(
                        C::EvidenceMissing,
                        "evidence with at least one signal is required",
                    )
                    .rule("evidence.required"),
                ),
                EvidenceCheck::Invalid { .. } => ensure(
                    &mut f.deny,
                    Reason::new(C::EvidenceInvalid, "the evidence does not match the schema"),
                ),
                EvidenceCheck::Valid { .. } => {}
            }
        } else if let EvidenceCheck::Invalid { .. } = &req.evidence {
            ensure(
                &mut f.deny,
                Reason::new(C::EvidenceInvalid, "the evidence does not match the schema"),
            );
        }
        f
    }

    /// STOP: Guard's own latch and the ConfigMap read now. Unreadable counts as engaged.
    pub fn stop_reasons(&self, stop: StopRead) -> Vec<Reason> {
        let mut out = vec![];
        if let Some(l) = &self.st.stop {
            out.push(
                Reason::new(C::StopEngaged, "STOP is set")
                    .detail(json!({"source": "latch", "by": l.by})),
            );
        }
        match stop {
            StopRead::Absent => {}
            StopRead::Present => out.push(
                Reason::new(C::StopEngaged, "the STOP ConfigMap exists")
                    .rule("stop.configmap")
                    .detail(json!({"source": "configmap"})),
            ),
            StopRead::Unreadable => out.push(
                Reason::new(C::StopEngaged, "the STOP ConfigMap could not be read")
                    .rule("stop.configmap")
                    .detail(json!({"source": "configmap", "reason": "stop_unreadable"})),
            ),
        }
        out
    }

    /// Freezes: the policy's windows and the run-time freeze. Returns (block reasons with retry,
    /// approval reasons).
    pub fn freezes(
        &self,
        namespace: Option<&str>,
        action: ActionName,
    ) -> (Vec<(Reason, Option<i64>)>, Vec<Reason>) {
        let mut block = vec![];
        let mut approval = vec![];
        for f in &self.policy.freezes {
            if let Some(until) = freeze_covers(f, namespace, action.as_str(), self.now) {
                let detail = json!({"freeze": f.name, "until": until.map(|u| u.to_rfc3339_secs())});
                match f.during {
                    BlockOrApproval::Block => block.push((
                        Reason::new(C::ChangeFreeze, format!("freeze {} is in force", f.name))
                            .rule("freezes")
                            .detail(detail),
                        until.map(|u| secs(u.since(self.now))),
                    )),
                    BlockOrApproval::RequireApproval => approval.push(
                        Reason::new(
                            C::ApprovalRequired,
                            format!("freeze {} requires approval", f.name),
                        )
                        .rule("freezes")
                        .detail(json!({"why": "freeze", "freeze": f.name})),
                    ),
                }
            }
        }
        if let Some(rf) = &self.st.runtime_freeze
            && self.now < rf.until
        {
            block.push((
                Reason::new(C::ChangeFreeze, "a run-time freeze is in force").detail(json!({
                    "freeze": "runtime", "by": rf.by, "until": rf.until.to_rfc3339_secs()
                })),
                Some(secs(rf.until.since(self.now))),
            ));
        }
        (block, approval)
    }

    /// One open action per target (POLICY.md section 10); `self_id` is ignored.
    pub fn busy(&self, self_id: &str, key: &TargetKey) -> Option<Reason> {
        let other = self.st.actions.values().find(|e| {
            e.id != self_id && e.target_key.as_ref() == Some(key) && e.holds_target(self.now)
        })?;
        Some(
            Reason::new(
                C::TargetBusy,
                format!("another action on {key} is still open"),
            )
            .detail(json!({"action_id": other.id})),
        )
    }

    /// The cooldown of a past start under the current policy (the earlier action's own cooldown).
    fn cooldown_of(&self, action: &str, recorded: Dur) -> Dur {
        ActionName::parse(action)
            .map(|a| self.policy.common(a).cooldown)
            .unwrap_or(recorded)
    }

    /// When the target, namespace and global cooldowns end (`None` where none is running).
    pub fn cooldown_ends(
        &self,
        key: &TargetKey,
        namespace: Option<&str>,
    ) -> [(&'static str, Option<UnixMillis>); 3] {
        let mut target_end: Option<UnixMillis> = None;
        let mut ns_end: Option<UnixMillis> = None;
        let mut global_end: Option<UnixMillis> = None;
        let later = |a: Option<UnixMillis>, b: UnixMillis| Some(a.map_or(b, |a| a.max(b)));
        for s in self.st.starts.iter().filter(|s| !s.compensation) {
            if &s.target_key == key {
                let end =
                    s.at.saturating_add(self.cooldown_of(&s.action, s.target_cooldown));
                if end > self.now {
                    target_end = later(target_end, end);
                }
            }
            if let (Some(ns), Some(sns)) = (namespace, s.namespace.as_deref())
                && ns == sns
            {
                let end = s.at.saturating_add(self.policy.cooldowns.namespace);
                if end > self.now {
                    ns_end = later(ns_end, end);
                }
            }
            let end = s.at.saturating_add(self.policy.cooldowns.global);
            if end > self.now {
                global_end = later(global_end, end);
            }
        }
        [
            ("target", target_end),
            ("namespace", ns_end),
            ("global", global_end),
        ]
    }

    pub fn cooldowns(
        &self,
        key: &TargetKey,
        namespace: Option<&str>,
    ) -> Vec<(Reason, Option<i64>)> {
        let mut out = vec![];
        for (scope, end) in self.cooldown_ends(key, namespace) {
            if let Some(end) = end {
                let rule = match scope {
                    "target" => "actions.<name>.cooldown".to_string(),
                    other => format!("cooldowns.{other}"),
                };
                out.push((
                    Reason::new(
                        C::CooldownActive,
                        format!("the {scope} cooldown is running"),
                    )
                    .rule(rule)
                    .detail(json!({"scope": scope, "until": end.to_rfc3339_secs()})),
                    Some(secs(end.since(self.now))),
                ));
            }
        }
        out
    }

    pub fn budgets(
        &self,
        action: ActionName,
        key: &TargetKey,
        principal: &str,
    ) -> Vec<(Reason, Option<i64>)> {
        let mut out = vec![];
        for (scope, id, cfg) in buckets_for(self.policy, action, &key.0, principal) {
            let b = level_at(self.st.buckets.get(&id), cfg, self.now);
            if b.level < 1 {
                let wait = wait_for_token(b, cfg, self.now);
                out.push((
                    Reason::new(
                        C::BudgetExhausted,
                        format!("the {} budget is empty", scope.as_str()),
                    )
                    .detail(json!({"scope": scope.as_str(), "bucket": id})),
                    wait.map(secs),
                ));
            }
        }
        out
    }

    /// The per-namespace limits over `blast_radius.window` and `max_percent_of_owner` (POLICY.md
    /// section 11). Every start counts, failed ones included; compensations do not.
    pub fn blast_window(
        &self,
        action: ActionName,
        key: &TargetKey,
        live: &LiveFacts,
    ) -> Vec<(Reason, Option<i64>)> {
        let br = &self.policy.blast_radius;
        let since = self.now.saturating_sub(br.window);
        let in_window: Vec<_> = self
            .st
            .starts
            .iter()
            .filter(|s| !s.compensation && s.at > since)
            .collect();
        let retry = |oldest: Option<UnixMillis>| {
            oldest.map(|o| secs(o.saturating_add(br.window).since(self.now)))
        };
        let mut out = vec![];
        if let Some(ns) = key.namespace() {
            let same_ns: Vec<_> = in_window
                .iter()
                .filter(|s| s.namespace.as_deref() == Some(ns))
                .collect();
            let mut keys: Vec<&TargetKey> = same_ns.iter().map(|s| &s.target_key).collect();
            keys.sort();
            keys.dedup();
            if !keys.contains(&key) && keys.len() as i64 + 1 > br.max_targets_per_namespace {
                out.push((
                    Reason::new(
                        C::BlastRadiusExceeded,
                        format!("too many workloads acted on in {ns} inside the window"),
                    )
                    .rule("blast_radius.max_targets_per_namespace"),
                    retry(same_ns.iter().map(|s| s.at).min()),
                ));
            }
            let pods: i64 = same_ns.iter().map(|s| s.pods_affected.max(0)).sum();
            if pods.saturating_add(live.pods_affected.max(0)) > br.max_pods_per_namespace {
                out.push((
                    Reason::new(
                        C::BlastRadiusExceeded,
                        format!("too many pods affected in {ns} inside the window"),
                    )
                    .rule("blast_radius.max_pods_per_namespace"),
                    retry(same_ns.iter().map(|s| s.at).min()),
                ));
            }
        }
        if action == ActionName::DeletePod
            && let Some(replicas) = live.owner_replicas
        {
            let pct = self.policy.actions.delete_pod.max_percent_of_owner;
            let allowed = (replicas.max(0).saturating_mul(pct) + 99) / 100;
            let mine: Vec<_> = in_window
                .iter()
                .filter(|s| &s.target_key == key && s.action == ActionName::DeletePod.as_str())
                .collect();
            if mine.len() as i64 + 1 > allowed {
                out.push((
                    Reason::new(
                        C::BlastRadiusExceeded,
                        format!("too many pods of {key} disrupted inside the window"),
                    )
                    .rule("actions.delete_pod.max_percent_of_owner"),
                    retry(mine.iter().map(|s| s.at).min()),
                ));
            }
        }
        out
    }

    /// Stages 2 to 5. `received_at` is `Some` at submit (evidence freshness is judged once, there).
    #[allow(clippy::too_many_arguments)]
    pub fn judge(
        &self,
        self_id: &str,
        req: &ValidatedRequest,
        snapshot: Option<&SnapshotResult>,
        stop: StopRead,
        received_at: Option<UnixMillis>,
    ) -> Judgement {
        let refuse = |outcome, reasons: Vec<Reason>, approval, live, key, retry| Judgement {
            outcome,
            reasons,
            approval,
            live,
            target_key: key,
            retry_after: retry,
        };
        // Stage 2.
        let s2 = self.stage2(req);
        if !s2.deny.is_empty() {
            let mut reasons = s2.deny;
            reasons.extend(s2.block);
            let key = match &req.target {
                TargetSel::Known { target } => Some(target.key()),
                _ => None,
            };
            return refuse(Outcome::Deny, reasons, s2.approval, None, key, None);
        }
        let (name, target, params) = match (&req.action, &req.target, &req.params) {
            (ActionSel::Known { name }, TargetSel::Known { target }, Ok(p)) => (*name, target, p),
            // stage2 refuses every other shape; this is the fail-closed arm.
            _ => {
                return refuse(
                    Outcome::Deny,
                    vec![Reason::new(
                        C::InvalidParams,
                        "the request cannot be evaluated",
                    )],
                    vec![],
                    None,
                    None,
                    None,
                );
            }
        };
        let evidence = match &req.evidence {
            EvidenceCheck::Valid { evidence } => Some(evidence),
            _ => None,
        };
        // The snapshot is read before the stages are judged; the live facts give the target key
        // (for delete_pod, the owning workload).
        let complete = match snapshot {
            Some(SnapshotResult::Complete { snapshot }) if snapshot_matches(target, snapshot) => {
                Some(snapshot)
            }
            _ => None,
        };
        let live = complete.map(|s| live_checks(self.policy, name, params, evidence, s, self.now));
        let key = live
            .as_ref()
            .and_then(|(_, lf)| lf.target_key.clone())
            .unwrap_or_else(|| target.key());
        let ns = key.namespace().map(str::to_string);
        let ns = ns.as_deref().or(target.namespace.as_deref());

        // Stage 3.
        let mut block: Vec<(Reason, Option<i64>)> = self
            .stop_reasons(stop)
            .into_iter()
            .map(|r| (r, None))
            .collect();
        let (fb, fa) = self.freezes(ns, name);
        block.extend(fb);
        if let (Some(at), Some(ev)) = (received_at, evidence) {
            for r in crate::preconditions::evidence_freshness(self.policy, ev, at) {
                block.push((r, None));
            }
        }
        if let Some(r) = self.busy(self_id, &key) {
            block.push((r, None));
        }
        block.extend(self.cooldowns(&key, ns));
        block.extend(self.budgets(name, &key, &req.principal.to_string()));
        let mut approval = s2.approval;
        approval.extend(fa);
        if !block.is_empty() {
            let retry = retry_of(&block);
            return refuse(
                Outcome::Block,
                block.into_iter().map(|(r, _)| r).collect(),
                approval,
                live.map(|(_, lf)| lf),
                Some(key),
                retry,
            );
        }

        // Stage 4.
        let (found, lf) = match (snapshot, live) {
            (_, Some(pair)) => pair,
            (Some(SnapshotResult::Incomplete { what }), None) => {
                return refuse(
                    Outcome::Block,
                    vec![
                        Reason::new(C::PreconditionUnknown, "the live state could not be read")
                            .detail(json!({"reason": "snapshot_incomplete", "what": what})),
                    ],
                    approval,
                    None,
                    Some(key),
                    None,
                );
            }
            (Some(SnapshotResult::Complete { .. }), None) => {
                return refuse(
                    Outcome::Block,
                    vec![
                        Reason::new(C::PreconditionUnknown, "the snapshot is not of the target")
                            .detail(json!({"reason": "snapshot_mismatch"})),
                    ],
                    approval,
                    None,
                    Some(key),
                    None,
                );
            }
            (None, None) => {
                return refuse(
                    Outcome::Block,
                    vec![
                        Reason::new(C::PreconditionUnknown, "no live state was read")
                            .detail(json!({"reason": "no_snapshot"})),
                    ],
                    approval,
                    None,
                    Some(key),
                    None,
                );
            }
        };
        let Findings {
            deny,
            block: lblock,
            approval: lapproval,
        } = found;
        approval.extend(lapproval);
        let mut block4: Vec<(Reason, Option<i64>)> =
            lblock.into_iter().map(|r| (r, None)).collect();
        block4.extend(self.blast_window(name, &key, &lf));
        if !deny.is_empty() {
            let mut reasons = deny;
            reasons.extend(block4.into_iter().map(|(r, _)| r));
            return refuse(Outcome::Deny, reasons, approval, Some(lf), Some(key), None);
        }
        if !block4.is_empty() {
            let retry = retry_of(&block4);
            return refuse(
                Outcome::Block,
                block4.into_iter().map(|(r, _)| r).collect(),
                approval,
                Some(lf),
                Some(key),
                retry,
            );
        }

        // Stage 5.
        if approval.is_empty() {
            Judgement {
                outcome: Outcome::Allow,
                reasons: vec![],
                approval,
                live: Some(lf),
                target_key: Some(key),
                retry_after: None,
            }
        } else {
            Judgement {
                outcome: Outcome::RequireApproval,
                reasons: approval.clone(),
                approval,
                live: Some(lf),
                target_key: Some(key),
                retry_after: None,
            }
        }
    }
}

/// `retry_after_seconds` when every blocking reason has one: the latest of them.
fn retry_of(block: &[(Reason, Option<i64>)]) -> Option<i64> {
    let mut max = 0i64;
    for (_, r) in block {
        max = max.max((*r)?);
    }
    Some(max)
}
