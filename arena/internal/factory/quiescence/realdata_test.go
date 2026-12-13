package quiescence

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRealDataDiagnosticCases runs Evaluate over real DIAGNOSTIC episode
// stages (nine-family diagnostic runs) when Q01_REAL_CASES names them
// (colon-separated case directories) and Q01_REAL_TOLERANCES a tolerance
// fixture. It only reports; the diagnostic runs have no Gate-A sub-stage,
// so Q01-GATE-A-GAP is MISSING by construction. Skipped otherwise.
func TestRealDataDiagnosticCases(t *testing.T) {
	cases, tolPath := os.Getenv("Q01_REAL_CASES"), os.Getenv("Q01_REAL_TOLERANCES")
	if cases == "" || tolPath == "" {
		t.Skip("Q01_REAL_CASES / Q01_REAL_TOLERANCES not set")
	}
	raw, err := os.ReadFile(tolPath)
	if err != nil {
		t.Fatal(err)
	}
	var tol Tolerances
	if err := json.Unmarshal(raw, &tol); err != nil {
		t.Fatal(err)
	}
	for _, dir := range strings.Split(cases, ":") {
		m, _ := filepath.Glob(filepath.Join(dir, "run", "dataset", "*.json"))
		if len(m) != 1 {
			t.Fatalf("%s: dataset manifests %v", dir, m)
		}
		var man manifest
		_ = readJSON(m[0], &man)
		var tg struct {
			Episode struct {
				Faults map[string]struct{ Service, Slot string } `json:"faults"`
			} `json:"episode"`
		}
		_ = readJSON(filepath.Join(dir, "TARGETS.json"), &tg)
		var sel struct {
			AsyncProvider string `json:"async_provider"`
		}
		_ = readJSON(filepath.Join(dir, "SELECTION.json"), &sel)
		for id, f := range tg.Episode.Faults {
			v := Evaluate(Input{StageDir: dir, EpisodeID: man.EpisodeID, Seed: man.EpisodeSeed, ActuatorID: id, TargetService: f.Service, TargetSlot: f.Slot,
				QueuesDeclared: sel.AsyncProvider != "", CampaignID: tol.CampaignID, ClusterUID: tol.ClusterUID, Tolerances: tol})
			out, _ := json.MarshalIndent(v, "", " ")
			t.Logf("%s:\n%s", filepath.Base(dir), out)
		}
	}
}

// TestRealDataFamilyMetrics computes each family's proposed effect and
// recovery metrics (Q01_REAL_TOLERANCES) over the windows the DIAGNOSTIC
// runs judged in real Gate-A stages (NF-MEASURE.json baseline / effect /
// recovery), for Q01_REAL_GATEA (colon-separated case directories). It
// only reports, so the catalogue's label selection and signal size can be
// compared with the diagnostic runs' own measurements. Skipped otherwise.
func TestRealDataFamilyMetrics(t *testing.T) {
	cases, tolPath := os.Getenv("Q01_REAL_GATEA"), os.Getenv("Q01_REAL_TOLERANCES")
	if cases == "" || tolPath == "" {
		t.Skip("Q01_REAL_GATEA / Q01_REAL_TOLERANCES not set")
	}
	raw, err := os.ReadFile(tolPath)
	if err != nil {
		t.Fatal(err)
	}
	var tol Tolerances
	if err := json.Unmarshal(raw, &tol); err != nil {
		t.Fatal(err)
	}
	for _, dir := range strings.Split(cases, ":") {
		var nm struct {
			Baseline, Effect, Recovery struct{ Start, End float64 }
			Checks                     map[string]any `json:"checks"`
		}
		var res struct {
			Target   struct{ Service, Slot string } `json:"target"`
			Actuator string                         `json:"actuator"`
		}
		var sel struct {
			Actuator string `json:"actuator"`
		}
		_ = readJSON(filepath.Join(dir, "NF-MEASURE.json"), &nm)
		_ = readJSON(filepath.Join(dir, "NF-RESULT.json"), &res)
		_ = readJSON(filepath.Join(dir, "SELECTION.json"), &sel)
		fam, ok := tol.Families[sel.Actuator]
		if !ok {
			t.Logf("%s: no proposal for %q", filepath.Base(dir), sel.Actuator)
			continue
		}
		x, err := loadExport(filepath.Join(dir, "prometheus-export"), exportMetrics...)
		if err != nil {
			t.Logf("%s: %v", filepath.Base(dir), err)
			continue
		}
		// Gate-A injects as soon as the run's baseline ends: the baseline's
		// last 30 s is the pre-injection segment here.
		e := &evaluation{in: Input{TargetService: res.Target.Service, TargetSlot: res.Target.Slot}, tol: tol, pre: window{nm.Baseline.End - 30, nm.Baseline.End}}
		B, X, R := window{nm.Baseline.Start, nm.Baseline.End}, window{nm.Effect.Start, nm.Effect.End}, window{nm.Recovery.Start, nm.Recovery.End}
		var out []string
		for _, c := range fam.Effect {
			v, why := e.metric(x, c.Metric, B, X, R, X)
			out = append(out, fmt.Sprintf("effect %s=%.4f %s %g %s", c.Metric, v, c.Op, c.Value, why))
		}
		for _, c := range fam.Recovery {
			v, why := e.metric(x, c.Metric, B, R, R, R)
			out = append(out, fmt.Sprintf("recovery %s=%.4f %s %g %s", c.Metric, v, c.Op, c.Value, why))
		}
		lane, _ := json.Marshal(nm.Checks)
		t.Logf("%s %s target %s/%s\n  %s\n  lane checks %s", filepath.Base(dir), sel.Actuator, res.Target.Service, res.Target.Slot, strings.Join(out, "\n  "), lane)
	}
}

// TestProposalIsValidExceptTheHumanFields checks an UNSIGNED proposal
// (Q01_PROPOSAL): as it stands it is refused; with only the human fields
// filled (status, approver, instant, campaign) it validates. Skipped
// otherwise.
func TestProposalIsValidExceptTheHumanFields(t *testing.T) {
	path := os.Getenv("Q01_PROPOSAL")
	if path == "" {
		t.Skip("Q01_PROPOSAL not set")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseTolerances(raw); err == nil {
		t.Fatal("the UNSIGNED proposal validated as it stands")
	}
	var x Tolerances
	if err := json.Unmarshal(raw, &x); err != nil {
		t.Fatal(err)
	}
	x.Status, x.PreregisteredBy, x.PreregisteredAt, x.CampaignID = StatusPreregistered, "Proposal Check", "2026-10-23T00:00:00Z", "proposal-check"
	if err := x.Validate(); err != nil {
		t.Fatalf("the proposal is not valid apart from the human fields: %v", err)
	}
	t.Logf("proposal valid apart from the human fields: %d families", len(x.Families))
}
