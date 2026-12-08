//! Leaving recovery mode (DESIGN.md section 7): `guard audit accept-loss`, and running start-up again
//! after it or after a genesis record that could not be anchored.

use super::{Engine, EngineError, Finding, Recovery, Shell};
use crate::api::{ApiError, GuardStatus};
use crate::notifier::{EventKind, NotificationEvent};
use guard_audit::payload;
use guard_audit::writer::LogWriter;
use guard_audit::{AnchorHead, RecordType};
use guard_core::kernel::Kernel;
use guard_core::principal::Principal;
use std::sync::atomic::Ordering;
use std::sync::{Arc, Weak};

fn refused(code: &str, message: impl Into<String>) -> ApiError {
    ApiError::Refused {
        code: code.into(),
        message: message.into(),
    }
}

impl Engine {
    /// Run start-up again from the log on disk: Guard is marked not ready (start-up is running), then the
    /// writer is closed, the kernel emptied and the recovery finding cleared. If start-up fails, Guard
    /// stays not ready with that error. The caller holds `reopening`.
    async fn reopen(&self) -> Result<(), EngineError> {
        let policy = self
            .shell
            .start_policy
            .lock()
            .ok()
            .and_then(|g| g.clone())
            .ok_or_else(|| EngineError::Other("no start-up policy".into()))?;
        self.mark_starting();
        *self.shell.writer.lock().await = None;
        *self.shell.kernel.write().map_err(super::poisoned)? = Kernel::new();
        if let Ok(mut g) = self.shell.recovery.write() {
            *g = None;
        }
        self.open(policy).await
    }

    /// The genesis record of a fresh install could not be anchored: Guard is not ready, and runs start-up
    /// again every tick interval until it is ready or in recovery mode (DESIGN.md section 7). One task
    /// at a time: a start-up run by this task that fails again does not start another.
    pub(super) fn spawn_genesis_retry(&self) {
        if self.shell.genesis_retry.swap(true, Ordering::SeqCst) {
            return;
        }
        let weak: Weak<Shell> = Arc::downgrade(&self.shell);
        let period = self.shell.opts.tick_interval;
        tokio::spawn(async move {
            loop {
                tokio::time::sleep(period).await;
                let Some(e) = Engine::upgrade(&weak) else {
                    return;
                };
                let _one = e.shell.reopening.lock().await;
                if e.recovery().is_some() || e.plain_not_ready().is_none() {
                    // Ready, or recovery mode: either way this retry is done.
                    e.shell.genesis_retry.store(false, Ordering::SeqCst);
                    return;
                }
                if let Err(err) = e.reopen().await {
                    tracing::error!(error = %err, "start-up retry failed");
                }
            }
        });
    }

