package liveworld

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"
)

// Continuous log capture diagnostics (D6-LOG-01). They are an operator-side
// record of exactly why a log plane is or is not complete: expected and
// observed pods and containers, every read with its outcome, the bytes
// captured, the capture's bounds and the pod watch's health. They carry no
// log content, never reach a BrainView and never change completeness: the
// capture's Finish decides that, as before.

const episodeLogCaptureDiagnosticsSchema = "arena.episode.log-capture-diagnostics.v1"

// EpisodeLogCaptureDiagnostics is one capture's record.
type EpisodeLogCaptureDiagnostics struct {
	SchemaVersion string    `json:"schema_version"`
	Namespace     string    `json:"namespace"`
	Since         time.Time `json:"since"`
	StoppedAt     time.Time `json:"stopped_at"`
	WindowStart   time.Time `json:"window_start"`
	WindowEnd     time.Time `json:"window_end"`
	Complete      bool      `json:"complete"`
	// Reasons are every reason Finish found, verbatim.
	Reasons []string                  `json:"reasons,omitempty"`
	Limits  EpisodeLogCaptureLimits   `json:"limits"`
	Watch   EpisodeLogWatchDiagnostic `json:"watch"`
	Totals  EpisodeLogCaptureTotals   `json:"totals"`
	Pods    []EpisodeLogPodDiagnostic `json:"pods"`
	// Coverage is filled by the environment: the pod set its Kubernetes
	// snapshots saw against the pods the capture read.
	Coverage *EpisodeLogCoverageDiagnostic `json:"coverage,omitempty"`
}

// EpisodeLogCaptureLimits are the capture's reader and timeout bounds.
type EpisodeLogCaptureLimits struct {
	MaxReadsPerInstance int     `json:"max_reads_per_instance"`
	MaxLineBytes        int     `json:"max_line_bytes"`
	StartTimeoutSeconds float64 `json:"start_timeout_seconds"`
	RetryDelaySeconds   float64 `json:"retry_delay_seconds"`
	StderrTailBytes     int     `json:"stderr_tail_bytes"`
}

// EpisodeLogWatchDiagnostic is the pod watch's health.
type EpisodeLogWatchDiagnostic struct {
	Events       map[string]int `json:"events"`
	DecodeErrors int            `json:"decode_errors"`
	EndError     string         `json:"end_error,omitempty"`
	Lost         string         `json:"lost,omitempty"`
}

// EpisodeLogCaptureTotals summarise the pods and containers.
type EpisodeLogCaptureTotals struct {
	PodsObserved            int   `json:"pods_observed"`
	PodsDeleted             int   `json:"pods_deleted"`
	PodsSkippedRestart      int   `json:"pods_skipped_restart"`
	ContainersObserved      int   `json:"containers_observed"`
	ContainersBeforeCapture int   `json:"containers_before_capture"`
	ContainersCovered       int   `json:"containers_covered"`
	ContainersUncovered     int   `json:"containers_uncovered"`
	ContainersTainted       int   `json:"containers_tainted"`
	ContainersPendingEnd    int   `json:"containers_pending_end"`
	Follows                 int   `json:"follows"`
	PreviousReads           int   `json:"previous_reads"`
	ReadErrors              int   `json:"read_errors"`
	KubeletInBandErrors     int   `json:"kubelet_in_band_errors"`
	LineTooLong             int   `json:"line_too_long"`
	TotalLines              int   `json:"total_lines"`
	TotalBytes              int64 `json:"total_bytes"`
	// FinalReads counts Finish's final plain reads (C9 review MINOR-1).
	// ContainersCoveredByFallback counts the covered containers whose
	// coverage is the LOGCAP-ROLLOUT-1 fallback (covered_by
	// clean_end_lagged_status). Both are omitted when zero: existing records
	// are unchanged.
	FinalReads                  int `json:"final_reads,omitempty"`
	ContainersCoveredByFallback int `json:"containers_covered_by_fallback,omitempty"`
}

// EpisodeLogPodDiagnostic is one runtime pod.
type EpisodeLogPodDiagnostic struct {
	Name           string                          `json:"name"`
	UID            string                          `json:"uid"`
	Restarts       int                             `json:"restarts"`
	Deleted        bool                            `json:"deleted,omitempty"`
	SkippedRestart bool                            `json:"skipped_restart,omitempty"`
	Bytes          int64                           `json:"bytes"`
	Containers     []EpisodeLogContainerDiagnostic `json:"containers"`
}

