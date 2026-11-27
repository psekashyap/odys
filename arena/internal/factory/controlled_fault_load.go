package factory

import (
	"fmt"
	"sort"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

// controlled_fault_load_qualification v1 (decision D1).
//
// A CONTROLLED_FAULT episode's injected fault is EXPECTED to degrade its
// world: latency, errors and saturation worsen during the fault's active
// window, and the healthy load criteria (ingress error ratio, concurrency,
// pressure) would then refuse exactly the episodes the mode exists to
// produce. v1 therefore qualifies such an episode's load over its
// pre-injection segment only -- [observation window start, fault applied) --
// with the unchanged Factory-v4 rule (QualifyLoadProfile), plus the
// conditions that make the overlay an experiment at all:
//
//   - the world was ready and its baseline was captured;
//   - the requested load profile was established before injection;
//   - the fault target is a service of this world;
//   - the target was exercised at >= ControlledFaultMinTargetRPS before
//     injection;
//   - the pre-injection telemetry was healthy (nothing MISSING or
//     COLLECTION_FAILED, coverage >= MinTelemetryCoveragePct).
//
// Telemetry completeness, provenance, topology, resource evidence, archive,
// cleanup, truth-leak and scientific admission are NOT relaxed: they are
// evaluated over the whole window exactly as for a healthy episode. A
// HEALTHY episode never reaches this code (LiveEpisodeEvidence.ControlledFault
// is nil), so its sidecar is byte-identical to the qualified Factory-v4 one.
//
// v2 (D7A-CANARY-DQ-001) changes only how a segment's counter rates are read
// (segmentRate): every series is first restricted to the segment, and a
// series with zero samples in the segment does not participate. A fault
// that creates new label sets after injection (for example 5xx status
// series) therefore no longer erases the pre-injection ingress and target
// rates. A required signal with no sample, or a participating series with a
// single sample, still fails; missing is never zero.
const ControlledFaultLoadQualificationVersion = "v2"

// ControlledFaultMinTargetRPS is the least pre-injection request rate of a
// fault target (decision D2: >= 1 request/second where request-rate
// semantics apply).
const ControlledFaultMinTargetRPS = 1.0

// ControlledFaultMinPreInjection is the shortest pre-injection segment v1
// qualifies (episodeharness.FactoryFaultMinPreInjection; a cross-package
// test pins their equality).
const ControlledFaultMinPreInjection = 180 * time.Second

// ControlledFaultEvidence is what a CONTROLLED_FAULT episode adds to its
// live evidence. Both values are evaluator truth read from the run's own
// fault journal and the sealed plan; they only bound the segment.
type ControlledFaultEvidence struct {
	// InjectionAt is the instant the fault was applied (the fault journal's
	// AppliedAt): the end of the pre-injection segment.
	InjectionAt time.Time
	// TargetService is the planned fault target service.
	TargetService string
}

// ControlledFaultLoadReason names one unmet v1 condition.
type ControlledFaultLoadReason string

const (
	CFReasonInjectionOutsideWindow      ControlledFaultLoadReason = "INJECTION_OUTSIDE_OBSERVATION_WINDOW"
	CFReasonPreInjectionSegmentShort    ControlledFaultLoadReason = "PRE_INJECTION_SEGMENT_SHORT"
	CFReasonPreInjectionEvidenceMissing ControlledFaultLoadReason = "PRE_INJECTION_EVIDENCE_MISSING"
	CFReasonBaselineNotEstablished      ControlledFaultLoadReason = "WORLD_BASELINE_NOT_ESTABLISHED"
	CFReasonLoadNotEstablished          ControlledFaultLoadReason = "PRE_INJECTION_LOAD_NOT_QUALIFIED"
	CFReasonTargetNotInWorld            ControlledFaultLoadReason = "TARGET_NOT_IN_WORLD"
	CFReasonTargetExerciseMissing       ControlledFaultLoadReason = "TARGET_EXERCISE_MISSING"
	CFReasonTargetExerciseBelowMin      ControlledFaultLoadReason = "TARGET_EXERCISE_BELOW_MINIMUM"
	CFReasonPreInjectionTelemetry       ControlledFaultLoadReason = "PRE_INJECTION_TELEMETRY_UNHEALTHY"
)

var knownCFReasons = map[ControlledFaultLoadReason]bool{
	CFReasonInjectionOutsideWindow: true, CFReasonPreInjectionSegmentShort: true, CFReasonPreInjectionEvidenceMissing: true,
	CFReasonBaselineNotEstablished: true, CFReasonLoadNotEstablished: true, CFReasonTargetNotInWorld: true,
	CFReasonTargetExerciseMissing: true, CFReasonTargetExerciseBelowMin: true, CFReasonPreInjectionTelemetry: true,
}

// ControlledFaultLoadRecord is the v1 qualification of one CONTROLLED_FAULT
// episode. It lives in the evaluator-private DQ sidecar only.
type ControlledFaultLoadRecord struct {
	Version       string    `json:"controlled_fault_load_qualification"`
	SegmentStart  time.Time `json:"pre_injection_segment_start"`
	SegmentEnd    time.Time `json:"pre_injection_segment_end"`
	TargetService string    `json:"target_service"`
	// TargetObservedRPS is the target's pre-injection request rate (nil:
	// not observed, never zero-filled).
	TargetObservedRPS *float64 `json:"target_observed_rps"`
	MinTargetRPS      float64  `json:"min_target_rps"`
	// PreInjectionTelemetry summarizes the expected signals over the segment.
	PreInjectionTelemetry *TelemetryCompletenessSummary `json:"pre_injection_telemetry"`
	// PreInjectionCPUPressure / PreInjectionMemoryPressure are the segment's
	// resource readings the pre-injection load record's pressures come from.
	PreInjectionCPUPressure    EvidenceValue `json:"pre_injection_cpu_pressure"`
	PreInjectionMemoryPressure EvidenceValue `json:"pre_injection_memory_pressure"`
	// PreInjectionLoadQualified is QualifyLoadProfile's outcome over the
	// segment (the sidecar's load_profile record).
	PreInjectionLoadQualified LoadQualified               `json:"pre_injection_load_profile_qualified"`
	Verdict                   LoadQualified               `json:"qualified"`
	Reasons                   []ControlledFaultLoadReason `json:"reasons"`
}

// Validate checks the record's internal consistency.
func (r ControlledFaultLoadRecord) Validate() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: controlled-fault load record: %s", ErrInvalidDQSidecar, fmt.Sprintf(format, args...))
	}
	if r.Version != ControlledFaultLoadQualificationVersion || r.MinTargetRPS != ControlledFaultMinTargetRPS {
		return bad("version %q / min target rps %v", r.Version, r.MinTargetRPS)
	}
	if r.Reasons == nil || !sort.SliceIsSorted(r.Reasons, func(i, j int) bool { return r.Reasons[i] < r.Reasons[j] }) {
		return bad("reasons must be a sorted list")
	}
	for _, x := range r.Reasons {
		if !knownCFReasons[x] {
			return bad("unknown reason %q", x)
		}
	}
	if (r.Verdict == LoadQualifiedYes) != (len(r.Reasons) == 0) || (r.Verdict != LoadQualifiedYes && r.Verdict != LoadQualifiedNo) {
		return bad("qualified %q with reasons %v", r.Verdict, r.Reasons)
	}
	if r.PreInjectionLoadQualified != LoadQualifiedYes && r.Verdict == LoadQualifiedYes {
		return bad("qualified while the pre-injection load is %q", r.PreInjectionLoadQualified)
	}
	if r.TargetObservedRPS != nil && *r.TargetObservedRPS < 0 {
		return bad("negative target rate")
	}

	return nil
}

