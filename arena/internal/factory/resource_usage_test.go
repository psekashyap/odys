package factory

import (
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/resourceusage"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// Repair4 (D7-FV4 CPU/memory): the eight required regressions.

// resourceEpisode is a healthy live NORMAL episode with the given resource
// evidence: a campaign sample of a novel world, so CPU/memory decides
// whether it can be INCLUDE.
func resourceEpisode(t *testing.T, resources func(liveWorld, string) *resourceusage.Evidence) (liveWorld, DQSidecar) {
	t.Helper()
	w := newLiveWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, eligible(4))
	target := float64(w.world.LoadProfile.TargetMilliRPS) / 1000
	in := liveEvidence(t, w, dataset.Trainable, view(t, brainview.CaptureComplete, healthySeries(w, 0.95*target, 2, 0.2, 0.1)...))
	if resources != nil {
		in.Resources = resources(w, in.EpisodeID)
	}
	s, err := ProduceEpisodeEvidence(in)
	if err != nil {
		t.Fatal(err)
	}

	return w, s
}

func fullResources(t *testing.T) func(liveWorld, string) *resourceusage.Evidence {
	return func(w liveWorld, ep string) *resourceusage.Evidence {
		return resourceFixture(t, ep, w.world, liveStart, liveEnd, nil)
	}
}

func resourceSignals(s DQSidecar) []SignalCompleteness {
	var out []SignalCompleteness
	for _, sig := range s.TelemetryCompleteness.Signals {
		if strings.HasPrefix(sig.Signal, SignalCPUUsage+"/") || strings.HasPrefix(sig.Signal, SignalMemoryWorkingSet+"/") {
			out = append(out, sig)
		}
	}

	return out
}

// 1. Valid CPU/memory evidence of every world workload permits INCLUDE.
func TestRepair4ValidCPUMemoryEvidencePermitsInclude(t *testing.T) {
	w, s := resourceEpisode(t, fullResources(t))
	if s.DatasetFitness != FitnessInclude || len(s.FitnessReasons) != 0 || s.ScientificVerdict != dataset.Trainable {
		t.Fatalf("valid CPU/memory evidence: fitness %s reasons %v", s.DatasetFitness, s.FitnessReasons)
	}
	sigs := resourceSignals(s)
	if want := 2 * len(expectedResourceWorkloads(w.world)); len(sigs) != want || want == 0 {
		t.Fatalf("%d resource signals, want %d", len(sigs), want)
	}
	for _, sig := range sigs {
		if sig.State != SignalObservedValue || sig.CoveragePct == nil || *sig.CoveragePct < MinTelemetryCoveragePct ||
			sig.ExpectedSampleCount != int(liveEnd.Sub(liveStart)/resourceusage.SourceStep)+1 || sig.MaxGapSeconds == nil || *sig.MaxGapSeconds > 15 {
			t.Fatalf("resource signal %+v", sig)
		}
		if sig.Kind == SignalCounter && (sig.CounterResetCount == nil || *sig.CounterResetCount != 0) {
			t.Fatalf("cpu signal reset count %+v", sig)
		}
	}
	r := s.ResourceUsage
	svc := workloadUsage(t, r, "svc-000")
	if svc.CPUMeanCores.State != SignalObservedValue || math.Abs(*svc.CPUMeanCores.Value-0.02) > 1e-9 ||
		svc.MemoryMeanBytes.State != SignalObservedValue || *svc.MemoryMeanBytes.Value != 40<<20 {
		t.Fatalf("svc-000 usage %+v", svc)
	}
	if svc.CPURequestUtil.State != SignalObservedValue || math.Abs(*svc.CPURequestUtil.Value-0.2) > 1e-9 {
		t.Fatalf("request utilization %+v", svc.CPURequestUtil)
	}
	if r.TotalCPUMeanCores.State != SignalObservedValue || r.TotalMemoryMeanBytes.State != SignalObservedValue {
		t.Fatalf("totals %+v %+v", r.TotalCPUMeanCores, r.TotalMemoryMeanBytes)
	}
	// Infrastructure is excluded by name and never counted.
	excluded := map[string]bool{}
	for _, e := range r.ExcludedWorkloads {
		excluded[e.Workload] = true
	}
	if !excluded["arena-traffic"] || !excluded["otel-collector"] || r.IgnoredSamples == 0 {
		t.Fatalf("infrastructure/foreign readings not excluded: %+v ignored=%d", r.ExcludedWorkloads, r.IgnoredSamples)
	}
	// The sidecar round-trips strictly under contract v2.
	raw, _ := json.Marshal(s)
	back, err := DecodeDQSidecar(raw)
	if err != nil || back.DatasetQualityContract != "v2" || back.ResourceUsage == nil {
		t.Fatalf("round trip: %v %+v", err, back.DatasetQualityContract)
	}
}

