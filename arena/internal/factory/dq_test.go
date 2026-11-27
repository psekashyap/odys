package factory

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

type dqFixture struct {
	world      worldgen.WorldSpec
	provenance ProvenanceV2
	loadYes    LoadProfileRecord
	loadNo     LoadProfileRecord
	telemetry  TelemetryCompletenessReport
	degraded   TelemetryCompletenessReport
	novel      TopologyDiversity
	duplicate  TopologyDiversity
	resources  ResourceUsageRecord
}

func newDQFixture(t *testing.T) dqFixture {
	t.Helper()
	w := generateWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, eligible(4)).World
	p, err := NewProvenanceV2(validCampaign(), w)
	if err != nil {
		t.Fatal(err)
	}
	req := *w.LoadProfile
	yes, err := QualifyLoadProfile(w, effectiveOf(req), achieved(req))
	if err != nil || yes.LoadProfileQualified != LoadQualifiedYes {
		t.Fatalf("load yes: %v %+v", err, yes)
	}
	low := achieved(req)
	low.ObservedRPS = f64(0.1 * (float64(req.TargetMilliRPS) / 1000))
	no, err := QualifyLoadProfile(w, effectiveOf(req), low)
	if err != nil || no.LoadProfileQualified != LoadQualifiedNo {
		t.Fatalf("load no: %v %+v", err, no)
	}
	// Every DQ input carries the world workloads' CPU/memory signals.
	resExpect, resCollect, resRecord := resourceSignalsAndRecord(t, "ep-0001", w, tcStart, tcEnd)
	with := func(c map[string]SignalCollection) map[string]SignalCollection {
		for k, v := range resCollect {
			c[k] = v
		}

		return c
	}
	good, err := BuildTelemetryCompleteness(
		append([]SignalExpectation{expect("requests_total", SignalCounter), expect("errors_total", SignalCounter)}, resExpect...),
		with(map[string]SignalCollection{"requests_total": {Samples: full(5)}, "errors_total": {Samples: full(0)}}),
	)
	if err != nil {
		t.Fatal(err)
	}
	degraded, err := BuildTelemetryCompleteness(
		append([]SignalExpectation{expect("requests_total", SignalCounter), expect("errors_total", SignalCounter)}, resExpect...),
		with(map[string]SignalCollection{"requests_total": {Samples: full(5)}}),
	)
	if err != nil {
		t.Fatal(err)
	}
	novel, err := AssessTopologyDiversity(w, "w-self", nil)
	if err != nil {
		t.Fatal(err)
	}
	selfFP, _ := FingerprintTopology(w)
	dup, err := AssessTopologyDiversity(w, "w-self", []CorpusWorld{{"w-twin", selfFP}})
	if err != nil {
		t.Fatal(err)
	}

	return dqFixture{w, p, yes, no, good, degraded, novel, dup, resRecord}
}

func (f dqFixture) input(verdict dataset.Disposition) DQInput {
	p, l, tm, tp, r := f.provenance, f.loadYes, f.telemetry, f.novel, f.resources

	return DQInput{EpisodeID: "ep-0001", ScientificVerdict: verdict, World: f.world, Provenance: &p, Load: &l, Telemetry: &tm, Topology: &tp, ResourceUsage: &r}
}

func hasDQ(s DQSidecar, r DQReason) bool {
	for _, x := range s.FitnessReasons {
		if x == r {
			return true
		}
	}

	return false
}

func TestDQIncludesCleanTrainableEpisode(t *testing.T) {
	f := newDQFixture(t)
	s, err := EvaluateDQ(f.input(dataset.Trainable))
	if err != nil {
		t.Fatal(err)
	}
	if s.DatasetFitness != FitnessInclude || len(s.FitnessReasons) != 0 || s.ScientificVerdict != dataset.Trainable {
		t.Fatalf("clean episode: %+v", s)
	}
	if s.GenerationConfigVersion != "v4" || s.TelemetrySummary == nil || s.LoadProfile == nil || s.Topology == nil || s.Provenance == nil {
		t.Fatalf("sidecar incomplete: %+v", s)
	}
}

