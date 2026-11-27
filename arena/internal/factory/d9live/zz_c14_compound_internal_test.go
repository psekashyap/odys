package d9live

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
)

// C14-COMPOUND: the pre-episode stage of a compound slot may hold member
// B's sealed Gate-A sub-stage, its pin, envelope, verdict copy and
// credential, and nothing else; a single slot may not.
func compoundStage(t *testing.T, compound bool) (production.SlotPlan, string) {
	t.Helper()
	stage := filepath.Join(t.TempDir(), "episodes", "P000002")
	run := filepath.Join(stage, "run")
	p := production.SlotPlan{ProductionID: "P000002", RunDir: run, FaultIDs: []string{"F-SERVICE-LATENCY"},
		Files: []production.PlanFile{{Path: filepath.Join(stage, "plan", "targets.json"), Raw: []byte("{}\n")}, {Path: filepath.Join(stage, "plan", "context.json"), Raw: []byte("{\"c\":1}\n")}}}
	if compound {
		p.FaultIDs = append(p.FaultIDs, "F-POD-CRASH")
		p.Context.ControlledFaultB = &factory.ControlledFaultPlan{ActuatorID: "F-POD-CRASH"}
	}
	for _, f := range p.Files {
		write(t, f.Path, f.Raw)
	}
	for _, id := range p.FaultIDs {
		write(t, filepath.Join(stage, "credentials", id+".json"), []byte(id))
	}
	gates := []string{"gate-a"}
	if compound {
		gates = append(gates, "gate-a-b")
	}
	for _, g := range gates {
		dir := filepath.Join(stage, g)
		write(t, filepath.Join(dir, "state", "RESULT.json"), []byte(g))
		if _, err := seal(dir); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(stage, g+"-"+productionrun.GateAVerdictFile), []byte("{}"))
	}
	write(t, productionrun.GateAEnvelopePath(run), []byte("{}"))
	if compound {
		write(t, productionrun.GateABEnvelopePath(run), []byte("{}"))
	}

	return p, stage
}

func write(t *testing.T, p string, b []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestC14PreEpisodeStageCompound(t *testing.T) {
	p, stage := compoundStage(t, true)
	if !compoundPlan(p) {
		t.Fatal("compound plan not recognised")
	}
	if err := preEpisodeStage(p, stage); err != nil {
		t.Fatalf("compound stage refused: %v", err)
	}
	single, sstage := compoundStage(t, false)
	if compoundPlan(single) {
		t.Fatal("single plan read as compound")
	}
	if err := preEpisodeStage(single, sstage); err != nil {
		t.Fatalf("single stage refused: %v", err)
	}
	for name, mut := range map[string]func(p production.SlotPlan, stage string) production.SlotPlan{
		"member B seal pin missing": func(p production.SlotPlan, stage string) production.SlotPlan {
			_ = os.Remove(SealPinPath(filepath.Join(stage, "gate-a-b")))
			return p
		},
		"member B stage changed after its seal": func(p production.SlotPlan, stage string) production.SlotPlan {
			write(t, filepath.Join(stage, "gate-a-b", "state", "RESULT.json"), []byte("drift"))
			return p
		},
		"a third credential": func(p production.SlotPlan, stage string) production.SlotPlan {
			write(t, filepath.Join(stage, "credentials", "F-ERROR-RATE.json"), []byte("x"))
			return p
		},
		"an unknown stage entry": func(p production.SlotPlan, stage string) production.SlotPlan {
			write(t, filepath.Join(stage, "gate-a-c.json"), []byte("x"))
			return p
		},
		"a single plan over a compound stage": func(p production.SlotPlan, stage string) production.SlotPlan {
			p.FaultIDs, p.Context.ControlledFaultB = p.FaultIDs[:1], nil
			return p
		},
	} {
		q, st := compoundStage(t, true)
		q = mut(q, st)
		if err := preEpisodeStage(q, st); err == nil {
			t.Errorf("%s: accepted", name)
		} else if !strings.Contains(err.Error(), "") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
