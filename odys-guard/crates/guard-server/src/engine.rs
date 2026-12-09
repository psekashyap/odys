//! The engine: the shell around the kernel. Owns the log writer, the single action lock, the cluster and
//! the anchor; carries out the write order record → fsync → anchor → effect; runs the outcome watcher
//! and start-up recovery. Implements [`crate::api::GuardApi`].
//!
//! Locks (DESIGN.md sections 4 and 5):
//! - the **writer lock** (`Shell::writer`, async) is held while a step function reads the kernel and its
//!   records are appended, fsynced, anchored and applied. Every record goes through it, so the kernel
//!   state a step function read is the state its records are applied to.
//! - the **action lock** (`Shell::action`, async) is held from a commit's fresh snapshot to its
//!   `execution_result`: one mutation at a time. STOP and freezes take it too, so they are recorded
//!   before a commit's last check or after its result, never in between (a wait bounded by the
//!   snapshot, STOP-read and executor timeouts). Commits queued for the lock step aside while a STOP
//!   or freeze waits for it. Approvals take only the writer lock.
//! - `submit`, `decide`, STOP and freezes run in their own tasks: a client that disconnects cannot
//!   leave an action half done.
//! - the kernel itself sits in a `std` `RwLock` and is only written by `apply`, so views (`get`, `list`,
//!   `status`) never wait for the cluster.

use crate::api::{ApiError, ApprovalCard, GuardApi, GuardStatus, Submitted, VersionInfo};
use crate::notifier::{AlertKind, EventKind, NoopNotifier, NotificationEvent, Notify};
use async_trait::async_trait;
use guard_audit::payload;
use guard_audit::writer::LogWriter;
use guard_audit::{AnchorHead, Dur, Record, RecordBody, RecordType, UnixMillis};
use guard_core::kernel::{
    Committed, DecideRefusal, EvalCtx, Evaluated, Kernel, ListFilter, Received, RecoveryPlan,
};
use guard_core::mutation::{ExecResult, Mutation};
use guard_core::policy::Policy;
use guard_core::principal::Principal;
use guard_core::reason::{Mode, Status};
use guard_core::request::ValidatedRequest;
use guard_core::resource::{ActionList, ActionResource};
use guard_core::snapshot::{SnapshotResult, StopRead};
use guard_core::verdict::{Sample, Verdict};
use guard_kube::{Anchor, Cluster, ExecCtx};
use serde_json::{Value, json};
use std::path::PathBuf;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, RwLock, Weak};
use std::time::Duration;
use tokio::sync::{Mutex, watch};

mod recovery;

/// How long a repeat of an idempotency key waits for the first request with that key to be answered.
const REPLAY_WAIT: Duration = Duration::from_secs(60);

/// The time source. Tests use a manual clock; Guard uses the system clock.
pub trait Clock: Send + Sync {
    fn now(&self) -> UnixMillis;
}

pub struct SystemClock;

impl Clock for SystemClock {
    fn now(&self) -> UnixMillis {
        UnixMillis(
            std::time::SystemTime::now()
                .duration_since(std::time::UNIX_EPOCH)
                .map(|d| i64::try_from(d.as_millis()).unwrap_or(i64::MAX))
                .unwrap_or(0),
        )
    }
}

/// What an outcome watcher knows about its own watch besides the samples (DESIGN.md section 10).
struct Watched {
    /// The engine-clock time at which the last sample that could be read was read.
    last_read_at: Option<UnixMillis>,
    interval: Duration,
    /// The window began under an earlier Guard process: this watcher did not see its start.
    resumed: bool,
}

impl Watched {
    /// Why the verdict `judged` from the samples cannot stand, if it cannot: the verdict is then
    /// `unknown` with this reason, and nothing is compensated.
    ///
    /// `unobserved`: the last sample was read more than two intervals before the window ended (the
    /// reads failed from then on), so the samples do not show the end of the window, whatever they
    /// say. `window_interrupted`: a watch resumed after a restart never gives `improved`, because
    /// what the samples before the restart showed (pods that were ready and then restarted) is gone.
    fn caps(&self, judged: Verdict, window_ends_at: UnixMillis) -> Option<&'static str> {
        let two_intervals = i64::try_from(self.interval.as_millis().saturating_mul(2));
        let stale = self.last_read_at.is_some_and(|at| {
            window_ends_at.0.saturating_sub(at.0) > two_intervals.unwrap_or(i64::MAX)
        });
        if stale {
            Some("unobserved")
        } else if self.resumed && judged == Verdict::Improved {
            Some("window_interrupted")
        } else {
            None
        }
    }
}

/// What the engine needs besides the cluster, the anchor and the policy.
#[derive(Clone, Debug)]
pub struct EngineOptions {
    pub state_dir: PathBuf,
    pub guard_namespace: String,
    /// `guard serve --mode`: can only make the policy's mode stricter.
    pub mode_floor: Mode,
    /// Outcome sampling interval (DESIGN.md section 10: ten seconds).
    pub sample_interval: Dur,
    /// How often approvals are expired and outcome windows closed.
    pub tick_interval: Duration,
    pub version: String,
    pub admission_validation_actions: Vec<String>,
    /// Whether `guard-stop` is installed (`guard status`).
    pub admission_stop: bool,
    /// Where the policy came from (`file:<path>`, `builtin`), recorded in `policy_loaded`.
    pub policy_source: String,
    pub max_file_bytes: u64,
    /// How often the audit head is published outside the log (DESIGN.md section 7); `None` never.
    pub publish_every: Option<Duration>,
    /// How long one anchor operation may take, its read-back included (DESIGN.md section 7: five
    /// seconds).
    pub anchor_timeout: Duration,
}

impl EngineOptions {
    pub fn new(state_dir: impl Into<PathBuf>) -> Self {
        EngineOptions {
            state_dir: state_dir.into(),
            guard_namespace: "odys-guard".into(),
            mode_floor: Mode::Enforce,
            sample_interval: Dur::secs(10),
            tick_interval: Duration::from_secs(1),
            version: env!("CARGO_PKG_VERSION").into(),
            admission_validation_actions: Vec::new(),
            admission_stop: false,
            policy_source: "builtin".into(),
            max_file_bytes: guard_audit::writer::DEFAULT_MAX_FILE_BYTES,
            publish_every: Some(Duration::from_secs(300)),
            anchor_timeout: guard_kube::ANCHOR_TIMEOUT,
        }
    }
}

#[derive(Debug, thiserror::Error)]
pub enum EngineError {
    #[error("audit log: {0}")]
    Write(#[from] guard_audit::writer::WriteError),
    #[error("kernel refused a written record: {0}")]
    Apply(#[from] guard_core::kernel::ApplyError),
    #[error("{0}")]
    Other(String),
}

impl From<EngineError> for ApiError {
    fn from(e: EngineError) -> Self {
        ApiError::NotReady(e.to_string())
    }
}

#[derive(Default)]
struct Counters {
    submitted: AtomicU64,
    executed: AtomicU64,
    failed: AtomicU64,
    denied: AtomicU64,
    blocked: AtomicU64,
    pending: AtomicU64,
    outcomes_worsened: AtomicU64,
    anchor_failures: AtomicU64,
}

struct Shell {
    kernel: RwLock<Kernel>,
    /// `None` in recovery mode: nothing is appended until an operator takes the exit.
    writer: Mutex<Option<LogWriter>>,
    action: Mutex<()>,
    cluster: Arc<dyn Cluster>,
    anchor: Arc<dyn Anchor>,
    notify: Arc<dyn Notify>,
    clock: Arc<dyn Clock>,
    opts: EngineOptions,
    /// Why Guard cannot make safe decisions now (recovery mode, a poisoned log, a kernel apply error).
    not_ready: RwLock<Option<String>>,
    /// Bumped after every applied record: long-poll `wait` and tests watch it.
    changed: watch::Sender<u64>,
    counters: Counters,
    /// A `stop_set` whose anchor write failed: the ticker repeats the write until the anchor is at or
    /// past it (DESIGN.md section 7). Cleared by any later successful anchor write that reaches it.
    anchor_behind: std::sync::Mutex<Option<AnchorHead>>,
    /// STOPs and freezes waiting for the action lock. A commit that gets the lock while one waits
    /// steps aside, so the operator's record goes in right after the mutation in flight.
    operator_waiting: AtomicU64,
    operator_done: tokio::sync::Notify,
    /// When the head was last published, and the seq of the `anchor` record that noted it.
    published: std::sync::Mutex<Option<(tokio::time::Instant, u64)>>,
    /// Set while Guard is in recovery mode (DESIGN.md section 7): what start-up found.
    recovery: RwLock<Option<Recovery>>,
    /// The policy Guard was started with: loaded again when start-up runs once more (after
    /// `accept-loss`, or when the genesis record could not be anchored).
    start_policy: std::sync::Mutex<Option<Policy>>,
    /// One `accept-loss` or start-up retry at a time.
    reopening: Mutex<()>,
    /// The head the anchor was last seen to hold (read at start-up, or written).
    anchored: std::sync::Mutex<Option<AnchorHead>>,
    /// The newest record of an anchored type in the log: what a repeated anchor write names.
    newest_anchored: std::sync::Mutex<Option<AnchorHead>>,
    ticker_started: std::sync::atomic::AtomicBool,
    /// The genesis retry task is running: start-up spawns it only when it is not.
    genesis_retry: std::sync::atomic::AtomicBool,
}

/// The not-ready reason while start-up runs (at start, after `accept-loss`, in a genesis retry): Guard is
/// not ready until start-up has written its records or reached a finding.
const STARTING: &str = "start-up is running";

/// What put Guard in recovery mode (DESIGN.md section 7), with the anchor as read when it began.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Recovery {
    pub finding: Finding,
    /// What the anchor named when recovery began (`None`: empty, or unreadable).
    pub anchor: Option<AnchorHead>,
    pub detail: String,
}

/// The start-up findings: the five of DESIGN.md section 7 and a log that verifies but cannot be replayed.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Finding {
    /// The chain does not verify; the first bad sequence number where one is known.
    ChainBroken {
        first_bad_seq: Option<u64>,
    },
    AnchorUnreadable,
    /// The anchor names a record the log does not contain, or is empty beside a log longer than its
    /// genesis record: a state rollback.
    AnchorMissing,
    /// A `state_reset` sits after the anchored sequence number.
    StateResetUnconfirmed {
        seq: u64,
    },
    /// The record `first_bad_seq` is dated more than `evidence.clock_skew` ahead of the wall clock.
    ClockAhead {
        first_bad_seq: u64,
    },
    /// The log verifies (and matches the anchor), but the kernel refuses the record `first_bad_seq`:
    /// written by something other than Guard, or by a Guard that disagrees with this one.
    ReplayFailed {
        first_bad_seq: u64,
    },
}