func TestDQNeverRewritesTheScientificVerdict(t *testing.T) {
	f := newDQFixture(t)

	// Perfect DQ evidence cannot make NOT_TRAINABLE usable.
	s, err := EvaluateDQ(f.input(dataset.NotTrainable))
	if err != nil {
		t.Fatal(err)
	}
	if s.ScientificVerdict != dataset.NotTrainable || s.DatasetFitness != FitnessExclude || !hasDQ(s, DQScientificallyNotTrainable) {
		t.Fatalf("NOT_TRAINABLE sidecar: %+v", s)
	}

	// Poor dataset quality does not make TRAINABLE NOT_TRAINABLE.
	in := f.input(dataset.Trainable)
	in.Topology = &f.duplicate
	in.Load = &f.loadNo
	s, err = EvaluateDQ(in)
	if err != nil {
		t.Fatal(err)
	}
	if s.ScientificVerdict != dataset.Trainable || s.DatasetFitness != FitnessReview ||
		!hasDQ(s, DQExactDuplicateNormTopology) || !hasDQ(s, DQLoadProfileNotQualified) {
		t.Fatalf("poor-diversity TRAINABLE: %+v", s)
	}

	// Exhaustively: every combination of evidence keeps the verdict.
	p := f.provenance
	qual := f.provenance
	qual.SelectionMode, qual.QualificationMode = SelectionQualificationTarget, QualificationLive
	broken := f.provenance
	broken.RuntimeCohortID = ""
	provs := []*ProvenanceV2{nil, &p, &qual, &broken}
	loads := []*LoadProfileRecord{nil, &f.loadYes, &f.loadNo}
	tels := []*TelemetryCompletenessReport{nil, &f.telemetry, &f.degraded}
	tops := []*TopologyDiversity{nil, &f.novel, &f.duplicate}

	var sidecars []DQSidecar
	authoritative := map[string]dataset.Disposition{}
	n := 0
	for _, verdict := range []dataset.Disposition{dataset.Trainable, dataset.NotTrainable} {
		for _, pv := range provs {
			for _, l := range loads {
				for _, tm := range tels {
					for _, tp := range tops {
						n++
						id := fmt.Sprintf("ep-%04d", n)
						s, err := EvaluateDQ(DQInput{EpisodeID: id, ScientificVerdict: verdict, World: f.world, Provenance: pv, Load: l, Telemetry: tm, Topology: tp})
						if err != nil {
							t.Fatalf("%s: %v", id, err)
						}
						if s.ScientificVerdict != verdict {
							t.Fatalf("%s: verdict %s rewritten to %s", id, verdict, s.ScientificVerdict)
						}
						if verdict == dataset.NotTrainable && s.DatasetFitness != FitnessExclude {
							t.Fatalf("%s: NOT_TRAINABLE got fitness %s", id, s.DatasetFitness)
						}
						if pv == nil && s.DatasetFitness != FitnessExclude {
							t.Fatalf("%s: missing provenance did not fail closed", id)
						}
						sidecars = append(sidecars, s)
						authoritative[id] = verdict
					}
				}
			}
		}
	}

	review, err := ReviewCorpus(sidecars, authoritative)
	if err != nil {
		t.Fatal(err)
	}
	if review.ScientificVerdictRewriteCount != 0 || review.Episodes != n ||
		review.ScientificallyTrainable+review.ScientificallyNotTrainable != n ||
		review.Include+review.Review+review.Exclude != n {
		t.Fatalf("review %+v", review)
	}
	t.Logf("SCIENTIFIC_VERDICT_REWRITE_COUNT=%d over %d sidecars (include=%d review=%d exclude=%d)",
		review.ScientificVerdictRewriteCount, review.Episodes, review.Include, review.Review, review.Exclude)
}

