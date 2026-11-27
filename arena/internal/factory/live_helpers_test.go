package factory

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

var (
	liveStart = time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	liveEnd   = liveStart.Add(12 * time.Minute)
	liveStep  = 15 * time.Second
)

// liveWorld is a generated v4 world with its private slot ground truth,
// derived exactly as the live executor derives it.
type liveWorld struct {
	world worldgen.WorldSpec
	slots map[string]config.SlotGroundTruth
}

func newLiveWorld(t *testing.T, seed int64, regime string, profile worldgen.HealthyLoadProfile, accept func(worldgen.Bundle) bool) liveWorld {
	t.Helper()
	b := generateWorld(t, seed, regime, profile, accept)
	slots := map[string]config.SlotGroundTruth{}
	for path, raw := range b.Files {
		if !strings.HasPrefix(path, "configs/") {
			continue
		}
		cfg, err := config.Load(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		slots[cfg.Service.Name] = config.AssignSlots(cfg).GroundTruth()
	}

	return liveWorld{world: b.World, slots: slots}
}

// raw is one Prometheus series over the observation window, one sample per
// step, value(i) at step i.
func raw(name string, labels map[string]string, value func(i int) float64) brainview.RawSeries {
	l := map[string]string{"__name__": name}
	for k, v := range labels {
		l[k] = v
	}
	s := brainview.RawSeries{Labels: l}
	for i := 0; liveStart.Add(time.Duration(i) * liveStep).Before(liveEnd.Add(time.Nanosecond)); i++ {
		s.Samples = append(s.Samples, brainview.RawSample{At: liveStart.Add(time.Duration(i) * liveStep), Value: fmt.Sprint(value(i))})
	}

	return s
}

// counterPerSecond is a counter growing at rate per second.
func counterPerSecond(rate float64) func(int) float64 {
	return func(i int) float64 { return rate * liveStep.Seconds() * float64(i) }
}

func constantValue(v float64) func(int) float64 { return func(int) float64 { return v } }

// view builds and encodes a validated BrainView of the window with the
// given metric capture status and series.
func view(t *testing.T, metrics brainview.CaptureStatus, series ...brainview.RawSeries) []byte {
	t.Helper()
	in := brainview.Input{
		Window:     brainview.Window{Start: liveStart, End: liveEnd},
		Metrics:    brainview.MetricInput{Capture: brainview.Capture{Status: metrics}, Series: series},
		Logs:       brainview.LogInput{Capture: brainview.Capture{Status: brainview.CaptureUnavailable}},
		Traces:     brainview.TraceInput{Capture: brainview.Capture{Status: brainview.CaptureUnavailable}},
		Kubernetes: brainview.KubernetesInput{Capture: brainview.Capture{Status: brainview.CaptureUnavailable}},
	}
	if metrics == brainview.CaptureIncomplete {
		in.Metrics.Capture.CoveredFrom, in.Metrics.Capture.CoveredTo = liveStart, liveStart.Add(time.Minute)
	}
	v, err := brainview.Build(in)
	if err != nil {
		t.Fatalf("build view: %v", err)
	}
	out, err := brainview.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}

	return out
}

