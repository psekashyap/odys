package productionrun

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/q01"
)

// C14 integration: q01c is linked in the default build, and a missing or
// garbled q01c record at the call site yields INCONCLUSIVE (not
// established), never PASS; a valid record reaches the real q01c.Evaluate,
// which never PASSes an empty stage.
func TestC14Q01CLinkedRecordFailClosed(t *testing.T) {
	if !CompoundContractLinked {
		t.Fatal("q01c is not linked in the default build")
	}
	tmpl, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "ops", "factory", "compound", "q01c", "Q01C-TOLERANCES.TEMPLATE.UNSIGNED.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(tmpl, &m); err != nil {
		t.Fatal(err)
	}
	m["status"], m["preregistered_by"], m["preregistered_at"] = "PREREGISTERED", "Test Fixture Signer", "2026-10-25T13:00:00Z"
	m["campaign_id"], m["cluster_uid"] = "D9_MULTISEED_PILOT_V1", "u"
	valid, _ := json.Marshal(m)
	stage := t.TempDir()
	base := compoundQ01Input{StageDir: stage, EpisodeID: "ep-x", Seed: 1, CampaignID: "D9_MULTISEED_PILOT_V1", ClusterUID: "u"}
	for _, c := range []struct {
		name      string
		raw       []byte
		pin       string
		evaluated bool
	}{
		{"missing record", nil, sha256Hex(nil), false},
		{"garbled record (pin of the garbled bytes)", []byte(`{"contract":"arena.d9.q01c.v1"`), sha256Hex([]byte(`{"contract":"arena.d9.q01c.v1"`)), false},
		{"record bytes not the pin", valid, strings.Repeat("0", 64), false},
		{"unsigned template pinned", tmpl, sha256Hex(tmpl), false},
		{"valid record, empty stage (real q01c)", valid, sha256Hex(valid), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := base
			in.TolerancesRecord, in.TolerancesSHA256 = c.raw, c.pin
			v := compoundEvaluate(in)
			if v.Established || v.Outcome == q01.OutcomePass {
				t.Fatalf("outcome %s established %t", v.Outcome, v.Established)
			}
			notEval := strings.Contains(string(v.Raw), "q01c not evaluated")
			if !c.evaluated && (v.Outcome != q01.OutcomeInconclusive || !notEval) {
				t.Fatalf("outcome %s, want INCONCLUSIVE not evaluated: %s", v.Outcome, v.Raw)
			}
			if c.evaluated && notEval {
				t.Fatalf("a valid record was not handed to q01c: %s", v.Raw)
			}
			var doc map[string]any
			if err := json.Unmarshal(v.Raw, &doc); err != nil || doc["schema"] != "arena.d9.q01c-verdict.v1" {
				t.Fatalf("verdict file %s (%v)", v.Raw, err)
			}
		})
	}
}