impl Finding {
    pub fn code(&self) -> &'static str {
        match self {
            Finding::ChainBroken { .. } => "chain_broken",
            Finding::AnchorUnreadable => "anchor_unreadable",
            Finding::AnchorMissing => "anchor_missing",
            Finding::StateResetUnconfirmed { .. } => "state_reset_unconfirmed",
            Finding::ClockAhead { .. } => "clock_ahead",
            Finding::ReplayFailed { .. } => "replay_failed",
        }
    }
}

/// The engine. Cheap to clone; every clone drives the same Guard. Background work (the ticker, outcome
/// watchers) holds it only while working, so dropping the last handle stops Guard and releases the log
/// (a commit or compensation already under way finishes first).
#[derive(Clone)]
pub struct Engine {
    shell: Arc<Shell>,
}

/// One step's records after they were written: the records and whether an anchor write failed.
struct Wrote {
    records: Vec<Record>,
    anchor_failed: bool,
}

fn poisoned<T>(_: std::sync::PoisonError<T>) -> EngineError {
    EngineError::Other("internal lock poisoned".into())
}

impl Engine {
    /// Open the state directory, verify and replay the log, record start-up, load the policy and run
    /// recovery (DESIGN.md section 11). A damaged log, an unreadable anchor or a future timestamp start
    /// Guard in recovery mode: it answers `not_ready` until an operator takes the exit.
    pub async fn start(
        opts: EngineOptions,
        policy: Policy,
        cluster: Arc<dyn Cluster>,
        anchor: Arc<dyn Anchor>,
        notify: Option<Arc<dyn Notify>>,
        clock: Arc<dyn Clock>,
    ) -> Result<Engine, EngineError> {
        let (changed, _) = watch::channel(0u64);
        let shell = Arc::new(Shell {
            kernel: RwLock::new(Kernel::new()),
            writer: Mutex::new(None),
            action: Mutex::new(()),
            cluster,
            anchor,
            notify: notify.unwrap_or_else(|| Arc::new(NoopNotifier)),
            clock,
            opts,
            not_ready: RwLock::new(None),
            changed,
            counters: Counters::default(),
            anchor_behind: std::sync::Mutex::new(None),
            operator_waiting: AtomicU64::new(0),
            operator_done: tokio::sync::Notify::new(),
            published: std::sync::Mutex::new(None),
            recovery: RwLock::new(None),
            start_policy: std::sync::Mutex::new(None),
            reopening: Mutex::new(()),
            anchored: std::sync::Mutex::new(None),
            newest_anchored: std::sync::Mutex::new(None),
            ticker_started: std::sync::atomic::AtomicBool::new(false),
            genesis_retry: std::sync::atomic::AtomicBool::new(false),
        });
        let engine = Engine { shell };
        engine.open(policy).await?;
        Ok(engine)
    }

    fn now(&self) -> UnixMillis {
        self.shell.clock.now()
    }

    fn upgrade(weak: &Weak<Shell>) -> Option<Engine> {
        weak.upgrade().map(|shell| Engine { shell })
    }

    /// Not ready for `why`. The first reason stays, except [`STARTING`], which any other replaces.
    fn set_not_ready(&self, why: impl Into<String>) {
        let why = why.into();
        tracing::error!(reason = %why, "guard is not ready");
        if let Ok(mut g) = self.shell.not_ready.write()
            && g.as_deref().is_none_or(|w| w == STARTING)
        {
            *g = Some(why);
        }
    }

    /// Start-up begins: not ready, whatever the reason was before.
    fn mark_starting(&self) {
        if let Ok(mut g) = self.shell.not_ready.write() {
            *g = Some(STARTING.into());
        }
    }

    /// Start-up is over: ready, unless something else made Guard not ready meanwhile.
    fn clear_starting(&self) {
        if let Ok(mut g) = self.shell.not_ready.write()
            && g.as_deref() == Some(STARTING)
        {
            *g = None;
        }
    }

    /// Why Guard cannot make safe decisions now: recovery mode first, then anything else.
    fn not_ready(&self) -> Option<String> {
        if let Some(r) = self.recovery() {
            return Some(format!(
                "recovery mode ({}): {}",
                r.finding.code(),
                r.detail
            ));
        }
        self.plain_not_ready()
    }

    /// Not ready for a reason other than recovery mode.
    fn plain_not_ready(&self) -> Option<String> {
        self.shell
            .not_ready
            .read()
            .map(|g| g.clone())
            .unwrap_or_else(|_| Some("internal lock poisoned".into()))
    }

    fn recovery(&self) -> Option<Recovery> {
        self.shell.recovery.read().ok().and_then(|g| g.clone())
    }

    /// Enter recovery mode: nothing is appended (the writer stays closed) until an operator takes the
    /// exit for the finding.
    fn enter_recovery(&self, finding: Finding, anchor: Option<AnchorHead>, detail: String) {
        tracing::error!(finding = finding.code(), %detail, "recovery mode");
        if let Ok(mut g) = self.shell.recovery.write() {
            *g = Some(Recovery {
                finding,
                anchor,
                detail,
            });
        }
        // Recovery mode is the reason now; start-up is over.
        self.clear_starting();
        self.shell.notify.notify(NotificationEvent::about_guard(
            EventKind::RecoveryModeEntered,
            self.now(),
        ));
    }

    fn note_anchored(&self, head: Option<AnchorHead>) {
        if let Ok(mut g) = self.shell.anchored.lock() {
            *g = head;
        }
    }

    /// Run one anchor operation, its read-back included, under the anchor timeout (DESIGN.md section 7).
    async fn anchor_budget<T>(
        &self,
        op: impl std::future::Future<Output = Result<T, guard_kube::ClusterError>>,
    ) -> Result<T, guard_kube::ClusterError> {
        tokio::time::timeout(self.shell.opts.anchor_timeout, op)
            .await
            .unwrap_or(Err(guard_kube::ClusterError::Timeout))
    }

    /// Read the anchor, under the anchor timeout.
    async fn anchor_read(&self) -> Result<Option<AnchorHead>, guard_kube::ClusterError> {
        self.anchor_budget(self.shell.anchor.read()).await
    }

    /// Write `head` to the anchor. A write without a definite answer counts only if a read-back then
    /// finds the anchor naming `head` (DESIGN.md section 7). Write and read-back share one timeout.
    async fn anchor_write(&self, head: &AnchorHead) -> Result<(), guard_kube::ClusterError> {
        let anchor = &self.shell.anchor;
        let wrote = self
            .anchor_budget(async {
                match anchor.write(head).await {
                    Ok(()) => Ok(()),
                    Err(e) => match anchor.read().await {
                        Ok(Some(h)) if h == *head => Ok(()),
                        _ => Err(e),
                    },
                }
            })
            .await;
        if wrote.is_ok() {
            self.note_anchored(Some(head.clone()));
        }
        wrote
    }

    fn ready_check(&self) -> Result<(), ApiError> {
        match self.not_ready() {
            Some(why) => Err(ApiError::NotReady(why)),
            None => Ok(()),
        }
    }

    /// Read the kernel (a short `std` read lock; never held across an await).
    fn with_kernel<T>(&self, f: impl FnOnce(&Kernel) -> T) -> Result<T, EngineError> {
        let k = self.shell.kernel.read().map_err(poisoned)?;
        Ok(f(&k))
    }

    fn ctx(&self, now: UnixMillis) -> (UnixMillis, String, Mode) {
        (
            now,
            self.shell.opts.guard_namespace.clone(),
            self.shell.opts.mode_floor,
        )
    }

    // ---------------------------------------------------------------------------------------------
    // Start-up
    // ---------------------------------------------------------------------------------------------

    /// Start-up (DESIGN.md sections 7 and 11). Guard is not ready while it runs; if it fails before it
    /// reaches a finding, Guard stays not ready with the error as the reason.
    async fn open(&self, policy: Policy) -> Result<(), EngineError> {
        self.mark_starting();
        let r = self.open_steps(policy).await;
        if let Err(e) = &r {
            self.set_not_ready(format!("start-up failed: {e}"));
        }
        r
    }