// healthySeries is a world carrying rps at its front door with the given
// in-flight level, every queue consumer busy queueBusy seconds per second,
// and every PostgreSQL contention row holding dbInflight updates.
func healthySeries(w liveWorld, rps, inflight, queueBusy, dbInflight float64) []brainview.RawSeries {
	out := []brainview.RawSeries{
		raw("http_requests_total", map[string]string{"service": "svc-000", "endpoint": "/work", "status": "200"}, counterPerSecond(rps)),
		raw("inflight_requests", map[string]string{"service": "svc-000"}, constantValue(inflight)),
	}
	concurrency := worldgen.QueueConsumerConcurrency(w.world)
	for _, q := range w.world.Queues {
		slot := slotFor(w.slots[q.Consumer].Queues, q.Name)
		out = append(out, raw("queue_consume_duration_seconds_sum",
			map[string]string{"service": q.Consumer, "queue_slot": slot}, counterPerSecond(queueBusy*float64(concurrency[q.Name]))))
	}
	services := make([]string, 0, len(w.slots))
	for svc := range w.slots {
		services = append(services, svc)
	}
	sort.Strings(services)
	seen := map[string]bool{}
	for _, svc := range services {
		slots := w.slots[svc].Datastores
		keys := make([]string, 0, len(slots))
		for k := range slots {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, slot := range keys {
			name := slots[slot]
			if seen[name] || !isPostgres(w.world, name) {
				continue
			}
			seen[name] = true
			out = append(out, raw("datastore_duration_seconds_sum",
				map[string]string{"service": svc, "datastore_slot": slot, "kind": "postgres", "op": "update"}, counterPerSecond(dbInflight)))
		}
	}

	return out
}

func isPostgres(w worldgen.WorldSpec, name string) bool {
	for _, d := range w.Datastores {
		if d.Name == name {
			return d.Kind == "postgres"
		}
	}

	return false
}

// testManifest is a valid written dataset manifest of either verdict.
func testManifest(t *testing.T, episodeID string, verdict dataset.Disposition) (dataset.Manifest, string) {
	t.Helper()
	m := dataset.Manifest{
		Schema: dataset.ManifestSchema, EpisodeID: episodeID, CatalogueID: "E1", CatalogueVersion: 1,
		ScenarioShape: "E1", ScenarioVersion: 4, ScenarioDigest: "sha256:x", EpisodeSeed: 1,
		WindowStart: liveStart, WindowEnd: liveEnd, EpisodeState: "ARCHIVED", CleanupState: "COMPLETE",
		Diagnostics: []string{},
	}
	switch verdict {
	case dataset.Trainable:
		policy := dataset.PhasePolicy{BaselineConsecutive: 1, EffectConsecutive: 1, RecoveryConsecutive: 1}
		canonical, _ := json.Marshal(struct {
			Version string `json:"version"`
			dataset.PhasePolicy
		}{"arena.phase-policy.v1", policy})
		sum := sha256.Sum256(canonical)
		start := liveStart.Add(-3 * time.Minute)
		m.Phases = &dataset.Phases{
			PolicyVersion: "arena.phase-policy.v1", PolicyDigest: hex.EncodeToString(sum[:]), Policy: policy,
			EpisodeStart: start, EpisodeEnd: liveEnd, EpisodeDurationNS: int64(liveEnd.Sub(start)),
			Baseline: &dataset.PhaseRecord{Phase: "BASELINE", Start: start, End: liveStart, DurationNS: int64(3 * time.Minute),
				StopReason: "MINIMUM_EVIDENCE_AND_STABLE", Criterion: "ADMITTED", Samples: 1, Consecutive: 1},
			Observation: &dataset.PhaseRecord{Phase: "OBSERVATION", Start: liveStart, End: liveEnd, DurationNS: int64(12 * time.Minute),
				StopReason: "MINIMUM_EVIDENCE_AND_STABLE", Criterion: "MINIMUM_EVIDENCE_AND_STABLE", Samples: 1, Consecutive: 1},
		}
		m.ArchiveComplete, m.BrainViewSHA256, m.TruthSeal, m.ArchiveSHA256 = true, "b", "sha256:t", "a"
		m.Decision = dataset.Decision{Disposition: dataset.Trainable, Reasons: []dataset.Reason{}, RecoveryClass: dataset.RecoveryNone}
	default:
		m.Decision = dataset.Decision{Disposition: dataset.NotTrainable, Reasons: []dataset.Reason{dataset.ReasonWorkloadNotObserved}}
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("test manifest: %v", err)
	}
	raw, _ := json.Marshal(m)
	sum := sha256.Sum256(raw)

	return m, hex.EncodeToString(sum[:])
}

func liveEvidence(t *testing.T, w liveWorld, verdict dataset.Disposition, brain []byte) LiveEpisodeEvidence {
	t.Helper()
	m, sum := testManifest(t, "ep-live-1", verdict)
	req := *w.world.LoadProfile

	return LiveEpisodeEvidence{
		EpisodeID:       "ep-live-1",
		Campaign:        validCampaign(),
		World:           w.world,
		ServiceSlots:    w.slots,
		IngressServices: []string{"svc-000"},
		Effective:       &EffectiveLoad{EffectiveMilliRPS: req.TargetMilliRPS, EffectivePeakMilliRPS: req.TargetPeakMilliRPS, EffectiveShape: req.Shape, EffectiveBurstMultiplier: req.BurstMultiplier},
		BrainView:       brain,
		MetricStep:      liveStep,
		Manifest:        m,
		ManifestSHA256:  sum,
		Reference:       EmptyReferenceSet(),
	}
}

func stateOf(t *testing.T, s DQSidecar, signal string) SignalState {
	t.Helper()
	if s.TelemetryCompleteness == nil {
		t.Fatal("sidecar has no telemetry completeness")
	}
	for _, sig := range s.TelemetryCompleteness.Signals {
		if sig.Signal == signal {
			return sig.State
		}
	}
	t.Fatalf("no signal %s", signal)

	return ""
}

func hasLoadReason(s DQSidecar, r LoadQualificationReason) bool {
	if s.LoadProfile == nil {
		return false
	}
	for _, x := range s.LoadProfile.Reasons {
		if x == r {
			return true
		}
	}

	return false
}
