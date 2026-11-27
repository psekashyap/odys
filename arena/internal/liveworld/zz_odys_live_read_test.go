package liveworld

import (
	"context"
	"errors"
	"testing"
)

// odys-live-v1: a live read uses the final capture's own query and window,
// and records nothing: no telemetry artifact, no log collection, no proof.
func TestLiveTelemetryReadRecordsNothing(t *testing.T) {
	q := &d4Found020RangeQuerier{}
	rec := &d4Found020TelemetryRecorder{}
	logs := &d4Found020WiringLogCollector{}
	logRec := &d4Found020WiringLogRecorder{}
	b := d4Found020ProductionBackend(q, rec, logs, logRec)
	args := append(d4Found020ProductionFinalizeArgs(), "--capture-phase", string(EpisodeCaptureFinal))

	live, err := b.ReadLiveTelemetry(context.Background(), args)
	if err != nil {
		t.Fatalf("live read: %v", err)
	}
	if len(rec.artifacts) != 0 || len(logs.identities) != 0 || len(logRec.artifacts) != 0 {
		t.Fatalf("a live read recorded: telemetry %d, log collections %d, log records %d", len(rec.artifacts), len(logs.identities), len(logRec.artifacts))
	}
	if live.CaptureStatus != "telemetry_complete" || len(q.requests) != 1 {
		t.Fatalf("status %q, %d queries", live.CaptureStatus, len(q.requests))
	}

	// the same arguments finalized: exactly the same Prometheus request
	if _, _, err := b.FinalizeEpisode(context.Background(), args); err != nil {
		t.Fatalf("finalize: %v", err)
	}
	if len(q.requests) < 2 || q.requests[0] != q.requests[1] {
		t.Fatalf("the live read is not the final capture's request: %+v", q.requests)
	}

	// a failed query stays incomplete, records nothing, and hides the cause
	q2 := &d4Found020RangeQuerier{err: errors.New("dial tcp 10.0.0.1: secret detail")}
	rec2 := &d4Found020TelemetryRecorder{}
	b2 := d4Found020ProductionBackend(q2, rec2, logs, logRec)
	live, err = b2.ReadLiveTelemetry(context.Background(), args)
	if !errors.Is(err, ErrTelemetryIncomplete) || live.CaptureStatus != "telemetry_incomplete" || len(rec2.artifacts) != 0 {
		t.Fatalf("failed live read: %v %q %d", err, live.CaptureStatus, len(rec2.artifacts))
	}
	if err != nil && (contains(err.Error(), "secret") || contains(err.Error(), "10.0.0.1")) {
		t.Fatalf("transport detail crossed the boundary: %v", err)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}

	return false
}