    /// The recovery-mode checks, then replay, the genesis anchor on a fresh install, `startup`,
    /// `policy_loaded` and recovery. The writer lock is held from the moment the writer is installed
    /// until these records are written, so nothing else is appended before them.
    async fn open_steps(&self, policy: Policy) -> Result<(), EngineError> {
        if let Ok(mut g) = self.shell.start_policy.lock() {
            *g = Some(policy.clone());
        }
        let dir = self.shell.opts.state_dir.clone();
        std::fs::create_dir_all(&dir)
            .map_err(|e| EngineError::Other(format!("state directory {}: {e}", dir.display())))?;
        let contents = match guard_audit::reader::read_log(&dir) {
            Ok(c) => c,
            Err(e) => {
                let first_bad_seq = e.first_bad_seq();
                self.enter_recovery(
                    Finding::ChainBroken { first_bad_seq },
                    None,
                    format!("the audit log does not verify: {e}"),
                );
                return Ok(());
            }
        };
        if let Err(e) = guard_audit::reader::verify_records(&contents.records) {
            let first_bad_seq = e.first_bad_seq();
            self.enter_recovery(
                Finding::ChainBroken { first_bad_seq },
                None,
                format!("the audit log does not verify: {e}"),
            );
            return Ok(());
        }
        let mut anchored = match self.anchor_read().await {
            Ok(h) => h,
            Err(e) => {
                self.enter_recovery(
                    Finding::AnchorUnreadable,
                    None,
                    format!("the anchor cannot be read: {e}"),
                );
                return Ok(());
            }
        };
        self.note_anchored(anchored.clone());
        // With `audit.anchor: none` there is no anchor to check and every record counts as confirmed.
        let enforced = self.shell.anchor.kind() != "none";
        if enforced {
            let records = &contents.records;
            match &anchored {
                Some(head) if !guard_audit::reader::contains_head(records, head) => {
                    self.enter_recovery(
                        Finding::AnchorMissing,
                        anchored.clone(),
                        format!(
                            "the anchor names {head}, which the log does not contain: its tail was cut off or an older copy restored (state rollback)"
                        ),
                    );
                    return Ok(());
                }
                Some(head) => {
                    if let Some(r) = records
                        .iter()
                        .find(|r| r.seq > head.seq && r.ty == RecordType::StateReset)
                    {
                        self.enter_recovery(
                            Finding::StateResetUnconfirmed { seq: r.seq },
                            anchored.clone(),
                            format!(
                                "the state_reset at seq {} is after the anchored seq {}: unconfirmed",
                                r.seq, head.seq
                            ),
                        );
                        return Ok(());
                    }
                }
                None if records.len() > 1 => {
                    self.enter_recovery(
                        Finding::AnchorMissing,
                        None,
                        format!(
                            "the anchor is empty beside a log of {} records (state rollback, or the anchor was reset)",
                            records.len()
                        ),
                    );
                    return Ok(());
                }
                None => {}
            }
        }
        let now = self.now();
        let limit = now.saturating_add(policy.evidence.clock_skew);
        if let Some(r) = contents.records.iter().find(|r| r.ts.0 > limit.0) {
            self.enter_recovery(
                Finding::ClockAhead {
                    first_bad_seq: r.seq,
                },
                anchored.clone(),
                format!(
                    "record seq {} ({}) is ahead of the wall clock ({now}) by more than evidence.clock_skew",
                    r.seq, r.ts
                ),
            );
            return Ok(());
        }
        // Records written at start-up never go back in time: a newest record ahead of the wall clock
        // (within the skew tolerated above) sets their time.
        let now = guard_audit::reader::newest_ts(&contents.records).map_or(now, |n| now.max(n));
        let replayed = if contents.records.is_empty() {
            Ok(Kernel::new())
        } else {
            Kernel::replay(&contents.records, anchored.as_ref().map(|h| h.seq))
        };
        let kernel = match replayed {
            Ok(k) => k,
            Err(e) => {
                self.enter_recovery(
                    Finding::ReplayFailed {
                        first_bad_seq: e.seq(),
                    },
                    anchored.clone(),
                    format!("the audit log verifies but cannot be replayed: {e}"),
                );
                return Ok(());
            }
        };
        let fresh = contents.records.is_empty();
        let writer = LogWriter::open(&dir, &contents, self.shell.opts.max_file_bytes)?;
        let torn = writer.torn_moved_to().map(|p| p.display().to_string());
        if let Ok(mut g) = self.shell.newest_anchored.lock() {
            *g = contents
                .records
                .iter()
                .rev()
                .find(|r| r.ty.is_anchored())
                .map(Record::head);
        }
        let mut w = self.shell.writer.lock().await;
        *self.shell.kernel.write().map_err(poisoned)? = kernel;
        *w = Some(writer);
        if fresh {
            let uid = self
                .shell
                .cluster
                .cluster_uid()
                .await
                .map_err(|e| EngineError::Other(format!("cannot read the cluster UID: {e}")))?;
            let chain_id = format!("chain_{}", ulid::Ulid::generate());
            self.write_locked(&mut w, vec![Kernel::genesis(&chain_id, &uid, now)])
                .await?;
        }
        // A fresh install (a log that holds only genesis counts as fresh): the genesis record is
        // anchored before anything else is appended or served (DESIGN.md section 7).
        if enforced && anchored.is_none() {
            let genesis = w.as_ref().and_then(|wr| wr.last().map(Record::head));
            let Some(genesis) = genesis else {
                return Err(EngineError::Other(
                    "no genesis record after creating the log".into(),
                ));
            };
            if let Err(e) = self.anchor_write(&genesis).await {
                *w = None;
                drop(w);
                self.set_not_ready(format!(
                    "the genesis record could not be anchored ({e}); Guard tries again"
                ));
                self.spawn_genesis_retry();
                return Ok(());
            }
            anchored = Some(genesis);
        }
        let startup = RecordBody::new(
            RecordType::Startup,
            now,
            serde_json::to_value(payload::Startup {
                guard_version: self.shell.opts.version.clone(),
                anchor: self.shell.anchor.kind().into(),
                anchored_seq: anchored.as_ref().map(|h| h.seq),
            })
            .unwrap_or(Value::Null),
        );
        self.write_locked(&mut w, vec![startup]).await?;

        // The policy in force from now on, recorded at every start (DESIGN.md section 7).
        let body = self.with_kernel(|k| {
            k.policy_loaded(
                &policy,
                &self.shell.opts.policy_source,
                self.shell.opts.mode_floor,
                now,
            )
        })?;
        self.write_locked(&mut w, vec![body]).await?;

        // Recovery (DESIGN.md section 11).
        let plan: RecoveryPlan = self.with_kernel(|k| k.recover(now))?;
        let closed: Vec<String> = plan
            .records
            .iter()
            .filter_map(|r| r.action_id.clone())
            .collect();
        self.write_locked(&mut w, plan.records.clone()).await?;
        let resumed: Vec<String> = plan
            .resume_watch
            .iter()
            .chain(plan.indeterminate.iter())
            .chain(plan.commit_once.iter())
            .cloned()
            .collect();
        if torn.is_some() || !closed.is_empty() || !resumed.is_empty() {
            let rec = RecordBody::new(
                RecordType::Recovered,
                now,
                serde_json::to_value(payload::Recovered {
                    torn_tail_moved_to: torn,
                    closed,
                    resumed,
                })
                .unwrap_or(Value::Null),
            );
            self.write_locked(&mut w, vec![rec]).await?;
        }
        drop(w);

        // Indeterminate starts: observe, record, never retry.
        for id in &plan.indeterminate {
            let mutation = self.with_kernel(|k| k.started_mutation(id))?;
            let observed = match mutation {
                Some(m) => self.shell.cluster.observe_interrupted(&m).await,
                None => None,
            };
            let now = self.now();
            let mut w = self.shell.writer.lock().await;
            let body = self.with_kernel(|k| k.interrupted_result(id, observed, now))?;
            self.write_locked(&mut w, vec![body]).await?;
            drop(w);
            self.alert(AlertKind::ExecutionIndeterminate, Some(id));
            // Its window begins with the result just recorded: this watch sees all of it.
            self.spawn_watch(id.clone(), false);
        }
        // Ready before the background work starts: a recovery commit checks readiness.
        self.clear_starting();
        for id in &plan.resume_watch {
            self.spawn_watch(id.clone(), true);
        }
        for id in &plan.rejudge_worsened {
            let weak = Arc::downgrade(&self.shell);
            let id = id.clone();
            tokio::spawn(Engine::rejudge_worsened(weak, id, None));
        }
        for (orig, comp) in &plan.resume_compensation {
            let weak = Arc::downgrade(&self.shell);
            tokio::spawn(Engine::rejudge_worsened(
                weak,
                orig.clone(),
                Some(comp.clone()),
            ));
        }
        // A worsened change nobody can compensate any more: a human must look (DESIGN.md section 11).
        for id in &plan.unresolved_worsened {
            self.alert(AlertKind::CompensationBlocked, Some(id));
        }
        for id in &plan.commit_once {
            let e = self.clone();
            let id = id.clone();
            tokio::spawn(async move {
                if let Err(err) = e.commit_path(&id).await {
                    tracing::error!(action = %id, error = %err, "recovery commit failed");
                }
            });
        }
        self.spawn_ticker();
        Ok(())
    }

    // ---------------------------------------------------------------------------------------------
    // Writing
    // ---------------------------------------------------------------------------------------------

    /// Append, fsync, apply and (for anchored types) anchor each body, in order, under the writer lock
    /// the caller holds. A grant whose anchor write failed is voided by an `unconfirmed` record before
    /// the lock is released (DESIGN.md section 7).
    async fn write_locked(
        &self,
        w: &mut tokio::sync::MutexGuard<'_, Option<LogWriter>>,
        bodies: Vec<RecordBody>,
    ) -> Result<Wrote, EngineError> {
        let mut out = Wrote {
            records: Vec::new(),
            anchor_failed: false,
        };
        for body in bodies {
            let rec = self.append_apply(w, body)?;
            if rec.ty.is_anchored() {
                let head = AnchorHead {
                    seq: rec.seq,
                    hash: rec.hash.clone(),
                };
                if let Ok(mut g) = self.shell.newest_anchored.lock() {
                    *g = Some(head.clone());
                }
                let wrote = self.anchor_write(&head).await;
                if wrote.is_ok() {
                    self.anchor_reached(rec.seq);
                }
                if let Err(e) = wrote {
                    out.anchor_failed = true;
                    if rec.ty == RecordType::StopSet {
                        self.set_anchor_behind(head.clone());
                    }
                    self.shell
                        .counters
                        .anchor_failures
                        .fetch_add(1, Ordering::Relaxed);
                    tracing::error!(seq = rec.seq, error = %e, "anchor write failed");
                    self.alert(AlertKind::AnchorWriteFailing, rec.action_id.as_deref());
                    if is_grant(&rec) {
                        let now = self.now();
                        let body = self
                            .with_kernel(|k| k.unconfirmed(rec.seq, "anchor_write_failed", now))?;
                        let u = self.append_apply(w, body)?;
                        out.records.push(rec);
                        out.records.push(u);
                        continue;
                    }
                }
            }
            out.records.push(rec);
        }
        self.shell.changed.send_modify(|n| *n += 1);
        Ok(out)
    }