    /// `guard audit accept-loss`: keep the longest prefix of the log that verifies (cut at the first
    /// record dated too far ahead for the clock finding, and at the first record the kernel refuses),
    /// move the rest aside, mark the grants the
    /// anchor did not confirm, append a `state_reset` naming the loss, anchor it, and start again in STOP.
    pub(super) async fn accept_loss_inner(
        &self,
        operator: &Principal,
    ) -> Result<GuardStatus, ApiError> {
        let _one = self.shell.reopening.lock().await;
        let Some(rec) = self.recovery() else {
            return Err(refused(
                "not_in_recovery_mode",
                "Guard is not in recovery mode; there is no loss to accept",
            ));
        };
        let unreadable = || {
            refused(
                "anchor_unreadable",
                "the anchor cannot be read: restore Guard's access to it and start Guard again; \
                 accept-loss can neither compare nor write it meanwhile",
            )
        };
        if rec.finding == Finding::AnchorUnreadable {
            return Err(unreadable());
        }
        let enforced = self.shell.anchor.kind() != "none";
        let anchor_now: Option<AnchorHead> = if enforced {
            self.anchor_read().await.map_err(|_| unreadable())?
        } else {
            None
        };
        let skew = self
            .shell
            .start_policy
            .lock()
            .ok()
            .and_then(|g| g.as_ref().map(|p| p.evidence.clock_skew))
            .ok_or_else(|| ApiError::Internal("no start-up policy".into()))?;
        let now = self.now();
        let dir = self.shell.opts.state_dir.clone();

        let mut w = self.shell.writer.lock().await;
        let prefix = guard_audit::reader::read_log_prefix(&dir)
            .map_err(|e| refused("audit_unreadable", format!("the audit log: {e}")))?;
        let all = &prefix.records;
        let valid = guard_audit::reader::longest_valid_prefix(all);
        let mut keep = valid;
        let mut first_bad = (valid < all.len() || prefix.first_unreadable.is_some())
            .then(|| u64::try_from(valid).unwrap_or(u64::MAX));
        let limit = now.saturating_add(skew);
        if let Some(i) = all[..keep].iter().position(|r| r.ts.0 > limit.0) {
            keep = i;
            first_bad = Some(u64::try_from(i).unwrap_or(u64::MAX));
        }
        // Records of an anchored type after the anchor's sequence number are unconfirmed; beside an
        // empty anchor, all of them.
        let anchored_seq = enforced.then(|| anchor_now.as_ref().map_or(0, |a| a.seq));
        // Cut at the first record the kernel refuses, until the prefix replays.
        let kernel = loop {
            if keep == 0 {
                break Kernel::new();
            }
            match Kernel::replay(&all[..keep], anchored_seq) {
                Ok(k) => break k,
                Err(e) => {
                    let at = all[..keep]
                        .iter()
                        .position(|r| r.seq == e.seq())
                        .unwrap_or(0)
                        .min(keep - 1);
                    keep = at;
                    let seq = all.get(at).map_or(0, |r| r.seq);
                    first_bad = Some(first_bad.map_or(seq, |b| b.min(seq)));
                }
            }
        };
        let kept = &all[..keep];
        let anchor_kept = anchor_now
            .as_ref()
            .is_some_and(|a| guard_audit::reader::contains_head(kept, a));
        if first_bad.is_none() && anchor_kept {
            // An unconfirmed `state_reset`: the new record names the earlier one.
            first_bad = anchor_now.as_ref().and_then(|a| {
                kept.iter()
                    .find(|r| r.seq > a.seq && r.ty == RecordType::StateReset)
                    .map(|r| r.seq)
            });
        }
        let mut writer = LogWriter::open_for_recovery(&dir, self.shell.opts.max_file_bytes)
            .map_err(|e| ApiError::Internal(format!("the audit log: {e}")))?;
        let moved = writer
            .truncate_after(keep, all)
            .map_err(|e| ApiError::Internal(format!("moving the tail aside: {e}")))?;
        let moved_aside: Vec<String> = moved
            .iter()
            .map(|p| {
                p.file_name()
                    .map_or_else(|| p.display().to_string(), |n| n.to_string_lossy().into())
            })
            .collect();
        *self
            .shell
            .kernel
            .write()
            .map_err(|_| ApiError::Internal("kernel lock".into()))? = kernel;
        *w = Some(writer);

        let written = self
            .write_reset(
                &mut w,
                &rec,
                kept.is_empty(),
                enforced,
                anchor_kept,
                anchor_now.clone(),
                first_bad,
                moved_aside,
                operator,
            )
            .await;
        // The writer is closed again either way; start-up opens it.
        *w = None;
        drop(w);
        let reset = match written {
            Ok(r) => r,
            Err(e) => {
                tracing::error!(error = %e, "accept-loss could not write its records");
                return Err(ApiError::Internal(format!("accept-loss: {e}")));
            }
        };
        // The one write that may move the anchor back: it replaces exactly the head compared above.
        let anchor = &self.shell.anchor;
        let anchored = self
            .anchor_budget(async {
                match anchor.reset(anchor_now.as_ref(), &reset).await {
                    Ok(()) => Ok(()),
                    Err(e) => match anchor.read().await {
                        Ok(Some(h)) if h == reset => Ok(()),
                        _ => Err(e),
                    },
                }
            })
            .await;
        if let Err(e) = anchored {
            tracing::error!(error = %e, "the state_reset could not be anchored; still in recovery mode");
            if anchor_kept && let Ok(mut g) = self.shell.recovery.write() {
                *g = Some(Recovery {
                    finding: Finding::StateResetUnconfirmed { seq: reset.seq },
                    anchor: anchor_now,
                    detail: format!(
                        "the state_reset at seq {} could not be anchored: {e}",
                        reset.seq
                    ),
                });
            }
            return Err(refused(
                "anchor_unavailable",
                format!(
                    "the state_reset could not be anchored ({e}); Guard stays in recovery mode. \
                     Restore the anchor's availability and run accept-loss again"
                ),
            ));
        }
        self.reopen().await.map_err(ApiError::from)?;
        self.shell
            .notify
            .notify(NotificationEvent::about_guard(EventKind::StateReset, self.now()).by(operator));
        Ok(self.guard_status().await)
    }

