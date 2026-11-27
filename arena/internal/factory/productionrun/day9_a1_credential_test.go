package productionrun

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/production"
)

// A7-F4 (C3d/C3e): the controller hands the gate a write-once per-slot copy
// of exactly the credential it admitted, records its sha256 in PREFLIGHT_OK,
// and refuses the slot (F01, consumed, never ACCEPTED) if the copy or the
// receipt store entry changed during the episode.
func TestDay9A1CredentialIsPinnedAndReverified(t *testing.T) {
	for _, target := range []string{"none", "store", "copy"} {
		t.Run(target, func(t *testing.T) {
			h := fullHarness(t)
			first := firstFaultSlot(t, h)
			id := first.Fault.ActuatorID
			pin := h.auth.QualificationReceipts[id]
			copyRunDir := filepath.Join(production.Layout{Root: h.root}.EpisodeDir(first.Sequence), "run")
			if target != "none" {
				h.sim.Outcomes[first.Sequence] = SimOutcome{OnRun: func() {
					p := filepath.Join(h.recDir, id+".json")
					if target == "copy" {
						// D9-023: never read the ledger from the runner
						// goroutine (Status races the controller's next
						// append: a false "truncated" error, and h.state's
						// t.Fatal there exits the runner without a result,
						// so the controller waits for it forever).
						p = filepath.Join(CredentialDir(copyRunDir), id+".json")
					}
					_ = os.Chmod(p, 0o600)
					if err := os.WriteFile(p, []byte(`{"swapped":true}`), 0o600); err != nil {
						t.Errorf("swap: %v", err)
					}
				}}
			}
			_, err := h.run(int(first.Sequence), nil)
			st := h.state()
			g := st.Gen(first.Sequence)
			if g == nil || g.Planned == nil {
				t.Fatalf("fault slot not planned: %+v", g)
			}
			if g.Planned.RunDir != copyRunDir {
				t.Fatalf("planned run dir %s, the test swapped the copy under %s", g.Planned.RunDir, copyRunDir)
			}
			handed, rerr := os.ReadFile(filepath.Join(CredentialDir(g.Planned.RunDir), id+".json"))
			_, l, _ := Status(h.root, ModeDryRun)
			recorded := false
			for _, e := range l.Entries() {
				var r ObservationRecord
				if e.Kind == KindPreflightOK && e.Sequence == first.Sequence && e.Decode(&r) == nil && r.CredentialSHA256 == pin {
					recorded = true
				}
			}
			if !recorded {
				t.Fatal("PREFLIGHT_OK does not record the admitted credential sha256")
			}
			switch target {
			case "none":
				if err != nil || g.Closing == nil || g.Closing.Outcome != OutcomeAccepted || rerr != nil || hx2(handed) != pin {
					t.Fatalf("clean slot: err=%v closing=%+v handed=%v", err, g.Closing, rerr)
				}
			default:
				s := lastStop(st)
				if !errors.Is(err, ErrStopped) || s.Rule != "F01" || s.Phase != "POSTFLIGHT" || g.Closing == nil || g.Closing.Outcome != OutcomeStopped || h.sim.Runs[first.Sequence] != 1 {
					t.Fatalf("swap of the %s not refused: %v %+v closing=%+v", target, err, s, g.Closing)
				}
			}
		})
	}
}