    fn anchor_reached(&self, seq: u64) {
        if let Ok(mut g) = self.shell.anchor_behind.lock()
            && g.as_ref().is_some_and(|h| h.seq <= seq)
        {
            *g = None;
        }
    }

    fn set_anchor_behind(&self, head: AnchorHead) {
        if let Ok(mut g) = self.shell.anchor_behind.lock()
            && g.as_ref().is_none_or(|h| h.seq < head.seq)
        {
            *g = Some(head);
        }
    }

    /// Repeat the anchor write of a `stop_set` whose write failed, outside the action lock. The
    /// repeated write names the newest record of an anchored type at that moment (DESIGN.md section 7).
    async fn repeat_anchor(&self) {
        let behind = self.shell.anchor_behind.lock().ok().and_then(|g| g.clone());
        if behind.is_none() {
            return;
        }
        // Under the writer lock, so no newer anchored record is written meanwhile; the anchor only
        // moves forward, so a newer head written since then is never undone.
        let _w = self.shell.writer.lock().await;
        let newest = self
            .shell
            .newest_anchored
            .lock()
            .ok()
            .and_then(|g| g.clone());
        let Some(head) = newest.or(behind) else {
            return;
        };
        match self.anchor_write(&head).await {
            Ok(()) => self.anchor_reached(head.seq),
            Err(e) => {
                tracing::warn!(seq = head.seq, error = %e, "anchor write for stop_set still failing");
            }
        }
    }

    fn append_apply(
        &self,
        w: &mut tokio::sync::MutexGuard<'_, Option<LogWriter>>,
        body: RecordBody,
    ) -> Result<Record, EngineError> {
        let Some(writer) = w.as_mut() else {
            return Err(EngineError::Other(format!(
                "nothing is appended: {}",
                self.not_ready()
                    .unwrap_or_else(|| "the audit log is closed".into())
            )));
        };
        let rec = match writer.append(body) {
            Ok(r) => r,
            Err(e) => {
                if writer.is_poisoned() {
                    self.set_not_ready(format!("the audit log cannot be written: {e}"));
                }
                return Err(e.into());
            }
        };
        let mut k = self.shell.kernel.write().map_err(poisoned)?;
        if let Err(e) = k.apply(&rec) {
            drop(k);
            self.set_not_ready(format!("kernel refused record seq {}: {e}", rec.seq));
            return Err(e.into());
        }
        Ok(rec)
    }

    /// Run a step function and write its records atomically under the writer lock.
    async fn step(&self, f: impl FnOnce(&Kernel) -> Vec<RecordBody>) -> Result<Wrote, EngineError> {
        let mut w = self.shell.writer.lock().await;
        let bodies = self.with_kernel(f)?;
        self.write_locked(&mut w, bodies).await
    }

    // ---------------------------------------------------------------------------------------------
    // Notifications
    // ---------------------------------------------------------------------------------------------

    fn alert(&self, kind: AlertKind, action_id: Option<&str>) {
        let now = self.now();
        let mut ev = NotificationEvent::alert(kind, now);
        if let Some(id) = action_id
            && let Ok(Some(r)) = self.with_kernel(|k| k.resource(id))
        {
            ev.action = NotificationEvent::about_action(EventKind::Alert, now, &r).action;
        }
        self.shell.notify.notify(ev);
        // A blocked compensation leaves a worsened change in place: it is also a Kubernetes Event in
        // Guard's namespace, like `OutcomeWorsened`, so it is seen without the notifier.
        if kind == AlertKind::CompensationBlocked {
            let cluster = self.shell.cluster.clone();
            let ns = self.shell.opts.guard_namespace.clone();
            let message = match action_id {
                Some(id) => format!("action {id}: the compensation is blocked; a human must look"),
                None => "a compensation is blocked; a human must look".to_string(),
            };
            tokio::spawn(async move {
                cluster
                    .publish_event(&ns, "CompensationBlocked", &message)
                    .await;
            });
        }
    }

    fn notify_action(&self, event: EventKind, id: &str, by: Option<&Principal>) {
        if let Ok(Some(r)) = self.with_kernel(|k| k.resource(id)) {
            let mut ev = NotificationEvent::about_action(event, self.now(), &r);
            if let Some(p) = by {
                ev = ev.by(p);
            }
            self.shell.notify.notify(ev);
        }
    }

    fn count_status(&self, r: &ActionResource) {
        let c = &self.shell.counters;
        match r.status {
            Status::Executed => c.executed.fetch_add(1, Ordering::Relaxed),
            Status::Failed => c.failed.fetch_add(1, Ordering::Relaxed),
            Status::Denied => c.denied.fetch_add(1, Ordering::Relaxed),
            Status::Blocked => c.blocked.fetch_add(1, Ordering::Relaxed),
            Status::PendingApproval => c.pending.fetch_add(1, Ordering::Relaxed),
        };
    }

    // ---------------------------------------------------------------------------------------------
    // The request path
    // ---------------------------------------------------------------------------------------------

    async fn read_stop(&self) -> StopRead {
        let name = self
            .with_kernel(|k| k.stop_configmap().map(str::to_owned))
            .ok()
            .flatten();
        match name {
            Some(n) => self.shell.cluster.read_stop(&n).await,
            // No policy means no decisions at all; refuse as if STOP could not be read.
            None => StopRead::Unreadable,
        }
    }

    async fn snapshot_for(&self, id: &str) -> Option<SnapshotResult> {
        let req = self
            .with_kernel(|k| k.snapshot_request(id))
            .ok()
            .flatten()?;
        Some(self.shell.cluster.snapshot(&req).await)
    }

    async fn submit_inner(
        &self,
        req: ValidatedRequest,
        idempotency_key: Option<String>,
    ) -> Result<Submitted, ApiError> {
        self.ready_check()?;
        self.shell
            .counters
            .submitted
            .fetch_add(1, Ordering::Relaxed);
        let id = format!("act_{}", ulid::Ulid::generate());

        // `status` and `list_pending` are recorded by one `read` record, without `request_received`.
        if Kernel::is_read(&req.action) {
            return self.read_action(&id, &req).await;
        }

        // Steps 1 and 2: idempotency, dedupe, request_received — one kernel step.
        let mut w = self.shell.writer.lock().await;
        let now = self.now();
        let received = self.with_kernel(|k| {
            let hash = k.action_hash_of(&req);
            let digest = guard_core::request::idempotency_digest(
                &req.principal,
                idempotency_key.as_deref(),
                req.decision_ref.as_deref(),
                &hash,
                req.dry_run,
            );
            k.receive(&id, &req, digest.as_deref(), now)
        })?;
        match received {
            Received::Replay { action_id } => {
                drop(w);
                // A repeat that arrives while the first request with that key is still being
                // processed waits for it (API.md section 10).
                let r = self.wait_answered(&action_id).await?;
                return Ok(Submitted {
                    resource: r,
                    replay: true,
                });
            }
            Received::Conflict => return Err(ApiError::IdempotencyConflict),
            Received::DuplicatePending { action_id } => {
                drop(w);
                let r = self.wait_answered(&action_id).await?;
                return Ok(Submitted {
                    resource: r,
                    replay: true,
                });
            }
            Received::Record(body) => {
                self.write_locked(&mut w, vec![*body]).await?;
            }
        }
        drop(w);

        // Steps 3 and 4: snapshot and STOP outside the writer lock, then evaluate and record.
        let snapshot = self.snapshot_for(&id).await;
        let stop = self.read_stop().await;
        let mut w = self.shell.writer.lock().await;
        let (now, ns, floor) = self.ctx(self.now());
        let evaluated = self.with_kernel(|k| {
            k.evaluate(
                &id,
                snapshot.as_ref(),
                stop,
                &EvalCtx {
                    now,
                    guard_namespace: &ns,
                    mode_floor: floor,
                },
            )
        })?;
        match evaluated {
            Evaluated::Records(bodies) => {
                let pending = bodies.iter().any(|b| b.ty == RecordType::ApprovalRequested);
                self.write_locked(&mut w, bodies).await?;
                drop(w);
                if pending {
                    self.notify_action(EventKind::ApprovalRequested, &id, None);
                }
            }
            Evaluated::Commit(body) => {
                self.write_locked(&mut w, vec![*body]).await?;
                drop(w);
                self.commit_path(&id).await?;
            }
            Evaluated::DryRun { record, mutation } => {
                self.write_locked(&mut w, vec![*record]).await?;
                drop(w);
                let answer = self
                    .shell
                    .cluster
                    .dry_run(
                        &mutation,
                        &ExecCtx {
                            action_id: Some(id.clone()),
                        },
                    )
                    .await;
                let now = self.now();
                self.step(|k| vec![k.finish_dry_run(&id, &answer, now)])
                    .await?;
            }
        }
        let r = self.resource_or_404(&id)?;
        self.count_status(&r);
        Ok(Submitted {
            resource: r,
            replay: false,
        })
    }