    /// Append, under the writer lock the caller holds: a new genesis when nothing was kept, an
    /// `unconfirmed` record for each grant the anchor did not confirm, and the `state_reset`. Returns
    /// the `state_reset`'s head.
    #[allow(clippy::too_many_arguments)]
    async fn write_reset(
        &self,
        w: &mut tokio::sync::MutexGuard<'_, Option<LogWriter>>,
        rec: &Recovery,
        new_log: bool,
        enforced: bool,
        anchor_kept: bool,
        anchor_now: Option<AnchorHead>,
        first_bad_seq: Option<u64>,
        moved_aside: Vec<String>,
        operator: &Principal,
    ) -> Result<AnchorHead, EngineError> {
        let now = self.now();
        if new_log {
            let uid = self
                .shell
                .cluster
                .cluster_uid()
                .await
                .map_err(|e| EngineError::Other(format!("cannot read the cluster UID: {e}")))?;
            let chain_id = format!("chain_{}", ulid::Ulid::generate());
            self.append_apply(w, Kernel::genesis(&chain_id, &uid, now))?;
        }
        let (pending, freeze_clears): (Vec<u64>, Vec<u64>) = self.with_kernel(|k| {
            let s = k.state();
            let pending: Vec<u64> = s.pending_unconfirmed.iter().copied().collect();
            let clears = s
                .anchored
                .iter()
                .filter(|(seq, ty)| **ty == RecordType::FreezeCleared && !s.is_void(**seq))
                .map(|(seq, _)| *seq)
                .collect();
            (pending, clears)
        })?;
        for seq in pending {
            let body = self.with_kernel(|k| k.unconfirmed(seq, "after_anchor_at_reset", now))?;
            self.append_apply(w, body)?;
        }
        // The anchor named no record of the kept prefix: no record can be told confirmed, so every
        // ad-hoc freeze the prefix set stays set until its own end (DESIGN.md section 7).
        if enforced && !anchor_kept {
            for seq in freeze_clears {
                let body =
                    self.with_kernel(|k| k.unconfirmed(seq, "anchor_missing_at_reset", now))?;
                self.append_apply(w, body)?;
            }
        }
        let loss = payload::StateReset {
            by: String::new(),
            finding: rec.finding.code().into(),
            missing_anchor: if enforced && !anchor_kept {
                anchor_now.clone()
            } else {
                None
            },
            first_bad_seq,
            anchor_at_recovery: anchor_now.map(|a| a.seq),
            moved_aside,
        };
        let body = self.with_kernel(|k| k.state_reset(operator, loss, now))?;
        let reset = self.append_apply(w, body)?;
        if let Ok(mut g) = self.shell.newest_anchored.lock() {
            *g = Some(reset.head());
        }
        Ok(reset.head())
    }
}