// 2. Missing required CPU/memory never silently passes: no sampler, one
// workload unread, or no record at all each leave the episode REVIEW.
func TestRepair4MissingCPUMemoryDoesNotSilentlyPass(t *testing.T) {
	_, none := resourceEpisode(t, nil)
	if none.DatasetFitness == FitnessInclude || !hasDQ(none, DQTelemetrySignalMissing) {
		t.Fatalf("no sampler: fitness %s reasons %v", none.DatasetFitness, none.FitnessReasons)
	}
	for _, sig := range resourceSignals(none) {
		if sig.State != SignalMissing || sig.SampleCount != 0 {
			t.Fatalf("unsampled %s classified %s", sig.Signal, sig.State)
		}
	}
	if none.ResourceUsage.TotalCPUMeanCores.State != SignalMissing || none.ResourceUsage.TotalCPUMeanCores.Value != nil {
		t.Fatalf("unsampled total %+v", none.ResourceUsage.TotalCPUMeanCores)
	}

	_, partial := resourceEpisode(t, func(w liveWorld, ep string) *resourceusage.Evidence {
		return withoutWorkload(resourceFixture(t, ep, w.world, liveStart, liveEnd, nil), "ds-001")
	})
	if partial.DatasetFitness == FitnessInclude || !hasDQ(partial, DQTelemetrySignalMissing) ||
		stateOf(t, partial, SignalCPUUsage+"/ds-001") != SignalMissing || stateOf(t, partial, SignalCPUUsage+"/svc-000") != SignalObservedValue {
		t.Fatalf("one workload unread: fitness %s reasons %v", partial.DatasetFitness, partial.FitnessReasons)
	}
	if partial.ResourceUsage.TotalCPUMeanCores.State != SignalMissing {
		t.Fatalf("a total over an unread workload: %+v", partial.ResourceUsage.TotalCPUMeanCores)
	}

	f := newDQFixture(t)
	in := f.input(dataset.Trainable)
	in.ResourceUsage = nil
	s, err := EvaluateDQ(in)
	if err != nil || s.DatasetFitness == FitnessInclude || !hasDQ(s, DQResourceTelemetryMissing) {
		t.Fatalf("no resource record: %v %s %v", err, s.DatasetFitness, s.FitnessReasons)
	}
}

