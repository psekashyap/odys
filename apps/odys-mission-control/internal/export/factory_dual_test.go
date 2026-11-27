package export_test

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/export"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

func readJSON(t *testing.T, p string, v any) {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("%s: %v", p, err)
	}
}

// rawMember returns the bytes of one EVALUATOR observation member of the
// fixture archive, read through the ODYS reader's observation sink.
func rawMember(t *testing.T, src testkit.FactorySource, member string) []byte {
	t.Helper()
	store, err := os.OpenRoot(filepath.Join(src.Factory, "run", "state", "run", "archive"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var buf bytes.Buffer
	if _, err := archive.Open(store, src.EpisodeID, archive.Options{Observation: func(name string) io.Writer {
		if name == member {
			return &buf
		}
		return nil
	}}); err != nil {
		t.Fatal(err)
	}

	return buf.Bytes()
}

// TestDualCadenceExport: the labelled synthetic dual-cadence fixture
// (ARCHIVED, the evidence pack's nested shape) exports both cadences: two
// Brain episodes (the 15 s and the BRAIN_5S projection, named by
// episode_5s), both views under brain/odys/, one bundle index entry with its
// nested 5 s block. Negative control: the canary that lives only in the raw
// 5 s record (observation/brain-metrics-5s.json, EVALUATOR class) is in no
// Brain partition byte; positive control: it is in that archive member.
func TestDualCadenceExport(t *testing.T) {
	src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), testkit.FactoryPlant{Dual: &testkit.DualPlant{}})
	out := filepath.Join(t.TempDir(), "bundle")
	res, err := export.RunFactoryEpisode(factoryOptions(src, out))
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if res.Kind != bundle.KindSyntheticTest || len(res.Episodes) != 2 {
		t.Fatalf("result %s %v", res.Kind, res.Episodes)
	}
	var bm bundle.BrainManifest
	readJSON(t, filepath.Join(out, "brain", "BRAIN-MANIFEST.json"), &bm)
	op5 := brainplane.OpaqueEpisodeID(src.View5sSHA256)
	if bm.Episode5s != op5 || bm.ODYS == nil || bm.ODYS.View5s != "odys/"+src.EpisodeID+".brainview-5s.json" {
		t.Fatalf("manifest %+v", bm)
	}
	for _, ep := range bm.Episodes {
		var h brainplane.EpisodeHeader
		readJSON(t, filepath.Join(out, "brain", "episodes", ep, "EPISODE.json"), &h)
		want := brainplane.Window{DurationS: h.Window.DurationS, StepS: 15}
		if ep == op5 {
			want = brainplane.Window{DurationS: h.Window.DurationS, StepS: 5, Profile: brainplane.ProfileBrain5S, MetricsFromS: -15}
		}
		if h.Window != want {
			t.Errorf("episode %s window %+v, want %+v", ep, h.Window, want)
		}
	}
	var em evalplane.Manifest
	readJSON(t, filepath.Join(out, "evaluator", "EVAL-MANIFEST.json"), &em)
	if em.Factory.EpisodeID5s != op5 || em.Factory.BrainView5sSHA256 != src.View5sSHA256 {
		t.Fatalf("evaluator manifest %+v", em.Factory)
	}
	brain := partitionBytes(t, filepath.Join(out, "brain"))
	if bytes.Contains(brain, []byte(testkit.FactoryCanaryRaw5s)) || len(testkit.ScanLeaks(brain, []string{testkit.FactoryCanaryRaw5s})) > 0 {
		t.Fatal("NEGATIVE CONTROL FAILED: the raw 5 s record reached the Brain partition")
	}
	if hits := testkit.ScanLeaks(brain, testkit.FactoryCanaries()); len(hits) > 0 {
		t.Fatalf("canaries in the Brain partition: %v", hits)
	}
	if !bytes.Contains(rawMember(t, src, "observation/brain-metrics-5s.json"), []byte(testkit.FactoryCanaryRaw5s)) {
		t.Fatal("positive control: the canary is not in the archive's raw 5 s record")
	}
	if bytes.Contains(partitionBytes(t, filepath.Join(out, "evaluator")), []byte(testkit.FactoryCanaryRaw5s)) {
		t.Error("the raw 5 s record is not an exported source either")
	}
	var ix struct {
		Episodes []map[string]json.RawMessage `json:"episodes"`
	}
	readJSON(t, filepath.Join(out, "brain", "odys", "BRAIN-INDEX.json"), &ix)
	var nested struct {
		File, Cadence, Profile, Status string
	}
	if len(ix.Episodes) != 1 || json.Unmarshal(ix.Episodes[0]["brainview_5s"], &nested) != nil ||
		nested.File != src.EpisodeID+".brainview-5s.json" || nested.Cadence != "5s" || nested.Profile != brainplane.ProfileBrain5S || nested.Status != "EXPORTED" {
		t.Fatalf("bundle index 5 s block %+v", nested)
	}
	// a plan run of the same source also verifies the 5 s view
	plan := factoryOptions(src, filepath.Join(t.TempDir(), "never"))
	plan.PlanSources = true
	if _, err := export.RunFactoryEpisode(plan); err != nil {
		t.Fatalf("plan: %v", err)
	}
}

