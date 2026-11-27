package export_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/export"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/factoryeval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/odysrec"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// P5 (LEAK-VERDICT-V2, docs/odys-integration/LEAK-VERDICT-V2-PREREGISTRATION.md §6): the separately versioned
// post-seal verdict odys.post-seal-leakage.v2 decides when present and bound; ok:false refuses whatever the
// recorded verdict says; absent, today's behaviour exactly; present but not accepted, refused; it never clears
// a recorded output-plane hit and never stands in for a missing sequence evaluation.

func recordedOK(se map[string]any)        { se["leakage_post_seal"] = map[string]any{"ok": true} }
func recordedMalformed(se map[string]any) { se["leakage_post_seal"] = "PASS" }
func recordedViewOnly(se map[string]any) {
	se["leakage_post_seal"] = map[string]any{"ok": false, "decision_hits": []any{}, "brainview_hits": []any{"x"}}
}
func recordedOutput(se map[string]any) {
	se["leakage_post_seal"] = map[string]any{"ok": false, "decision_hits": []any{"x"}, "brainview_hits": []any{}}
}
func recordedNoDecisionHits(se map[string]any) {
	se["leakage_post_seal"] = map[string]any{"ok": false, "brainview_hits": []any{"x"}}
}
func v2True(map[string]any)    {}
func v2False(v map[string]any) { v["ok"], v["status"] = false, "LEAK" }

// v2NotVerified is A2's fail-closed outcome: no hit, but the governance verdicts were not all scanned and bound.
func v2NotVerified(v map[string]any) {
	v["ok"], v["status"] = false, "NOT_VERIFIED"
	v["output_plane"].(map[string]any)["o2"].(map[string]any)["coverage"] = "NOT_VERIFIED"
}

func leakPlant(dual, seqEvalV1 bool, recorded func(map[string]any), v2 func(map[string]any)) testkit.FactoryPlant {
	pl := testkit.FactoryPlant{SeqEval: func(se map[string]any, _ testkit.FactorySource, _ string) { recorded(se) }, PostSealV2: v2}
	if dual {
		pl.Dual = &testkit.DualPlant{SeqEvalV1: seqEvalV1}
	}

	return pl
}

func checkLine(res export.Result, name string) (string, string) {
	for _, c := range res.Provenance.Checks {
		if c.Check == name {
			return c.Result, c.Detail
		}
	}

	return "", ""
}