// 3. A failed query is COLLECTION_FAILED, never MISSING or zero.
func TestRepair4QueryFailureIsCollectionFailed(t *testing.T) {
	_, s := resourceEpisode(t, func(w liveWorld, ep string) *resourceusage.Evidence {
		ev := resourceFixture(t, ep, w.world, liveStart, liveEnd, nil)

		return failingFetches(ev, len(ev.Rounds))
	})
	if s.DatasetFitness == FitnessInclude || !hasDQ(s, DQTelemetryCollectionFailed) {
		t.Fatalf("all reads failed: fitness %s reasons %v", s.DatasetFitness, s.FitnessReasons)
	}
	for _, sig := range resourceSignals(s) {
		if sig.State != SignalCollectionFailed || !strings.HasPrefix(sig.Reason, ResourceFailureFetch) {
			t.Fatalf("%s classified %s (%s)", sig.Signal, sig.State, sig.Reason)
		}
	}
	svc := workloadUsage(t, s.ResourceUsage, "svc-000")
	if svc.CPUMeanCores.State != SignalCollectionFailed || svc.CPUMeanCores.Value != nil {
		t.Fatalf("failed collection produced a value: %+v", svc.CPUMeanCores)
	}

	// The node list itself failed: nothing was polled.
	_, s = resourceEpisode(t, func(w liveWorld, ep string) *resourceusage.Evidence {
		ev := resourceFixture(t, ep, w.world, liveStart, liveEnd, nil)
		ev.Nodes, ev.Rounds, ev.NodesError = nil, nil, "list nodes: exit status 1"

		return ev
	})
	if stateOf(t, s, SignalMemoryWorkingSet+"/svc-000") != SignalCollectionFailed || !hasDQ(s, DQTelemetryCollectionFailed) {
		t.Fatalf("node list failure: %v", s.FitnessReasons)
	}

	// A failed pod read makes the declared requests COLLECTION_FAILED.
	_, s = resourceEpisode(t, func(w liveWorld, ep string) *resourceusage.Evidence {
		ev := resourceFixture(t, ep, w.world, liveStart, liveEnd, nil)
		ev.Pods, ev.PodsError = nil, "read pods: exit status 1"

		return ev
	})
	if svc := workloadUsage(t, s.ResourceUsage, "svc-000"); svc.CPURequestCores.State != SignalCollectionFailed || svc.CPURequestUtil.State != SignalCollectionFailed {
		t.Fatalf("pod read failure: %+v", svc)
	}

	// A few transient failures (<= 10% of the window's rounds) are a gap,
	// not a failed collection.
	_, s = resourceEpisode(t, func(w liveWorld, ep string) *resourceusage.Evidence {
		return failingFetches(resourceFixture(t, ep, w.world, liveStart, liveEnd, nil), 18)
	})
	if stateOf(t, s, SignalCPUUsage+"/svc-000") != SignalObservedValue || s.DatasetFitness != FitnessInclude {
		t.Fatalf("transient failures: %s %v", s.DatasetFitness, s.FitnessReasons)
	}
}

// 4. A real zero is OBSERVED_ZERO with the value 0.
func TestRepair4RealZeroIsObservedZero(t *testing.T) {
	_, s := resourceEpisode(t, func(w liveWorld, ep string) *resourceusage.Evidence {
		return resourceFixture(t, ep, w.world, liveStart, liveEnd, map[string]resourceWorkloadReading{
			"svc-001": {cpuSeconds: func(int) float64 { return 12.5 }, workingSet: func(int) float64 { return 0 }},
		})
	})
	idle := workloadUsage(t, s.ResourceUsage, "svc-001")
	if stateOf(t, s, SignalCPUUsage+"/svc-001") != SignalObservedZero || stateOf(t, s, SignalMemoryWorkingSet+"/svc-001") != SignalObservedZero {
		t.Fatal("an idle container is not OBSERVED_ZERO")
	}
	if idle.CPUMeanCores.State != SignalObservedZero || idle.CPUMeanCores.Value == nil || *idle.CPUMeanCores.Value != 0 ||
		idle.MemoryPeakBytes.State != SignalObservedZero || *idle.MemoryPeakBytes.Value != 0 {
		t.Fatalf("observed zero lost its value: %+v", idle)
	}
	// A real zero is complete evidence: it does not cost INCLUDE.
	if s.DatasetFitness != FitnessInclude {
		t.Fatalf("observed zero cost INCLUDE: %v", s.FitnessReasons)
	}
}

// 5. A missing metric is never a zero.
func TestRepair4MissingMetricIsNotZero(t *testing.T) {
	_, s := resourceEpisode(t, func(w liveWorld, ep string) *resourceusage.Evidence {
		return withoutWorkload(resourceFixture(t, ep, w.world, liveStart, liveEnd, nil), "svc-002")
	})
	u := workloadUsage(t, s.ResourceUsage, "svc-002")
	for name, v := range map[string]EvidenceValue{"cpu mean": u.CPUMeanCores, "cpu peak": u.CPUPeakCores, "memory mean": u.MemoryMeanBytes, "memory peak": u.MemoryPeakBytes} {
		if v.State != SignalMissing || v.Value != nil {
			t.Fatalf("%s of an unread workload: %+v", name, v)
		}
	}
	if u.CPURequestUtil.State != SignalMissing || u.CPURequestUtil.Value != nil {
		t.Fatalf("a ratio over a missing usage: %+v", u.CPURequestUtil)
	}
	raw, _ := json.Marshal(u)
	if !strings.Contains(string(raw), `"cpu_mean_cores":{"state":"MISSING","value":null`) {
		t.Fatalf("missing serialized as %s", raw)
	}
}