// TestDualCadenceStatuses: a 5 s plane the dataset record does not name
// ARCHIVED is never exported; the episode exports with its 15 s projection
// only and the evaluator manifest records no 5 s episode. The pairing and
// status/archive agreement refuse.
func TestDualCadenceStatuses(t *testing.T) {
	for _, st := range []string{"WITHHELD", "NOT_READ", "READ_FAILED", "THIN_MISMATCH", "BUILD_REFUSED", "DROPPED_ARCHIVE_CONTRACT", "DROPPED_READER_REFUSED", "READ_TIMEOUT"} {
		src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), testkit.FactoryPlant{Dual: &testkit.DualPlant{Status: st}})
		out := filepath.Join(t.TempDir(), "bundle")
		res, err := export.RunFactoryEpisode(factoryOptions(src, out))
		if err != nil {
			t.Fatalf("%s: export: %v", st, err)
		}
		if len(res.Episodes) != 1 {
			t.Errorf("%s: %d Brain episodes", st, len(res.Episodes))
		}
		if _, err := os.Stat(filepath.Join(out, "brain", "odys", src.EpisodeID+".brainview-5s.json")); err == nil {
			t.Errorf("%s: a 5 s view reached the Brain partition", st)
		}
		if bytes.Contains(partitionBytes(t, filepath.Join(out, "brain")), []byte(testkit.FactoryCanaryRaw5s)) {
			t.Errorf("%s: the raw 5 s record reached the Brain partition", st)
		}
		var em evalplane.Manifest
		readJSON(t, filepath.Join(out, "evaluator", "EVAL-MANIFEST.json"), &em)
		if em.Factory.EpisodeID5s != "" {
			t.Errorf("%s: evaluator manifest names a 5 s episode", st)
		}
	}
	for name, tc := range map[string]struct {
		plant testkit.DualPlant
		want  string
	}{
		"view without its raw record":       {testkit.DualPlant{OmitRecord: true}, "archived together"},
		"raw record without its view":       {testkit.DualPlant{OmitView: true}, "archived together"},
		"NOT_READ beside an archived plane": {testkit.DualPlant{Status: "NOT_READ", ForceArchive: true}, "archived 5 s view"},
		"an unknown status":                 {testkit.DualPlant{Status: "MAYBE"}, "brainview_5s_status"},
		// r2: READ_TIMEOUT is never ARCHIVED: beside an archived plane it refuses like every other absence status
		"READ_TIMEOUT, archived plane": {testkit.DualPlant{Status: "READ_TIMEOUT", ForceArchive: true}, "archived 5 s view"},
	} {
		src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), testkit.FactoryPlant{Dual: &tc.plant})
		out := filepath.Join(t.TempDir(), "bundle")
		_, err := export.RunFactoryEpisode(factoryOptions(src, out))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v (want %q)", name, err, tc.want)
		}
		if entries, _ := os.ReadDir(out); len(entries) != 0 {
			t.Errorf("%s: a refused export wrote %d entries", name, len(entries))
		}
	}
}