// TestPostSealV2Combinations is every row of the preregistered table, on a 15 s-only and on a dual-cadence source.
func TestPostSealV2Combinations(t *testing.T) {
	for _, tc := range []struct {
		name      string
		seqEvalV1 bool // dual only: a v1 evaluation (bound to the 15 s view)
		recorded  func(map[string]any)
		v2        func(map[string]any)
		code      string
		cover5s   bool // dual: the 5 s view reaches the Brain partition
	}{
		{"v2 absent, recorded ok:true (today)", false, recordedOK, nil, "", true},
		{"v2 absent, recorded ok:false (today)", false, recordedViewOnly, nil, export.EPostSealLeak, false},
		{"v2 absent, recorded malformed (today)", false, recordedMalformed, nil, export.EPostSealUnverified, false},
		{"recorded ok:true, v2 ok:true", false, recordedOK, v2True, "", true},
		{"recorded ok:true, v2 ok:false", false, recordedOK, v2False, export.EPostSealLeak, false},
		{"recorded ok:true, v2 NOT_VERIFIED (A2)", false, recordedOK, v2NotVerified, export.EPostSealUnverified, false},
		{"recorded view-only ok:false, v2 NOT_VERIFIED (A2)", false, recordedViewOnly, v2NotVerified, export.EPostSealUnverified, false},
		{"recorded view-only ok:false, v2 ok:true", false, recordedViewOnly, v2True, "", true},
		{"recorded view-only ok:false, v2 ok:false", false, recordedViewOnly, v2False, export.EPostSealLeak, false},
		{"recorded output ok:false, v2 ok:true (contradiction)", false, recordedOutput, v2True, export.EFactoryRefused, false},
		{"recorded output ok:false, v2 ok:false", false, recordedOutput, v2False, export.EPostSealLeak, false},
		{"recorded ok:false without decision_hits, v2 ok:true", false, recordedNoDecisionHits, v2True, export.EFactoryRefused, false},
		{"recorded malformed, v2 ok:true", false, recordedMalformed, v2True, export.EPostSealUnverified, false},
		{"v1 evaluation, recorded view-only ok:false, v2 ok:true", true, recordedViewOnly, v2True, "", false},
		{"v1 evaluation, recorded ok:true, v2 ok:false", true, recordedOK, v2False, export.EPostSealLeak, false},
	} {
		for _, dual := range []bool{false, true} {
			if tc.seqEvalV1 && !dual {
				continue // a 15 s-only fixture always carries a v1 evaluation: covered by the dual=false rows
			}
			name := tc.name + map[bool]string{false: " [15 s]", true: " [dual]"}[dual]
			src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), leakPlant(dual, tc.seqEvalV1, tc.recorded, tc.v2))
			out := filepath.Join(t.TempDir(), "bundle")
			res, err := export.RunFactoryEpisode(factoryOptions(src, out))
			if tc.code != "" {
				if export.CodeOf(err) != tc.code {
					t.Errorf("%s: %v, want %s", name, err, tc.code)
				}
				if entries, _ := os.ReadDir(out); len(entries) != 0 {
					t.Errorf("%s: a refused export wrote %d entries", name, len(entries))
				}
				continue
			}
			if err != nil {
				t.Errorf("%s: %v", name, err)
				continue
			}
			r, d := checkLine(res, "lane D post-seal leakage check")
			if r != "PASS" || (tc.v2 != nil) != strings.Contains(d, factoryeval.PostSealV2Schema) {
				t.Errorf("%s: post-seal check line %s: %s", name, r, d)
			}
			var em evalplane.Manifest
			readJSON(t, filepath.Join(out, "evaluator", "EVAL-MANIFEST.json"), &em)
			_, viewErr := os.Stat(filepath.Join(out, "brain", "odys", src.EpisodeID+".brainview-5s.json"))
			switch {
			case !dual:
				if len(res.Episodes) != 1 || em.Factory.EpisodeID5s != "" {
					t.Errorf("%s: episodes %v", name, res.Episodes)
				}
			case tc.cover5s:
				if len(res.Episodes) != 2 || em.Factory.EpisodeID5s == "" || viewErr != nil || em.Factory.BrainView5sWithheld != "" {
					t.Errorf("%s: the 5 s view was not exported (episodes %v, withheld %q)", name, res.Episodes, em.Factory.BrainView5sWithheld)
				}
			default:
				if len(res.Episodes) != 1 || viewErr == nil || em.Factory.BrainView5sWithheld != export.PostSealNotVerified {
					t.Errorf("%s: episodes %v, withheld %q: the 5 s view must stay withheld (R-2)", name, res.Episodes, em.Factory.BrainView5sWithheld)
				}
			}
			if tc.v2 != nil {
				if _, err := os.Stat(filepath.Join(out, "evaluator", "odys", filepath.FromSlash(factoryeval.PostSealV2Member))); err != nil {
					t.Errorf("%s: the v2 verdict is not in the evaluator partition: %v", name, err)
				}
				if b := partitionBytes(t, filepath.Join(out, "brain")); strings.Contains(string(b), factoryeval.PostSealV2Schema) {
					t.Errorf("%s: the v2 verdict reached the Brain partition", name)
				}
			}
		}
	}
}

// TestPostSealV2NeedsTheEvaluation: a v2 verdict never stands in for a missing sequence evaluation (R-1).
func TestPostSealV2NeedsTheEvaluation(t *testing.T) {
	for _, dual := range []bool{false, true} {
		src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), leakPlant(dual, false, recordedViewOnly, v2True))
		if err := os.Remove(filepath.Join(src.ODYS, "eval-seq", "SEQUENCE-EVALUATION.json")); err != nil {
			t.Fatal(err)
		}
		if _, err := export.RunFactoryEpisode(factoryOptions(src, filepath.Join(t.TempDir(), "bundle"))); export.CodeOf(err) != export.EFactoryRefused ||
			!strings.Contains(err.Error(), "without the sequence evaluation") {
			t.Errorf("dual=%v: %v, want %s", dual, err, export.EFactoryRefused)
		}
	}
}

