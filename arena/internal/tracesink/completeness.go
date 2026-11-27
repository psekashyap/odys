package tracesink

import "time"

// DefaultHorizonSettle is how far past a window's end the capture horizon
// must have advanced, and the delivery barrier must lie on the sink's own
// clock, before the window is treated as fully delivered.
//
// Spans reach the sink when they END, after the SDK batch processor's
// schedule delay (5 s by default) and the collector hop, so the sink
// receiving a span that STARTED at t does not prove that every span that
// started before t has arrived. Requiring a received span that started at
// least this long after window end is an explicit, declared lateness bound:
// an in-window span that finishes and is delivered more than this long
// after the window closed is outside the delivery contract. It is never
// silently admitted, though: the window is read AS OF a delivery barrier,
// so a late span cannot change a window already assessed, and a late span
// that arrived before the read proves the window INCOMPLETE (F1-02). It is
// not an assumption that event time equals ingestion time.
const DefaultHorizonSettle = 30 * time.Second

// Assessment is the retention verdict for one requested window.
type Assessment struct {
	Complete bool
	// Reason names why the window is not provably complete; empty when it
	// is. It is diagnostic only and never Brain-visible.
	Reason string
	// CoveredFrom / CoveredTo bound the part of the window that IS provably
	// retained when the window is incomplete; both zero when no part is
	// provable.
	CoveredFrom time.Time
	CoveredTo   time.Time
}

// Assessment reasons.
const (
	ReasonInvalidWindow       = "invalid_window"
	ReasonInconsistentReport  = "inconsistent_retention_report"
	ReasonCaptureStartUnknown = "capture_start_unknown"
	ReasonCaptureStartedLate  = "capture_started_after_window_start"
	ReasonHorizonNotObserved  = "capture_horizon_not_observed"
	ReasonEvictionUnbounded   = "eviction_not_bounded_in_time"
	ReasonEvictionInWindow    = "eviction_overlaps_window"
	ReasonBarrierMissing      = "delivery_barrier_missing"
	ReasonBarrierBeforeSettle = "delivery_barrier_before_settle"
	ReasonLateDelivery        = "late_in_window_delivery"
	ReasonIngestRejected      = "ingest_rejected_in_window"
)

// Assess decides whether the requested window [start, end] is provably
// fully delivered and retained by the sink that produced doc (LD-002,
// F1-02). The window is COMPLETE only when all of these are proven:
//
//   - the document was read as of a delivery barrier (AsOf), on the sink's
//     own clock, at least settle past window end: every in-window span had
//     its bounded delivery opportunity before the barrier, and nothing that
//     arrives later can change the window read;
//   - no in-window span was delivered after that barrier (LateInWindow == 0);
//   - the sink was capturing before the window began (CaptureStart <= start);
//   - the capture horizon as of the barrier passed window end by settle
//     (NewestStart >= end + settle);
//   - nothing the sink ever evicted started inside or after the window
//     (no eviction, or EvictedThrough < start);
//   - nothing ingest admission ever refused started inside or after the
//     window (no refusal, or RejectedThrough < start).
//
// An old overflow therefore does not poison a later window: once every
// evicted span provably predates the window start, the window is COMPLETE.
// Anything that cannot be proven -- a missing or self-contradictory report,
// evictions with no time bound -- is INCOMPLETE. Completeness is never
// inferred from the absence of evidence.
func Assess(doc Document, start, end time.Time, settle time.Duration) Assessment {
	if start.IsZero() || end.IsZero() || end.Before(start) || settle < 0 {
		return Assessment{Reason: ReasonInvalidWindow}
	}
	// An eviction watermark with nothing dropped is self-contradictory.
	// So is a rejection watermark with nothing rejected, or rejections with
	// no watermark: their time bound is unknown.
	if doc.Dropped < 0 || doc.Received < 0 || doc.Dropped > doc.Received || doc.LateInWindow < 0 ||
		(doc.Dropped == 0 && !doc.EvictedThrough.IsZero()) ||
		doc.Rejected < 0 || (doc.Rejected == 0) != doc.RejectedThrough.IsZero() ||
		(!doc.AsOf.IsZero() && doc.AsOf.After(doc.ReportedAt)) {
		return Assessment{Reason: ReasonInconsistentReport}
	}
	if doc.AsOf.IsZero() {
		// Without a barrier the answer is a moving target: a late span can
		// still join the window after it was read.
		return Assessment{Reason: ReasonBarrierMissing}
	}
	if doc.LateInWindow > 0 {
		// An in-window span was delivered after the barrier: the window as
		// read is provably missing it, and where is not bounded.
		return Assessment{Reason: ReasonLateDelivery}
	}
	if doc.CaptureStart.IsZero() {
		return Assessment{Reason: ReasonCaptureStartUnknown}
	}
	if doc.Dropped > 0 && doc.EvictedThrough.IsZero() {
		return Assessment{Reason: ReasonEvictionUnbounded}
	}

	from, to := start, end
	var reason string
	if doc.CaptureStart.After(start) {
		from, reason = doc.CaptureStart, ReasonCaptureStartedLate
	}
	if doc.Dropped > 0 && !doc.EvictedThrough.Before(start) {
		if after := doc.EvictedThrough.Add(time.Nanosecond); after.After(from) {
			from = after
		}
		reason = ReasonEvictionInWindow
	}
	// Refused spans are treated like evicted ones: every refused span
	// started at or before RejectedThrough, so only a window starting
	// after it is unaffected.
	if doc.Rejected > 0 && !doc.RejectedThrough.Before(start) {
		if after := doc.RejectedThrough.Add(time.Nanosecond); after.After(from) {
			from = after
		}
		reason = ReasonIngestRejected
	}
	horizon := time.Time{}
	if !doc.NewestStart.IsZero() {
		horizon = doc.NewestStart.Add(-settle)
	}
	if horizon.Before(end) {
		to = horizon
		if reason == "" {
			reason = ReasonHorizonNotObserved
		}
	}
	if delivered := doc.AsOf.Add(-settle); delivered.Before(end) {
		if delivered.Before(to) {
			to = delivered
		}
		if reason == "" {
			reason = ReasonBarrierBeforeSettle
		}
	}

	if reason == "" {
		return Assessment{Complete: true}
	}
	out := Assessment{Reason: reason}
	if !to.IsZero() && to.After(from) {
		out.CoveredFrom, out.CoveredTo = from, to
	}

	return out
}
