package export_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/export"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// TestGovSequenceIdentity (negative tests M4): the governance sequence is bound by every identity field it carries:
// sequence_id and sequence_sha256 to the evaluated sequence (Parse), episode_ref and data_state to the verified Brain
// sequence (CheckGovSequence). Each altered alone and re-stamped refuses the export, with and without a v2 verdict;
// the control exports. The bundle-open side applies the same check (evalplane).
func TestGovSequenceIdentity(t *testing.T) {
	for _, tc := range []struct {
		field, value, inErr string
	}{
		{"", "", ""},
		{"sequence_id", "seq-other", "sequence_id or sequence_sha256"},
		{"sequence_sha256", strings.Repeat("f", 64), "sequence_id or sequence_sha256"},
		{"episode_ref", "ep-other-episode", "episode_ref or data_state"},
		{"data_state", "LIVE", "episode_ref or data_state"},
	} {
		src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), secPlant(false, recordedOK, v2True))
		p := filepath.Join(src.ODYS, "governance-seq", "SEQUENCE-GOVERNANCE.json")
		if tc.field != "" {
			m := readMap(t, p)
			if _, ok := m[tc.field]; !ok {
				t.Fatalf("the fixture's governance sequence has no %s", tc.field)
			}
			m[tc.field] = tc.value
			writeStamped(t, p, m)
			// without a v2 verdict the governance sequence must still be the evaluated one
			if err := os.Remove(filepath.Join(src.ODYS, "eval-seq", "POST-SEAL-LEAKAGE.v2.json")); err != nil {
				t.Fatal(err)
			}
		}
		out := filepath.Join(t.TempDir(), "bundle")
		_, err := export.RunFactoryEpisode(factoryOptions(src, out))
		if tc.field == "" {
			if err != nil {
				t.Fatalf("control: %v", err)
			}
			if err := openEval(t, out); err != nil {
				t.Fatalf("control open: %v", err)
			}
			// bundle open: the evaluator partition's copy, altered and resealed
			bp := filepath.Join(out, "evaluator", "odys", "governance-seq", "SEQUENCE-GOVERNANCE.json")
			m := readMap(t, bp)
			m["episode_ref"] = "ep-other-episode"
			writeStamped(t, bp, m)
			// re-bind the v2 verdict to the altered record, so that only the identity check can refuse
			vp := filepath.Join(out, "evaluator", "odys", "eval-seq", "POST-SEAL-LEAKAGE.v2.json")
			v := readMap(t, vp)
			v["output_plane"].(map[string]any)["o2"].(map[string]any)["binding"].(map[string]any)["sequence_governance_sha256"] = readMap(t, bp)["content_sha256"]
			writeStamped(t, vp, v)
			resealEvaluator(t, out)
			if err := openEval(t, out); err == nil || !strings.Contains(err.Error(), "episode_ref or data_state") {
				t.Errorf("bundle open of an altered governance sequence: %v", err)
			}
			continue
		}
		if export.CodeOf(err) != export.EFactoryRefused || !strings.Contains(err.Error(), tc.inErr) {
			t.Errorf("%s altered: %v, want %s naming %q", tc.field, err, export.EFactoryRefused, tc.inErr)
		}
	}
}