    /// `status` and `list_pending`: a compact `read` record, then the data in `result` (not logged).
    async fn read_action(&self, id: &str, req: &ValidatedRequest) -> Result<Submitted, ApiError> {
        let (now, ns, floor) = self.ctx(self.now());
        let allowed = self.with_kernel(|k| {
            k.read_allowed(
                req,
                &EvalCtx {
                    now,
                    guard_namespace: &ns,
                    mode_floor: floor,
                },
            )
        })?;
        let ok = allowed.is_ok();
        self.step(|k| vec![k.read(id, req, ok, now)]).await?;
        let mut r = self.resource_or_404(id)?;
        if !ok {
            return Ok(Submitted {
                resource: r,
                replay: false,
            });
        }
        let result = match (&req.action, &req.target) {
            (
                guard_core::request::ActionSel::Known {
                    name: guard_core::action::ActionName::ListPending,
                },
                _,
            ) => {
                let list = self.with_kernel(|k| {
                    k.list(
                        &req.principal,
                        &ListFilter {
                            status: Some(Status::PendingApproval),
                            limit: 200,
                            ..ListFilter::default()
                        },
                    )
                })?;
                serde_json::to_value(list).unwrap_or(Value::Null)
            }
            (_, guard_core::request::TargetSel::Known { target }) => {
                self.status_result(target).await
            }
            _ => Value::Null,
        };
        r.result = Some(result);
        Ok(Submitted {
            resource: r,
            replay: false,
        })
    }

    async fn status_result(&self, target: &guard_core::action::Target) -> Value {
        let gitops = self
            .with_kernel(|k| {
                k.state()
                    .policy
                    .as_ref()
                    .map(|p| p.gitops_detect())
                    .unwrap_or_default()
            })
            .unwrap_or_default();
        let snap = self
            .shell
            .cluster
            .snapshot(&guard_core::snapshot::SnapshotRequest {
                target: target.clone(),
                with_history: false,
                gitops,
                database: None,
            })
            .await;
        let now = self.now();
        let view = self.with_kernel(|k| k.guard_view(&target.key(), now)).ok();
        match (snap, view) {
            (SnapshotResult::Complete { snapshot }, Some(view)) => {
                match guard_core::health::status_result(&snapshot.target, view) {
                    Some(s) => serde_json::to_value(s).unwrap_or(Value::Null),
                    None => json!({"unknown": "the target could not be read"}),
                }
            }
            (SnapshotResult::Incomplete { what }, _) => json!({ "unknown": what }),
            _ => Value::Null,
        }
    }

