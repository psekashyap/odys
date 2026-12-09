//! The replay: one pass over the records, the checker's own state, and the rules.
//!
//! The state is what the rules need and no more: per action, what was received, decided, approved,
//! started, returned and observed; the STOP latch and the run-time freeze, each as the list of
//! records that set and cleared it; the token buckets; every start with its target and cooldown;
//! the policy in force. Nothing here calls the kernel (`guard-core`).
//!
//! **Void records.** A record of an anchored type never counted when an `unconfirmed` record names
//! it or, with an anchor given, when it sits after the anchored sequence number (DESIGN.md sections 7
//! and 11). Which records are void is worked out before the replay, as Guard does at start-up, with
//! one exception: an `unconfirmed` record with `why: anchor_missing_at_reset` voids a
//! `freeze_cleared` only from that record on, because that unfreeze was in force when it was
//! written and until the reset.

use crate::bucket::{Bucket, Config};
use crate::policy::{FreezeSays, Lookup, PolicyView};
use crate::report::{NotCheckable, Report, Violation};
use crate::rule::Rule;
use crate::wire;
use guard_audit::{AnchorHead, Dur, Record, RecordType, UnixMillis};
use std::collections::{BTreeSet, HashMap};

/// Replay `records` (a whole log, from its genesis record) and check every rule. With `anchor`, the
/// log must hold that record, and records of an anchored type after it never counted.
/// Whether the `unconfirmed` record at `marker_seq` voids the record it names (DESIGN.md section
/// 4.1). Guard names only a record written before the marker, of a type whose effect waits for the
/// anchor. And a marker the anchor does not cover cannot take back an `execution_started` the anchor
/// does cover: Guard marks a start only at a start-up that finds it after the anchored record, and
/// the anchor passes that start only by naming a record written after the marker.
fn marker_counts(
    marker_seq: u64,
    named_seq: u64,
    named_type: Option<RecordType>,
    anchored_seq: Option<u64>,
) -> bool {
    let Some(ty) = named_type else {
        return false;
    };
    if named_seq >= marker_seq || !ty.is_anchored() {
        return false;
    }
    let covered_start = ty == RecordType::ExecutionStarted
        && anchored_seq.is_some_and(|a| named_seq <= a && a < marker_seq);
    !covered_start
}

fn type_at(records: &[Record], by_seq: &HashMap<u64, usize>, seq: u64) -> Option<RecordType> {
    by_seq.get(&seq).and_then(|i| records.get(*i)).map(|r| r.ty)
}

pub fn check_records(records: &[Record], anchor: Option<&AnchorHead>) -> Report {
    let mut c = Checker::new(records, anchor);
    for r in records {
        c.chain(r);
        c.record(r);
    }
    c.finish(anchor)
}

/// The submit decision of an action.
struct Submit {
    decision: Option<String>,
    mode: Option<String>,
}

struct ApprovalRequest {
    hash: Option<String>,
    expires_at: Option<UnixMillis>,
}

struct Started {
    void: bool,
}

struct Returned {
    /// `executed`, `execution_timeout` or `execution_indeterminate`: the outcome is watched.
    watched: bool,
}

/// What the log says about one action so far.
#[derive(Default)]
struct Action {
    principal: Option<String>,
    hash: Option<String>,
    dry_run: Option<bool>,
    compensates: Option<String>,
    /// The `request_received` payload could not be read.
    unreadable: bool,
    submit: Option<Submit>,
    /// The record that closed the action before any start, and how.
    closed: Option<(u64, &'static str)>,
    approval_request: Option<ApprovalRequest>,
    /// A confirmed approval by someone who may decide: a later denial changes nothing.
    approved: bool,
    start: Option<Started>,
    result: Option<Returned>,
    verdict: Option<String>,
    /// The first compensation start that names this action.
    compensated_by: Option<u64>,
}

/// One start, as later starts see it.
struct StartFact {
    seq: u64,
    at: UnixMillis,
    action: Option<String>,
    target_key: Option<String>,
    namespace: Option<String>,
    cooldown: Option<Dur>,
    policy_sha256: Option<String>,
    compensation: bool,
}

/// A replayed bucket: `None` when a step could not be followed, until the next debit states it.
type Level = Option<Bucket>;

enum Freeze {
    None,
    Until(UnixMillis),
    /// A `freeze_set` whose end cannot be read.
    Unknown,
}

enum FreezeEvent {
    Set(Option<UnixMillis>),
    Cleared,
}

struct Checker<'a> {
    records: &'a [Record],
    by_seq: HashMap<u64, usize>,
    /// The sequence number the anchor names, when one was given.
    anchored_seq: Option<u64>,
    void: BTreeSet<u64>,
    report: Report,
    prev: Option<&'a Record>,
    actions: HashMap<String, Action>,
    ids_seen: BTreeSet<String>,
    stop_events: Vec<(u64, bool)>,
    freeze_events: Vec<(u64, FreezeEvent)>,
    last_state_reset: Option<u64>,
    buckets: HashMap<String, Level>,
    starts: Vec<StartFact>,
    longest_recorded_cooldown: Dur,
    policy: Option<PolicyView>,
    used_approvals: HashMap<u64, u64>,
}

