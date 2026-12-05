package odysrec

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

// Parity of the revision-2 port with contracts/odys_contracts.py: every
// case in testdata/parity-rev2/MANIFEST.json carries the Python verdict
// (gen_rev2.py), and the Go port must reach the same one: the same rule
// and seal problems, the same admission reason (and detail, except where
// it quotes a schema problem, whose wording is each validator's own), the
// same select_scores choice and rejections, the same sequence_problems.

type parityCase struct {
	Kind        string   `json:"kind"`
	Name        string   `json:"name"`
	File        string   `json:"file"`
	Files       []string `json:"files"`
	Decisions   []string `json:"decisions"`
	SchemaValid bool     `json:"schema_valid"`
	Problems    []string `json:"problems"`
	Params      struct {
		BrainViewSHA256 string   `json:"brainview_sha256"`
		EpisodeRef      string   `json:"episode_ref"`
		DataState       string   `json:"data_state"`
		Cutoff          string   `json:"cutoff"`
		Subject         *Subject `json:"subject"`
		ViewWindow      *struct {
			Start string `json:"start"`
			End   string `json:"end"`
		} `json:"view_window"`
		MaxAgeS *float64 `json:"max_age_s"`
	} `json:"params"`
	Reason      *string           `json:"reason"`
	Detail      *string           `json:"detail"`
	DetailExact bool              `json:"detail_exact"`
	Latest      map[string]string `json:"latest"`
	Rejected    []Rejected        `json:"rejected"`
}

const parityDir = "testdata/parity-rev2"

func parityCases(t *testing.T) []parityCase {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(parityDir, "MANIFEST.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		ContractsSHA256 string       `json:"contracts_sha256"`
		Cases           []parityCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	// the manifest is regenerated whenever the Python contracts change
	py, err := os.ReadFile(filepath.Join(repoRoot(), "contracts", "odys_contracts.py"))
	if err != nil {
		t.Fatal(err)
	}
	if h := sha256.Sum256(py); hex.EncodeToString(h[:]) != m.ContractsSHA256 {
		t.Fatalf("parity manifest was generated from another contracts/odys_contracts.py: run testdata/gen_rev2.py")
	}
	if len(m.Cases) < 80 {
		t.Fatalf("only %d parity cases", len(m.Cases))
	}

	return m.Cases
}

func readCase(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(parityDir, name))
	if err != nil {
		t.Fatal(err)
	}

	return b
}

func (c parityCase) inputs() AdmissionInputs {
	in := AdmissionInputs{BrainViewSHA256: c.Params.BrainViewSHA256, EpisodeRef: c.Params.EpisodeRef, DataState: c.Params.DataState,
		Cutoff: c.Params.Cutoff, Subject: c.Params.Subject, MaxAgeS: c.Params.MaxAgeS}
	if w := c.Params.ViewWindow; w != nil {
		in.ViewWindow = &[2]string{w.Start, w.End}
	}

	return in
}