// 6. An absent request/limit is NOT_APPLICABLE: no ratio, no saturation,
// no division by zero; a declared limit yields a real saturation.
func TestRepair4AbsentRequestOrLimitIsNotApplicable(t *testing.T) {
	_, s := resourceEpisode(t, fullResources(t))
	svc := workloadUsage(t, s.ResourceUsage, "svc-000")
	for name, v := range map[string]EvidenceValue{"cpu limit": svc.CPULimitCores, "memory limit": svc.MemoryLimitBytes,
		"cpu saturation": svc.CPULimitSaturation, "memory saturation": svc.MemoryLimitSaturation} {
		if v.State != SignalNotApplicable || v.Value != nil || v.Reason == "" {
			t.Fatalf("%s without a declared limit: %+v", name, v)
		}
	}
	if s.ResourceUsage.CPUPressure.State != SignalNotApplicable || s.LoadProfile.Observed.ObservedCPUPressure != nil ||
		s.ResourceUsage.MemoryPressure.State != SignalNotApplicable || s.LoadProfile.Observed.ObservedMemoryPressure != nil {
		t.Fatalf("pressure without any limit: %+v %+v", s.ResourceUsage.CPUPressure, s.LoadProfile.Observed)
	}

	// A zero request is observed, but never a denominator.
	zero := observedValue(0)
	if r := ratio(observedValue(0.3), zero, "CPU request"); r.State != SignalNotApplicable || r.Value != nil {
		t.Fatalf("divided by a zero request: %+v", r)
	}
	if r := ratio(observedValue(0.3), notApplicableValue("none"), "CPU request"); r.State != SignalNotApplicable {
		t.Fatalf("divided by an absent request: %+v", r)
	}

	// Declared limits: saturation = peak / limit, and the pressure is the
	// worst one -- above 0.9 it fails the healthy profile.
	_, limited := resourceEpisode(t, func(w liveWorld, ep string) *resourceusage.Evidence {
		ev := resourceFixture(t, ep, w.world, liveStart, liveEnd, nil)
		for i, p := range ev.Pods {
			if p.Workload == "svc-000" {
				cpu, mem := int64(25), int64(42<<20)
				ev.Pods[i].Containers[0].CPULimitMilli, ev.Pods[i].Containers[0].MemoryLimitBytes = &cpu, &mem
			}
		}

		return ev
	})
	l := workloadUsage(t, limited.ResourceUsage, "svc-000")
	if l.CPULimitSaturation.State != SignalObservedValue || math.Abs(*l.CPULimitSaturation.Value-0.8) > 1e-9 ||
		l.MemoryLimitSaturation.State != SignalObservedValue || math.Abs(*l.MemoryLimitSaturation.Value-40.0/42) > 1e-9 {
		t.Fatalf("declared limits: %+v %+v", l.CPULimitSaturation, l.MemoryLimitSaturation)
	}
	o := limited.LoadProfile.Observed
	if o.ObservedCPUPressure == nil || math.Abs(*o.ObservedCPUPressure-0.8) > 1e-9 || o.ObservedMemoryPressure == nil ||
		!hasLoadReason(limited, LoadReasonNotHealthyMemory) || hasLoadReason(limited, LoadReasonNotHealthyCPU) {
		t.Fatalf("pressure from declared limits: %+v reasons %v", o, limited.LoadProfile.Reasons)
	}
}

