package export_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/export"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/factoryeval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// Security review of 81cc193a: MEDIUM-1 (NOT_APPLICABLE coverage on a self-reported n_decisions) and MEDIUM-2
// (case-folded keys read differently by Mission Control and the chain). Every case must refuse.

func secPlant(dual bool, se func(map[string]any), v2 func(map[string]any)) testkit.FactoryPlant {
	pl := testkit.FactoryPlant{SeqEval: func(m map[string]any, _ testkit.FactorySource, _ string) { se(m) }, PostSealV2: v2}
	if dual {
		pl.Dual = &testkit.DualPlant{}
	}

	return pl
}

func notApplicable(v map[string]any) {
	o2 := v["output_plane"].(map[string]any)["o2"].(map[string]any)
	o2["coverage"] = "NOT_APPLICABLE"
	delete(o2, "binding")
}

func seq(m map[string]any) map[string]any { return m["sequence"].(map[string]any) }

func refused(t *testing.T, name string, src testkit.FactorySource, code, inErr string) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "bundle")
	_, err := export.RunFactoryEpisode(factoryOptions(src, out))
	if export.CodeOf(err) != code || !strings.Contains(err.Error(), inErr) {
		t.Errorf("%s: %v, want %s naming %q", name, err, code, inErr)
	}
	if entries, _ := os.ReadDir(out); len(entries) != 0 {
		t.Errorf("%s: a refused export wrote %d entries", name, len(entries))
	}
}

// TestSecMedium1NotApplicableNeedsZeroVerifiedDecisions reproduces P2 (15 s) and P12 (dual): a v2 PASS with
// NOT_APPLICABLE coverage beside a recorded view-only ok:false, on a sequence with verified decisions, refuses
// whether n_decisions is 0, absent, not an integer or negative, with and without the governance sequence.
func TestSecMedium1NotApplicableNeedsZeroVerifiedDecisions(t *testing.T) {
	for _, dual := range []bool{false, true} {
		for name, edit := range map[string]func(map[string]any){
			"n_decisions 0":       func(m map[string]any) { seq(m)["n_decisions"] = 0 },
			"n_decisions absent":  func(m map[string]any) { delete(seq(m), "n_decisions") },
			"n_decisions string":  func(m map[string]any) { seq(m)["n_decisions"] = "3" },
			"n_decisions float":   func(m map[string]any) { seq(m)["n_decisions"] = 1.5 },
			"n_decisions -1":      func(m map[string]any) { seq(m)["n_decisions"] = -1 },
			"n_decisions too big": func(m map[string]any) { seq(m)["n_decisions"] = 99 },
		} {
			for _, keepGov := range []bool{true, false} {
				label := name + map[bool]string{false: " [15 s]", true: " [dual]"}[dual] + map[bool]string{true: "", false: " (no governance sequence)"}[keepGov]
				e := edit
				src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), secPlant(dual, func(m map[string]any) { recordedViewOnly(m); e(m) }, notApplicable))
				if !keepGov {
					if err := os.Remove(filepath.Join(src.ODYS, "governance-seq", "SEQUENCE-GOVERNANCE.json")); err != nil {
						t.Fatal(err)
					}
				}
				refused(t, label, src, export.EFactoryRefused, "n_decisions")
			}
		}
	}
}