// TestDualCadenceBrainPartitionRefusesRawRecordRule: classification never
// lets the raw 5 s record be Brain-class, whatever the archive holds.
func TestDualCadenceRawRecordIsEvaluatorClass(t *testing.T) {
	src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), testkit.FactoryPlant{Dual: &testkit.DualPlant{}})
	store, err := os.OpenRoot(filepath.Join(src.Factory, "run", "state", "run", "archive"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	v, err := archive.Open(store, src.EpisodeID, archive.Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range v.Manifest.Entries {
		if e.Path == "observation/brain-metrics-5s.json" && e.Class != "EVALUATOR" || e.Path == "brain/brainview-5s.json" && e.Class != "BRAIN" {
			t.Errorf("%s classed %s", e.Path, e.Class)
		}
	}
	if !v.HasBrainView5s || v.BrainView5sSHA256 != src.View5sSHA256 {
		t.Fatalf("5 s member %v %s", v.HasBrainView5s, v.BrainView5sSHA256)
	}
}

// TestEvidenceLabel: the operator's provenance label of the evidence source
// is carried in the bundle index (Brain) and the evaluator manifest; a label
// with a path or a colon is refused before anything is read.
func TestEvidenceLabel(t *testing.T) {
	src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), testkit.FactoryPlant{Dual: &testkit.DualPlant{}})
	const label = "SYNTHETIC LABELLED FIXTURE (NOT AN INSTALLED RELEASE)"
	o := factoryOptions(src, filepath.Join(t.TempDir(), "bundle"))
	o.EvidenceLabel, o.EvidenceClass = label, "RESHAPED_QUALIFICATION_STORE"
	if _, err := export.RunFactoryEpisode(o); err != nil {
		t.Fatal(err)
	}
	var ix struct {
		EvidenceLabel string `json:"evidence_label"`
		EvidenceClass string `json:"evidence_class"`
	}
	readJSON(t, filepath.Join(o.Out, "brain", "odys", "BRAIN-INDEX.json"), &ix)
	var em evalplane.Manifest
	readJSON(t, filepath.Join(o.Out, "evaluator", "EVAL-MANIFEST.json"), &em)
	if ix.EvidenceLabel != label || em.Factory.EvidenceLabel != label || ix.EvidenceClass != "RESHAPED_QUALIFICATION_STORE" || em.Factory.EvidenceClass != ix.EvidenceClass {
		t.Fatalf("labels %q %q, class %q %q", ix.EvidenceLabel, em.Factory.EvidenceLabel, ix.EvidenceClass, em.Factory.EvidenceClass)
	}
	bad := factoryOptions(src, filepath.Join(t.TempDir(), "bundle"))
	bad.EvidenceClass = "INSTALLED_RELEASE"
	if _, err := export.RunFactoryEpisode(bad); err == nil {
		t.Error("an unknown evidence class was accepted")
	}
	for _, bad := range []string{"see ~/odys-work/x", "a: b", "/home/u/x", "../x", strings.Repeat("A", 161), "odys-work/si3/chain", "x /etc/shadow",
		"x \\root", "a..b", "x .ssh"} {
		o := factoryOptions(src, filepath.Join(t.TempDir(), "bundle"))
		o.EvidenceLabel = bad
		if _, err := export.RunFactoryEpisode(o); err == nil {
			t.Errorf("label %q accepted", bad)
		}
	}
}

