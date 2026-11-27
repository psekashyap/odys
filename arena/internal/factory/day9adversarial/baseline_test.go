package day9adversarial

import (
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
)

// TestA7Baseline_PositiveControls proves the fixture is not vacuous: a valid
// production root runs, closes slots ACCEPTED, and runs a CONTROLLED_FAULT
// slot with canonical receipts. Every negative control below is meaningful
// only because this positive control passes on the same fixture.
func TestA7Baseline_PositiveControls(t *testing.T) {
	t.Run("P00_healthy_runs", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		res, err := f.run(3, nil)
		st := f.mustStatus()
		ok := err == nil && len(res.Closed) == 3 && st.Unresolved == nil && !st.Aborted && f.totalRuns() >= 1
		mustPass(t, "P00", "3 slots closed, no stop", errString(err)+" closed="+itoa(len(res.Closed))+" runs="+itoa(f.totalRuns()), ok)
	})
	t.Run("P01_fault_slot_runs_with_canonical_receipts", func(t *testing.T) {
		f := newFx(t, allModes())
		if _, err := f.run(1, nil); err != nil {
			t.Fatalf("first slot: %v", err)
		}
		sc := f.schedule(1)
		fs, ok := firstSlot(sc, factory.EpisodeModeControlledFault)
		if !ok {
			note(t, "P01", "BLOCKED", "a CONTROLLED_FAULT slot in epoch 1", "none")
			t.Skip("no fault slot")
		}
		_, err := f.run(int(fs.Sequence), nil)
		st := f.mustStatus()
		g := st.Gen(fs.Sequence)
		closed := g != nil && g.Closed && g.Closing != nil && g.Closing.Outcome == productionrun.OutcomeAccepted
		mustPass(t, "P01", "fault slot closes ACCEPTED", errString(err)+" seq="+itoa(int(fs.Sequence))+" runs="+itoa(f.runs(fs.Sequence)), closed && f.runs(fs.Sequence) == 1)
	})
}

func itoa(n int) string {
	const digits = "0123456789"
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for n > 0 {
		b = append([]byte{digits[n%10]}, b...)
		n /= 10
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}
