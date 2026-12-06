package factory

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// D7A-CANARY-DQ-001: a segment's counter rates are read only from the
// series that exist in that segment. A fault-created label set (for example
// a 5xx status series that first appears after injection) has zero samples
// in the pre-injection segment and must not erase the pre-injection rates;
// required signals with no sample, and participating single-sample series,
// still fail; missing never becomes zero.

// rawFrom is raw restricted to the window steps at or after born: a series
// Prometheus only starts reporting once its label set first appears.
func rawFrom(name string, labels map[string]string, born time.Time, value func(i int) float64) brainview.RawSeries {
	s := raw(name, labels, value)
	kept := s.Samples[:0]
	for _, sm := range s.Samples {
		if !sm.At.Before(born) {
			kept = append(kept, sm)
		}
	}
	s.Samples = kept

	return s
}

func series(name, svc, status string, at []time.Time, values []float64) brainview.MetricSeries {
	s := brainview.MetricSeries{Name: name, Service: svc, Status: status}
	for i := range at {
		s.Samples = append(s.Samples, brainview.Sample{At: at[i], Value: values[i]})
	}

	return s
}

func steps(from time.Time, n int) []time.Time {
	var out []time.Time
	for i := 0; i < n; i++ {
		out = append(out, from.Add(time.Duration(i)*liveStep))
	}

	return out
}

const segInjection = 200 * time.Second

// lastPreInjectionStep is the last metric step strictly before injection.
var lastPreInjectionStep = liveStart.Add(195 * time.Second)

// cfRun produces the CONTROLLED_FAULT sidecar of a fault-shaped window.
func cfRun(t *testing.T, w liveWorld, target string, series ...brainview.RawSeries) DQSidecar {
	t.Helper()
	brain := view(t, brainview.CaptureComplete, series...)
	s, err := ProduceEpisodeEvidence(cfEvidence(t, w, dataset.Trainable, brain, target, liveStart.Add(segInjection)))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}

	return s
}

func noteContains(s DQSidecar, sub string) bool {
	for _, n := range s.EvidenceNotes {
		if strings.Contains(n, sub) {
			return true
		}
	}

	return false
}

// healthyBase is a healthy world without the front door's 200 series (each
// test supplies its own ingress and target request series).
func healthyBase(w liveWorld, rps float64) []brainview.RawSeries {
	var out []brainview.RawSeries
	for _, s := range healthySeries(w, rps, 2, 0.2, 0.1) {
		if s.Labels["__name__"] == "http_requests_total" && s.Labels["service"] == "svc-000" {
			continue
		}
		out = append(out, s)
	}

	return out
}

func segWorld(t *testing.T) (liveWorld, float64, string) {
	w := newLiveWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, eligible(4))
	return w, float64(w.world.LoadProfile.TargetMilliRPS) / 1000, cfTarget(w)
}

// 1. A post-injection-only 5xx series has zero pre-injection samples, does
// not participate, and the pre-injection qualification passes.
func TestSegmentRatePostInjectionOnlySeriesExcluded(t *testing.T) {
	w, rps, target := segWorld(t)
	inj := liveStart.Add(segInjection)
	s := cfRun(t, w, target, append(healthyBase(w, rps),
		raw("http_requests_total", map[string]string{"service": "svc-000", "endpoint": "/work", "status": "200"}, counterPerSecond(rps)),
		rawFrom("http_requests_total", map[string]string{"service": "svc-000", "endpoint": "/work", "status": "502"}, inj.Add(15*time.Second), counterFrom(0.3*rps, inj)),
		raw("http_requests_total", map[string]string{"service": target, "endpoint": "/work", "status": "200"}, counterPerSecond(2)),
		rawFrom("http_requests_total", map[string]string{"service": target, "endpoint": "/work", "status": "503"}, inj.Add(30*time.Second), counterFrom(5, inj)),
	)...)
	cf := s.ControlledFaultLoad
	if cf.Verdict != LoadQualifiedYes || len(cf.Reasons) != 0 || s.LoadProfile.LoadProfileQualified != LoadQualifiedYes || hasDQ(s, DQLoadProfileNotQualified) {
		t.Fatalf("post-injection-only series failed pre-injection qualification: %+v %v %v", cf, s.LoadProfile.Reasons, s.FitnessReasons)
	}
	if cf.TargetObservedRPS == nil || math.Abs(*cf.TargetObservedRPS-2) > 1e-9 || s.LoadProfile.Observed.ObservedRPS == nil || math.Abs(*s.LoadProfile.Observed.ObservedRPS-rps) > 1e-9 {
		t.Fatalf("rates %v %v", cf.TargetObservedRPS, s.LoadProfile.Observed.ObservedRPS)
	}
}

