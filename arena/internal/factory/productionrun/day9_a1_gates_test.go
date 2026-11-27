package productionrun

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory"
)

// dqBase is a DQInput that EvaluateDQ accepts with zero stops: the first
// executed slot of an offline production, read back through the Sim.
func dqBase(t *testing.T) func() DQInput {
	t.Helper()
	h := fullHarness(t)
	if _, err := h.run(3, nil); err != nil {
		t.Fatal(err)
	}
	st := h.state()
	var g *GenState
	for seq := int64(1); seq <= 3; seq++ {
		if x := st.Gen(seq); x != nil && x.Planned != nil && x.Closing != nil && x.Closing.Outcome == OutcomeAccepted {
			g = x
			break
		}
	}
	if g == nil {
		t.Fatal("fixture: no executed slot")
	}
	epoch, _ := st.Epochs[1]
	sched, err := ReadSchedule(h.controller(nil).layout(), 1, epoch.ScheduleSHA256)
	if err != nil {
		t.Fatal(err)
	}
	slot, _ := sched.SlotFor(g.Sequence)
	m, manifestSHA, err := h.sim.Manifest(g.Planned.RunDir, slot.EpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	side, _, err := h.sim.Sidecar(g.Planned.DQSidecarRoot, slot.EpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(side)
	if err != nil {
		t.Fatal(err)
	}
	return func() DQInput {
		var s factory.DQSidecar
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Fatal(err)
		}
		return DQInput{Sequence: g.Sequence, Slot: slot, Sealed: h.s, Runtime: testRuntime, QualificationMode: factory.QualificationNone,
			Sidecar: s, ManifestSHA256: manifestSHA, Disposition: string(m.Decision.Disposition)}
	}
}

// A4 GATES-ZERO-FILL-SPEC sections 2 and 6 (A7-F6, F7, F9, F10): missing or
// non-finite evidence never passes and is never zero.
func TestDay9A1GatesMissingIsNeverZeroOrPass(t *testing.T) {
	base := dqBase(t)
	f := func(v float64) *float64 { return &v }
	nan, inf := math.NaN(), math.Inf(1)
	ev := func(st factory.SignalState, v *float64, reason string) factory.EvidenceValue {
		return factory.EvidenceValue{State: st, Value: v, Reason: reason}
	}
	vectors := []struct {
		name string
		mut  func(in *DQInput)
		want RuleID
	}{
		// 2.1 zeroFillAudit
		{"Z1 empty state", func(in *DQInput) { in.Sidecar.ResourceUsage.Workloads[0].CPUMeanCores = ev("", nil, "") }, "H17"},
		{"Z1 unknown state", func(in *DQInput) { in.Sidecar.ResourceUsage.Workloads[0].CPUMeanCores = ev("PRESENT", f(1), "") }, "H17"},
		{"Z2 OBSERVED_VALUE NaN", func(in *DQInput) {
			in.Sidecar.ResourceUsage.Workloads[0].CPUPeakCores = ev(factory.SignalObservedValue, f(nan), "")
		}, "H17"},
		{"Z2 OBSERVED_VALUE +Inf", func(in *DQInput) {
			in.Sidecar.ResourceUsage.Workloads[0].CPUPeakCores = ev(factory.SignalObservedValue, f(inf), "")
		}, "H17"},
		{"Z2 OBSERVED_VALUE negative", func(in *DQInput) {
			in.Sidecar.ResourceUsage.Workloads[0].MemoryMeanBytes = ev(factory.SignalObservedValue, f(-1), "")
		}, "H17"},
		{"Z2 OBSERVED_VALUE zero", func(in *DQInput) {
			in.Sidecar.ResourceUsage.Workloads[0].MemoryMeanBytes = ev(factory.SignalObservedValue, f(0), "")
		}, "H17"},
		{"OBSERVED_VALUE nil", func(in *DQInput) {
			in.Sidecar.ResourceUsage.Workloads[0].MemoryPeakBytes = ev(factory.SignalObservedValue, nil, "")
		}, "H17"},
		{"OBSERVED_ZERO NaN", func(in *DQInput) {
			in.Sidecar.ResourceUsage.Workloads[0].CPULimitCores = ev(factory.SignalObservedZero, f(nan), "")
		}, "H17"},
		{"OBSERVED with reason", func(in *DQInput) {
			in.Sidecar.ResourceUsage.Workloads[0].CPULimitCores = ev(factory.SignalObservedValue, f(2), "guessed")
		}, "H17"},
		{"MISSING zero-filled", func(in *DQInput) {
			in.Sidecar.ResourceUsage.Workloads[0].CPURequestCores = ev(factory.SignalMissing, f(0), "")
		}, "H17"},
		{"Z3 NOT_APPLICABLE without reason", func(in *DQInput) {
			in.Sidecar.ResourceUsage.Workloads[0].MemoryLimitBytes = ev(factory.SignalNotApplicable, nil, "")
		}, "H17"},
		{"Z3 COLLECTION_FAILED without reason", func(in *DQInput) {
			in.Sidecar.ResourceUsage.Workloads[0].MemoryLimitBytes = ev(factory.SignalCollectionFailed, nil, "")
		}, "H17"},
		{"pressure NaN", func(in *DQInput) { in.Sidecar.ResourceUsage.CPUPressure = ev(factory.SignalObservedValue, f(nan), "") }, "H17"},
		{"utilization NaN", func(in *DQInput) {
			in.Sidecar.ResourceUsage.Workloads[0].CPURequestUtil = ev(factory.SignalObservedValue, f(nan), "")
		}, "H17"},
		// 2.2 telemetry
		{"C5d1 NaN coverage", func(in *DQInput) { in.Sidecar.TelemetryCompleteness.Signals[0].CoveragePct = f(nan) }, "H17"},
		{"C5d1b +Inf coverage", func(in *DQInput) { in.Sidecar.TelemetryCompleteness.Signals[0].CoveragePct = f(inf) }, "H17"},
		{"Z5 observed signal without coverage", func(in *DQInput) { in.Sidecar.TelemetryCompleteness.Signals[0].CoveragePct = nil }, "H17"},
		{"Z6 coverage 250", func(in *DQInput) { in.Sidecar.TelemetryCompleteness.Signals[0].CoveragePct = f(250) }, "H17"},
		{"Z6 coverage -5", func(in *DQInput) { in.Sidecar.TelemetryCompleteness.Signals[0].CoveragePct = f(-5) }, "H17"},
		{"Z7 summary min coverage forged", func(in *DQInput) {
			in.Sidecar.TelemetryCompleteness.Signals[0].CoveragePct = f(95)
			in.Sidecar.TelemetrySummary.MinCoveragePct = f(100)
		}, "H17"},
		{"Z7 summary min coverage absent", func(in *DQInput) { in.Sidecar.TelemetrySummary.MinCoveragePct = nil }, "H17"},
		{"C5d4 NaN summary min coverage", func(in *DQInput) { in.Sidecar.TelemetrySummary.MinCoveragePct = f(nan) }, "H17"},
		{"max gap NaN", func(in *DQInput) { in.Sidecar.TelemetryCompleteness.Signals[0].MaxGapSeconds = f(nan) }, "H17"},
		{"2.2.6 no signals", func(in *DQInput) {
			in.Sidecar.TelemetryCompleteness.Signals = nil
			*in.Sidecar.TelemetrySummary = factory.TelemetryCompletenessSummary{}
		}, "H19"},
		{"C5f5 80% coverage, fitness INCLUDE", func(in *DQInput) {
			for i := range in.Sidecar.TelemetryCompleteness.Signals {
				in.Sidecar.TelemetryCompleteness.Signals[i].CoveragePct = f(80)
			}
			in.Sidecar.TelemetrySummary.MinCoveragePct = f(80)
		}, "H32"},
		{"C5f5b 80% coverage without TELEMETRY_COVERAGE_LOW", func(in *DQInput) {
			for i := range in.Sidecar.TelemetryCompleteness.Signals {
				in.Sidecar.TelemetryCompleteness.Signals[i].CoveragePct = f(80)
			}
			in.Sidecar.TelemetrySummary.MinCoveragePct = f(80)
		}, "H17"},
		// 2.3 resource usage
		{"C5d2 NaN workload cpu mean", func(in *DQInput) {
			in.Sidecar.ResourceUsage.Workloads[0].CPUMeanCores = ev(factory.SignalObservedValue, f(nan), "")
		}, "H17"},
		{"C5d2b -Inf memory peak", func(in *DQInput) {
			in.Sidecar.ResourceUsage.Workloads[0].MemoryPeakBytes = ev(factory.SignalObservedValue, f(math.Inf(-1)), "")
		}, "H17"},
		{"Z8 no workloads", func(in *DQInput) { in.Sidecar.ResourceUsage.Workloads = []factory.WorkloadResourceUsage{} }, "H19"},
		{"resource record absent", func(in *DQInput) { in.Sidecar.ResourceUsage = nil }, "H19"},
		// 2.4 topology, 6.1 load
		{"C5c6 topology absent", func(in *DQInput) { in.Sidecar.Topology = nil }, "H34"},
		{"C5d3 NaN novelty", func(in *DQInput) { in.Sidecar.Topology.NoveltyScore = nan }, "H17"},
		{"Z11 near-duplicate 1.5", func(in *DQInput) { in.Sidecar.Topology.NearDuplicateScore = 1.5 }, "H17"},
		{"no nearest world in a non-empty corpus", func(in *DQInput) { in.Sidecar.Topology.NearestExistingWorld = nil }, "H34"},
		{"C5c5 load_profile absent", func(in *DQInput) { in.Sidecar.LoadProfile = nil }, "H20"},
		{"C5c5b load_profile absent but named", func(in *DQInput) {
			in.Sidecar.LoadProfile = nil
			in.Sidecar.FitnessReasons = append(in.Sidecar.FitnessReasons, factory.DQLoadRecordMissing)
		}, "H20"},
		// 2.5 digests
		{"Z13 both manifest digests empty", func(in *DQInput) { in.ManifestSHA256, in.Sidecar.ScientificManifestSHA256 = "", "" }, "H13"},
		{"Z14 no campaign generation", func(in *DQInput) { in.Sidecar.Provenance.CampaignGeneration = nil }, "H03"},
		{"control: unmodified", func(in *DQInput) {}, ""},
	}
	// An honest MISSING signal (factory contract: coverage exactly 0, the
	// summary minimum 0, TELEMETRY_COVERAGE_LOW named) is REVIEW (H19),
	// never a zero-fill ABORT (H17).
	t.Run("honest MISSING with coverage 0", func(t *testing.T) {
		in := base()
		sig := &in.Sidecar.TelemetryCompleteness.Signals[0]
		sig.State, sig.SampleCount, sig.CoveragePct = factory.SignalMissing, 0, f(0)
		sum := in.Sidecar.TelemetryCompleteness.Summary()
		*in.Sidecar.TelemetrySummary = sum
		in.Sidecar.FitnessReasons = append(in.Sidecar.FitnessReasons, factory.DQTelemetryCoverageLow)
		_, stops := EvaluateDQ(in)
		got := map[RuleID]bool{}
		for _, s := range stops {
			got[s.Rule] = true
		}
		if !got["H19"] || got["H17"] {
			t.Fatalf("honest MISSING: %v", stops)
		}
	})
	for _, v := range vectors {
		t.Run(v.name, func(t *testing.T) {
			in := base()
			v.mut(&in)
			metrics, stops := EvaluateDQ(in)
			got := map[RuleID]bool{}
			for _, s := range stops {
				got[s.Rule] = true
			}
			if v.want == "" && len(stops) != 0 {
				t.Fatalf("control stopped: %v", stops)
			}
			if v.want != "" && !got[v.want] {
				t.Fatalf("want %s, got %v", v.want, stops)
			}
			if got["H29"] {
				t.Fatalf("a DQ defect raised H29: %v", stops)
			}
			if _, err := json.Marshal(metrics); err != nil {
				t.Fatalf("metrics not representable in the ledger: %v", err)
			}
		})
	}
}

// A4 spec 6.5 (A7-F8): any truth-leak reason refuses (F04) whatever the
// disposition; a clean TRAINABLE/INCLUDE still classifies INCLUDE.
func TestDay9A1ClassifyOutcomeRefusesAnyTruthLeak(t *testing.T) {
	a := sealedAuthority(t).Authority
	for _, tc := range []struct {
		disp, fit string
		sci       []string
		want      string
		rule      RuleID
	}{
		{"TRAINABLE", "INCLUDE", []string{"HIDDEN_TRUTH_LEAK"}, ClassStoppedOutcome, "F04"},
		{"NOT_TRAINABLE", "EXCLUDE", []string{"HIDDEN_TRUTH_LEAK"}, ClassStoppedOutcome, "F04"},
		{"TRAINABLE", "INCLUDE", nil, ClassInclude, ""},
	} {
		class, stops := ClassifyOutcome(a, 7, tc.disp, tc.fit, nil, tc.sci)
		if class != tc.want || (tc.rule == "" && len(stops) != 0) || (tc.rule != "" && (len(stops) == 0 || stops[0].Rule != tc.rule)) {
			t.Fatalf("%s/%s %v: class %s stops %v", tc.disp, tc.fit, tc.sci, class, stops)
		}
	}
}

// A7-F8 at the controller: a TRAINABLE manifest that lists the leak is
// refused at ADMISSION with F04 and the slot is consumed (closed STOPPED).
func TestDay9A1TrainableManifestListingALeakIsRefused(t *testing.T) {
	h := fullHarness(t)
	for seq := int64(1); seq <= 6; seq++ {
		h.sim.Outcomes[seq] = SimOutcome{ScientificReasons: []string{"HIDDEN_TRUTH_LEAK"}}
	}
	_, err := h.run(6, nil)
	st := h.state()
	s := lastStop(st)
	if err == nil || s.Rule != "F04" || s.Phase != "ADMISSION" || !st.Aborted {
		t.Fatalf("TRAINABLE + HIDDEN_TRUTH_LEAK not refused: %v %+v", err, s)
	}
	if g := st.Gen(s.Sequence); g == nil || g.Closing == nil || g.Closing.Outcome != OutcomeStopped || g.Admission != nil {
		t.Fatalf("leaking slot not consumed before admission: %+v", g)
	}
}