func TestRevision2ParityWithPython(t *testing.T) {
	kinds := map[string]int{}
	for _, c := range parityCases(t) {
		kinds[c.Kind]++
		t.Run(c.Kind+"/"+c.Name, func(t *testing.T) {
			switch c.Kind {
			case "problems":
				got := Problems(readCase(t, c.File))
				if !c.SchemaValid {
					// both validators refuse the shape (wording differs)
					if len(got) == 0 || len(c.Problems) == 0 {
						t.Fatalf("python %v, go %v", c.Problems, got)
					}
					return
				}
				if len(got) == 0 && len(c.Problems) == 0 {
					return
				}
				if !reflect.DeepEqual(got, c.Problems) {
					t.Fatalf("\npython %q\ngo     %q", c.Problems, got)
				}
			case "admission":
				reason, detail := ScoreAdmission(readCase(t, c.File), c.inputs())
				want := ""
				if c.Reason != nil {
					want = *c.Reason
				}
				if reason != want {
					t.Fatalf("reason: python %q go %q (%s)", want, reason, detail)
				}
				if c.DetailExact && detail != *c.Detail {
					t.Fatalf("detail:\npython %q\ngo     %q", *c.Detail, detail)
				}
			case "select":
				var recs [][]byte
				ids := []string{}
				for _, f := range c.Files {
					b := readCase(t, f)
					recs = append(recs, b)
					var s struct {
						ScoreID string `json:"score_id"`
					}
					_ = json.Unmarshal(b, &s)
					ids = append(ids, s.ScoreID)
				}
				latest, rejected := SelectScores(recs, c.inputs())
				got := map[string]string{}
				for k, i := range latest {
					got[k.Stream+"|"+k.Kind+"|"+k.ID] = ids[i]
				}
				if !reflect.DeepEqual(got, c.Latest) {
					t.Fatalf("latest:\npython %v\ngo     %v", c.Latest, got)
				}
				if !reflect.DeepEqual(rejected, c.Rejected) {
					t.Fatalf("rejected:\npython %+v\ngo     %+v", c.Rejected, rejected)
				}
			case "sequence":
				var decs [][]byte
				for _, f := range c.Decisions {
					decs = append(decs, readCase(t, f))
				}
				got, err := SequenceProblemsRaw(readCase(t, c.File), decs)
				if err != nil {
					t.Fatal(err)
				}
				if len(got) == 0 && len(c.Problems) == 0 {
					return
				}
				if !reflect.DeepEqual(got, c.Problems) {
					t.Fatalf("\npython %q\ngo     %q", c.Problems, got)
				}
			default:
				t.Fatalf("unknown case kind %q", c.Kind)
			}
		})
	}
	for _, k := range []string{"problems", "admission", "select", "sequence"} {
		if kinds[k] == 0 {
			t.Errorf("no %s parity case", k)
		}
	}
}