// 2. The same error series with >= 2 pre-injection samples participates.
func TestSegmentRateSeriesWithPreInjectionSamplesParticipates(t *testing.T) {
	inj := liveStart.Add(segInjection)
	ok200 := series("http_requests_total", "svc-000", "200", steps(liveStart, 14), []float64{0, 15, 30, 45, 60, 75, 90, 105, 120, 135, 150, 165, 180, 195})
	err500 := series("http_requests_total", "svc-000", "500", steps(liveStart.Add(150*time.Second), 3), []float64{0, 3, 6})
	seg := preInjectionSegment(brainview.BrainView{Window: brainview.Window{Start: liveStart, End: liveEnd}, Metrics: []brainview.MetricSeries{ok200, err500}}, inj)
	r, st := segmentRate(seg.Metrics)
	if st != RateObserved || math.Abs(r-(1.0+0.2)) > 1e-9 {
		t.Fatalf("participating error series: rate %v status %s", r, st)
	}
}

// 3. A required ingress signal with zero pre-injection samples fails.
func TestSegmentRateRequiredIngressZeroSamplesFails(t *testing.T) {
	if _, st := segmentRate([]brainview.MetricSeries{{Name: "http_requests_total", Service: "svc-000"}}); st != RateRequiredSignalMissing {
		t.Fatalf("status %s", st)
	}
	if _, st := segmentRate(nil); st != RateRequiredSignalMissing {
		t.Fatalf("no series: status %s", st)
	}
	w, rps, target := segWorld(t)
	inj := liveStart.Add(segInjection)
	s := cfRun(t, w, target, append(healthyBase(w, rps),
		rawFrom("http_requests_total", map[string]string{"service": "svc-000", "endpoint": "/work", "status": "200"}, inj, counterPerSecond(rps)),
		raw("http_requests_total", map[string]string{"service": target, "endpoint": "/work", "status": "200"}, counterPerSecond(2)),
	)...)
	if s.ControlledFaultLoad.Verdict != LoadQualifiedNo || !hasCF(s, CFReasonPreInjectionTelemetry) || !hasCF(s, CFReasonLoadNotEstablished) ||
		!hasLoadReason(s, LoadReasonObservedRPSMissing) || s.LoadProfile.Observed.ObservedRPS != nil {
		t.Fatalf("missing ingress qualified: %+v %v", s.ControlledFaultLoad, s.LoadProfile.Reasons)
	}
}

// 4. A required ingress signal with one pre-injection sample fails.
func TestSegmentRateRequiredIngressOneSampleFails(t *testing.T) {
	if _, st := segmentRate([]brainview.MetricSeries{series("http_requests_total", "svc-000", "200", steps(liveStart, 1), []float64{4})}); st != RateInsufficientSamples {
		t.Fatalf("status %s", st)
	}
	w, rps, target := segWorld(t)
	s := cfRun(t, w, target, append(healthyBase(w, rps),
		rawFrom("http_requests_total", map[string]string{"service": "svc-000", "endpoint": "/work", "status": "200"}, lastPreInjectionStep, counterPerSecond(rps)),
		raw("http_requests_total", map[string]string{"service": target, "endpoint": "/work", "status": "200"}, counterPerSecond(2)),
	)...)
	if s.ControlledFaultLoad.Verdict != LoadQualifiedNo || !hasLoadReason(s, LoadReasonObservedRPSMissing) || !noteContains(s, string(RateInsufficientSamples)) {
		t.Fatalf("single-sample ingress qualified: %+v %v", s.ControlledFaultLoad, s.LoadProfile.Reasons)
	}
}