// EpisodeLogContainerDiagnostic is one container instance of a pod.
type EpisodeLogContainerDiagnostic struct {
	ContainerID   string                     `json:"container_id"`
	Covered       bool                       `json:"covered"`
	Tainted       bool                       `json:"tainted,omitempty"`
	PendingEnd    bool                       `json:"pending_end,omitempty"`
	BeforeCapture bool                       `json:"before_capture,omitempty"`
	Previous      bool                       `json:"previous_read_kept,omitempty"`
	Follows       int                        `json:"follows"`
	PreviousReads int                        `json:"previous_reads"`
	Lines         int                        `json:"lines"`
	Bytes         int64                      `json:"bytes"`
	Reads         []EpisodeLogReadDiagnostic `json:"reads"`
	// EvidenceState is the instance's explicit evidence state;
	// CollectionFailure is why it is COLLECTION_FAILED (D7-FV4-010).
	EvidenceState     LogEvidenceState `json:"evidence_state"`
	CollectionFailure string           `json:"collection_failure,omitempty"`
	// CoveredBy names a LOGCAP-ROLLOUT-1 fallback coverage, or a coverage
	// proven by Finish's final read (disclosed).
	CoveredBy string `json:"covered_by,omitempty"`
}

// EpisodeLogReadDiagnostic is one follow, --previous or final read.
type EpisodeLogReadDiagnostic struct {
	Kind       string    `json:"kind"`
	EndedAt    time.Time `json:"ended_at"`
	Lines      int       `json:"lines"`
	Bytes      int64     `json:"bytes"`
	Outcome    string    `json:"outcome"`
	ExitCode   *int      `json:"exit_code,omitempty"`
	StderrTail string    `json:"stderr_tail,omitempty"`
	// StreamErrorTail is the bounded text kubelet appended to a stream it
	// failed in-band (D7-FV4-010); Lines and Bytes are then what the read
	// delivered before it, none of which is kept.
	StreamErrorTail string `json:"stream_error_tail,omitempty"`
}

// logReadKubeletInBandError is the outcome of a read kubelet failed
// in-band: a collection failure, although kubectl exited 0.
const logReadKubeletInBandError = "kubelet_in_band_error"

// logReadFinalShort is the outcome of a final read that returned fewer lines
// than the earlier reads kept: a collection failure (C9 review MINOR-1).
const logReadFinalShort = "final_read_short"

// logReadFinalIdentityChanged is the outcome of a final read whose pod no
// longer runs the instance it had to prove (C10 review MAJOR-1).
const logReadFinalIdentityChanged = "final_read_identity_changed"

// cleanReadOutcome reports a read outcome that is not a read failure.
func cleanReadOutcome(outcome string) bool {
	switch outcome {
	case "ended_cleanly", "ran_to_capture_stop", "canceled_at_capture_stop", "aborted_by_previous_read":
		return true
	}

	return false
}

// EpisodeLogCoverageDiagnostic is the environment's pod-coverage check.
type EpisodeLogCoverageDiagnostic struct {
	SnapshotPods      int      `json:"snapshot_pods"`
	ReadPods          int      `json:"read_pods"`
	PodsUnknown       bool     `json:"pods_unknown"`
	PodsUnknownReason string   `json:"pods_unknown_reason,omitempty"`
	MissingUIDs       []string `json:"missing_uids,omitempty"`
	Covered           bool     `json:"covered"`
	PlaneStatus       string   `json:"plane_status"`
}

func linesBytes(lines []string) int64 {
	var n int64
	for _, l := range lines {
		n += int64(len(l)) + 1
	}

	return n
}

// readDiagnostic classifies one read's outcome.
func readDiagnostic(kind string, at time.Time, lines []string, err error, stopping, aborted bool) EpisodeLogReadDiagnostic {
	d := EpisodeLogReadDiagnostic{Kind: kind, EndedAt: at.UTC(), Lines: len(lines), Bytes: linesBytes(lines)}
	var inBand *kubeletInBandError
	switch {
	case errors.As(err, &inBand):
		// Checked first: kubelet failed the read whatever happened to the
		// capture meanwhile.
		d.Outcome, d.StreamErrorTail = logReadKubeletInBandError, inBand.tail
		d.Lines, d.Bytes = inBand.lines, inBand.bytes
	case aborted:
		d.Outcome = "aborted_by_previous_read"
	case err == nil && stopping:
		d.Outcome = "ran_to_capture_stop"
	case err == nil:
		d.Outcome = "ended_cleanly"
	default:
		d.Outcome = describeStreamErr(err)
		var se *kubectlStreamError
		if errors.As(err, &se) {
			code := se.exitCode
			d.ExitCode = &code
			d.StderrTail = se.stderrTail
		}
		if stopping && errors.Is(err, context.Canceled) {
			d.Outcome = "canceled_at_capture_stop"
		}
	}

	return d
}