// TestSequenceEval5s: the separately versioned 5 s sequence evaluation is
// accepted as its own exact schema, bound to a sealed view of the episode
// with that view's cadence, profile and step; every other shape refuses.
func TestSequenceEval5s(t *testing.T) {
	bind := func(cadence, profile, sha string, step float64) func(map[string]any, testkit.FactorySource, string) {
		return func(se map[string]any, src testkit.FactorySource, ds string) {
			if sha == "5s" {
				sha = src.View5sSHA256
			} else if sha == "15s" {
				sha = src.ViewSHA256
			}
			se["schema"], se["evaluator_version"] = "odys.decision-sequence-eval.5s.v1", "DECISION-EVAL-SEQ-5S-1"
			se["view_binding"] = map[string]any{"bound_cadence": cadence, "bound_profile": profile, "bound_sha256": sha, "scanned_view_sha256": sha,
				"grid_step_s": step, "dataset_record_sha256": ds}
		}
	}
	run := func(plant testkit.FactoryPlant) error {
		src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), plant)
		o := factoryOptions(src, filepath.Join(t.TempDir(), "bundle"))
		o.PlanSources = true
		_, err := export.RunFactoryEpisode(o)
		return err
	}
	for name, tc := range map[string]struct {
		plant testkit.FactoryPlant
		ok    bool
	}{
		"5 s, bound to the 5 s view":              {testkit.FactoryPlant{Dual: &testkit.DualPlant{}, SeqEval: bind("5s", "BRAIN_5S", "5s", 5)}, true},
		"5 s, bound to the 15 s view":             {testkit.FactoryPlant{Dual: &testkit.DualPlant{}, SeqEval: bind("15s", "FACTORY_72427B7", "15s", 15)}, true},
		"v1 unchanged":                            {testkit.FactoryPlant{Dual: &testkit.DualPlant{SeqEvalV1: true}}, true},
		"5 s view with the 15 s step":             {testkit.FactoryPlant{Dual: &testkit.DualPlant{}, SeqEval: bind("5s", "BRAIN_5S", "5s", 15)}, false},
		"5 s view called 15s":                     {testkit.FactoryPlant{Dual: &testkit.DualPlant{}, SeqEval: bind("15s", "FACTORY_72427B7", "5s", 15)}, false},
		"another view":                            {testkit.FactoryPlant{Dual: &testkit.DualPlant{}, SeqEval: bind("5s", "BRAIN_5S", strings.Repeat("a", 64), 5)}, false},
		"5 s view WITHHELD by the dataset record": {testkit.FactoryPlant{Dual: &testkit.DualPlant{Status: "WITHHELD"}, SeqEval: bind("5s", "BRAIN_5S", "5s", 5)}, false},
		"schema by prefix": {testkit.FactoryPlant{Dual: &testkit.DualPlant{}, SeqEval: func(se map[string]any, src testkit.FactorySource, ds string) {
			bind("5s", "BRAIN_5S", "5s", 5)(se, src, ds)
			se["schema"] = "odys.decision-sequence-eval.5s.v1.x"
		}}, false},
		"v1 carrying 5 s fields": {testkit.FactoryPlant{Dual: &testkit.DualPlant{}, SeqEval: func(se map[string]any, src testkit.FactorySource, ds string) {
			bind("5s", "BRAIN_5S", "5s", 5)(se, src, ds)
			se["schema"] = "odys.decision-sequence-eval.v1"
		}}, false},
		"another dataset record": {testkit.FactoryPlant{Dual: &testkit.DualPlant{}, SeqEval: func(se map[string]any, src testkit.FactorySource, ds string) {
			bind("5s", "BRAIN_5S", "5s", 5)(se, src, strings.Repeat("b", 64))
		}}, false},
	} {
		err := run(tc.plant)
		if (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestPackBlockGatesThe5sView (security review BLOCKER-1): an ARCHIVED 5 s
// view reaches the Brain partition only when the pack's brainview_5s block
// is EXPORTED with a PASS precheck and the archive member's digest. Every
// non-EXPORTED status the chain writes withholds it (no 5 s episode, no 5 s
// view, nothing of the chain's reason in the Brain partition; the status
// and reason recorded on the evaluator side); an unknown status or key
// shape refuses the export.
func TestPackBlockGatesThe5sView(t *testing.T) {
	for _, tc := range []struct {
		block, withheld, code string
	}{
		{"", "", ""},
		{"REFUSED", "PACK_REFUSED", ""},
		{"REFUSED_NAMED", "PACK_REFUSED", ""},
		{"NOT_NAMED_BY_RECORD", "PACK_NOT_NAMED_BY_RECORD", ""},
		{"NONE", "PACK_NO_5S_VIEW", ""},
		{"UNKNOWN_STATUS", "", export.EPack5sBlock},
		{"EXTRA_KEY", "", export.EPack5sBlock},
		{"FAIL_PRECHECK", "", export.EIdentityMismatch},
	} {
		src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), testkit.FactoryPlant{Dual: &testkit.DualPlant{Block: tc.block}})
		out := filepath.Join(t.TempDir(), "bundle")
		res, err := export.RunFactoryEpisode(factoryOptions(src, out))
		if tc.code != "" {
			if export.CodeOf(err) != tc.code {
				t.Errorf("%s: %v, want %s", tc.block, err, tc.code)
			}
			if entries, _ := os.ReadDir(out); len(entries) != 0 {
				t.Errorf("%s: a refused export wrote %d entries", tc.block, len(entries))
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", tc.block, err)
		}
		var em evalplane.Manifest
		readJSON(t, filepath.Join(out, "evaluator", "EVAL-MANIFEST.json"), &em)
		brain := partitionBytes(t, filepath.Join(out, "brain"))
		_, viewErr := os.Stat(filepath.Join(out, "brain", "odys", src.EpisodeID+".brainview-5s.json"))
		if tc.withheld == "" {
			if len(res.Episodes) != 2 || em.Factory.EpisodeID5s == "" || viewErr != nil {
				t.Errorf("EXPORTED: %v %q", res.Episodes, em.Factory.EpisodeID5s)
			}
			continue
		}
		if len(res.Episodes) != 1 || em.Factory.EpisodeID5s != "" || viewErr == nil || em.Factory.BrainView5sWithheld != tc.withheld {
			t.Errorf("%s: episodes %v, 5 s episode %q, withheld %q", tc.block, res.Episodes, em.Factory.EpisodeID5s, em.Factory.BrainView5sWithheld)
		}
		if bytes.Contains(brain, []byte("synthetic fixture refusal")) || bytes.Contains(brain, []byte("brainview_5s_sha256_named")) ||
			bytes.Contains(brain, []byte(`"brainview_5s"`)) || bytes.Contains(brain, []byte("BRAIN_5S")) {
			t.Errorf("%s: the chain's refused block or the 5 s profile reached the Brain partition", tc.block)
		}
		found := false
		for _, c := range res.Provenance.Checks {
			if strings.Contains(c.Detail, tc.withheld) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: no check line records %s", tc.block, tc.withheld)
		}
	}
}

// TestPostSealVerdict (security review MAJOR-1): lane D's post-seal leakage
// verdict is read: ok:false refuses with E_POST_SEAL_LEAK, a missing or
// malformed verdict with E_POST_SEAL_UNVERIFIED; ok:true exports.
func TestPostSealVerdict(t *testing.T) {
	for name, tc := range map[string]struct {
		set  func(se map[string]any)
		code string
	}{
		"ok true":   {func(se map[string]any) { se["leakage_post_seal"] = map[string]any{"ok": true} }, ""},
		"ok false":  {func(se map[string]any) { se["leakage_post_seal"] = map[string]any{"ok": false, "brainview_hits": []any{"x"}} }, export.EPostSealLeak},
		"absent":    {func(se map[string]any) { delete(se, "leakage_post_seal") }, export.EPostSealUnverified},
		"no ok":     {func(se map[string]any) { se["leakage_post_seal"] = map[string]any{"method": "x"} }, export.EPostSealUnverified},
		"malformed": {func(se map[string]any) { se["leakage_post_seal"] = "PASS" }, export.EPostSealUnverified},
		"ok string": {func(se map[string]any) { se["leakage_post_seal"] = map[string]any{"ok": "true"} }, export.EPostSealUnverified},
	} {
		set := tc.set
		src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), testkit.FactoryPlant{
			SeqEval: func(se map[string]any, _ testkit.FactorySource, _ string) { set(se) }})
		out := filepath.Join(t.TempDir(), "bundle")
		_, err := export.RunFactoryEpisode(factoryOptions(src, out))
		if export.CodeOf(err) != tc.code && !(tc.code == "" && err == nil) {
			t.Errorf("%s: %v, want %q", name, err, tc.code)
		}
	}
}