// 5. A required target signal with zero pre-injection samples fails.
func TestSegmentRateRequiredTargetZeroSamplesFails(t *testing.T) {
	w, rps, target := segWorld(t)
	inj := liveStart.Add(segInjection)
	s := cfRun(t, w, target, append(healthyBase(w, rps),
		raw("http_requests_total", map[string]string{"service": "svc-000", "endpoint": "/work", "status": "200"}, counterPerSecond(rps)),
		rawFrom("http_requests_total", map[string]string{"service": target, "endpoint": "/work", "status": "503"}, inj, counterFrom(5, inj)),
	)...)
	if !hasCF(s, CFReasonTargetExerciseMissing) || s.ControlledFaultLoad.TargetObservedRPS != nil || !noteContains(s, string(RateRequiredSignalMissing)) {
		t.Fatalf("target without pre-injection samples qualified: %+v", s.ControlledFaultLoad)
	}
}

// 6. A required target signal with one pre-injection sample fails.
func TestSegmentRateRequiredTargetOneSampleFails(t *testing.T) {
	w, rps, target := segWorld(t)
	s := cfRun(t, w, target, append(healthyBase(w, rps),
		raw("http_requests_total", map[string]string{"service": "svc-000", "endpoint": "/work", "status": "200"}, counterPerSecond(rps)),
		rawFrom("http_requests_total", map[string]string{"service": target, "endpoint": "/work", "status": "200"}, lastPreInjectionStep, counterPerSecond(2)),
	)...)
	if !hasCF(s, CFReasonTargetExerciseMissing) || s.ControlledFaultLoad.TargetObservedRPS != nil || !noteContains(s, string(RateInsufficientSamples)) {
		t.Fatalf("single-sample target qualified: %+v", s.ControlledFaultLoad)
	}
}

// 7. Two or more samples with zero increase is an observed zero.
func TestSegmentRateObservedZero(t *testing.T) {
	r, st := segmentRate([]brainview.MetricSeries{series("http_requests_total", "svc-001", "200", steps(liveStart, 5), []float64{7, 7, 7, 7, 7})})
	if st != RateObserved || r != 0 {
		t.Fatalf("observed zero: %v %s", r, st)
	}
	w, rps, target := segWorld(t)
	s := cfRun(t, w, target, append(healthyBase(w, rps),
		raw("http_requests_total", map[string]string{"service": "svc-000", "endpoint": "/work", "status": "200"}, counterPerSecond(rps)),
		raw("http_requests_total", map[string]string{"service": target, "endpoint": "/work", "status": "200"}, constantValue(7)),
	)...)
	cf := s.ControlledFaultLoad
	if cf.TargetObservedRPS == nil || *cf.TargetObservedRPS != 0 || !hasCF(s, CFReasonTargetExerciseBelowMin) || hasCF(s, CFReasonTargetExerciseMissing) {
		t.Fatalf("observed zero target: %+v", cf)
	}
}

// 8. Counter-reset handling is unchanged.
func TestSegmentRateCounterResetUnchanged(t *testing.T) {
	s := series("http_requests_total", "svc-000", "200", steps(liveStart, 5), []float64{10, 25, 4, 19, 34})
	r, st := segmentRate([]brainview.MetricSeries{s})
	want := (15.0 + 4 + 15 + 15) / 60
	if st != RateObserved || math.Abs(r-want) > 1e-12 {
		t.Fatalf("reset-aware rate %v want %v (%s)", r, want, st)
	}
	if lr, ok := legacySeriesRate([]brainview.MetricSeries{s}); !ok || lr != r {
		t.Fatalf("reset handling changed: legacy %v new %v", lr, r)
	}
}

