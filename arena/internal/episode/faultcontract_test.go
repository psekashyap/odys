package episode

import (
	"errors"
	"testing"
	"time"
)

// The read-only exports for the fault controller agree exactly with the frozen tables they view.
func TestFaultContractExportsMirrorFrozenTables(t *testing.T) {
	for from := range faultTransitions {
		if !from.Valid() {
			t.Errorf("%s not Valid", from)
		}
		if from.Terminal() != faultTransitions.terminal(from) {
			t.Errorf("%s Terminal mismatch", from)
		}
		for to := range faultTransitions {
			if FaultTransitionAllowed(from, to) != faultTransitions.allows(from, to) {
				t.Errorf("%s -> %s mismatch", from, to)
			}
		}
	}
	if FaultState("EXECUTING").Valid() || FaultState("").Valid() {
		t.Error("unknown fault state is Valid")
	}
}

func TestValidFaultIDMatchesPlanValidation(t *testing.T) {
	for _, id := range []string{"F-A", "F-REDIS-LATENCY", "F-1", "f-a", "F-", "F-A-", "X-A", "", "F-A B"} {
		p := EpisodePlan{
			ID: "p", Arm: ArmFaulted, Traffic: normal(), ObservationWindow: time.Minute,
			Faults: []FaultSchedule{{FaultID: id, TTL: time.Second, Expected: ExpectedRequired}},
		}
		rejected := errors.Is(p.Validate(), ErrInvalidFaultID)
		if ValidFaultID(id) == rejected {
			t.Errorf("%q: ValidFaultID=%v but plan rejection=%v", id, ValidFaultID(id), rejected)
		}
	}
}