// TestSecMedium1EvaluationListsFewerDecisions: an evaluation whose decision list and n_decisions agree with each
// other but not with the verified Brain sequence refuses at export (no v2), and at bundle open.
func TestSecMedium1EvaluationListsFewerDecisions(t *testing.T) {
	src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), secPlant(false, func(m map[string]any) {
		m["decisions"] = []any{}
		seq(m)["n_decisions"] = 0
	}, nil))
	refused(t, "an empty decision list beside verified decisions", src, export.EFactoryRefused, "verified Brain sequence")

	// bundle open: export a valid bundle, then shrink its evaluation and re-stamp it
	ok := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), secPlant(false, recordedOK, nil))
	out := filepath.Join(t.TempDir(), "bundle")
	if _, err := export.RunFactoryEpisode(factoryOptions(ok, out)); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(out, "evaluator", "odys", "eval-seq", "SEQUENCE-EVALUATION.json")
	m := readMap(t, p)
	m["decisions"] = []any{}
	seq(m)["n_decisions"] = 0
	writeStamped(t, p, m)
	resealEvaluator(t, out)
	if err := openEval(t, out); err == nil || !strings.Contains(err.Error(), "verified Brain sequence") {
		t.Errorf("bundle open of a shrunk evaluation: %v", err)
	}
}

// TestSecMedium2CaseFoldedKeys reproduces P13 (the recorded verdict, no v2: exported at freeze-3), P5 (the v2
// verdict and the recorded decision_hits beside a v2 PASS) and lone case variants, on 15 s and dual sources.
func TestSecMedium2CaseFoldedKeys(t *testing.T) {
	for _, dual := range []bool{false, true} {
		for _, tc := range []struct {
			name  string
			se    func(map[string]any)
			v2    func(map[string]any)
			code  string
			inErr string
		}{
			{"P13 recorded ok:false with OK:true, no v2", func(m map[string]any) {
				m["leakage_post_seal"] = map[string]any{"ok": false, "brainview_hits": []any{"x"}, "decision_hits": []any{}, "OK": true}
			}, nil, export.EFactoryRefused, "differ only by case"},
			{"recorded lone OK:true, no v2", func(m map[string]any) {
				m["leakage_post_seal"] = map[string]any{"OK": true, "decision_hits": []any{}}
			}, nil, export.EPostSealUnverified, "leakage_post_seal"},
			{"P5 v2 ok:false/LEAK with OK:true/Status:PASS", recordedViewOnly, func(v map[string]any) {
				v["ok"], v["status"], v["OK"], v["Status"] = false, "LEAK", true, "PASS"
			}, export.EFactoryRefused, "differ only by case"},
			{"v2 lone Ok:true", recordedOK, func(v map[string]any) { delete(v, "ok"); v["Ok"] = true }, export.EFactoryRefused, "post-seal verdict v2"},
			{"P5 recorded decision_hits:[x] with Decision_Hits:[] beside a v2 PASS", func(m map[string]any) {
				m["leakage_post_seal"] = map[string]any{"ok": false, "decision_hits": []any{"x"}, "brainview_hits": []any{}, "Decision_Hits": []any{}}
			}, v2True, export.EFactoryRefused, "differ only by case"},
			{"recorded lone Decision_Hits:[] beside a v2 PASS", func(m map[string]any) {
				m["leakage_post_seal"] = map[string]any{"ok": false, "Decision_Hits": []any{}, "brainview_hits": []any{"x"}}
			}, v2True, export.EFactoryRefused, "contradiction"},
			{"evaluation sequence N_Decisions", func(m map[string]any) { seq(m)["N_Decisions"] = seq(m)["n_decisions"] }, nil, export.EFactoryRefused, "differ only by case"},
			{"evaluation non-ASCII key", func(m map[string]any) { m["overallé"] = "PASS" }, nil, export.EFactoryRefused, "non-ASCII"},
			{"v2 nested Coverage", recordedViewOnly, func(v map[string]any) {
				v["output_plane"].(map[string]any)["o2"].(map[string]any)["Coverage"] = "VERIFIED"
			}, export.EFactoryRefused, "differ only by case"},
		} {
			label := tc.name + map[bool]string{false: " [15 s]", true: " [dual]"}[dual]
			src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), secPlant(dual, tc.se, tc.v2))
			refused(t, label, src, tc.code, tc.inErr)
		}
	}
}