func TestCumulativeReviewDetectsARewrite(t *testing.T) {
	f := newDQFixture(t)
	s, err := EvaluateDQ(f.input(dataset.NotTrainable))
	if err != nil {
		t.Fatal(err)
	}
	// A tampered (still self-consistent) sidecar claiming TRAINABLE.
	s.ScientificVerdict = dataset.Trainable
	if err := s.Validate(); err != nil {
		t.Fatalf("setup: %v", err)
	}
	review, err := ReviewCorpus([]DQSidecar{s}, map[string]dataset.Disposition{s.EpisodeID: dataset.NotTrainable})
	if !errors.Is(err, ErrScientificVerdictRewrite) || review.ScientificVerdictRewriteCount != 1 {
		t.Fatalf("rewrite not detected: %v %+v", err, review)
	}
	if _, err := ReviewCorpus([]DQSidecar{s}, map[string]dataset.Disposition{}); !errors.Is(err, ErrInvalidDQSidecar) {
		t.Fatalf("sidecar without authoritative verdict accepted: %v", err)
	}
}

func TestDQFitnessReasons(t *testing.T) {
	f := newDQFixture(t)
	for _, tc := range []struct {
		name    string
		mutate  func(*DQInput)
		fitness DatasetFitness
		reason  DQReason
	}{
		{"missing provenance", func(in *DQInput) { in.Provenance = nil }, FitnessExclude, DQProvenanceMissing},
		{"invalid provenance", func(in *DQInput) { p := *in.Provenance; p.CampaignGeneration = nil; in.Provenance = &p }, FitnessExclude, DQProvenanceInvalid},
		{"qualification episode", func(in *DQInput) {
			p := *in.Provenance
			p.SelectionMode, p.QualificationMode = SelectionQualificationTarget, QualificationCanary
			in.Provenance = &p
		}, FitnessReview, DQNotCampaignSample},
		{"missing load record", func(in *DQInput) { in.Load = nil }, FitnessExclude, DQLoadRecordMissing},
		{"missing telemetry record", func(in *DQInput) { in.Telemetry = nil }, FitnessExclude, DQTelemetryRecordMissing},
		{"missing topology record", func(in *DQInput) { in.Topology = nil }, FitnessExclude, DQTopologyRecordMissing},
		{"missing signal", func(in *DQInput) { in.Telemetry = &f.degraded }, FitnessReview, DQTelemetrySignalMissing},
		{"low coverage", func(in *DQInput) { in.Telemetry = &f.degraded }, FitnessReview, DQTelemetryCoverageLow},
		{"missing resource record", func(in *DQInput) { in.ResourceUsage = nil }, FitnessReview, DQResourceTelemetryMissing},
		{"near duplicate", func(in *DQInput) {
			d := f.novel
			id := "w-near"
			d.NearestExistingWorld, d.NearDuplicateScore, d.NoveltyScore = &id, 0.99, 0.01
			in.Topology = &d
		}, FitnessReview, DQNearDuplicateTopology},
	} {
		in := f.input(dataset.Trainable)
		tc.mutate(&in)
		s, err := EvaluateDQ(in)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if s.DatasetFitness != tc.fitness || !hasDQ(s, tc.reason) || s.ScientificVerdict != dataset.Trainable {
			t.Fatalf("%s: fitness %s reasons %v", tc.name, s.DatasetFitness, s.FitnessReasons)
		}
	}
}