// describeStreamErr is a bounded class for a stream error.
func describeStreamErr(err error) string {
	var se *kubectlStreamError
	switch {
	case err == nil:
		return ""
	case errors.Is(err, errLogLineTooLong):
		return "line_too_long"
	case errors.As(err, new(*kubeletInBandError)):
		return logReadKubeletInBandError
	case errors.As(err, &se):
		return "kubectl_exit_nonzero"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded),
		strings.HasPrefix(err.Error(), "kubectl stream canceled"):
		return "canceled"
	case strings.HasPrefix(err.Error(), "decode pod watch event"):
		return "watch_decode_error"
	default:
		return "error: " + err.Error()
	}
}

// diagnosticsLocked builds the record. It holds c.mu.
func (c *episodeLogCapture) diagnosticsLocked(windowStart, windowEnd time.Time, reasons []string, complete bool) *EpisodeLogCaptureDiagnostics {
	d := &EpisodeLogCaptureDiagnostics{
		SchemaVersion: episodeLogCaptureDiagnosticsSchema,
		Namespace:     c.namespace, Since: c.since, StoppedAt: c.stoppedAt,
		WindowStart: windowStart.UTC(), WindowEnd: windowEnd.UTC(),
		Complete: complete, Reasons: append([]string(nil), reasons...),
		Limits: EpisodeLogCaptureLimits{
			MaxReadsPerInstance: episodeLogMaxReads, MaxLineBytes: episodeLogMaxLineBytes,
			StartTimeoutSeconds: episodeLogCaptureStartTimeout.Seconds(), RetryDelaySeconds: c.retryDelay.Seconds(),
			StderrTailBytes: kubectlStreamStderrTailBytes,
		},
		Watch: EpisodeLogWatchDiagnostic{Events: map[string]int{}, DecodeErrors: c.watchDecodeErrs, EndError: c.watchEndErr, Lost: c.lost},
	}
	for k, v := range c.watchEvents {
		d.Watch.Events[k] = v
	}
	uids := make([]string, 0, len(c.pods))
	for uid := range c.pods {
		uids = append(uids, uid)
	}
	sort.Strings(uids)
	t := &d.Totals
	for _, uid := range uids {
		p := c.pods[uid]
		pd := EpisodeLogPodDiagnostic{Name: p.name, UID: p.uid, Restarts: p.restarts, Deleted: p.deleted, SkippedRestart: p.skippedRestart}
		t.PodsObserved++
		if p.deleted {
			t.PodsDeleted++
		}
		if p.skippedRestart {
			t.PodsSkippedRestart++
		}
		ids := make([]string, 0, len(p.containers))
		for id := range p.containers {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			lc := p.containers[id]
			cd := EpisodeLogContainerDiagnostic{
				ContainerID: id, Covered: lc.covered, Tainted: lc.tainted, PendingEnd: lc.pendingEnd,
				BeforeCapture: lc.beforeCapture, Previous: lc.previous, Follows: lc.follows, PreviousReads: lc.previousReads,
				Lines: len(lc.lines), Bytes: linesBytes(lc.lines), Reads: append([]EpisodeLogReadDiagnostic(nil), lc.reads...),
				CoveredBy: lc.coveredBy,
			}
			cd.EvidenceState, cd.CollectionFailure = lc.evidence()
			t.ContainersObserved++
			switch {
			case lc.beforeCapture:
				t.ContainersBeforeCapture++
			case lc.covered && !lc.tainted:
				t.ContainersCovered++
				if lc.coveredBy == coveredByCleanEndLaggedStatus {
					t.ContainersCoveredByFallback++
				}
			default:
				t.ContainersUncovered++
			}
			if lc.tainted {
				t.ContainersTainted++
			}
			if lc.pendingEnd {
				t.ContainersPendingEnd++
			}
			t.Follows += lc.follows
			t.PreviousReads += lc.previousReads
			for _, r := range lc.reads {
				if r.Kind == "final" {
					t.FinalReads++
				}
				if !cleanReadOutcome(r.Outcome) {
					t.ReadErrors++
				}
				if r.Outcome == logReadKubeletInBandError {
					t.KubeletInBandErrors++
				}
				if r.Outcome == "line_too_long" {
					t.LineTooLong++
				}
			}
			t.TotalLines += cd.Lines
			t.TotalBytes += cd.Bytes
			pd.Bytes += cd.Bytes
			pd.Containers = append(pd.Containers, cd)
		}
		d.Pods = append(d.Pods, pd)
	}

	return d
}
