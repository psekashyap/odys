package episodeharness

import (
	"reflect"
	"testing"
	"time"
)

// CBL-001: live WallClock phases carried monotonic elapsed time in DurationNS,
// while the dataset manifest serialized UTC wall timestamps. A wall-clock
// adjustment can make those two intervals differ. Closing a phase must record
// one serializable clock basis before the manifest validates it.
func TestCBL001ClosedPhaseUsesSerializableWallInterval(t *testing.T) {
	start := time.Now()
	if reflect.DeepEqual(start, start.UTC()) {
		t.Fatal("test needs a WallClock instant with a monotonic component")
	}
	rec := &PhaseRecord{Phase: PhaseBaseline, Start: start}
	rec.close(start.Add(2*time.Minute), StopMinimumEvidenceAndStable)
	if !reflect.DeepEqual(rec.Start, rec.Start.UTC()) || !reflect.DeepEqual(rec.End, rec.End.UTC()) {
		t.Fatalf("phase retained a monotonic clock basis after close: %+v", rec)
	}
	if rec.DurationNS != int64(rec.End.Sub(rec.Start)) {
		t.Fatalf("serialized interval and duration disagree: %+v", rec)
	}
}