    /// Step 6 to 8 under the action lock: fresh snapshot, commit, anchor, execute, result; then watch.
    /// The action lock for a commit: yields to a STOP or freeze that is waiting for it.
    async fn commit_lock(&self) -> tokio::sync::MutexGuard<'_, ()> {
        loop {
            let g = self.shell.action.lock().await;
            if self.shell.operator_waiting.load(Ordering::SeqCst) == 0 {
                return g;
            }
            let done = self.shell.operator_done.notified();
            drop(g);
            if self.shell.operator_waiting.load(Ordering::SeqCst) != 0 {
                done.await;
            }
        }
    }

    /// Run an operator's STOP or freeze record under the action lock, ahead of queued commits, in a
    /// task of its own (it is written even if the operator's client goes away).
    async fn operator_step(
        &self,
        f: impl FnOnce(&Kernel, UnixMillis) -> Vec<RecordBody> + Send + 'static,
    ) -> Result<Wrote, ApiError> {
        struct Waiting(Arc<Shell>);
        impl Drop for Waiting {
            fn drop(&mut self) {
                self.0.operator_waiting.fetch_sub(1, Ordering::SeqCst);
                self.0.operator_done.notify_waiters();
            }
        }
        let e = self.clone();
        tokio::spawn(async move {
            e.shell.operator_waiting.fetch_add(1, Ordering::SeqCst);
            let _waiting = Waiting(e.shell.clone());
            let _action = e.shell.action.lock().await;
            let now = e.now();
            e.step(|k| f(k, now)).await
        })
        .await
        .map_err(|err| ApiError::Internal(format!("operator task failed: {err}")))?
        .map_err(ApiError::from)
    }

    async fn commit_path(&self, id: &str) -> Result<(), EngineError> {
        let _action = self.commit_lock().await;
        // Unknown is refusal: no mutation goes out while the kernel may not match the log.
        if let Some(why) = self.not_ready() {
            return Err(EngineError::Other(format!("not ready: {why}")));
        }
        let snapshot = match self.snapshot_for(id).await {
            Some(s) => s,
            None => SnapshotResult::Incomplete {
                what: "no snapshot request for this action".into(),
            },
        };
        let stop = self.read_stop().await;
        let w = self.shell.writer.lock().await;
        let (now, ns, floor) = self.ctx(self.now());
        let committed = self.with_kernel(|k| {
            k.commit(
                id,
                &snapshot,
                stop,
                &EvalCtx {
                    now,
                    guard_namespace: &ns,
                    mode_floor: floor,
                },
            )
        })?;
        self.start_or_close(w, id, committed, None).await
    }

    /// Write `execution_started` (or the closing decision), anchor it, send the mutation, record the
    /// result. Called with the action lock held and the writer lock in `w`.
    async fn start_or_close(
        &self,
        mut w: tokio::sync::MutexGuard<'_, Option<LogWriter>>,
        id: &str,
        committed: Committed,
        compensates: Option<&str>,
    ) -> Result<(), EngineError> {
        match committed {
            Committed::Close(body) => {
                self.write_locked(&mut w, vec![*body]).await?;
                if compensates.is_some() {
                    self.alert(AlertKind::CompensationBlocked, Some(id));
                }
                Ok(())
            }
            Committed::Start { record, mutation } => {
                if let Some(why) = self.not_ready() {
                    return Err(EngineError::Other(format!("not ready: {why}")));
                }
                let wrote = self.write_locked(&mut w, vec![*record]).await?;
                let now = self.now();
                if wrote.anchor_failed {
                    let result = ExecResult::Error {
                        reason: "anchor_unavailable".into(),
                        http_status: None,
                        status_reason: None,
                        causes: Vec::new(),
                        attempts: 0,
                    };
                    let body = self.with_kernel(|k| k.applied(id, &result, now))?;
                    self.write_locked(&mut w, vec![body]).await?;
                    drop(w);
                    self.notify_action(EventKind::ActionFailed, id, None);
                    return Ok(());
                }
                // Release the writer lock while the API server answers: views and submits go on.
                // The action lock (held by the caller) keeps mutations one at a time.
                drop(w);
                let result = self.execute(id, &mutation).await;
                let mut w = self.shell.writer.lock().await;
                let now = self.now();
                let body = self.with_kernel(|k| k.applied(id, &result, now))?;
                self.write_locked(&mut w, vec![body]).await?;
                drop(w);
                let ok = matches!(result, ExecResult::Ok { .. });
                self.notify_action(
                    match (ok, compensates.is_some()) {
                        (true, true) => EventKind::CompensationExecuted,
                        (true, false) => EventKind::ActionExecuted,
                        _ => EventKind::ActionFailed,
                    },
                    id,
                    None,
                );
                if !ok {
                    self.shell.counters.failed.fetch_add(1, Ordering::Relaxed);
                }
                if matches!(
                    result,
                    ExecResult::Ok { .. }
                        | ExecResult::Timeout { .. }
                        | ExecResult::Indeterminate { .. }
                ) {
                    self.spawn_watch(id.to_owned(), false);
                }
                Ok(())
            }
        }
    }

    async fn execute(&self, id: &str, mutation: &Mutation) -> ExecResult {
        self.shell
            .cluster
            .execute(
                mutation,
                &ExecCtx {
                    action_id: Some(id.to_owned()),
                },
            )
            .await
    }

    // ---------------------------------------------------------------------------------------------
    // Outcome verification and compensation (DESIGN.md section 10)
    // ---------------------------------------------------------------------------------------------

    /// Start the outcome watcher of `id`. `resumed` says that the window began under an earlier
    /// Guard process (recovery found it open).
    fn spawn_watch(&self, id: String, resumed: bool) {
        let weak = Arc::downgrade(&self.shell);
        tokio::spawn(async move {
            if let Err(err) = Engine::watch(weak, &id, resumed).await {
                tracing::error!(action = %id, error = %err, "outcome watch failed");
            }
        });
    }

    fn sample_interval(&self) -> Duration {
        Duration::from_millis(
            u64::try_from(self.shell.opts.sample_interval.0.max(10)).unwrap_or(10),
        )
    }

    /// The outcome watcher. It holds the engine only while it works, never across a sleep, so an
    /// engine whose last handle is dropped stops (and releases the log) without waiting for windows.
    async fn watch(weak: Weak<Shell>, id: &str, resumed: bool) -> Result<(), EngineError> {
        let Some(e) = Engine::upgrade(&weak) else {
            return Ok(());
        };
        let Some(plan) = e.with_kernel(|k| k.outcome_plan(id))? else {
            return Ok(());
        };
        let interval = e.sample_interval();
        drop(e);
        let mut samples: Vec<Sample> = Vec::new();
        let mut watched = Watched {
            last_read_at: None,
            interval,
            resumed,
        };
        loop {
            let Some(e) = Engine::upgrade(&weak) else {
                return Ok(());
            };
            let now = e.now();
            drop(e);
            if now.0 >= plan.ends_at.0 {
                break;
            }
            let left =
                Duration::from_millis(u64::try_from((plan.ends_at.0 - now.0).max(1)).unwrap_or(1));
            if left < interval / 2 {
                // Too close to the previous sample to count as a second observation: a blip seen
                // twice within a moment must not read as two worse samples. Wait out the window.
                tokio::time::sleep(left).await;
                continue;
            }
            tokio::time::sleep(interval.min(left)).await;
            let Some(e) = Engine::upgrade(&weak) else {
                return Ok(());
            };
            // A read that failed is skipped, not taken as "the target disappeared": one API hiccup
            // must not turn a worsened outcome into `unknown` and suppress its compensation. Reads
            // that fail until the window ends are another matter: see [`Watched::caps`].
            match e.sample_outcome(id, &plan.target).await {
                Ok(s) => {
                    samples.push(s);
                    watched.last_read_at = Some(e.now());
                }
                Err(err) => tracing::warn!(action = %id, error = %err, "outcome sample failed"),
            }
        }
        let Some(e) = Engine::upgrade(&weak) else {
            return Ok(());
        };
        e.finish_watch(id, &plan, &samples, &watched).await
    }

    /// One outcome sample of `id`'s target. terminate_db_connections is judged on the database it
    /// acted on (the entry recorded in its started mutation), every other action on its target.
    async fn sample_outcome(
        &self,
        id: &str,
        target: &guard_core::action::Target,
    ) -> Result<Sample, guard_kube::ClusterError> {
        if let Ok(Some(m @ Mutation::TerminateDb { .. })) =
            self.with_kernel(|k| k.started_mutation(id))
        {
            return self.shell.cluster.sample_database(&m).await;
        }
        self.shell.cluster.sample(target).await
    }

    async fn finish_watch(
        &self,
        id: &str,
        plan: &guard_core::kernel::OutcomePlan,
        samples: &[Sample],
        watched: &Watched,
    ) -> Result<(), EngineError> {
        let judged = guard_core::verdict::judge(&plan.before, samples, plan.desired_after);
        let (verdict, why) = match watched.caps(judged.0, plan.ends_at) {
            Some(why) => (Verdict::Unknown, Some(why.to_string())),
            None => judged,
        };
        let after = samples.last().cloned().flatten();
        let now = self.now();
        // The ticker may have closed this window as unknown while the watcher was late: one execution
        // has one outcome record, and a verdict that was not recorded is not announced.
        let wrote = self
            .step(|k| {
                if k.awaits_outcome(id) {
                    vec![k.observed(id, verdict, why.as_deref(), after.as_ref(), samples, now)]
                } else {
                    Vec::new()
                }
            })
            .await?;
        if wrote.records.is_empty() {
            tracing::warn!(action = %id, "the outcome window was closed before the watcher finished");
            return Ok(());
        }
        if verdict == Verdict::Worsened {
            self.shell
                .counters
                .outcomes_worsened
                .fetch_add(1, Ordering::Relaxed);
            self.notify_action(EventKind::OutcomeWorsened, id, None);
            self.shell
                .cluster
                .publish_event(
                    &self.shell.opts.guard_namespace,
                    "OutcomeWorsened",
                    &format!("action {id}: the target is worse after the action"),
                )
                .await;
            self.compensate(id).await?;
        }
        Ok(())
    }

    async fn compensate(&self, original: &str) -> Result<(), EngineError> {
        if !self.with_kernel(|k| k.wants_compensation(original))? {
            return Ok(());
        }
        let comp_id = format!("act_{}", ulid::Ulid::generate());
        let now = self.now();
        self.step(|k| vec![k.compensation_received(original, &comp_id, now)])
            .await?;
        self.commit_compensation_path(original, &comp_id).await
    }

    /// Commit a received compensation: snapshot, STOP, the kernel's commit, then execute.
    async fn commit_compensation_path(
        &self,
        original: &str,
        comp_id: &str,
    ) -> Result<(), EngineError> {
        let comp_id = comp_id.to_string();
        let _action = self.commit_lock().await;
        if let Some(why) = self.not_ready() {
            return Err(EngineError::Other(format!("not ready: {why}")));
        }
        let snapshot = self
            .snapshot_for(&comp_id)
            .await
            .unwrap_or(SnapshotResult::Incomplete {
                what: "no snapshot request for the compensation".into(),
            });
        let stop = self.read_stop().await;
        let w = self.shell.writer.lock().await;
        let (now, ns, floor) = self.ctx(self.now());
        let committed = self.with_kernel(|k| {
            k.commit_compensation(
                &comp_id,
                &snapshot,
                stop,
                &EvalCtx {
                    now,
                    guard_namespace: &ns,
                    mode_floor: floor,
                },
            )
        })?;
        self.start_or_close(w, &comp_id, committed, Some(original))
            .await
    }

    /// After a restart: compensate only on a verdict computed again from live state (two samples ten
    /// seconds apart) against the before-snapshot in `execution_started`. `pending` is a compensation
    /// that was received but not started before the restart: it is committed if the target is still
    /// worse, and closed otherwise. Anything that cannot be re-judged raises an alert.
    async fn rejudge_worsened(weak: Weak<Shell>, id: String, pending: Option<String>) {
        let Some(e) = Engine::upgrade(&weak) else {
            return;
        };
        let plan = e.with_kernel(|k| k.outcome_plan(&id)).ok().flatten();
        let Some(plan) = plan else {
            e.abandon_compensation(pending.as_deref(), "cannot_rejudge")
                .await;
            e.alert(AlertKind::CompensationBlocked, Some(&id));
            return;
        };
        let interval = e.sample_interval();
        drop(e);
        // Two successful samples, `interval` apart; failed reads are retried a few times.
        let mut samples: Vec<Sample> = Vec::new();
        for attempt in 0..6 {
            if samples.len() == 2 {
                break;
            }
            if attempt > 0 {
                tokio::time::sleep(interval).await;
            }
            let Some(e) = Engine::upgrade(&weak) else {
                return;
            };
            match e.sample_outcome(&id, &plan.target).await {
                Ok(s) => samples.push(s),
                Err(err) => tracing::warn!(action = %id, error = %err, "re-judge sample failed"),
            }
        }
        let Some(e) = Engine::upgrade(&weak) else {
            return;
        };
        let (verdict, _) = guard_core::verdict::judge(&plan.before, &samples, plan.desired_after);
        if verdict == Verdict::Worsened {
            let done = match &pending {
                Some(comp) => e.commit_compensation_path(&id, comp).await,
                None => e.compensate(&id).await,
            };
            if let Err(err) = done {
                tracing::error!(action = %id, error = %err, "compensation after restart failed");
                e.alert(AlertKind::CompensationBlocked, Some(&id));
            }
        } else {
            e.abandon_compensation(pending.as_deref(), "not_worsened_after_restart")
                .await;
            e.alert(AlertKind::CompensationBlocked, Some(&id));
        }
    }

    /// Close a compensation that recovery decided not to run (its original closes with it).
    async fn abandon_compensation(&self, comp: Option<&str>, why: &str) {
        let Some(comp) = comp else {
            return;
        };
        let now = self.now();
        if let Err(err) = self
            .step(|k| vec![k.compensation_interrupted(comp, why, now)])
            .await
        {
            tracing::error!(action = %comp, error = %err, "cannot close a compensation");
        }
    }

    // ---------------------------------------------------------------------------------------------
    // Background
    // ---------------------------------------------------------------------------------------------

    /// The ticker holds the engine only during a tick: it ends when the last handle is dropped.
    fn spawn_ticker(&self) {
        if self.shell.ticker_started.swap(true, Ordering::SeqCst) {
            return;
        }
        let weak = Arc::downgrade(&self.shell);
        let period = self.shell.opts.tick_interval;
        tokio::spawn(async move {
            let mut t = tokio::time::interval(period);
            t.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);
            loop {
                t.tick().await;
                let Some(e) = Engine::upgrade(&weak) else {
                    return;
                };
                if e.not_ready().is_some() {
                    continue;
                }
                e.repeat_anchor().await;
                e.publish_head().await;
                let now = e.now();
                match e.step(|k| k.tick(now)).await {
                    Ok(wrote) => {
                        for r in &wrote.records {
                            if r.ty == RecordType::ApprovalExpired
                                && let Some(id) = &r.action_id
                            {
                                e.notify_action(EventKind::ApprovalExpired, id, None);
                            }
                        }
                    }
                    Err(err) => tracing::error!(error = %err, "tick failed"),
                }
            }
        });
    }

    /// Publish the audit head outside the log when it is due and has moved (DESIGN.md section 7):
    /// a JSON line on standard output, the notifier (`anchor_published`) and a Kubernetes Event in
    /// Guard's namespace; then an `anchor` record notes the publication.
    async fn publish_head(&self) {
        let Some(every) = self.shell.opts.publish_every else {
            return;
        };
        let last = *self
            .shell
            .published
            .lock()
            .unwrap_or_else(|e| e.into_inner());
        if last.is_some_and(|(at, _)| at.elapsed() < every) {
            return;
        }
        let Ok(Some(head)) = self.with_kernel(|k| k.state().head.clone()) else {
            return;
        };
        // Nothing new since the last publication (the head is the anchor record that noted it).
        if last.is_some_and(|(_, seq)| seq == head.seq) {
            return;
        }
        let published_to = vec![
            "stdout".to_string(),
            "notifier".to_string(),
            "kubernetes_event".to_string(),
        ];
        println!(
            "{}",
            json!({"anchor_published": {"seq": head.seq, "hash": head.hash}})
        );
        let now = self.now();
        let mut ev = NotificationEvent::about_guard(EventKind::AnchorPublished, now);
        ev.anchor = Some(head.clone());
        self.shell.notify.notify(ev);
        self.shell
            .cluster
            .publish_event(
                &self.shell.opts.guard_namespace,
                "AuditHeadPublished",
                &format!("audit head {}:{}", head.seq, head.hash),
            )
            .await;
        let data = serde_json::to_value(payload::AnchorPublished {
            head: head.clone(),
            published_to,
        })
        .unwrap_or(Value::Null);
        let rec = |k: &Kernel| {
            let t = self.now().max(k.state().high_ts);
            vec![RecordBody::new(RecordType::Anchor, t, data)]
        };
        match self.step(rec).await {
            Ok(wrote) => {
                let seq = wrote.records.last().map_or(head.seq, |r| r.seq);
                *self
                    .shell
                    .published
                    .lock()
                    .unwrap_or_else(|e| e.into_inner()) = Some((tokio::time::Instant::now(), seq));
            }
            Err(err) => tracing::error!(error = %err, "cannot record the published head"),
        }
    }

    /// Wait until `id` changes from `pending` (or `deadline`), for tests and long-poll.
    pub async fn wait_closed(&self, id: &str, deadline: Duration) -> Option<ActionResource> {
        let mut rx = self.shell.changed.subscribe();
        let until = tokio::time::Instant::now() + deadline;
        loop {
            let r = self.with_kernel(|k| k.resource(id)).ok().flatten()?;
            if r.status != Status::PendingApproval {
                return Some(r);
            }
            if tokio::time::timeout_at(until, rx.changed()).await.is_err() {
                return Some(r);
            }
        }
    }

    /// The resource of `id` once it has a status (its first request has been answered). The first
    /// request is bounded by the snapshot, anchor and executor timeouts, so this waits at most
    /// [`REPLAY_WAIT`].
    async fn wait_answered(&self, id: &str) -> Result<ActionResource, ApiError> {
        let mut rx = self.shell.changed.subscribe();
        let until = tokio::time::Instant::now() + REPLAY_WAIT;
        loop {
            if let Some(r) = self.with_kernel(|k| k.resource(id))? {
                return Ok(r);
            }
            if tokio::time::timeout_at(until, rx.changed()).await.is_err() {
                return Err(ApiError::NotReady(
                    "the first request with this idempotency key is still being processed".into(),
                ));
            }
        }
    }

    /// Long-poll (API.md section 5): wait until the `status` or the `outcome.verdict` of `seen`'s
    /// action differs from `seen`, or `deadline` passes; then return the current resource either way.
    async fn wait_changed(
        &self,
        seen: ActionResource,
        deadline: Duration,
    ) -> Result<ActionResource, ApiError> {
        let verdict = |r: &ActionResource| r.outcome.as_ref().map(|o| o.verdict);
        let mut rx = self.shell.changed.subscribe();
        let until = tokio::time::Instant::now() + deadline;
        loop {
            let r = self.resource_or_404(&seen.id)?;
            if r.status != seen.status || verdict(&r) != verdict(&seen) {
                return Ok(r);
            }
            if tokio::time::timeout_at(until, rx.changed()).await.is_err() {
                return Ok(r);
            }
        }
    }

    /// Wait until the outcome of `id` is recorded (tests).
    pub async fn wait_outcome(&self, id: &str, deadline: Duration) -> Option<ActionResource> {
        let mut rx = self.shell.changed.subscribe();
        let until = tokio::time::Instant::now() + deadline;
        loop {
            let r = self.with_kernel(|k| k.resource(id)).ok().flatten()?;
            if r.outcome
                .as_ref()
                .is_some_and(|o| o.verdict != guard_core::resource::VerdictView::Pending)
            {
                return Some(r);
            }
            if tokio::time::timeout_at(until, rx.changed()).await.is_err() {
                return Some(r);
            }
        }
    }

    /// An operator decision; on approval the commit follows.
    async fn decide_inner(
        &self,
        operator: &Principal,
        id: &str,
        approve: bool,
        shown_hash: &str,
        message: Option<String>,
    ) -> Result<ActionResource, ApiError> {
        self.ready_check()?;
        let mut w = self.shell.writer.lock().await;
        let now = self.now();
        let decided = self.with_kernel(|k| {
            k.decide(id, operator, approve, shown_hash, message.as_deref(), now)
        })?;
        match decided {
            Err(refused) => {
                let body = self.with_kernel(|k| k.decide_rejected(id, operator, &refused, now))?;
                self.write_locked(&mut w, vec![body]).await?;
                Err(refusal(&refused))
            }
            Ok(body) => {
                let wrote = self.write_locked(&mut w, vec![body]).await?;
                drop(w);
                if wrote.anchor_failed && approve {
                    return Err(ApiError::Refused {
                        code: "anchor_unavailable".into(),
                        message: "the approval could not be anchored; the request stays pending"
                            .into(),
                    });
                }
                self.notify_action(EventKind::ApprovalDecided, id, Some(operator));
                if approve {
                    self.commit_path(id).await?;
                }
                let r = self.resource_or_404(id)?;
                self.count_status(&r);
                Ok(r)
            }
        }
    }

    fn resource_or_404(&self, id: &str) -> Result<ActionResource, ApiError> {
        self.with_kernel(|k| k.resource(id))?
            .ok_or(ApiError::NotFound)
    }

    fn card(&self, r: ActionResource) -> Result<ApprovalCard, ApiError> {
        let now = self.now();
        let (verified, claimed, live_gates) = self.with_kernel(|k| {
            (
                k.verified_view(&r.id),
                k.claimed_view(&r.id),
                k.live_gates(&r.id, now),
            )
        })?;
        Ok(ApprovalCard {
            resource: r,
            verified,
            claimed,
            live_gates,
        })
    }

    async fn guard_status(&self) -> GuardStatus {
        let now = self.now();
        let mut st = self
            .with_kernel(|k| {
                let s = k.state();
                GuardStatus {
                    ready: true,
                    recovery_mode: None,
                    recovery_detail: None,
                    not_ready: None,
                    anchored: None,
                    stop: s.stop.is_some(),
                    stop_configmap: k.stop_configmap().map(str::to_owned),
                    freeze_until: s
                        .runtime_freeze
                        .as_ref()
                        .filter(|f| f.until.0 > now.0)
                        .map(|f| f.until.to_rfc3339_secs()),
                    mode: s
                        .policy
                        .as_ref()
                        .map(|p| p.mode.stricter(s.mode_floor).as_str().to_owned())
                        .unwrap_or_else(|| "unknown".into()),
                    admission_validation_actions: self
                        .shell
                        .opts
                        .admission_validation_actions
                        .clone(),
                    admission_observing_only: !self
                        .shell
                        .opts
                        .admission_validation_actions
                        .iter()
                        .any(|a| a == "Deny"),
                    admission_stop: self.shell.opts.admission_stop,
                    head: s.head.clone(),
                    anchor: self.shell.anchor.kind().into(),
                    pending: s.actions.values().filter(|a| a.is_pending()).count(),
                    policy_sha256: s.policy_sha256.clone(),
                }
            })
            .unwrap_or_else(|_| GuardStatus {
                ready: false,
                recovery_mode: None,
                recovery_detail: None,
                not_ready: Some("internal lock poisoned".into()),
                anchored: None,
                stop: true,
                stop_configmap: None,
                freeze_until: None,
                mode: "unknown".into(),
                admission_validation_actions: Vec::new(),
                admission_observing_only: true,
                admission_stop: self.shell.opts.admission_stop,
                head: None,
                anchor: self.shell.anchor.kind().into(),
                pending: 0,
                policy_sha256: String::new(),
            });
        if self.shell.anchor.kind() != "none" {
            st.anchored = self.shell.anchored.lock().ok().and_then(|g| g.clone());
        }
        if self.state_unknown() {
            // Nothing was replayed: STOP reads as set (nothing runs), and no freeze or pending
            // approval is claimed.
            st.stop = true;
            st.freeze_until = None;
            st.pending = 0;
        }
        if let Some(r) = self.recovery() {
            st.ready = false;
            st.recovery_mode = Some(r.finding.code().to_string());
            st.recovery_detail = Some(r.detail);
        } else if let Some(why) = self.plain_not_ready() {
            st.ready = false;
            st.not_ready = Some(why);
        }
        st
    }

    /// The kernel does not hold the log's state: recovery mode, or start-up has not replayed the log.
    fn state_unknown(&self) -> bool {
        self.recovery().is_some()
            || (self.plain_not_ready().is_some()
                && self
                    .with_kernel(|k| k.state().head.is_none())
                    .unwrap_or(true))
    }

    fn operator_only(p: &Principal) -> Result<(), ApiError> {
        if p.is_operator() {
            Ok(())
        } else {
            Err(ApiError::WrongCredentialClass)
        }
    }
}