// 7. A CPU counter reset never produces negative usage.
func TestRepair4CPUCounterResetCannotGoNegative(t *testing.T) {
	at := func(s int) time.Time { return liveStart.Add(time.Duration(s) * time.Second) }
	d := deriveCPU(map[resourceSeriesKey][]Sample{
		{"svc-000-a-b", "arena-node"}: {{at(0), 100}, {at(15), 110}, {at(30), 5}, {at(45), 15}},
	})
	if d.resets != 1 {
		t.Fatalf("resets %d", d.resets)
	}
	// 10 + 5 (since the reset) + 10 over 45 s.
	if d.mean.State != SignalObservedValue || math.Abs(*d.mean.Value-25.0/45) > 1e-12 || *d.peak.Value < 0 {
		t.Fatalf("mean %+v peak %+v", d.mean, d.peak)
	}
	for i := 1; i < len(d.cumulative); i++ {
		if d.cumulative[i].Value < d.cumulative[i-1].Value {
			t.Fatalf("cumulative usage decreased: %+v", d.cumulative)
		}
	}

	// Live: a restarted container's signal records its reset and stays
	// non-negative.
	_, s := resourceEpisode(t, func(w liveWorld, ep string) *resourceusage.Evidence {
		return resourceFixture(t, ep, w.world, liveStart, liveEnd, map[string]resourceWorkloadReading{
			"svc-003": {cpuSeconds: func(i int) float64 {
				if i < 20 {
					return 300 + 0.3*float64(i)
				}

				return 0.3 * float64(i-20)
			}, workingSet: func(int) float64 { return 1 << 20 }},
		})
	})
	u := workloadUsage(t, s.ResourceUsage, "svc-003")
	if u.CPUCounterResets == nil || *u.CPUCounterResets != 1 || u.CPUMeanCores.Value == nil || *u.CPUMeanCores.Value < 0 || *u.CPUPeakCores.Value < 0 {
		t.Fatalf("restarted container: %+v", u)
	}
	for _, sig := range s.TelemetryCompleteness.Signals {
		if sig.Signal == SignalCPUUsage+"/svc-003" && (sig.CounterResetCount == nil || *sig.CounterResetCount != 1) {
			t.Fatalf("signal reset count %+v", sig)
		}
	}
}

// 8. Another namespace can never satisfy the episode.
func TestRepair4AnotherNamespaceCannotSatisfyTheEpisode(t *testing.T) {
	// Readings of another namespace inside this episode's evidence are
	// ignored: the workloads stay MISSING.
	_, s := resourceEpisode(t, func(w liveWorld, ep string) *resourceusage.Evidence {
		ev := resourceFixture(t, ep, w.world, liveStart, liveEnd, nil)
		for _, r := range ev.Rounds {
			for j := range r.Fetches {
				for k := range r.Fetches[j].Samples {
					r.Fetches[j].Samples[k].Namespace = "arena-ep-previous"
				}
			}
		}

		return ev
	})
	if stateOf(t, s, SignalCPUUsage+"/svc-000") != SignalMissing || s.DatasetFitness == FitnessInclude || s.ResourceUsage.IgnoredSamples == 0 {
		t.Fatalf("another namespace satisfied the episode: %s %v", s.DatasetFitness, s.FitnessReasons)
	}

	// Evidence sampled for another namespace is refused outright.
	w := newLiveWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, eligible(4))
	in := liveEvidence(t, w, dataset.Trainable, view(t, brainview.CaptureComplete, healthySeries(w, 1, 2, 0.2, 0.1)...))
	in.Resources = resourceFixture(t, "ep-previous", w.world, liveStart, liveEnd, nil)
	if _, err := ProduceEpisodeEvidence(in); !errors.Is(err, ErrInvalidLiveEvidence) {
		t.Fatalf("a prior episode's evidence was accepted: %v", err)
	}

	// A record of another episode's namespace never enters a sidecar.
	f := newDQFixture(t)
	dq := f.input(dataset.Trainable)
	dq.EpisodeID = "ep-0002"
	if _, err := EvaluateDQ(dq); !errors.Is(err, ErrInvalidDQSidecar) {
		t.Fatalf("a foreign resource record was accepted: %v", err)
	}
}