// TestSeqEvalOmitted (security re-review R-1, the reviewer's R1/R2 probes):
// a source without lane D's sequence evaluation has no post-seal verdict.
// The check line reads NOT_VERIFIED (never PASS), the ARCHIVED 5 s view is
// withheld from the Brain partition (POST_SEAL_NOT_VERIFIED, evaluator side)
// and only the 15 s episode is exported. The SEALED_EXPORT refusal of such a
// source is TestPostSealGate.
func TestSeqEvalOmitted(t *testing.T) {
	for _, probe := range []string{"R1 SEQUENCE-EVALUATION.json removed", "R2 eval-seq removed"} {
		src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), testkit.FactoryPlant{Dual: &testkit.DualPlant{}})
		if strings.HasPrefix(probe, "R1") {
			if err := os.Remove(filepath.Join(src.ODYS, "eval-seq", "SEQUENCE-EVALUATION.json")); err != nil {
				t.Fatal(err)
			}
		} else if err := os.RemoveAll(filepath.Join(src.ODYS, "eval-seq")); err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(t.TempDir(), "bundle")
		res, err := export.RunFactoryEpisode(factoryOptions(src, out))
		if err != nil {
			t.Fatalf("%s: %v", probe, err)
		}
		if res.Kind != bundle.KindSyntheticTest || len(res.Episodes) != 1 {
			t.Errorf("%s: kind %s, episodes %v: the 5 s episode was exported", probe, res.Kind, res.Episodes)
		}
		var em evalplane.Manifest
		readJSON(t, filepath.Join(out, "evaluator", "EVAL-MANIFEST.json"), &em)
		if em.Factory.EpisodeID5s != "" || em.Factory.BrainView5sWithheld != export.PostSealNotVerified || em.Factory.BrainView5sWithheldReason == "" {
			t.Errorf("%s: 5 s episode %q, withheld %q (%q)", probe, em.Factory.EpisodeID5s, em.Factory.BrainView5sWithheld, em.Factory.BrainView5sWithheldReason)
		}
		if _, err := os.Stat(filepath.Join(out, "brain", "odys", src.EpisodeID+".brainview-5s.json")); err == nil {
			t.Errorf("%s: the 5 s view reached the Brain partition", probe)
		}
		brain := partitionBytes(t, filepath.Join(out, "brain"))
		if bytes.Contains(brain, []byte(src.View5sSHA256)) || bytes.Contains(brain, []byte(`"brainview_5s"`)) || bytes.Contains(brain, []byte("BRAIN_5S")) {
			t.Errorf("%s: the 5 s view's digest, block or profile reached the Brain partition", probe)
		}
		verdict := map[string]string{}
		for _, c := range res.Provenance.Checks {
			if strings.Contains(c.Check, "post-seal") || strings.Contains(c.Check, "5 s view withheld") {
				verdict[c.Check] = c.Result
			}
			if c.Result == "PASS" && (strings.Contains(c.Check+c.Detail, "post-seal") || strings.Contains(c.Detail, "sequence evaluation agree")) {
				t.Errorf("%s: a PASS line vouches for the missing verdict: %s: %s", probe, c.Check, c.Detail)
			}
		}
		if verdict["lane D post-seal leakage check"] != "NOT_VERIFIED" || verdict["dual-cadence 5 s view withheld"] != "NOT_VERIFIED" {
			t.Errorf("%s: check lines %v, want NOT_VERIFIED", probe, verdict)
		}
	}
}