// TestRevision2SetServesSequenceAdmissionAndGovernance: the SYNTHETIC
// revision-2 records load with no refusal; the sequence binds; every
// decision shows the gate's admitted and refused scores in agreement with
// the Brain's recorded inputs; the governance verdict of the rollback is
// REFUSED with APPROVAL_REQUIRED.
func TestRevision2SetServesSequenceAdmissionAndGovernance(t *testing.T) {
	s := load(t, Options{RecordsDir: filepath.Join("testdata", "records", "rev2-synthetic"), ReplayIndexes: []string{p6Index()},
		AllowSynthetic: true, GovernanceDir: filepath.Join("testdata", "governance", "rev2-synthetic")})
	ix := index(t, s)
	if len(ix.Refusals) != 0 {
		t.Fatalf("refusals: %+v", ix.Refusals)
	}
	seqs := s.Sequences(ctx).Data.([]providers.SequenceSummary)
	if len(seqs) != 1 || seqs[0].Binding != SeqBound || seqs[0].Decisions != 3 || seqs[0].DataState != providers.DataSynthetic {
		t.Fatalf("sequences %+v", seqs)
	}
	a, ok := s.Sequence(ctx, seqs[0].SequenceID)
	if !ok {
		t.Fatal("sequence not served")
	}
	v := a.Data.(providers.SequenceView)
	if len(v.Steps) != 3 || v.Steps[1].Changes == nil || !v.Steps[1].Changes.DiagnosisChanged || len(v.Steps[1].Changes.Reasons) != 2 ||
		v.Steps[0].Outcome != "INSUFFICIENT_EVIDENCE" || v.Steps[1].Leading == nil || v.Steps[1].Leading.Mechanism != "BAD_DEPLOY" ||
		v.Steps[1].Governance != "REFUSED" || !v.Steps[2].Final {
		t.Fatalf("steps %+v", v.Steps)
	}
	for i, st := range v.Steps {
		d, ok := s.Decision(ctx, st.DecisionID)
		if !ok {
			t.Fatalf("decision %d not served", i)
		}
		dv := d.Data.(providers.DecisionView)
		ad := dv.Admission
		if ad.Status != "EVALUATED" || ad.Disagreements != 0 || ad.Admitted == 0 || ad.Refused == 0 || dv.Revision2.SequenceID != seqs[0].SequenceID {
			t.Fatalf("decision %d admission %+v rev2 %+v", i, ad, dv.Revision2)
		}
		reasons := map[string]bool{}
		for _, e := range ad.Entries {
			reasons[e.Gate] = true
			if e.UsedByBrain && (!e.Selected || e.Gate != GateAdmitted || e.Agreement != AgreeYes) {
				t.Errorf("decision %d: used score %s: %+v", i, e.ScoreID, e)
			}
			if e.BrainRejection != "" && e.Agreement != AgreeYes {
				t.Errorf("decision %d: rejected score %s: %+v", i, e.ScoreID, e)
			}
		}
		if !reasons[AdmitUnbound] || !reasons[AdmitViewMismatch] || (i < 2 && !reasons[AdmitFutureData]) {
			t.Errorf("decision %d gate reasons %v", i, reasons)
		}
		if i > 0 {
			g := dv.Governance
			if g == nil || g.Result != "REFUSED" || !g.ApprovalRequired || g.ApprovalSupplied || g.Action == nil || g.Action.Kind != "rollback" ||
				len(g.Refusals) != 1 || g.Refusals[0].Rule != "APPROVAL_REQUIRED" {
				t.Fatalf("decision %d governance %+v", i, g)
			}
		}
	}
	o := s.Observability(ctx).Data.(providers.Observability)
	subjects := map[string]providers.StreamSubject{}
	for _, x := range o.Subjects {
		if x.BrainViewSHA256 != strings.Repeat("b", 64) { // one score is bound to another view
			subjects[x.StreamID+"|"+x.SubjectKind+"|"+x.SubjectID] = x
		}
	}
	m := subjects["M5-D01|SERVICE|svc-001"]
	if !m.Bound || m.Records != 6 || m.WindowTo != "2026-01-01T00:06:21Z" || m.ObservedThrough != "2026-01-01T00:06:21Z" || m.Status != "SCORED" {
		t.Fatalf("subject %+v", m)
	}
	// the served timeline: one point per record, in window order, the last
	// one the latest record; an abstention has no score and states why
	if len(m.Points) != m.Records || m.Points[len(m.Points)-1].WindowTo != m.WindowTo || m.Points[len(m.Points)-1].Status != m.Status {
		t.Fatalf("subject points %+v", m.Points)
	}
	for i, p := range m.Points {
		if i > 0 && p.WindowTo < m.Points[i-1].WindowTo {
			t.Fatalf("points out of window order: %+v", m.Points)
		}
		if (p.Status == "SCORED") != (p.Score != nil) || (p.Status != "SCORED" && p.Reason == "") {
			t.Fatalf("point %d %+v", i, p)
		}
		// top signals are the record's own contributions; an abstention has none
		if p.Status == "SCORED" && (len(p.TopSignals) != 1 || p.TopSignals[0].Feature != "http_latency_mean_s" ||
			p.TopSignals[0].Contribution != 0.42 || p.ContributionMethod != "FORMULA_TERMS") {
			t.Fatalf("point %d top signals %+v", i, p)
		}
		if p.Status != "SCORED" && (len(p.TopSignals) != 0 || p.ContributionMethod != "" || p.Detail == "") {
			t.Fatalf("abstaining point %d %+v", i, p)
		}
	}
	if len(m.TopSignals) != 1 || m.TopSignals[0].Feature != "http_latency_mean_s" {
		t.Fatalf("subject top signals %+v", m.TopSignals)
	}
	if a := subjects["M1|SERVICE|svc-001"]; a.Status != "NOT_SCOREABLE" || a.TopSignals == nil || len(a.TopSignals) != 0 {
		t.Fatalf("abstaining subject %+v", a)
	}
	if u := subjects["M5-D01|UNBOUND|svc-001"]; u.Bound || u.Records != 1 || len(u.Points) != 1 {
		t.Fatalf("unbound subject %+v (%v)", u, subjects)
	}
	// the public P6 index declares its generated views SYNTHETIC: so is their world
	w, ok := s.World(ctx, "ep-5e0000045e5e5e5e5e5e")
	if !ok || w.State != providers.DataSynthetic {
		t.Fatal("world not served")
	}
	world := w.Data.(providers.ReplayWorld)
	if len(world.Services) < 15 || len(world.Edges) == 0 || world.BucketS != WorldBucketS {
		t.Fatalf("world %d services %d edges", len(world.Services), len(world.Edges))
	}
	var svc1 *providers.WorldService
	for i := range world.Services {
		if world.Services[i].Service == "svc-001" {
			svc1 = &world.Services[i]
		}
	}
	if svc1 == nil || len(svc1.Events) == 0 || len(svc1.Buckets) != 12 {
		t.Fatalf("svc-001 %+v", svc1)
	}
	g := s.Governance(ctx).Data.(providers.GovernanceSet)
	if len(g.Verdicts) != 3 || len(g.Refusals) != 0 {
		t.Fatalf("governance %+v", g)
	}
}

