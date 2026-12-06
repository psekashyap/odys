package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/quiescence"
)

// Review REVIEW-GEN-F-2960a99 M-6: the Go driver (this command, -contract)
// and the independent Python evaluator (factory/evaluator) on the
// same input, in-tree. For every committed Python contract fixture (q01-*), quiescence-eval
// -contract runs on its stage, contract and record, and each check's status
// and values must equal the independent evaluator's committed per-check
// results (independent-checks.json, regenerated and checked by the Python
// suite so it cannot go stale): same ids in the same order, the same status,
// the same value keys, values within 1e-9 relative.
const pyFixtures = "../../../factory/evaluator/tests/fixtures/synthetic"

func TestGoAgreesWithThePythonEvaluatorOnTheContractFixtures(t *testing.T) {
	dirs, _ := filepath.Glob(filepath.Join(pyFixtures, "q01-*"))
	// The committed contract fixtures: q01-errors, q01-latency, q01-binomial,
	// q01-anchor, q01-anchor-over, q01-guard (and later additions).
	if len(dirs) < 6 {
		t.Fatalf("expected at least the 6 committed contract fixtures, found %v", dirs)
	}
	for _, dir := range dirs {
		dir := dir
		t.Run(filepath.Base(dir), func(t *testing.T) {
			// The gate_a_departure.v1 golden fixtures are judged with the
			// (review-gated) guard computation enabled on both sides.
			if strings.HasPrefix(filepath.Base(dir), "q01-gate-") {
				defer quiescence.SetGateADepartureEnabled(true)()
			}
			var sub struct {
				ActuatorID     string `json:"actuator_id"`
				CampaignID     string `json:"campaign_id"`
				ClusterUID     string `json:"cluster_uid"`
				EpisodeID      string `json:"episode_id"`
				GateAEnd       string `json:"gate_a_end"`
				QueuesDeclared bool   `json:"queues_declared"`
				Seed           int64  `json:"seed"`
				TargetService  string `json:"target_service"`
				TargetSlot     string `json:"target_slot"`
			}
			readJSONFile(t, filepath.Join(dir, "subject.json"), &sub)
			raw, err := os.ReadFile(filepath.Join(dir, "contract.json"))
			if err != nil {
				t.Fatal(err)
			}
			sci, err := scientificSHA256(raw)
			if err != nil {
				t.Fatal(err)
			}
			args := []string{"-contract", filepath.Join(dir, "contract.json"), "-contract-sha256", sci,
				"-tolerances", filepath.Join(dir, "tolerances.json"), "-stage-dir", filepath.Join(dir, "stage"),
				"-gate-a-end", sub.GateAEnd, "-episode-id", sub.EpisodeID, "-seed", fmt.Sprint(sub.Seed), "-actuator", sub.ActuatorID,
				"-target-service", sub.TargetService, "-campaign-id", sub.CampaignID, "-cluster-uid", sub.ClusterUID}
			if sub.TargetSlot != "" {
				args = append(args, "-target-slot", sub.TargetSlot)
			}
			if sub.QueuesDeclared {
				args = append(args, "-queues-declared")
			}
			var out, errOut bytes.Buffer
			if code := run(args, &out, &errOut); code != 0 {
				t.Fatalf("quiescence-eval -contract exit %d: %s", code, errOut.String())
			}
			var v quiescence.Verdict
			if err := json.Unmarshal(out.Bytes(), &v); err != nil {
				t.Fatal(err)
			}
			var ind []struct {
				ID     string             `json:"id"`
				Status string             `json:"status"`
				Values map[string]float64 `json:"values"`
			}
			readJSONFile(t, filepath.Join(dir, "independent-checks.json"), &ind)
			if len(ind) != len(v.Checks) {
				t.Fatalf("checks: Go %d, independent %d\ngo: %v\nindependent: %v", len(v.Checks), len(ind), ids(v.Checks), ind)
			}
			binomialSeen := false
			for i, g := range v.Checks {
				p := ind[i]
				if g.ID != p.ID || g.Status != p.Status {
					t.Errorf("check %d: Go %s %s, independent %s %s (%s)", i, g.ID, g.Status, p.ID, p.Status, g.Detail)

					continue
				}
				if gk, pk := keys(g.Values), keys(p.Values); strings.Join(gk, ",") != strings.Join(pk, ",") {
					t.Errorf("%s value keys: Go %v, independent %v", g.ID, gk, pk)

					continue
				}
				for k, gv := range g.Values {
					if pv := p.Values[k]; math.Abs(gv-pv) > 1e-9*math.Max(1, math.Abs(pv)) {
						t.Errorf("%s %s: Go %v, independent %v", g.ID, k, gv, pv)
					}
				}
				if _, ok := g.Values["p_baseline"]; ok && g.Values["p_baseline"] > 0 {
					binomialSeen = true
				}
			}
			if filepath.Base(dir) == "q01-binomial" && !binomialSeen {
				t.Error("the non-degenerate fixture judged no binomial check with a baseline proportion > 0")
			}
			t.Logf("%s: %d checks agree (outcome %s)", filepath.Base(dir), len(v.Checks), v.Outcome)
		})
	}
}

func readJSONFile(t *testing.T, path string, out any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func keys(m map[string]float64) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)

	return out
}

func ids(cs []quiescence.Check) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.ID+"="+c.Status)
	}

	return out
}
