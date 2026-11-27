package productionrun

import (
	"errors"
	"os"
	"testing"
)

// Day 9 A1 validation inventory gap: H28 DUPLICATE_SLOT_EXECUTION had no
// direct test. A run directory that appears for a planned, not yet started
// slot (another executor) aborts the production at START; the slot's
// runner is never invoked by this controller.
func TestDay9A1DuplicateExecutionRefusedH28(t *testing.T) {
	h := fullHarness(t)
	const target = 3
	if _, err := h.run(0, func(c *Config) { c.CrashAfter, c.CrashAfterSequence = KindPlanned, target }); !errors.Is(err, errCrash) {
		t.Fatalf("no crash: %v", err)
	}
	h.humanResolve("") // stale lock reviewed
	g := h.state().Gen(target)
	if g == nil || g.Planned == nil {
		t.Fatalf("P%06d not planned: %+v", target, g)
	}
	if err := os.Mkdir(g.Planned.RunDir, 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := h.run(4, nil)
	st := h.state()
	s := lastStop(st)
	if !errors.Is(err, ErrStopped) || s.Rule != "H28" || s.Class != ClassAbort || !st.Aborted || s.Sequence != target {
		t.Fatalf("duplicate execution not refused: %v %+v", err, s)
	}
	if h.sim.Runs[target] != 0 || phaseOrder[st.Gen(target).Phase] >= phaseOrder[PhaseStarted] {
		t.Fatalf("P%06d started under a duplicate run dir: runs=%d phase=%s", target, h.sim.Runs[target], st.Gen(target).Phase)
	}
}