// TestPostSealV2NotAccepted: each acceptance field altered alone (the verdict re-stamped), and a broken stamp,
// refuse the episode; a recorded ok:false is never relieved by a verdict Mission Control does not accept.
func TestPostSealV2NotAccepted(t *testing.T) {
	other := strings.Repeat("c", 64)
	sub := func(k string, f func(m map[string]any)) func(map[string]any) {
		return func(v map[string]any) { f(v[k].(map[string]any)) }
	}
	edits := map[string]func(map[string]any){
		"schema":                  func(v map[string]any) { v["schema"] = "odys.post-seal-leakage.v2.1" },
		"schema v1":               func(v map[string]any) { v["schema"] = "odys.post-seal-leakage.v1" },
		"rule_version":            func(v map[string]any) { v["rule_version"] = "LEAK-VERDICT-V3" },
		"episode_id":              func(v map[string]any) { v["episode_id"] = "ep-00000000000000000000" },
		"ok absent":               func(v map[string]any) { delete(v, "ok") },
		"ok string":               func(v map[string]any) { v["ok"] = "true" },
		"ok null":                 func(v map[string]any) { v["ok"] = nil },
		"evaluation.schema":       sub("evaluation", func(m map[string]any) { m["schema"] = factoryeval.SequenceEvalSchema + "x" }),
		"evaluation.content":      sub("evaluation", func(m map[string]any) { m["content_sha256"] = other }),
		"evaluation.file":         sub("evaluation", func(m map[string]any) { m["file_sha256"] = other }),
		"sequence_content_sha256": func(v map[string]any) { v["sequence_content_sha256"] = other },
		"view bound+scanned":      sub("view_binding", func(m map[string]any) { m["bound_sha256"], m["scanned_view_sha256"] = other, other }),
		"view scanned":            sub("view_binding", func(m map[string]any) { m["scanned_view_sha256"] = other }),
		"view cadence":            sub("view_binding", func(m map[string]any) { m["bound_cadence"] = "1s" }),
		"view profile":            sub("view_binding", func(m map[string]any) { m["bound_profile"] = "BRAIN_1S" }),
		"view step":               sub("view_binding", func(m map[string]any) { m["grid_step_s"] = 1 }),
		"view dataset":            sub("view_binding", func(m map[string]any) { m["dataset_record_sha256"] = other }),
		"truth.truth_seal":        sub("truth", func(m map[string]any) { m["truth_seal"] = "sha256:" + other }),
		"truth.episode_json":      sub("truth", func(m map[string]any) { m["episode_json_sha256"] = other }),
		"evaluation absent":       func(v map[string]any) { delete(v, "evaluation") },
		"view_binding absent":     func(v map[string]any) { delete(v, "view_binding") },
		// A2: status and governance coverage
		"status absent":               func(v map[string]any) { delete(v, "status") },
		"status unknown":              func(v map[string]any) { v["status"] = "OK" },
		"status PASS with ok:false":   func(v map[string]any) { v["ok"] = false },
		"status LEAK with ok:true":    func(v map[string]any) { v["status"] = "LEAK" },
		"status NOT_VERIFIED, ok":     func(v map[string]any) { v["status"] = "NOT_VERIFIED" },
		"coverage NOT_VERIFIED, ok":   sub("output_plane", func(m map[string]any) { m["o2"].(map[string]any)["coverage"] = "NOT_VERIFIED" }),
		"coverage NOT_APPLICABLE, ok": sub("output_plane", func(m map[string]any) { m["o2"].(map[string]any)["coverage"] = "NOT_APPLICABLE" }),
		"coverage absent":             func(v map[string]any) { delete(v, "output_plane") },
		"coverage other sequence governance": sub("output_plane", func(m map[string]any) {
			m["o2"].(map[string]any)["binding"].(map[string]any)["sequence_governance_sha256"] = other
		}),
		"coverage other ledger head": sub("output_plane", func(m map[string]any) {
			m["o2"].(map[string]any)["binding"].(map[string]any)["ledger_head"] = other
		}),
		"governance sequence removed": nil, // set below
		"bound to the other view":     nil, // set below per cadence
		"stamp (edited after it)":     nil,
	}
	for _, dual := range []bool{false, true} {
		for name, edit := range edits {
			label := name + map[bool]string{false: " [15 s]", true: " [dual]"}[dual]
			e := edit
			switch {
			case name == "bound to the other view" && !dual: // the v1 evaluation's verdict bound to a 5 s profile
				e = sub("view_binding", func(m map[string]any) { m["bound_cadence"], m["bound_profile"], m["grid_step_s"] = "5s", "BRAIN_5S", 5 })
			case e == nil:
				e = v2True
			}
			pl := leakPlant(dual, false, recordedViewOnly, e)
			src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), pl)
			if name == "bound to the other view" && dual { // the 5 s evaluation's verdict re-bound to the 15 s view
				rebindV2(t, src, func(vb map[string]any) {
					vb["bound_cadence"], vb["bound_profile"], vb["grid_step_s"] = "15s", "FACTORY_72427B7", 15
					vb["bound_sha256"], vb["scanned_view_sha256"] = src.ViewSHA256, src.ViewSHA256
				})
			}
			if name == "governance sequence removed" {
				if err := os.Remove(filepath.Join(src.ODYS, "governance-seq", "SEQUENCE-GOVERNANCE.json")); err != nil {
					t.Fatal(err)
				}
			}
			if name == "stamp (edited after it)" {
				p := filepath.Join(src.ODYS, filepath.FromSlash(factoryeval.PostSealV2Member))
				b, _ := os.ReadFile(p)
				var m map[string]any
				_ = json.Unmarshal(b, &m)
				m["note"] = "edited after the stamp"
				nb, _ := json.Marshal(m)
				if err := os.WriteFile(p, nb, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			out := filepath.Join(t.TempDir(), "bundle")
			_, err := export.RunFactoryEpisode(factoryOptions(src, out))
			if export.CodeOf(err) != export.EFactoryRefused || !strings.Contains(err.Error(), "post-seal verdict v2") {
				t.Errorf("%s: %v, want %s (post-seal verdict v2)", label, err, export.EFactoryRefused)
			}
			if entries, _ := os.ReadDir(out); len(entries) != 0 {
				t.Errorf("%s: a refused export wrote %d entries", label, len(entries))
			}
		}
	}
}