// TestSeqEvalOmittedCitedView (re-review R-1): with no sequence evaluation
// the 5 s view is withheld, so a Brain record that cites it refuses the
// export (E_POST_SEAL_UNVERIFIED) instead of shipping a dangling reference.
func TestSeqEvalOmittedCitedView(t *testing.T) {
	probe := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "probe"), testkit.FactoryPlant{Dual: &testkit.DualPlant{}})
	sha5 := probe.View5sSHA256
	src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), testkit.FactoryPlant{Dual: &testkit.DualPlant{},
		Records: func(r map[string][]byte) {
			testkit.FactoryRecordEdit(t, "brain/d000/decision.json", func(m map[string]any) {
				e := m["explanation"].(map[string]any)
				e["summary"] = fmter(e["summary"]) + " (5 s view " + sha5 + ")"
			})(r)
		}})
	if src.View5sSHA256 != sha5 {
		t.Skip("the fixture's 5 s view digest is not deterministic")
	}
	if err := os.Remove(filepath.Join(src.ODYS, "eval-seq", "SEQUENCE-EVALUATION.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := export.RunFactoryEpisode(factoryOptions(src, filepath.Join(t.TempDir(), "bundle"))); export.CodeOf(err) != export.EPostSealUnverified {
		t.Fatalf("a record citing the withheld 5 s view: %v, want %s", err, export.EPostSealUnverified)
	}
}

