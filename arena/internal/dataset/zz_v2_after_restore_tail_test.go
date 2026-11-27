package dataset

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// V2 recovery_anchor after_restore_tail: RECOVERY starts at clearance +
// the recorded tail; the tail is recorded exactly with the anchor.
func TestAfterRestoreTailAnchor(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0).UTC()
	tail := 20 * time.Second
	ok := FaultPhases{FaultID: "F-X", AppliedAt: t0, ClearedAt: t0.Add(5 * time.Minute),
		Effect:         &PhaseRecord{Phase: "EFFECT", Start: t0, End: t0.Add(2 * time.Minute)},
		Recovery:       &PhaseRecord{Phase: "RECOVERY", Start: t0.Add(5*time.Minute + tail), End: t0.Add(6*time.Minute + tail)},
		RecoveryAnchor: RecoveryAnchorAfterRestoreTail, RecoveryMode: "TTL", RecoveryTailNS: int64(tail)}
	if err := ok.validateRecoveryStart(PhasePolicy{}); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(*FaultPhases){
		"start not clearance + tail": func(f *FaultPhases) { f.Recovery.Start = f.ClearedAt },
		"no tail":                    func(f *FaultPhases) { f.RecoveryTailNS = 0 },
		"tail without the anchor":    func(f *FaultPhases) { f.RecoveryAnchor = "" },
		"tail with EFFECT_END":       func(f *FaultPhases) { f.RecoveryAnchor = RecoveryAnchorEffectEnd },
		"unbound confirmation":       func(f *FaultPhases) { f.RecoveryConfirmation = &RecoveryConfirmation{} },
	} {
		f := ok
		r := *ok.Recovery
		f.Recovery = &r
		mut(&f)
		if err := f.validateRecoveryStart(PhasePolicy{}); err == nil {
			t.Errorf("%s admitted", name)
		} else if !strings.Contains(err.Error(), "F-X") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// recovery_entry_lag_s is omitted unless recorded (v8 manifests only).
func TestRecoveryEntryLagOptional(t *testing.T) {
	r := PhaseRecord{Phase: "RECOVERY"}
	raw, _ := json.Marshal(r)
	if strings.Contains(string(raw), "recovery_entry_lag_s") {
		t.Fatalf("absent lag rendered: %s", raw)
	}
	lag := 1.25
	r.RecoveryEntryLagS = &lag
	if raw, _ = json.Marshal(r); !strings.Contains(string(raw), `"recovery_entry_lag_s":1.25`) {
		t.Fatalf("lag not rendered: %s", raw)
	}
}

// review MAJOR-1: a tail-anchored recovery may carry its confirmation over
// the anchored window, with the tail as the attribution window.
func TestAfterRestoreTailConfirmation(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0).UTC()
	tail := 20 * time.Second
	cleared, start := t0.Add(5*time.Minute), t0.Add(5*time.Minute+tail)
	f := FaultPhases{FaultID: "F-X", AppliedAt: t0, ClearedAt: cleared,
		Recovery:       &PhaseRecord{Phase: "RECOVERY", Start: start, End: start.Add(time.Minute), StopReason: "RECOVERY_ESTABLISHED", Criterion: "RECOVERED"},
		RecoveryAnchor: RecoveryAnchorAfterRestoreTail, RecoveryMode: "TTL", RecoveryTailNS: int64(tail),
		RecoveryConfirmation: &RecoveryConfirmation{
			ConfirmationRead: ConfirmationRead{WindowStart: start, WindowEnd: start.Add(2 * time.Minute), Outcome: "RECOVERED", NaturalEvidence: true},
			AfterVerdictAt:   start.Add(time.Minute), Confirmed: true, TailAffected: ptr(int64(3)), InflightBound: ptr(int64(5)),
			Attribution: &ConfirmationRead{WindowStart: cleared, WindowEnd: start, Outcome: "RECOVERY_NOT_OBSERVED", NaturalEvidence: true},
			PreRemoval:  &ConfirmationRead{WindowStart: t0, WindowEnd: cleared, Outcome: "RECOVERY_NOT_OBSERVED", NaturalEvidence: true},
			TailDecision: &TailDecision{PreCount: 300, PreFailures: 270, TailExercised: 10, PreWindowNS: int64(5 * time.Minute), BrokenCDF: 1e-6, InflightBound: 5, Alpha: 0.05,
				MinPreCount: 20, Verdict: "IN_FLIGHT_ONLY"}}}
	if err := f.validateRecoveryStart(PhasePolicy{}); err != nil {
		t.Fatal(err)
	}
	// N-1: confirmed with more affected calls in the tail than the bound.
	f.RecoveryConfirmation.TailAffected = ptr(int64(6))
	if err := f.validateRecoveryStart(PhasePolicy{}); err == nil {
		t.Fatal("a confirmed recovery above the in-flight bound was admitted")
	}
	f.RecoveryConfirmation.TailAffected = ptr(int64(3))
	f.RecoveryConfirmation.InflightBound = nil
	if err := f.validateRecoveryStart(PhasePolicy{}); err == nil {
		t.Fatal("a tail confirmation without its in-flight bound was admitted")
	}
	f.RecoveryConfirmation.InflightBound = ptr(int64(5))
	f.RecoveryConfirmation.PreRemoval.WindowStart = cleared.Add(-tail)
	if err := f.validateRecoveryStart(PhasePolicy{}); err == nil {
		t.Fatal("a pre-removal read that is not the fault-active period was admitted")
	}
	f.RecoveryConfirmation.PreRemoval.WindowStart = t0
	f.RecoveryConfirmation.TailDecision.Verdict = "NOT_SEPARABLE"
	if err := f.validateRecoveryStart(PhasePolicy{}); err == nil {
		t.Fatal("a confirmed recovery with a NOT_SEPARABLE tail decision was admitted")
	}
	f.RecoveryConfirmation.TailDecision.Verdict = "IN_FLIGHT_ONLY"
	f.RecoveryConfirmation.Attribution.WindowStart = start.Add(-time.Second)
	if err := f.validateRecoveryStart(PhasePolicy{}); err == nil {
		t.Fatal("an attribution window that is not the tail was admitted")
	}
}

func ptr[T any](v T) *T { return &v }