// rebindV2 edits the fixture's v2 verdict's view binding and re-stamps it.
func rebindV2(t *testing.T, src testkit.FactorySource, edit func(vb map[string]any)) {
	t.Helper()
	p := filepath.Join(src.ODYS, filepath.FromSlash(factoryeval.PostSealV2Member))
	m := readMap(t, p)
	edit(m["view_binding"].(map[string]any))
	writeStamped(t, p, m)
}

func readMap(t *testing.T, p string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}

	return m
}

// writeStamped writes m with content_sha256 = common.stamp's digest.
func writeStamped(t *testing.T, p string, m map[string]any) {
	t.Helper()
	delete(m, "content_sha256")
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	c, err := odysrec.Canonical(b, "content_sha256")
	if err != nil {
		t.Fatal(err)
	}
	s := sha256.Sum256(c)
	m["content_sha256"] = hex.EncodeToString(s[:])
	nb, _ := json.MarshalIndent(m, "", " ")
	if err := os.WriteFile(p, nb, 0o644); err != nil {
		t.Fatal(err)
	}
}

// openEval opens an exported bundle as the evaluator server does.
func openEval(t *testing.T, out string) error {
	t.Helper()
	brain, err := brainplane.Open(out, true)
	if err != nil {
		t.Fatal(err)
	}
	set, err := odysrec.Attach(brain, out, true)
	brain.Close()
	if err != nil {
		t.Fatal(err)
	}
	_, err = evalplane.Open(evalplane.Options{BundleDir: out, AllowSynthetic: true, ODYS: set})

	return err
}