// legacySeriesRate is the pre-D7A-CANARY-DQ-001 rule, kept only to prove the
// change is confined to zero-sample series.
func legacySeriesRate(series []brainview.MetricSeries) (float64, bool) {
	if len(series) == 0 {
		return 0, false
	}
	total := 0.0
	for _, s := range series {
		if len(s.Samples) < 2 {
			return 0, false
		}
		span := s.Samples[len(s.Samples)-1].At.Sub(s.Samples[0].At).Seconds()
		if span <= 0 {
			return 0, false
		}
		inc := 0.0
		for i := 1; i < len(s.Samples); i++ {
			d := s.Samples[i].Value - s.Samples[i-1].Value
			if d < 0 {
				d = s.Samples[i].Value
			}
			inc += d
		}
		total += inc / span
	}

	return total, true
}

// Rates are unchanged whenever no series is empty in the segment.
func TestSegmentRateEqualsLegacyWithoutEmptySeries(t *testing.T) {
	for _, set := range [][]brainview.MetricSeries{
		{series("x", "a", "200", steps(liveStart, 3), []float64{0, 5, 9})},
		{series("x", "a", "200", steps(liveStart, 3), []float64{0, 5, 9}), series("x", "a", "500", steps(liveStart, 2), []float64{1, 2})},
		{series("x", "a", "200", steps(liveStart, 1), []float64{3})},
	} {
		r, st := segmentRate(set)
		lr, ok := legacySeriesRate(set)
		if (st == RateObserved) != ok || r != lr {
			t.Fatalf("divergence without empty series: %v/%s vs %v/%t", r, st, lr, ok)
		}
	}
}

// 9. Missing metric handling is unchanged: no ingress series at all is a
// MISSING signal and no observed rate (never zero).
func TestSegmentRateMissingMetricUnchanged(t *testing.T) {
	w, rps, _ := segWorld(t)
	brain := view(t, brainview.CaptureComplete, healthyBase(w, rps)...)
	s, err := ProduceEpisodeEvidence(liveEvidence(t, w, dataset.Trainable, brain))
	if err != nil {
		t.Fatal(err)
	}
	if s.TelemetrySummary.Missing == 0 || s.LoadProfile.Observed.ObservedRPS != nil || !hasLoadReason(s, LoadReasonObservedRPSMissing) {
		t.Fatalf("missing ingress: summary %+v observed %v", s.TelemetrySummary, s.LoadProfile.Observed.ObservedRPS)
	}
}

// 10. Collection-failure handling is unchanged.
func TestSegmentRateCollectionFailureUnchanged(t *testing.T) {
	w, rps, _ := segWorld(t)
	brain := view(t, brainview.CaptureIncomplete, healthySeries(w, rps, 2, 0.2, 0.1)...)
	s, err := ProduceEpisodeEvidence(liveEvidence(t, w, dataset.Trainable, brain))
	if err != nil {
		t.Fatal(err)
	}
	if s.TelemetrySummary.CollectionFailed == 0 {
		t.Fatalf("an incomplete metrics plane must stay COLLECTION_FAILED: %+v", s.TelemetrySummary)
	}
}

// 11. In a post-injection segment a newly created error series with enough
// samples is evaluated normally.
func TestSegmentRatePostInjectionSegmentEvaluatesNewSeries(t *testing.T) {
	inj := liveStart.Add(segInjection)
	err := series("http_requests_total", "svc-000", "503", steps(inj.Add(15*time.Second), 10), []float64{2, 5, 8, 11, 14, 17, 20, 23, 26, 29})
	ok := series("http_requests_total", "svc-000", "200", steps(liveStart, 40), func() []float64 {
		v := make([]float64, 40)
		for i := range v {
			v[i] = float64(15 * i)
		}
		return v
	}())
	post := brainview.BrainView{Window: brainview.Window{Start: inj, End: liveEnd}}
	for _, s := range []brainview.MetricSeries{ok, err} {
		c := s
		c.Samples = nil
		for _, sm := range s.Samples {
			if !sm.At.Before(inj) {
				c.Samples = append(c.Samples, sm)
			}
		}
		post.Metrics = append(post.Metrics, c)
	}
	r, st := segmentRate(post.Metrics[1:])
	if st != RateObserved || math.Abs(r-0.2) > 1e-9 {
		t.Fatalf("post-injection error series: %v %s", r, st)
	}
	if all, st := segmentRate(post.Metrics); st != RateObserved || math.Abs(all-1.2) > 1e-9 {
		t.Fatalf("post-injection ingress: %v %s", all, st)
	}
}