/// Records that grant something and are voided when their anchor write fails.
/// `GET /v1/policy` (API.md section 15): the policy as it applies to `principal`. Only the caller's
/// own tiers and namespaces; no other requesters, databases, freezes or STOP settings.
fn effective_policy(
    p: &Policy,
    principal: &Principal,
    floor: Mode,
    policy_sha256: Option<&str>,
) -> Value {
    let me = p.requester(&principal.to_string());
    let mode = if floor > p.mode { floor } else { p.mode };
    let namespaces: Vec<&String> = p
        .namespaces
        .allow
        .iter()
        .filter(|n| me.is_some_and(|r| r.namespaces.matches(n)))
        .collect();
    let mut actions = serde_json::Map::new();
    if let Value::Object(all) = serde_json::to_value(&p.actions).unwrap_or(Value::Null) {
        for (name, mut settings) in all {
            let tier = settings
                .get("tier")
                .and_then(Value::as_str)
                .unwrap_or("deny");
            let tier = match me {
                None => "deny",
                Some(r) if !r.actions.matches(&name) => "deny",
                Some(r) if r.always_require_approval && tier == "auto" => "approval",
                Some(_) => tier,
            }
            .to_string();
            if let Value::Object(m) = &mut settings {
                m.insert("tier".into(), Value::String(tier));
            }
            actions.insert(name, settings);
        }
    }
    json!({
        "mode": mode.as_str(),
        "namespaces": namespaces,
        "actions": actions,
        "policy_sha256": policy_sha256,
    })
}

fn is_grant(rec: &Record) -> bool {
    match rec.ty {
        RecordType::StopCleared | RecordType::FreezeCleared => true,
        RecordType::ApprovalDecided => rec
            .data
            .get("approve")
            .or_else(|| rec.data.get("approved"))
            .and_then(Value::as_bool)
            .unwrap_or(true),
        _ => false,
    }
}

fn refusal(r: &DecideRefusal) -> ApiError {
    let code = match r {
        DecideRefusal::NotFound => return ApiError::NotFound,
        DecideRefusal::NotPending => "not_pending",
        DecideRefusal::Expired => "approval_expired",
        DecideRefusal::HashMismatch => "hash_mismatch",
        DecideRefusal::NotOperator => "wrong_credential_class",
        DecideRefusal::SelfApproval => "self_approval",
    };
    ApiError::Refused {
        code: code.into(),
        message: r.to_string(),
    }
}

#[async_trait]
impl GuardApi for Engine {
    async fn submit(
        &self,
        req: ValidatedRequest,
        idempotency_key: Option<String>,
    ) -> Result<Submitted, ApiError> {
        // A client that disconnects drops this future; the submission (and any mutation it starts)
        // still runs to its result, outcome watch and compensation.
        let e = self.clone();
        tokio::spawn(async move { e.submit_inner(req, idempotency_key).await })
            .await
            .map_err(|err| ApiError::Internal(format!("submission task failed: {err}")))?
    }