func TestDQRefusesInconsistentInput(t *testing.T) {
	f := newDQFixture(t)

	in := f.input("MAYBE")
	if _, err := EvaluateDQ(in); !errors.Is(err, ErrInvalidDQSidecar) {
		t.Fatalf("unknown verdict accepted: %v", err)
	}

	in = f.input(dataset.Trainable)
	other := generateWorld(t, 52001, "medium_mixed", worldgen.LoadProfileHealthyLow, nil).World
	otherTopology, _ := AssessTopologyDiversity(other, "w-other", nil)
	in.Topology = &otherTopology
	if _, err := EvaluateDQ(in); !errors.Is(err, ErrInvalidDQSidecar) {
		t.Fatalf("foreign topology record accepted: %v", err)
	}

	in = f.input(dataset.Trainable)
	high := generateWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyHigh, eligible(4)).World
	rec, err := QualifyLoadProfile(high, effectiveOf(*high.LoadProfile), achieved(*high.LoadProfile))
	if err != nil {
		t.Fatal(err)
	}
	in.Load = &rec
	if _, err := EvaluateDQ(in); !errors.Is(err, ErrInvalidDQSidecar) {
		t.Fatalf("load record of another profile accepted: %v", err)
	}

	// A historical v3 world is never dataset-fit Factory-v4 evidence.
	hist := DQInput{EpisodeID: "ep-hist", ScientificVerdict: dataset.Trainable, World: historicalV3World(t)}
	s, err := EvaluateDQ(hist)
	if err != nil {
		t.Fatal(err)
	}
	if s.DatasetFitness != FitnessExclude || !hasDQ(s, DQHistoricalGenerationSemantic) || s.ScientificVerdict != dataset.Trainable {
		t.Fatalf("historical world: %+v", s)
	}
}

func TestDQSidecarValidationAndStrictDecode(t *testing.T) {
	f := newDQFixture(t)
	s, err := EvaluateDQ(f.input(dataset.Trainable))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(s)
	back, err := DecodeDQSidecar(raw)
	if err != nil {
		t.Fatal(err)
	}
	if back.DatasetFitness != s.DatasetFitness || back.ScientificVerdict != s.ScientificVerdict {
		t.Fatal("round trip changed the outcome")
	}

	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	m["brain_visible"] = true
	extra, _ := json.Marshal(m)
	if _, err := DecodeDQSidecar(extra); !errors.Is(err, ErrInvalidDQSidecar) {
		t.Fatalf("unknown field accepted: %v", err)
	}

	tampered := s
	tampered.ScientificVerdict = dataset.NotTrainable
	if err := tampered.Validate(); !errors.Is(err, ErrInvalidDQSidecar) {
		t.Fatalf("NOT_TRAINABLE with INCLUDE validated: %v", err)
	}
	tampered = s
	tampered.DatasetFitness = FitnessExclude
	if err := tampered.Validate(); !errors.Is(err, ErrInvalidDQSidecar) {
		t.Fatalf("fitness inconsistent with reasons validated: %v", err)
	}
}

func TestWriteDQSidecarIsPrivateAndImmutable(t *testing.T) {
	f := newDQFixture(t)
	s, err := EvaluateDQ(f.input(dataset.Trainable))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	path, err := WriteDQSidecar(root, s)
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join(root, "factory-v4-dq", "ep-0001.json") {
		t.Fatalf("path %s", path)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("sidecar mode %v", info.Mode().Perm())
	}
	raw, _ := os.ReadFile(path)
	if _, err := DecodeDQSidecar(raw); err != nil {
		t.Fatal(err)
	}

	if _, err := WriteDQSidecar(root, s); err != nil {
		t.Fatalf("identical rewrite refused: %v", err)
	}
	changed, err := EvaluateDQ(func() DQInput { in := f.input(dataset.Trainable); in.Load = &f.loadNo; return in }())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := WriteDQSidecar(root, changed); !errors.Is(err, ErrDQSidecarCollision) {
		t.Fatalf("existing sidecar overwritten: %v", err)
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(raw) {
		t.Fatal("existing sidecar mutated")
	}
	if _, err := WriteDQSidecar("relative/root", s); !errors.Is(err, ErrInvalidDQSidecar) {
		t.Fatalf("relative root accepted: %v", err)
	}
}