impl<'a> Checker<'a> {
    fn new(records: &'a [Record], anchor: Option<&AnchorHead>) -> Checker<'a> {
        let mut by_seq = HashMap::new();
        for (i, r) in records.iter().enumerate() {
            by_seq.entry(r.seq).or_insert(i);
        }
        let anchored_seq = anchor.map(|a| a.seq);
        let mut void = BTreeSet::new();
        for r in records {
            if r.ty == RecordType::Unconfirmed
                && let Some(u) = wire::read::<wire::Unconfirmed>(&r.data)
                && let Some(seq) = u.seq
                && u.why.as_deref() != Some("anchor_missing_at_reset")
                && marker_counts(r.seq, seq, type_at(records, &by_seq, seq), anchored_seq)
            {
                void.insert(seq);
            }
            if let Some(a) = anchor
                && r.seq > a.seq
                && r.ty.is_anchored()
            {
                void.insert(r.seq);
            }
        }
        Checker {
            records,
            by_seq,
            anchored_seq,
            void,
            report: Report {
                records: records.len(),
                anchor: anchor.cloned(),
                ..Report::default()
            },
            prev: None,
            actions: HashMap::new(),
            ids_seen: BTreeSet::new(),
            stop_events: Vec::new(),
            freeze_events: Vec::new(),
            last_state_reset: None,
            buckets: HashMap::new(),
            starts: Vec::new(),
            longest_recorded_cooldown: Dur::ZERO,
            policy: None,
            used_approvals: HashMap::new(),
        }
    }

    fn finish(mut self, anchor: Option<&AnchorHead>) -> Report {
        if let Some(a) = anchor {
            let held = self
                .by_seq
                .get(&a.seq)
                .and_then(|i| self.records.get(*i))
                .is_some_and(|r| r.hash == a.hash);
            if !held {
                self.report.violations.push(Violation {
                    rule: Rule::AnchorContained,
                    seq: a.seq,
                    action_id: None,
                    message: format!("the log does not hold the anchored record {a}"),
                });
            }
        }
        self.report.violations.sort_by_key(|v| v.seq);
        self.report
    }

    fn violation(&mut self, rule: Rule, r: &Record, message: impl Into<String>) {
        self.report.violations.push(Violation {
            rule,
            seq: r.seq,
            action_id: r.action_id.clone(),
            message: message.into(),
        });
    }

    fn not_checkable(&mut self, rule: Rule, r: &Record, why: impl Into<String>) {
        self.report.not_checkable.push(NotCheckable {
            rule,
            seq: r.seq,
            action_id: r.action_id.clone(),
            why: why.into(),
        });
    }

    // ---- the chain ----

    fn chain(&mut self, r: &'a Record) {
        match self.prev {
            None => {
                if r.seq != 0 {
                    self.violation(
                        Rule::SeqContiguous,
                        r,
                        format!("the first record has seq {}, not 0", r.seq),
                    );
                }
                if r.ty != RecordType::Genesis {
                    self.violation(
                        Rule::HashChain,
                        r,
                        format!("the first record is {}, not genesis", r.ty.as_str()),
                    );
                } else if r.prev != guard_audit::ZERO_HASH {
                    self.violation(Rule::HashChain, r, "the prev of genesis is not all zeros");
                }
            }
            Some(p) => {
                if r.seq != p.seq.wrapping_add(1) {
                    self.violation(
                        Rule::SeqContiguous,
                        r,
                        format!("seq {} follows seq {}", r.seq, p.seq),
                    );
                }
                if r.ty == RecordType::Genesis {
                    self.violation(Rule::HashChain, r, "a second genesis record");
                }
                if r.prev != p.hash {
                    self.violation(
                        Rule::HashChain,
                        r,
                        format!(
                            "prev {} is not the hash {} of the record before it (seq {})",
                            r.prev, p.hash, p.seq
                        ),
                    );
                }
                if r.ts < p.ts {
                    self.violation(
                        Rule::TimestampsMonotonic,
                        r,
                        format!("dated {}, before {} of seq {}", r.ts, p.ts, p.seq),
                    );
                }
            }
        }
        if r.v != guard_audit::record::RECORD_VERSION {
            self.violation(
                Rule::HashChain,
                r,
                format!("record version {} is not one this checker reads", r.v),
            );
        }
        match guard_audit::chain::record_hash(r) {
            Ok(h) if h == r.hash => {}
            Ok(h) => self.violation(
                Rule::HashChain,
                r,
                format!("hash {} does not recompute (computed {h})", r.hash),
            ),
            Err(e) => self.violation(Rule::HashChain, r, format!("not canonical: {e}")),
        }
        self.prev = Some(r);
    }

    // ---- STOP and the run-time freeze ----

    fn stop_set_by(&self) -> Option<u64> {
        let mut set = None;
        for (seq, sets) in &self.stop_events {
            if *sets {
                set.get_or_insert(*seq);
            } else if !self.void.contains(seq) {
                set = None;
            }
        }
        set
    }

    fn freeze(&self) -> Freeze {
        let mut f = Freeze::None;
        for (seq, ev) in &self.freeze_events {
            match ev {
                // One run-time freeze at a time: a second freeze_set can only extend it.
                FreezeEvent::Set(until) => {
                    f = match (f, until) {
                        (Freeze::Unknown, _) | (_, None) => Freeze::Unknown,
                        (Freeze::Until(cur), Some(u)) => Freeze::Until(cur.max(*u)),
                        (Freeze::None, Some(u)) => Freeze::Until(*u),
                    }
                }
                FreezeEvent::Cleared => {
                    if !self.void.contains(seq) {
                        f = Freeze::None;
                    }
                }
            }
        }
        f
    }

    // ---- one record ----

    fn record(&mut self, r: &'a Record) {
        match r.ty {
            RecordType::PolicyLoaded => self.policy_loaded(r),
            RecordType::Unconfirmed => {
                // Void from here on (anchor_missing_at_reset); every other reason was known
                // before the replay began.
                if let Some(seq) = wire::read::<wire::Unconfirmed>(&r.data).and_then(|u| u.seq)
                    && marker_counts(
                        r.seq,
                        seq,
                        type_at(self.records, &self.by_seq, seq),
                        self.anchored_seq,
                    )
                {
                    self.void.insert(seq);
                }
            }
            RecordType::StateReset => {
                self.stop_events.push((r.seq, true));
                self.last_state_reset = Some(r.seq);
            }
            RecordType::StopSet => self.stop_events.push((r.seq, true)),
            RecordType::StopCleared => self.stop_events.push((r.seq, false)),
            RecordType::FreezeSet => {
                let until = wire::read::<wire::FreezeSet>(&r.data).and_then(|f| f.until);
                self.freeze_events.push((r.seq, FreezeEvent::Set(until)));
            }
            RecordType::FreezeCleared => self.freeze_events.push((r.seq, FreezeEvent::Cleared)),
            RecordType::RequestReceived => self.request_received(r),
            RecordType::Read => {
                self.new_id(r);
            }
            RecordType::Decision => self.decision(r),
            RecordType::ApprovalRequested => self.approval_requested(r),
            RecordType::ApprovalDecided => self.approval_decided(r),
            RecordType::ApprovalExpired => self.approval_expired(r),
            RecordType::ExecutionStarted => self.execution_started(r),
            RecordType::ExecutionResult => self.execution_result(r),
            RecordType::Outcome => self.outcome(r),
            RecordType::Genesis
            | RecordType::Startup
            | RecordType::Recovered
            | RecordType::PolicyRejected
            | RecordType::RequestRejected
            | RecordType::Anchor => {}
        }
    }

    fn policy_loaded(&mut self, r: &Record) {
        let view = wire::read::<wire::PolicyLoaded>(&r.data)
            .and_then(|p| p.policy)
            .map(PolicyView::new);
        // A new policy clamps every level to its capacity and never raises one.
        for (id, level) in self.buckets.iter_mut() {
            let Some(b) = level else { continue };
            match view.as_ref().map(|v| v.bucket(id)) {
                Some(Lookup::Known(cfg)) => b.level = b.level.min(cfg.capacity),
                Some(Lookup::Absent) => {}
                Some(Lookup::Unreadable) | None => *level = None,
            }
        }
        self.policy = view;
    }

    /// An id for a new action (or read): no earlier record may have introduced it.
    fn new_id(&mut self, r: &Record) -> Option<String> {
        let Some(id) = r.action_id.clone() else {
            self.violation(
                Rule::ActionRecorded,
                r,
                format!("{} without an action id", r.ty.as_str()),
            );
            return None;
        };
        if !self.ids_seen.insert(id.clone()) {
            self.violation(
                Rule::ActionRecorded,
                r,
                format!("action id {id} was already recorded"),
            );
            return None;
        }
        Some(id)
    }

    /// The id of a record about an action that must have been received.
    fn known_id(&mut self, r: &Record) -> Option<String> {
        match &r.action_id {
            Some(id) if self.actions.contains_key(id) => Some(id.clone()),
            other => {
                let what = match other {
                    Some(id) => format!("about action {id}, which was never received"),
                    None => "without an action id".to_string(),
                };
                self.violation(Rule::ActionRecorded, r, format!("{} {what}", r.ty.as_str()));
                None
            }
        }
    }

    fn request_received(&mut self, r: &Record) {
        let Some(id) = self.new_id(r) else { return };
        self.report.actions += 1;
        let action = match wire::read::<wire::RequestReceived>(&r.data) {
            Some(q) => Action {
                principal: q.principal,
                hash: q.action_hash,
                dry_run: q.dry_run,
                compensates: q.compensates,
                ..Action::default()
            },
            None => Action {
                unreadable: true,
                ..Action::default()
            },
        };
        self.actions.insert(id, action);
    }

    fn decision(&mut self, r: &Record) {
        let Some(id) = self.known_id(r) else { return };
        let Some(d) = wire::read::<wire::Decision>(&r.data) else {
            self.not_checkable(
                Rule::NoDeniedActionExecutes,
                r,
                "the decision cannot be read",
            );
            return;
        };
        let Some(a) = self.actions.get_mut(&id) else {
            return;
        };
        if d.stage.as_deref() == Some("submit") && a.submit.is_none() {
            a.submit = Some(Submit {
                decision: d.decision,
                mode: d.mode,
            });
        }
        if d.closes_as.is_some() && a.start.is_none() && a.closed.is_none() {
            a.closed = Some((r.seq, "a closing decision"));
        }
    }

    fn approval_requested(&mut self, r: &Record) {
        let Some(id) = self.known_id(r) else { return };
        let q = wire::read::<wire::ApprovalRequested>(&r.data);
        let Some(a) = self.actions.get_mut(&id) else {
            return;
        };
        if a.approval_request.is_none() {
            a.approval_request = Some(match q {
                Some(q) => ApprovalRequest {
                    hash: q.action_hash,
                    expires_at: q.expires_at,
                },
                None => ApprovalRequest {
                    hash: None,
                    expires_at: None,
                },
            });
        }
    }

    /// A decision counts only when an operator other than the requester made it on a pending,
    /// unexpired request (DESIGN.md section 6). One that does not count is not a violation by
    /// itself: Guard ignores it too. It becomes one when a start uses it.
    fn approval_decided(&mut self, r: &Record) {
        let Some(id) = self.known_id(r) else { return };
        let void = self.void.contains(&r.seq);
        let Some(d) = wire::read::<wire::ApprovalDecided>(&r.data) else {
            return;
        };
        let Some(a) = self.actions.get_mut(&id) else {
            return;
        };
        let (Some(by), Some(req)) = (d.by.as_deref(), a.approval_request.as_ref()) else {
            return;
        };
        let pending = a.closed.is_none() && a.start.is_none() && !a.approved;
        let may_decide = wire::is_operator(by) && a.principal.as_deref() != Some(by);
        let in_time = req.expires_at.is_none_or(|e| r.ts < e);
        if !(pending && may_decide && in_time) {
            return;
        }
        match d.approved {
            Some(true) => {
                if !void && d.shown_hash.is_some() && d.shown_hash == a.hash {
                    a.approved = true;
                }
            }
            // A denial is a restriction: it holds whether or not the anchor confirmed it.
            Some(false) => a.closed = Some((r.seq, "an operator's denial")),
            None => {}
        }
    }

    fn approval_expired(&mut self, r: &Record) {
        let Some(id) = self.known_id(r) else { return };
        if let Some(a) = self.actions.get_mut(&id)
            && a.approval_request.is_some()
            && a.start.is_none()
            && a.closed.is_none()
        {
            a.closed = Some((r.seq, "approval_expired"));
        }
    }

    fn execution_result(&mut self, r: &Record) {
        let x = wire::read::<wire::ExecutionResult>(&r.data);
        let a = r.action_id.as_ref().and_then(|id| self.actions.get_mut(id));
        let Some(start) = a.as_ref().and_then(|a| a.start.as_ref()) else {
            self.violation(
                Rule::EveryExecutionAudited,
                r,
                "an execution_result for an action with no execution_started before it",
            );
            return;
        };
        // What is recorded for a void start counts for nothing (see `execution_started`).
        if start.void {
            return;
        }
        let Some(a) = a else { return };
        if a.result.is_some() {
            self.violation(
                Rule::EveryExecutionAudited,
                r,
                "a second execution_result for one start",
            );
            return;
        }
        let watched = x.is_some_and(|x| {
            x.status.as_deref() == Some("executed")
                || matches!(
                    x.code.as_deref(),
                    Some("execution_timeout") | Some("execution_indeterminate")
                )
        });
        a.result = Some(Returned { watched });
    }

    fn outcome(&mut self, r: &Record) {
        let o = wire::read::<wire::Outcome>(&r.data);
        let a = r.action_id.as_ref().and_then(|id| self.actions.get_mut(id));
        let Some(start) = a.as_ref().and_then(|a| a.start.as_ref()) else {
            self.violation(
                Rule::EveryExecutionAudited,
                r,
                "an outcome for an action with no execution_started before it",
            );
            return;
        };
        if start.void {
            return;
        }
        let Some(a) = a else { return };
        let problem = match &a.result {
            None => Some("an outcome before the execution_result"),
            Some(res) if !res.watched => Some(
                "an outcome for an execution that was not sent or was refused (its result is \
                 neither executed, execution_timeout nor execution_indeterminate)",
            ),
            Some(_) if a.verdict.is_some() => Some("a second outcome for one execution"),
            Some(_) => None,
        };
        match problem {
            Some(p) => self.violation(Rule::EveryExecutionAudited, r, p),
            None => {
                a.verdict = Some(
                    o.and_then(|o| o.verdict)
                        .unwrap_or_else(|| "unreadable".to_string()),
                );
            }
        }
    }

    // ---- a start ----

    fn execution_started(&mut self, r: &'a Record) {
        self.report.starts += 1;
        let void = self.void.contains(&r.seq);
        if void {
            self.report.void_starts += 1;
        }
        let id = r.action_id.clone();
        let Some(x) = wire::read::<wire::ExecutionStarted>(&r.data) else {
            self.not_checkable(
                Rule::StartRequiresAllow,
                r,
                "the execution_started payload cannot be read",
            );
            if let Some(a) = id.as_ref().and_then(|id| self.actions.get_mut(id)) {
                a.start.get_or_insert(Started { void });
            }
            return;
        };
        let compensation = x.compensates.is_some();

        // A void start is not judged: its record may have been appended to the volume by someone
        // else, and Guard sent nothing for it. What it took still stands (below).
        if !void {
            self.judge_start(r, &x);
        }
        self.debit(r, &x, void);

        // What later records see of this start.
        let cooldown = x.cooldown.as_ref().and_then(|c| c.target_cooldown);
        if let Some(c) = cooldown {
            self.longest_recorded_cooldown = self.longest_recorded_cooldown.max(c);
        }
        self.starts.push(StartFact {
            seq: r.seq,
            at: r.ts,
            action: x.action.clone(),
            target_key: x.target_key.clone(),
            namespace: x.namespace.clone(),
            cooldown,
            policy_sha256: r.policy_sha256.clone(),
            compensation,
        });
        if let Some(seq) = x.approval.as_ref().and_then(|u| u.decided_seq) {
            self.used_approvals.entry(seq).or_insert(r.seq);
        }
        if let Some(orig) = x.compensates.as_ref().and_then(|o| self.actions.get_mut(o)) {
            orig.compensated_by.get_or_insert(r.seq);
        }
        if let Some(a) = id.as_ref().and_then(|id| self.actions.get_mut(id)) {
            a.start.get_or_insert(Started { void });
        }
    }

    fn judge_start(&mut self, r: &'a Record, x: &wire::ExecutionStarted) {
        let compensation = x.compensates.is_some();
        let id = r.action_id.as_deref();
        let known = id.is_some_and(|id| self.actions.contains_key(id));
        if known {
            self.judge_request(r, x);
        } else {
            self.violation(
                Rule::StartRequiresAllow,
                r,
                "a start for an action with no request_received before it",
            );
        }
        if let Some(seq) = self.stop_set_by() {
            self.violation(
                Rule::NoActionAfterStop,
                r,
                format!(
                    "a start while STOP is set (seq {seq}) and no confirmed stop_cleared followed"
                ),
            );
        }
        if compensation {
            self.judge_compensation(r, x);
        } else {
            self.judge_freeze(r, x);
            self.judge_cooldown(r, x);
            self.judge_debits(r, x);
        }
    }

    /// The start against its own action: the request, the decision, the approval.
    fn judge_request(&mut self, r: &'a Record, x: &wire::ExecutionStarted) {
        let Some(a) = r.action_id.as_ref().and_then(|id| self.actions.get(id)) else {
            return;
        };
        let compensation = x.compensates.is_some();
        let mut found: Vec<(Rule, String)> = Vec::new();
        let mut skipped: Vec<(Rule, String)> = Vec::new();

        if a.start.is_some() {
            found.push((
                Rule::NoDuplicateExecutionAfterCrash,
                "a second start of one action".into(),
            ));
        }
        if let Some((seq, how)) = a.closed {
            found.push((
                Rule::NoDeniedActionExecutes,
                format!("a start after {how} closed the action (seq {seq})"),
            ));
        }

        // The request and the decision that let it continue.
        let mut allow: Option<String> = None;
        if a.unreadable || a.hash.is_none() || x.action_hash.is_none() {
            skipped.push((
                Rule::StartRequiresAllow,
                "the action hash of the request or of the start cannot be read".into(),
            ));
        } else if a.hash != x.action_hash {
            allow = Some("the start carries another action hash than its request".into());
        }
        if a.dry_run == Some(true) {
            allow.get_or_insert("the request is a dry run".into());
        }
        if a.compensates != x.compensates {
            allow.get_or_insert(format!(
                "the start compensates {} and its request {}",
                x.compensates.as_deref().unwrap_or("nothing"),
                a.compensates.as_deref().unwrap_or("nothing"),
            ));
        }
        let tier = a.submit.as_ref().and_then(|s| s.decision.as_deref());
        // A closed action is reported as closed, not for the decision that closed it.
        if !compensation && a.closed.is_none() {
            match &a.submit {
                None => {
                    allow.get_or_insert("no submit decision precedes the start".into());
                }
                Some(s) => {
                    if !matches!(tier, Some("allow") | Some("require_approval")) {
                        allow.get_or_insert(format!(
                            "the submit decision is {}, not allow or require_approval",
                            tier.unwrap_or("unreadable")
                        ));
                    }
                    if s.mode.as_deref() != Some("enforce") {
                        allow.get_or_insert(format!(
                            "the submit decision was made in mode {}, not enforce",
                            s.mode.as_deref().unwrap_or("unreadable")
                        ));
                    }
                }
            }
        }
        if let Some(message) = allow {
            found.push((Rule::StartRequiresAllow, message));
        }

        // The approval.
        let needs = !compensation && tier == Some("require_approval");
        match &x.approval {
            None if needs => found.push((
                Rule::NoApprovalTierWithoutApproval,
                "the submit decision was require_approval and the start names no approval".into(),
            )),
            None => {}
            Some(u) => self.judge_approval(r, a, u, &mut found, &mut skipped),
        }

        for (rule, message) in found {
            self.violation(rule, r, message);
        }
        for (rule, why) in skipped {
            self.not_checkable(rule, r, why);
        }
    }

    fn judge_approval(
        &self,
        r: &Record,
        a: &Action,
        u: &wire::ApprovalUse,
        found: &mut Vec<(Rule, String)>,
        skipped: &mut Vec<(Rule, String)>,
    ) {
        let tier = Rule::NoApprovalTierWithoutApproval;
        let Some(decided_seq) = u.decided_seq else {
            skipped.push((tier, "the approval use names no decided_seq".into()));
            return;
        };
        let decided = self
            .by_seq
            .get(&decided_seq)
            .and_then(|i| self.records.get(*i))
            .filter(|d| d.seq < r.seq);
        let Some(decided) = decided else {
            found.push((
                tier,
                format!("the approval named (seq {decided_seq}) is not an earlier record"),
            ));
            return;
        };
        let d = wire::read::<wire::ApprovalDecided>(&decided.data);
        let own = decided.ty == RecordType::ApprovalDecided && decided.action_id == r.action_id;
        let (Some(d), true) = (d, own) else {
            found.push((
                tier,
                format!(
                    "the record named as the approval (seq {decided_seq}) is not an \
                     approval_decided of this action"
                ),
            ));
            return;
        };
        if d.approved != Some(true) {
            found.push((
                tier,
                format!("the approval_decided named (seq {decided_seq}) is not an approval"),
            ));
            return;
        }
        let Some(req) = &a.approval_request else {
            found.push((
                tier,
                "no approval_requested precedes the approval used".into(),
            ));
            return;
        };
        if a.hash.is_none() || d.shown_hash.is_none() || req.hash.is_none() {
            skipped.push((tier, "an action hash of the approval cannot be read".into()));
        } else if d.shown_hash != a.hash || req.hash != a.hash {
            found.push((
                tier,
                format!("the approval (seq {decided_seq}) is for another action hash"),
            ));
            return;
        }
        if d.by != u.by {
            found.push((
                tier,
                format!(
                    "the start says {} approved; the approval_decided (seq {decided_seq}) says {}",
                    u.by.as_deref().unwrap_or("nobody"),
                    d.by.as_deref().unwrap_or("nobody")
                ),
            ));
            return;
        }

        if self.void.contains(&decided_seq) {
            found.push((
                Rule::NoEffectWithoutAnchoredGrant,
                format!("the approval used (seq {decided_seq}) was never confirmed by the anchor"),
            ));
        } else if let Some(reset) = self.last_state_reset.filter(|s| *s > decided_seq) {
            found.push((
                Rule::NoEffectWithoutAnchoredGrant,
                format!(
                    "the approval used (seq {decided_seq}) was voided by the state_reset at seq {reset}"
                ),
            ));
        }

        match (d.by.as_deref(), a.principal.as_deref()) {
            (Some(by), _) if !wire::is_operator(by) => found.push((
                Rule::NoSelfApproval,
                format!("the approval was decided by {by}, which is not an operator principal"),
            )),
            (Some(by), Some(requester)) if by == requester => found.push((
                Rule::NoSelfApproval,
                format!("{by} approved its own request"),
            )),
            (Some(_), Some(_)) => {}
            _ => skipped.push((
                Rule::NoSelfApproval,
                "the approver or the requester cannot be read".into(),
            )),
        }

        match req.expires_at {
            None => skipped.push((
                Rule::NoExpiredApprovalUse,
                "the approval_requested record gives no expires_at".into(),
            )),
            Some(e) if decided.ts >= e => found.push((
                Rule::NoExpiredApprovalUse,
                format!(
                    "the approval was decided at {}, not before it expired at {e}",
                    decided.ts
                ),
            )),
            Some(e) if r.ts >= e => found.push((
                Rule::NoExpiredApprovalUse,
                format!(
                    "the start is dated {}, not before the approval expired at {e}",
                    r.ts
                ),
            )),
            Some(_) => {}
        }

        if let Some(first) = self.used_approvals.get(&decided_seq) {
            found.push((
                Rule::NoApprovalReuse,
                format!(
                    "the approval (seq {decided_seq}) was already used by the start at seq {first}"
                ),
            ));
        }
    }

    fn judge_compensation(&mut self, r: &Record, x: &wire::ExecutionStarted) {
        let Some(orig_id) = x.compensates.as_deref() else {
            return;
        };
        let Some(orig) = self.actions.get(orig_id) else {
            self.violation(
                Rule::CompensationBounded,
                r,
                format!("a compensation of {orig_id}, which was never received"),
            );
            return;
        };
        let (rule, problem) = match &orig.start {
            _ if orig.compensates.is_some() => (
                Rule::CompensationBounded,
                Some(format!(
                    "a compensation of {orig_id}, which is itself a compensation"
                )),
            ),
            None => (
                Rule::CompensationBounded,
                Some(format!("a compensation of {orig_id}, which never started")),
            ),
            Some(s) if s.void => (
                Rule::NoEffectWithoutAnchoredGrant,
                Some(format!(
                    "a compensation of {orig_id}, whose own start the anchor never confirmed: \
                     nothing was sent for it, so there is nothing to undo"
                )),
            ),
            Some(_) if orig.verdict.as_deref() != Some("worsened") => (
                Rule::CompensationBounded,
                Some(format!(
                    "a compensation of {orig_id}, whose outcome is {}, not worsened",
                    orig.verdict.as_deref().unwrap_or("not recorded")
                )),
            ),
            Some(_) => (
                Rule::CompensationBounded,
                orig.compensated_by.map(|first| {
                    format!("a second compensation of {orig_id} (the first started at seq {first})")
                }),
            ),
        };
        if let Some(p) = problem {
            self.violation(rule, r, p);
        }
    }

    fn judge_freeze(&mut self, r: &Record, x: &wire::ExecutionStarted) {
        match self.freeze() {
            Freeze::None => {}
            Freeze::Until(until) if r.ts < until => {
                self.violation(
                    Rule::NoActionDuringFreeze,
                    r,
                    format!("a start inside the run-time freeze, which lasts until {until}"),
                );
                return;
            }
            Freeze::Until(_) => {}
            Freeze::Unknown => self.not_checkable(
                Rule::NoActionDuringFreeze,
                r,
                "the end of a run-time freeze cannot be read",
            ),
        }
        let (Some(policy), Some(action)) = (&self.policy, x.action.as_deref()) else {
            return;
        };
        match policy.freeze(x.namespace.as_deref(), action, r.ts) {
            FreezeSays::Clear => {}
            FreezeSays::Covers(name) => self.violation(
                Rule::NoActionDuringFreeze,
                r,
                format!("a start inside the policy freeze {name:?}"),
            ),
            FreezeSays::Unknown(why) => self.not_checkable(Rule::NoActionDuringFreeze, r, why),
        }
    }

    /// The cooldowns, against every earlier start that is not a compensation, void ones included
    /// (a void start's cooldown stands). The durations are those of the policy in force now
    /// (POLICY.md section 10): for the target, the earlier action's own cooldown.
    fn judge_cooldown(&mut self, r: &Record, x: &wire::ExecutionStarted) {
        let now = r.ts;
        let ns_cooldown = self.policy.as_ref().map(|p| p.cooldown("namespace"));
        let global_cooldown = self.policy.as_ref().map(|p| p.cooldown("global"));
        // No cooldown reaches further back than the longest one there is.
        let horizon = self
            .policy
            .as_ref()
            .map_or(Some(Dur::ZERO), |p| p.longest_cooldown())
            .map(|d| d.max(self.longest_recorded_cooldown));
        let mut found: Option<String> = None;
        let mut skipped: Option<String> = None;
        for s in self.starts.iter().rev().filter(|s| !s.compensation) {
            let gap = now.since(s.at);
            if horizon.is_some_and(|h| gap >= h) {
                break;
            }
            // The target.
            if x.target_key.is_some() && s.target_key == x.target_key {
                let by_policy = match (&self.policy, s.action.as_deref()) {
                    (Some(p), Some(action)) => p.action_cooldown(action),
                    _ => Lookup::Unreadable,
                };
                let cooldown = match by_policy {
                    Lookup::Known(d) => Some(d),
                    // An action the policy does not list keeps the cooldown its start recorded.
                    Lookup::Absent => s.cooldown,
                    // The policy has not changed since that start: its record still says it.
                    Lookup::Unreadable if s.policy_sha256 == r.policy_sha256 => s.cooldown,
                    Lookup::Unreadable => None,
                };
                match cooldown {
                    Some(d) if gap < d => {
                        found.get_or_insert(format!(
                            "{} after the start at seq {} on the same target, inside its \
                             target cooldown of {d}",
                            gap, s.seq
                        ));
                    }
                    Some(_) => {}
                    None => {
                        skipped.get_or_insert(format!(
                            "the target cooldown begun by the start at seq {} is not in the log \
                             under the policy now in force",
                            s.seq
                        ));
                    }
                }
            }
            // The namespace (a Node action has none) and every start anywhere.
            let same_ns = x.namespace.is_some() && s.namespace == x.namespace;
            for (scope, applies, cooldown) in [
                ("namespace", same_ns, ns_cooldown),
                ("global", true, global_cooldown),
            ] {
                if !applies {
                    continue;
                }
                match cooldown {
                    Some(Lookup::Known(d)) if gap < d => {
                        found.get_or_insert(format!(
                            "{gap} after the start at seq {}, inside the {scope} cooldown of {d}",
                            s.seq
                        ));
                    }
                    Some(Lookup::Known(_)) | None => {}
                    Some(_) => {
                        skipped.get_or_insert(format!(
                            "cooldowns.{scope} cannot be read from the policy in force"
                        ));
                    }
                }
            }
        }
        if x.target_key.is_none() {
            skipped.get_or_insert("the start names no target key".into());
        }
        if let Some(message) = found {
            self.violation(Rule::CooldownRespected, r, message);
        } else if let Some(why) = skipped {
            self.not_checkable(Rule::CooldownRespected, r, why);
        }
    }

    /// The set of buckets a start debits: its action, its target, its requester, and the global one.
    fn judge_debits(&mut self, r: &Record, x: &wire::ExecutionStarted) {
        let requester = r
            .action_id
            .as_ref()
            .and_then(|id| self.actions.get(id))
            .and_then(|a| a.principal.clone());
        let (Some(action), Some(key), Some(debits)) = (&x.action, &x.target_key, &x.debits) else {
            self.not_checkable(
                Rule::EveryStartDebited,
                r,
                "the start does not give its action, its target key or its debits",
            );
            return;
        };
        let mut want = vec![
            format!("action:{action}"),
            format!("target:{key}"),
            "global".to_string(),
        ];
        match &requester {
            Some(p) => want.push(format!("requester:{p}")),
            None => self.not_checkable(
                Rule::EveryStartDebited,
                r,
                "the requester of the action cannot be read",
            ),
        }
        let mut problems = Vec::new();
        let mut got: Vec<&str> = Vec::new();
        for d in debits {
            match d.bucket.as_deref() {
                None | Some("") => problems.push("a debit names no bucket".to_string()),
                Some(b) if got.contains(&b) => problems.push(format!("{b} is debited twice")),
                Some(b) => {
                    let requester_unknown = requester.is_none() && b.starts_with("requester:");
                    if !requester_unknown && !want.iter().any(|w| w == b) {
                        problems.push(format!("{b} is not a bucket of this start"));
                    }
                    got.push(b);
                }
            }
        }
        for w in &want {
            if !got.contains(&w.as_str()) {
                problems.push(format!("{w} is not debited"));
            }
        }
        if !problems.is_empty() {
            self.violation(Rule::EveryStartDebited, r, problems.join("; "));
        }
    }

    // ---- budgets ----

    /// Replay the debits of a start. A confirmed start is replayed with the capacity and refill its
    /// record gives, and its `level_before` must be the replayed level. A void start takes one token
    /// from each bucket it names, from the level as it stands and without a refill: what its own
    /// record claims is not read, and no level is raised by it (SECURITY.md section 5.6).
    fn debit(&mut self, r: &Record, x: &wire::ExecutionStarted, void: bool) {
        let now = r.ts;
        for d in x.debits.iter().flatten() {
            let Some(id) = d.bucket.as_deref().filter(|b| !b.is_empty()) else {
                continue;
            };
            if void {
                // A level the replay holds loses one token, and its refill clock starts again
                // at this record. Nothing is refilled first: the interval would be the
                // policy's, and the policy record is not one the anchor covers.
                match self.buckets.get(id).copied() {
                    Some(Some(b)) => {
                        self.buckets.insert(
                            id.to_string(),
                            Some(Bucket {
                                level: (b.level - 1).max(0),
                                last: b.last.max(now),
                            }),
                        );
                    }
                    // A level that could not be followed stays unknown.
                    Some(None) => {}
                    // Never debited: capacity less one, if the policy in force knows the bucket.
                    None => match self.policy.as_ref().map(|p| p.bucket(id)) {
                        Some(Lookup::Known(cfg)) => {
                            self.buckets.insert(
                                id.to_string(),
                                Some(Bucket {
                                    level: (cfg.capacity.max(0) - 1).max(0),
                                    last: now,
                                }),
                            );
                        }
                        Some(Lookup::Absent) | None => {}
                        Some(Lookup::Unreadable) => {
                            self.buckets.insert(id.to_string(), None);
                        }
                    },
                }
                continue;
            }
            let (Some(capacity), Some(refill_every), Some(recorded)) =
                (d.capacity, d.refill_every, d.level_before)
            else {
                self.not_checkable(
                    Rule::BudgetRefillOnly,
                    r,
                    format!("the debit of {id} lacks its capacity, refill_every or level_before"),
                );
                self.buckets.insert(id.to_string(), None);
                continue;
            };
            let cfg = Config {
                capacity,
                refill_every,
            };
            let replayed = match self.buckets.get(id) {
                None => Some(Bucket::full(cfg, now).at(cfg, now)),
                Some(Some(b)) => Some(b.at(cfg, now)),
                Some(None) => None,
            };
            match replayed {
                Some(b) if b.level != recorded => self.violation(
                    Rule::BudgetRefillOnly,
                    r,
                    format!(
                        "the debit of {id} records level {recorded}; replaying the earlier debits \
                         with capacity {capacity} and one token every {refill_every} gives {}",
                        b.level
                    ),
                ),
                Some(_) => {}
                None => self.not_checkable(
                    Rule::BudgetRefillOnly,
                    r,
                    format!("the level of {id} could not be followed up to this debit"),
                ),
            }
            if recorded < 1 {
                self.violation(
                    Rule::BudgetNeverNegative,
                    r,
                    format!("a token is taken from {id} at level {recorded}"),
                );
            }
            // Continue from what the record says, so one broken debit is reported once.
            let last = replayed.map_or(now, |b| b.last);
            self.buckets.insert(
                id.to_string(),
                Some(Bucket {
                    level: recorded - 1,
                    last,
                }),
            );
        }
    }
}
