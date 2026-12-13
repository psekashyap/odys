package quiescence

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRealDataImpactV1V2 (v1/v2 impact assessment) evaluates real DIAGNOSTIC
// E2 stages (Q01_IMPACT_CASES, colon-separated) under each record of
// Q01_IMPACT_TOLERANCES (colon-separated; v1 and v2 analysis records) and
// reports, per stage, the outcome and the recovery checks. The diagnostic
// runs have no Gate-A sub-stage (Q01-GATE-A-GAP MISSING by construction).
// It only reports. Skipped otherwise.
func TestRealDataImpactV1V2(t *testing.T) {
	cases, tols := os.Getenv("Q01_IMPACT_CASES"), os.Getenv("Q01_IMPACT_TOLERANCES")
	if cases == "" || tols == "" {
		t.Skip("Q01_IMPACT_CASES / Q01_IMPACT_TOLERANCES not set")
	}
	var recs []Tolerances
	for _, p := range strings.Split(tols, ":") {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var tol Tolerances
		if err := json.Unmarshal(raw, &tol); err != nil {
			t.Fatal(err)
		}
		recs = append(recs, tol)
	}
	for _, dir := range strings.Split(cases, ":") {
		m, _ := filepath.Glob(filepath.Join(dir, "run", "dataset", "*.json"))
		if len(m) != 1 {
			t.Logf("%s: dataset manifests %v", filepath.Base(dir), m)
			continue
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
			for _, tol := range recs {
				tol.CampaignID, tol.ClusterUID = "impact", "impact"
				v := Evaluate(Input{StageDir: dir, EpisodeID: man.EpisodeID, Seed: man.EpisodeSeed, ActuatorID: id, TargetService: f.Service, TargetSlot: f.Slot,
					QueuesDeclared: sel.AsyncProvider != "", CampaignID: "impact", ClusterUID: "impact", Tolerances: tol})
				off := "v1"
				if tol.RecoveryObservation != nil {
					off = fmt.Sprintf("v2/%gs", tol.RecoveryObservation.StartOffsetSeconds)
				}
				var parts []string
				for _, c := range v.Checks {
					switch c.ID {
					case "Q01-RECOVERY", "Q01-WINDOWS", "Q01-RECOVERY-WINDOW", "Q01-POST-RECOVERY", "Q01-FAMILY-RECOVERY", "Q01-EFFECT", "Q01-TELEMETRY":
						vals, _ := json.Marshal(c.Values)
						d := c.Detail
						if len(d) > 140 {
							d = d[:140]
						}
						parts = append(parts, fmt.Sprintf("%s=%s %s %s", c.ID, c.Status, vals, d))
					}
				}
				t.Logf("IMPACT %s %s %s outcome=%s\n    %s", filepath.Base(dir), id, off, v.Outcome, strings.Join(parts, "\n    "))
			}
		}
	}
}