// TestPostSealMustCover5sView (security re-check R-2, the reviewer's D4 and
// D5 probes): lane D scans only the view its evaluation is bound to, so an
// ok:true verdict unlocks the 5 s view only from a 5 s evaluation bound to
// that view. D4 (a 5 s evaluation bound to the 15 s view) and D5 (a v1
// evaluation) export the 15 s episode only, with the 5 s view withheld as
// POST_SEAL_NOT_VERIFIED; a 5 s evaluation bound to another digest refuses
// (the binding names no sealed view of the episode).
func TestPostSealMustCover5sView(t *testing.T) {
	bind15 := func(se map[string]any, s testkit.FactorySource, ds string) {
		se["view_binding"] = map[string]any{"bound_cadence": "15s", "bound_profile": "FACTORY_72427B7", "bound_sha256": s.ViewSHA256,
			"scanned_view_sha256": s.ViewSHA256, "grid_step_s": 15, "dataset_record_sha256": ds}
	}
	other := strings.Repeat("c", 64)
	bindOther := func(se map[string]any, _ testkit.FactorySource, ds string) {
		se["view_binding"] = map[string]any{"bound_cadence": "5s", "bound_profile": "BRAIN_5S", "bound_sha256": other,
			"scanned_view_sha256": other, "grid_step_s": 5, "dataset_record_sha256": ds}
	}
	for _, tc := range []struct {
		name     string
		plant    testkit.FactoryPlant
		exported bool
		code     string
	}{
		{"control: 5 s evaluation bound to the 5 s view", testkit.FactoryPlant{Dual: &testkit.DualPlant{}}, true, ""},
		{"D4: 5 s evaluation bound to the 15 s view", testkit.FactoryPlant{Dual: &testkit.DualPlant{}, SeqEval: bind15}, false, ""},
		{"D5: v1 evaluation", testkit.FactoryPlant{Dual: &testkit.DualPlant{SeqEvalV1: true}}, false, ""},
		{"digest mismatch", testkit.FactoryPlant{Dual: &testkit.DualPlant{}, SeqEval: bindOther}, false, export.EFactoryRefused},
	} {
		src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), tc.plant)
		out := filepath.Join(t.TempDir(), "bundle")
		res, err := export.RunFactoryEpisode(factoryOptions(src, out))
		if tc.code != "" {
			if export.CodeOf(err) != tc.code {
				t.Errorf("%s: %v, want %s", tc.name, err, tc.code)
			}
			if entries, _ := os.ReadDir(out); len(entries) != 0 {
				t.Errorf("%s: a refused export wrote %d entries", tc.name, len(entries))
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var em evalplane.Manifest
		readJSON(t, filepath.Join(out, "evaluator", "EVAL-MANIFEST.json"), &em)
		_, viewErr := os.Stat(filepath.Join(out, "brain", "odys", src.EpisodeID+".brainview-5s.json"))
		if tc.exported {
			if len(res.Episodes) != 2 || em.Factory.EpisodeID5s == "" || viewErr != nil || em.Factory.BrainView5sWithheld != "" {
				t.Errorf("%s: episodes %v, 5 s episode %q, withheld %q", tc.name, res.Episodes, em.Factory.EpisodeID5s, em.Factory.BrainView5sWithheld)
			}
			continue
		}
		if len(res.Episodes) != 1 || em.Factory.EpisodeID5s != "" || viewErr == nil || em.Factory.BrainView5sWithheld != export.PostSealNotVerified ||
			!strings.Contains(em.Factory.BrainView5sWithheldReason, "not a 5 s evaluation bound to this 5 s view") {
			t.Errorf("%s: episodes %v, 5 s episode %q, withheld %q (%q)", tc.name, res.Episodes, em.Factory.EpisodeID5s,
				em.Factory.BrainView5sWithheld, em.Factory.BrainView5sWithheldReason)
		}
		brain := partitionBytes(t, filepath.Join(out, "brain"))
		if bytes.Contains(brain, []byte(src.View5sSHA256)) || bytes.Contains(brain, []byte(`"brainview_5s"`)) || bytes.Contains(brain, []byte("BRAIN_5S")) {
			t.Errorf("%s: the 5 s view's digest, block or profile reached the Brain partition", tc.name)
		}
		withheld := ""
		for _, c := range res.Provenance.Checks {
			if c.Check == "dual-cadence 5 s view withheld" {
				withheld = c.Result
			}
		}
		if withheld != "NOT_VERIFIED" {
			t.Errorf("%s: withheld check line %q, want NOT_VERIFIED", tc.name, withheld)
		}
	}
}