// TestGovernanceRefusesUnboundOrTampered: a verdict whose stamp does not
// match, or whose decision is not loaded, is refused and never bound.
func TestGovernanceRefusesUnboundOrTampered(t *testing.T) {
	src := filepath.Join("testdata", "governance", "rev2-synthetic")
	dir := t.TempDir()
	files, _ := filepath.Glob(filepath.Join(src, "*.json"))
	for _, f := range files {
		b, _ := os.ReadFile(f)
		if strings.HasSuffix(f, "verdict-d1.json") {
			b = []byte(strings.Replace(string(b), `"result": "REFUSED"`, `"result": "ALLOWED"`, 1))
		}
		_ = os.WriteFile(filepath.Join(dir, filepath.Base(f)), b, 0o600)
	}
	s := load(t, Options{RecordsDir: filepath.Join("testdata", "records", "rev2-synthetic"), ReplayIndexes: []string{p6Index()},
		AllowSynthetic: true, GovernanceDir: dir})
	g := s.Governance(ctx).Data.(providers.GovernanceSet)
	if len(g.Verdicts) != 2 || len(g.Refusals) != 1 || g.Refusals[0].Code != CodeGovStamp {
		t.Fatalf("governance %+v", g)
	}
	d, _ := s.Decision(ctx, "dec-test-rev2-d1")
	if d.Data.(providers.DecisionView).Governance != nil {
		t.Fatal("a tampered verdict was bound")
	}
	// without the decisions, every verdict is unbound
	s = load(t, Options{RecordsDir: t.TempDir(), GovernanceDir: src})
	g = s.Governance(ctx).Data.(providers.GovernanceSet)
	if len(g.Verdicts) != 0 || len(g.Refusals) != 3 || g.Refusals[0].Code != CodeGovUnbound {
		t.Fatalf("governance %+v", g)
	}
}

// TestSequenceIncompleteAndInvalid: a sequence whose decisions are missing
// is INCOMPLETE; one whose chain is broken is INVALID; neither marks its
// decisions as sequenced.
func TestSequenceIncompleteAndInvalid(t *testing.T) {
	dir := copyDir(t, filepath.Join("testdata", "records", "rev2-synthetic"), nil)
	if err := os.Remove(filepath.Join(dir, "dec-test-rev2-d2.json")); err != nil {
		t.Fatal(err)
	}
	s := load(t, Options{RecordsDir: dir, ReplayIndexes: []string{p6Index()}, AllowSynthetic: true})
	seqs := s.Sequences(ctx).Data.([]providers.SequenceSummary)
	if len(seqs) != 1 || seqs[0].Binding != SeqIncomplete || len(seqs[0].Problems) != 1 {
		t.Fatalf("sequences %+v", seqs)
	}
	d, _ := s.Decision(ctx, "dec-test-rev2-d0")
	if d.Data.(providers.DecisionView).Revision2.SequenceID != "" {
		t.Fatal("an incomplete sequence marked its decisions")
	}
}