// preInjectionSegment is the BrainView restricted to [start, injection):
// every metric sample at or after the injection instant is dropped. A series
// whose samples all lie at or after injection is kept with zero samples; it
// does not exist in the segment and never participates in a segment rate
// (segmentRate). The result is only ever read by the evidence producer,
// never archived.
func preInjectionSegment(view brainview.BrainView, injection time.Time) brainview.BrainView {
	seg := view
	seg.Window = brainview.Window{Start: view.Window.Start, End: injection.UTC()}
	seg.Metrics = make([]brainview.MetricSeries, 0, len(view.Metrics))
	for _, s := range view.Metrics {
		c := s
		c.Samples = nil
		for _, sm := range s.Samples {
			if !sm.At.Before(view.Window.Start) && sm.At.Before(injection) {
				c.Samples = append(c.Samples, sm)
			}
		}
		seg.Metrics = append(seg.Metrics, c)
	}

	return seg
}

// observeControlledFault derives the pre-injection observed load and the
// v1 conditions that do not depend on the load rule's outcome.
func observeControlledFault(in LiveEpisodeEvidence, view *brainview.BrainView) (ObservedLoad, ControlledFaultLoadRecord, []string, error) {
	cf := *in.ControlledFault
	rec := ControlledFaultLoadRecord{
		Version: ControlledFaultLoadQualificationVersion, TargetService: cf.TargetService, MinTargetRPS: ControlledFaultMinTargetRPS,
		SegmentEnd: cf.InjectionAt.UTC(), Reasons: []ControlledFaultLoadReason{},
		PreInjectionCPUPressure:    EvidenceValue{State: SignalMissing},
		PreInjectionMemoryPressure: EvidenceValue{State: SignalMissing},
	}
	reasons := map[ControlledFaultLoadReason]bool{}
	notes := []string{"controlled_fault_load_qualification v1: load is qualified over the pre-injection segment [window start, fault applied); telemetry completeness and every other rule cover the whole window"}

	found := false
	for _, s := range in.World.Services {
		found = found || s.Name == cf.TargetService
	}
	if !found {
		reasons[CFReasonTargetNotInWorld] = true
	}
	if p := in.Manifest.Phases; p == nil || p.Baseline == nil || p.Baseline.StopReason != "MINIMUM_EVIDENCE_AND_STABLE" {
		reasons[CFReasonBaselineNotEstablished] = true
	}

	var observed ObservedLoad
	switch {
	case view == nil:
		reasons[CFReasonPreInjectionEvidenceMissing] = true
	case cf.InjectionAt.IsZero() || !cf.InjectionAt.After(view.Window.Start) || cf.InjectionAt.After(view.Window.End):
		rec.SegmentStart = view.Window.Start
		reasons[CFReasonInjectionOutsideWindow] = true
	default:
		rec.SegmentStart = view.Window.Start
		if cf.InjectionAt.Sub(view.Window.Start) < ControlledFaultMinPreInjection {
			reasons[CFReasonPreInjectionSegmentShort] = true
		}
		seg := preInjectionSegment(*view, cf.InjectionAt)
		report, obs, res, more, err := observeLiveEpisode(in, seg)
		if err != nil {
			return ObservedLoad{}, ControlledFaultLoadRecord{}, nil, err
		}
		observed = obs
		notes = append(notes, more...)
		sum := report.Summary()
		rec.PreInjectionTelemetry = &sum
		if sum.Missing > 0 || sum.CollectionFailed > 0 || (sum.MinCoveragePct != nil && *sum.MinCoveragePct < MinTelemetryCoveragePct) {
			reasons[CFReasonPreInjectionTelemetry] = true
		}
		rec.PreInjectionCPUPressure, rec.PreInjectionMemoryPressure = res.CPUPressure, res.MemoryPressure
		var target []brainview.MetricSeries
		for _, s := range seg.Metrics {
			if s.Name == "http_requests_total" && s.Service == cf.TargetService {
				target = append(target, s)
			}
		}
		if rate, st := segmentRate(target); st != RateObserved {
			reasons[CFReasonTargetExerciseMissing] = true
			notes = append(notes, "controlled-fault target "+cf.TargetService+" pre-injection request rate: "+string(st))
		} else {
			rec.TargetObservedRPS = &rate
			if rate < ControlledFaultMinTargetRPS {
				reasons[CFReasonTargetExerciseBelowMin] = true
			}
		}
	}
	for r := range reasons {
		rec.Reasons = append(rec.Reasons, r)
	}

	return observed, rec, notes, nil
}

// finishControlledFault folds the pre-injection load rule's outcome in.
func finishControlledFault(rec ControlledFaultLoadRecord, load LoadProfileRecord) ControlledFaultLoadRecord {
	rec.PreInjectionLoadQualified = load.LoadProfileQualified
	if load.LoadProfileQualified != LoadQualifiedYes {
		rec.Reasons = append(rec.Reasons, CFReasonLoadNotEstablished)
	}
	sort.Slice(rec.Reasons, func(i, j int) bool { return rec.Reasons[i] < rec.Reasons[j] })
	rec.Verdict = LoadQualifiedYes
	if len(rec.Reasons) > 0 {
		rec.Verdict = LoadQualifiedNo
	}

	return rec
}