    async fn record_rejection(&self, principal: &Principal, code: &str, body: &[u8]) {
        if self.not_ready().is_some() {
            return;
        }
        let now = self.now();
        let data = payload::RequestRejected {
            principal: principal.to_string(),
            code: code.into(),
            body_sha256: guard_audit::sha256_tagged(body),
            detail: None,
        };
        let data = serde_json::to_value(data).unwrap_or(Value::Null);
        // The time is taken under the writer lock and never before the newest record.
        let rec = |k: &Kernel| {
            let t = self.now().max(now).max(k.state().high_ts);
            vec![RecordBody::new(RecordType::RequestRejected, t, data)]
        };
        if let Err(e) = self.step(rec).await {
            tracing::error!(error = %e, "cannot record a rejection");
        }
    }

    async fn get(
        &self,
        principal: &Principal,
        id: &str,
        wait: Option<Duration>,
    ) -> Result<ActionResource, ApiError> {
        let r = self.resource_or_404(id)?;
        // The caller's own actions, and the compensations of its actions (API.md section 4); an
        // operator may read any.
        let me = principal.to_string();
        let owner = match &r.compensates {
            Some(orig) => self
                .with_kernel(|k| k.resource(orig))?
                .map(|o| o.requester.id),
            None => Some(r.requester.id.clone()),
        };
        if owner.as_deref() != Some(me.as_str()) && !principal.is_operator() {
            return Err(ApiError::NotFound);
        }
        match wait {
            Some(d) if !d.is_zero() => self.wait_changed(r, d).await,
            _ => Ok(r),
        }
    }

    async fn list(
        &self,
        principal: &Principal,
        filter: ListFilter,
    ) -> Result<ActionList, ApiError> {
        Ok(self.with_kernel(|k| k.list(principal, &filter))?)
    }

    async fn policy_view(&self, principal: &Principal) -> Result<Value, ApiError> {
        let floor = self.shell.opts.mode_floor;
        let v = self.with_kernel(|k| {
            k.state().policy.as_ref().map(|p| {
                effective_policy(p, principal, floor, Some(k.state().policy_sha256.as_str()))
            })
        })?;
        v.ok_or_else(|| ApiError::NotReady("no policy loaded".into()))
    }

    async fn version(&self, principal: &Principal) -> Result<VersionInfo, ApiError> {
        let (sha, chain) =
            self.with_kernel(|k| (k.state().policy_sha256.clone(), k.state().chain_id.clone()))?;
        Ok(VersionInfo {
            version: self.shell.opts.version.clone(),
            api: "v1".into(),
            policy_sha256: sha,
            chain_id: chain,
            principal: principal.to_string(),
        })
    }

    async fn pending(&self) -> Result<Vec<ApprovalCard>, ApiError> {
        let ids: Vec<String> = self.with_kernel(|k| {
            k.state()
                .actions
                .iter()
                .filter(|(_, a)| a.is_pending())
                .map(|(id, _)| id.clone())
                .collect()
        })?;
        let mut cards = Vec::new();
        for id in ids {
            if let Some(r) = self.with_kernel(|k| k.resource(&id))? {
                cards.push(self.card(r)?);
            }
        }
        Ok(cards)
    }

    async fn show(&self, id: &str) -> Result<ApprovalCard, ApiError> {
        let r = self.resource_or_404(id)?;
        self.card(r)
    }

    async fn decide(
        &self,
        operator: &Principal,
        id: &str,
        approve: bool,
        shown_hash: &str,
        message: Option<String>,
    ) -> Result<ActionResource, ApiError> {
        // Like submit: an approval runs to its result even if the operator's client goes away.
        let e = self.clone();
        let (operator, id, shown_hash) = (operator.clone(), id.to_string(), shown_hash.to_string());
        tokio::spawn(async move {
            e.decide_inner(&operator, &id, approve, &shown_hash, message)
                .await
        })
        .await
        .map_err(|err| ApiError::Internal(format!("decision task failed: {err}")))?
    }

    async fn stop(
        &self,
        operator: &Principal,
        message: Option<String>,
    ) -> Result<GuardStatus, ApiError> {
        Self::operator_only(operator)?;
        // STOP takes the action lock: it is recorded either before a commit's last check or after
        // the mutation's result, never between them (DESIGN.md section 4). Run in its own task so
        // the record is written even if the operator's client goes away while it waits.
        let op = operator.clone();
        self.operator_step(move |k, now| vec![k.stop_set(&op, message.as_deref(), now)])
            .await?;
        let now = self.now();
        self.shell
            .notify
            .notify(NotificationEvent::about_guard(EventKind::StopSet, now).by(operator));
        Ok(self.guard_status().await)
    }

    async fn resume(&self, operator: &Principal) -> Result<GuardStatus, ApiError> {
        Self::operator_only(operator)?;
        self.ready_check()?;
        let now = self.now();
        let wrote = self.step(|k| vec![k.stop_cleared(operator, now)]).await?;
        if wrote.anchor_failed {
            return Err(ApiError::Refused {
                code: "anchor_unavailable".into(),
                message: "STOP stays set: the resume could not be anchored".into(),
            });
        }
        self.shell
            .notify
            .notify(NotificationEvent::about_guard(EventKind::StopCleared, now).by(operator));
        Ok(self.guard_status().await)
    }

    async fn freeze(
        &self,
        operator: &Principal,
        duration: Dur,
        message: Option<String>,
    ) -> Result<GuardStatus, ApiError> {
        Self::operator_only(operator)?;
        let op = operator.clone();
        self.operator_step(move |k, now| {
            let until = now.saturating_add(duration);
            vec![k.freeze_set(&op, until, message.as_deref(), now)]
        })
        .await?;
        let now = self.now();
        self.shell
            .notify
            .notify(NotificationEvent::about_guard(EventKind::FreezeSet, now).by(operator));
        Ok(self.guard_status().await)
    }

    async fn unfreeze(&self, operator: &Principal) -> Result<GuardStatus, ApiError> {
        Self::operator_only(operator)?;
        self.ready_check()?;
        let now = self.now();
        let wrote = self.step(|k| vec![k.freeze_cleared(operator, now)]).await?;
        if wrote.anchor_failed {
            return Err(ApiError::Refused {
                code: "anchor_unavailable".into(),
                message: "the freeze stays: the unfreeze could not be anchored".into(),
            });
        }
        self.shell
            .notify
            .notify(NotificationEvent::about_guard(EventKind::FreezeCleared, now).by(operator));
        Ok(self.guard_status().await)
    }

    async fn status(&self) -> GuardStatus {
        self.guard_status().await
    }

    async fn audit_head(&self) -> Option<AnchorHead> {
        self.with_kernel(|k| k.state().head.clone()).ok().flatten()
    }

    async fn audit_show(&self, seq: u64) -> Result<Record, ApiError> {
        let dir = self.shell.opts.state_dir.clone();
        let contents = tokio::task::spawn_blocking(move || guard_audit::reader::read_log(&dir))
            .await
            .map_err(|e| ApiError::Internal(e.to_string()))?
            .map_err(|e| ApiError::NotReady(e.to_string()))?;
        contents
            .records
            .into_iter()
            .find(|r| r.seq == seq)
            .ok_or(ApiError::NotFound)
    }

    async fn audit_verify(&self) -> Result<Option<AnchorHead>, ApiError> {
        let dir = self.shell.opts.state_dir.clone();
        let anchored = self
            .shell
            .anchor
            .read()
            .await
            .map_err(|e| ApiError::NotReady(e.to_string()))?;
        tokio::task::spawn_blocking(move || {
            guard_audit::reader::verify_dir(&dir, anchored.as_ref())
        })
        .await
        .map_err(|e| ApiError::Internal(e.to_string()))?
        .map_err(|e| ApiError::Refused {
            code: "audit_verify_failed".into(),
            message: e.to_string(),
        })
    }

    async fn accept_loss(&self, operator: &Principal) -> Result<GuardStatus, ApiError> {
        Self::operator_only(operator)?;
        self.accept_loss_inner(operator).await
    }

    fn ready(&self) -> Result<(), String> {
        match self.not_ready() {
            Some(why) => Err(why),
            None => Ok(()),
        }
    }

    fn metrics(&self) -> String {
        let c = &self.shell.counters;
        let g = |a: &AtomicU64| a.load(Ordering::Relaxed);
        let ready = u8::from(self.not_ready().is_none());
        let recovery = u8::from(self.recovery().is_some());
        let stop = if self.state_unknown() {
            1
        } else {
            self.with_kernel(|k| u8::from(k.state().stop.is_some()))
                .unwrap_or(1)
        };
        format!(
            "# TYPE guard_ready gauge\nguard_ready {ready}\n\
             # TYPE guard_recovery_mode gauge\nguard_recovery_mode {recovery}\n\
             # TYPE guard_stop gauge\nguard_stop {stop}\n\
             # TYPE guard_actions_submitted_total counter\nguard_actions_submitted_total {}\n\
             # TYPE guard_actions_total counter\n\
             guard_actions_total{{status=\"executed\"}} {}\n\
             guard_actions_total{{status=\"failed\"}} {}\n\
             guard_actions_total{{status=\"denied\"}} {}\n\
             guard_actions_total{{status=\"blocked\"}} {}\n\
             guard_actions_total{{status=\"pending_approval\"}} {}\n\
             # TYPE guard_outcomes_worsened_total counter\nguard_outcomes_worsened_total {}\n\
             # TYPE guard_anchor_write_failures_total counter\nguard_anchor_write_failures_total {}\n",
            g(&c.submitted),
            g(&c.executed),
            g(&c.failed),
            g(&c.denied),
            g(&c.blocked),
            g(&c.pending),
            g(&c.outcomes_worsened),
            g(&c.anchor_failures),
        )
    }
}