// 12. SERVICE_ERROR: fault-created 500 series at the front door and the
// target no longer produce a pre-injection false negative.
func TestSegmentRateServiceErrorFaultCreatedStatusSeries(t *testing.T) {
	w, rps, target := segWorld(t)
	inj := liveStart.Add(segInjection)
	s := cfRun(t, w, target, append(healthyBase(w, rps),
		raw("http_requests_total", map[string]string{"service": "svc-000", "endpoint": "/work", "status": "200"}, counterPerSecond(rps)),
		rawFrom("http_requests_total", map[string]string{"service": "svc-000", "endpoint": "/work", "status": "500"}, inj.Add(15*time.Second), counterFrom(0.05*rps, inj)),
		raw("http_requests_total", map[string]string{"service": target, "endpoint": "/work", "status": "200"}, counterPerSecond(1.5)),
		rawFrom("http_requests_total", map[string]string{"service": target, "endpoint": "/work", "status": "500"}, inj.Add(15*time.Second), counterFrom(0.4, inj)),
	)...)
	if s.ControlledFaultLoad.Verdict != LoadQualifiedYes || hasDQ(s, DQLoadProfileNotQualified) {
		t.Fatalf("SERVICE_ERROR pre-injection false negative: %+v %v", s.ControlledFaultLoad, s.LoadProfile.Reasons)
	}
	// The whole window is unchanged: the error series are observed there.
	if s.TelemetrySummary.Missing != 0 {
		t.Fatalf("whole-window telemetry %+v", s.TelemetrySummary)
	}
}

// 13. DB_LOCK: the archived C000002 (canary V2) series qualify offline.
func TestSegmentRateDBLockC000002EvidenceQualifiesOffline(t *testing.T) {
	raw, err := os.ReadFile("testdata/d7a_c000002_v2_series.json")
	if err != nil {
		t.Fatal(err)
	}
	var fx struct {
		Window  brainview.Window         `json:"window"`
		Metrics []brainview.MetricSeries `json:"metrics"`
	}
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	inj := time.Date(2026, 10, 7, 18, 11, 30, 50872243, time.UTC)
	seg := preInjectionSegment(brainview.BrainView{Window: fx.Window, Metrics: fx.Metrics}, inj)
	pick := func(svc string) []brainview.MetricSeries {
		var out []brainview.MetricSeries
		for _, s := range seg.Metrics {
			if s.Name == "http_requests_total" && s.Service == svc {
				out = append(out, s)
			}
		}
		return out
	}
	ingress, target := pick("svc-000"), pick("svc-005")
	if len(ingress) != 2 || len(target) != 2 {
		t.Fatalf("fixture shape %d %d", len(ingress), len(target))
	}
	if _, ok := legacySeriesRate(ingress); ok {
		t.Fatal("fixture no longer reproduces the defect")
	}
	ri, sti := segmentRate(ingress)
	rt, stt := segmentRate(target)
	if sti != RateObserved || stt != RateObserved || ri < 0.8 || ri > 0.9 || rt < ControlledFaultMinTargetRPS {
		t.Fatalf("C000002 pre-injection: ingress %v %s (requested 0.833), target %v %s", ri, sti, rt, stt)
	}
	fmt.Fprintf(os.Stderr, "C000002 offline: ingress %.4f rps, DB target %.4f rps\n", ri, rt)
}