// TestDay9FixtureIndexIsLabelledNotFactory: lane B's Day 9 5 s custody
// fixture index is accepted only with its declared origin, and every view it
// lists is labelled DAY9_CUSTODY_5S_FIXTURE (the label comes from the
// verified index kind, never from a path); P6 views keep their own origin
// (the same bytes listed twice are served once, under the first index).
func TestDay9FixtureIndexIsLabelledNotFactory(t *testing.T) {
	src, err := os.ReadFile(filepath.Join(repoRoot(), "ops", "factory", "v2", "tests", "fixtures", "p6", "f09", "brainview.json"))
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(src)
	dir := t.TempDir()
	const ep = "d9fx-0123456789abcdef"
	if err := os.WriteFile(filepath.Join(dir, ep+".brainview.json"), src, 0o600); err != nil {
		t.Fatal(err)
	}
	write := func(origin string) string {
		ix := map[string]any{"schema": IndexD9Fixture, "data_state": "REPLAY", "origin": origin, "episodes": []map[string]any{{
			"episode_id": ep, "file": ep + ".brainview.json", "brainview_sha256": hex.EncodeToString(h[:]), "leakage_precheck": "PASS", "leakage_problems": []string{}}}}
		b, _ := json.Marshal(ix)
		p := filepath.Join(dir, "BRAIN-INDEX.json")
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	s := load(t, Options{ReplayIndexes: []string{write("DAY9_CUSTODY_RAW_5S_FIXTURE"), p6ReplayIndex(t)}})
	views := s.Replays(ctx).Data.([]providers.BrainViewRef)
	origins := map[string]string{}
	for _, v := range views {
		origins[v.EpisodeID] = v.Origin
	}
	if origins[ep] != OriginD9Fixture || origins["ep-5e0000045e5e5e5e5e5e"] != OriginP6Reduced || origins["ep-5e0000055e5e5e5e5e5e"] != "" {
		t.Fatalf("origins %v", origins)
	}
	if _, ok := s.World(ctx, ep); !ok {
		t.Fatal("no world for the fixture view")
	}
	if _, err := Load(Options{ReplayIndexes: []string{write("FACTORY")}}); err == nil {
		t.Fatal("a fixture index without its origin was accepted")
	}
}

// TestCandidateShapeAndDisplayLabels: a view that needs the release-candidate
// shape is served under it (and labelled so); the 72427b7 base is not; a
// CAMPAIGN evidence pack is labelled REPLAY OF FRESH LIVE EXPERIMENT and a
// CREDITED_14 one REPLAY (development); a candidate fixture index labels its
// views HISTORICAL FIXTURE, refuses a SYNTHETIC entry and accepts PASS_RC4
// only with the metrics_from finding alone.
func TestCandidateShapeAndDisplayLabels(t *testing.T) {
	rc := filepath.Join("..", "brainplane", "testdata", "rc-shape")
	dir := t.TempDir()
	sha := func(name string) string {
		b, err := os.ReadFile(filepath.Join(rc, name))
		if err != nil {
			t.Fatal(err)
		}
		h := sha256.Sum256(b)
		return hex.EncodeToString(h[:])
	}
	cp := func(src, dst string) {
		b, _ := os.ReadFile(filepath.Join(rc, src))
		if err := os.WriteFile(filepath.Join(dir, dst), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeIx := func(name string, ix map[string]any) string {
		b, _ := json.Marshal(ix)
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	const epBase, epRC = "ep-00000000000000000001", "ep-00000000000000000002"
	cp("base-72427b7.json", epBase+".brainview.json")
	cp("rc-all.json", epRC+".brainview.json")
	entry := func(ep, file, src string) map[string]any {
		return map[string]any{"episode_id": ep, "file": file, "brainview_sha256": sha(src), "leakage_precheck": "PASS", "leakage_problems": []string{}}
	}
	campaign := writeIx("campaign.json", map[string]any{"schema": IndexEvidencePack, "data_state": "REPLAY", "pack_kind": "CAMPAIGN",
		"episodes": []any{entry(epRC, epRC+".brainview.json", "rc-all.json")}})
	credited := writeIx("credited.json", map[string]any{"schema": IndexEvidencePack, "data_state": "REPLAY", "pack_kind": "CREDITED_14",
		"episodes": []any{entry(epBase, epBase+".brainview.json", "base-72427b7.json")}})
	const fx, fxSyn, fxBad = "d9rc-0123456789abcdef", "d9rc-0123456789abcdef-synthetic-stale", "d9rc-0123456789abcdef-leaky"
	cp("rc4-preroll.json", fx+".brainview.json")
	cp("rc1-attempts.json", fxSyn+".brainview.json")
	cp("rc2-scrape-timestamps.json", fxBad+".brainview.json")
	rcEntry := func(ep, src, state string, problems []string) map[string]any {
		return map[string]any{"episode_id": ep, "file": ep + ".brainview.json", "brainview_sha256": sha(src), "data_state": state,
			"leakage_precheck": "PASS_RC4", "leakage_problems": problems}
	}
	fixtures := writeIx("fixtures.json", map[string]any{"schema": IndexD9FixtureRC, "data_state": "REPLAY", "origin": "DAY9_CUSTODY_RAW_5S_FIXTURE_RC",
		"episodes": []any{rcEntry(fx, "rc4-preroll.json", "REPLAY", []string{rc4OnlyFinding}),
			rcEntry(fxSyn, "rc1-attempts.json", "SYNTHETIC", []string{rc4OnlyFinding}),
			rcEntry(fxBad, "rc2-scrape-timestamps.json", "REPLAY", []string{rc4OnlyFinding, "key secret at $.x is not in the brainview allowlist"})}})
	s := load(t, Options{ReplayIndexes: []string{campaign, credited, fixtures}})
	got := map[string]providers.BrainViewRef{}
	for _, v := range s.Replays(ctx).Data.([]providers.BrainViewRef) {
		got[v.EpisodeID] = v
	}
	if v := got[epRC]; v.Shape != "RC_5S_EB3F29D7" || v.DisplayLabel != LabelFreshLive || v.PackKind != "CAMPAIGN" || v.DataState != "REPLAY" {
		t.Fatalf("campaign view %+v", v)
	}
	if v := got[epBase]; v.Shape != "ARENA_72427B7" || v.DisplayLabel != LabelDevelopment {
		t.Fatalf("credited view %+v", v)
	}
	if v := got[fx]; v.Shape != "RC_5S_EB3F29D7" || v.DisplayLabel != LabelHistorical || v.Origin != OriginD9Fixture {
		t.Fatalf("fixture view %+v", v)
	}
	if _, ok := got[fxSyn]; ok {
		t.Fatal("a SYNTHETIC fixture entry was served as REPLAY")
	}
	if _, ok := got[fxBad]; ok {
		t.Fatal("PASS_RC4 with another leakage finding was accepted")
	}
	codes := map[string]string{}
	for _, r := range index(t, s).Refusals {
		codes[r.RecordID] = r.Code
	}
	if codes[fxSyn] != "VIEW_NOT_REPLAY" || codes[fxBad] != "LEAKAGE_PRECHECK_NOT_PASS" {
		t.Fatalf("refusals %v", codes)
	}
}

func TestTopSignalsAreTheRecordsLargestContributions(t *testing.T) {
	m := "SHAP"
	sc := &Score{Status: "SCORED"}
	sc.Contributions.Supported, sc.Contributions.Method = true, &m
	for _, v := range []struct {
		f string
		c float64
	}{{"a", 0.1}, {"b", -0.7}, {"c", 0.3}, {"d", 0.3}, {"e", math.Inf(1)}} {
		sc.Contributions.Values = append(sc.Contributions.Values, struct {
			Feature      string  `json:"feature"`
			Contribution float64 `json:"contribution"`
		}{v.f, v.c})
	}
	got := topSignals(sc)
	if len(got) != 3 || got[0].Feature != "b" || got[1].Feature != "c" || got[2].Feature != "d" {
		t.Fatalf("top signals %+v", got)
	}
	sc.Status = "NOT_SCOREABLE"
	if g := topSignals(sc); g == nil || len(g) != 0 {
		t.Fatalf("an abstention has no signals: %+v", g)
	}
}