// TestSecMedium2OtherEvaluatorRecords: the intake, the governance sequence, the pack index and SCENARIOS.json are
// read case-exactly too (each edited after the build, re-stamped where it carries a stamp).
func TestSecMedium2OtherEvaluatorRecords(t *testing.T) {
	for _, tc := range []struct {
		name, rel, key string
		stamp          bool
		inErr          string
	}{
		{"intake", "odys/eval-seq/INTAKE.json", "Truth_Read_Before_Seal", true, "intake"},
		{"governance sequence", "odys/governance-seq/SEQUENCE-GOVERNANCE.json", "LEDGER_HEAD", true, "governance sequence"},
		{"pack index", "pack/brain/BRAIN-INDEX.json", "Data_State", false, "BRAIN-INDEX.json"},
		{"scenarios", "pack/evaluator/SCENARIOS.json", "SCHEMA", false, "SCENARIOS.json"},
	} {
		src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), secPlant(false, recordedOK, v2True))
		root := map[string]string{"odys": src.ODYS, "pack": src.Pack}[strings.SplitN(tc.rel, "/", 2)[0]]
		p := filepath.Join(root, filepath.FromSlash(strings.SplitN(tc.rel, "/", 2)[1]))
		m := readMap(t, p)
		lower := strings.ToLower(tc.key)
		v, ok := m[lower]
		if !ok {
			t.Fatalf("%s: the fixture has no %q", tc.name, lower)
		}
		m[tc.key] = v
		if tc.stamp {
			writeStamped(t, p, m)
		} else {
			writePlain(t, p, m)
		}
		_, err := export.RunFactoryEpisode(factoryOptions(src, filepath.Join(t.TempDir(), "bundle")))
		if err == nil || !strings.Contains(err.Error(), tc.inErr) || !strings.Contains(err.Error(), "differ only by case") {
			t.Errorf("%s with %q beside %q: %v", tc.name, tc.key, lower, err)
		}
	}
	_ = factoryeval.PostSealV2Member
}

// writePlain writes m as indented JSON (an unstamped record).
func writePlain(t *testing.T, p string, m map[string]any) {
	t.Helper()
	b, err := json.MarshalIndent(m, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestSecLow6StrippedV2DoesNotOpen reproduces P8: a 15 s bundle exported on a recorded view-only ok:false beside a
// v2 PASS, with the v2 member, its manifest role and its SHA256SUMS line removed and the partition resealed, is not
// opened (its governing verdict would be the recorded ok:false, which the export gate refuses).
func TestSecLow6StrippedV2DoesNotOpen(t *testing.T) {
	src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), secPlant(false, recordedViewOnly, v2True))
	out := filepath.Join(t.TempDir(), "bundle")
	if _, err := export.RunFactoryEpisode(factoryOptions(src, out)); err != nil {
		t.Fatal(err)
	}
	if err := openEval(t, out); err != nil {
		t.Fatalf("control: %v", err)
	}
	root := filepath.Join(out, "evaluator")
	if err := os.Remove(filepath.Join(root, "odys", filepath.FromSlash(factoryeval.PostSealV2Member))); err != nil {
		t.Fatal(err)
	}
	em := readMap(t, filepath.Join(root, "EVAL-MANIFEST.json"))
	delete(em["factory"].(map[string]any)["sources"].(map[string]any), "odys:"+factoryeval.PostSealV2Member)
	writePlain(t, filepath.Join(root, "EVAL-MANIFEST.json"), em)
	sums, err := os.ReadFile(filepath.Join(root, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	var keep []string
	for _, l := range strings.Split(strings.TrimRight(string(sums), "\n"), "\n") {
		if !strings.HasSuffix(l, "  odys/"+factoryeval.PostSealV2Member) {
			keep = append(keep, l)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "SHA256SUMS"), []byte(strings.Join(keep, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	resealEvaluator(t, out)
	if err := openEval(t, out); err == nil || !strings.Contains(err.Error(), "governing post-seal verdict") {
		t.Errorf("a stripped v2 bundle: %v", err)
	}
}