// TestPostSealV2BundleOpen: the evaluator server re-applies the rule on the bundle's evaluator partition. A dual
// bundle exported on a recorded view-only ok:false and a v2 ok:true opens with its 5 s projection; the same bundle
// with the v2 verdict removed (the recorded ok:false then governs the 5 s gate, R-2), turned ok:false, re-bound or
// unstamped does not.
func TestPostSealV2BundleOpen(t *testing.T) {
	export1 := func(t *testing.T, dual bool) (string, testkit.FactorySource) {
		src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), leakPlant(dual, false, recordedViewOnly, v2True))
		out := filepath.Join(t.TempDir(), "bundle")
		res, err := export.RunFactoryEpisode(factoryOptions(src, out))
		if err != nil {
			t.Fatal(err)
		}
		if dual && len(res.Episodes) != 2 {
			t.Fatalf("episodes %v", res.Episodes)
		}

		return out, src
	}
	member := func(out string) string {
		return filepath.Join(out, "evaluator", "odys", filepath.FromSlash(factoryeval.PostSealV2Member))
	}
	for _, dual := range []bool{true, false} {
		out, _ := export1(t, dual)
		if err := openEval(t, out); err != nil {
			t.Fatalf("dual=%v: the exported bundle does not open: %v", dual, err)
		}
	}
	for _, tc := range []struct {
		name  string
		dual  bool
		edit  func(t *testing.T, p string)
		inErr string
	}{
		{"v2 removed (dual: the recorded ok:false governs the 5 s gate)", true, func(t *testing.T, p string) {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			// drop its manifest role and its SHA256SUMS line (resealEvaluator re-hashes every listed file)
			root := strings.TrimSuffix(p, filepath.FromSlash("/odys/"+factoryeval.PostSealV2Member))
			em := readMap(t, filepath.Join(root, "EVAL-MANIFEST.json"))
			delete(em["factory"].(map[string]any)["sources"].(map[string]any), "odys:"+factoryeval.PostSealV2Member)
			emb, _ := json.MarshalIndent(em, "", " ")
			if err := os.WriteFile(filepath.Join(root, "EVAL-MANIFEST.json"), append(emb, '\n'), 0o644); err != nil {
				t.Fatal(err)
			}
			sp := filepath.Join(root, "SHA256SUMS")
			sums, err := os.ReadFile(sp)
			if err != nil {
				t.Fatal(err)
			}
			var keep []string
			for _, l := range strings.Split(strings.TrimRight(string(sums), "\n"), "\n") {
				if !strings.HasSuffix(l, "  odys/"+factoryeval.PostSealV2Member) {
					keep = append(keep, l)
				}
			}
			if err := os.WriteFile(sp, []byte(strings.Join(keep, "\n")+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, "the governing post-seal verdict (the recorded leakage_post_seal"}, // LOW-6 refuses it before the 5 s gate
		{"v2 ok:false [dual]", true, func(t *testing.T, p string) { m := readMap(t, p); v2False(m); writeStamped(t, p, m) }, "is ok:false (LEAK)"},
		{"v2 ok:false [15 s]", false, func(t *testing.T, p string) { m := readMap(t, p); v2False(m); writeStamped(t, p, m) }, "is ok:false (LEAK)"},
		{"v2 NOT_VERIFIED [15 s]", false, func(t *testing.T, p string) { m := readMap(t, p); v2NotVerified(m); writeStamped(t, p, m) }, "is ok:false (NOT_VERIFIED)"},
		{"v2 ok:true with unverified coverage [15 s]", false, func(t *testing.T, p string) {
			m := readMap(t, p)
			m["output_plane"].(map[string]any)["o2"].(map[string]any)["coverage"] = "NOT_VERIFIED"
			writeStamped(t, p, m)
		}, "without verified governance coverage"},
		{"v2 re-bound to another evaluation", true, func(t *testing.T, p string) {
			m := readMap(t, p)
			m["evaluation"].(map[string]any)["content_sha256"] = strings.Repeat("c", 64)
			writeStamped(t, p, m)
		}, "post-seal verdict v2"},
		{"v2 stamp broken", false, func(t *testing.T, p string) {
			m := readMap(t, p)
			m["note"] = "x"
			b, _ := json.Marshal(m)
			if err := os.WriteFile(p, b, 0o644); err != nil {
				t.Fatal(err)
			}
		}, "post-seal verdict v2"},
	} {
		out, _ := export1(t, tc.dual)
		tc.edit(t, member(out))
		resealEvaluator(t, out)
		if err := openEval(t, out); err == nil || !strings.Contains(err.Error(), tc.inErr) {
			t.Errorf("%s: %v, want an error naming %q", tc.name, err, tc.inErr)
		}
	}
}
