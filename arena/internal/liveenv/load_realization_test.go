package liveenv

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/liveworld"
)

// FC-P3-01: a generated world's generator sends every request to its front
// door, which round-robins them between the world's declared entry service
// and svc-001. Realized load was read from the entry service alone, so a
// world serving 20 rps measured ~10 and no 20-rps tier could ever be
// realized. Realized load is the workload the traffic ingress served; the
// threshold (0.8 x tier), the tier and LOAD_NOT_REALIZED are unchanged.

// fcp301Graph is the shape of a generated world: svc-000 is the front door
// (routes r0 to the entry service svc-011 and to svc-001); svc-009 also
// calls svc-001, so svc-001 carries internal requests as well.
func fcp301Graph() map[string]config.SlotGroundTruth {
	return map[string]config.SlotGroundTruth{
		"svc-000": {Routes: map[string][]string{"r0": {"svc-011", "svc-001"}}},
		"svc-011": {Calls: map[string]string{"c0": "svc-010"}},
		"svc-010": {Calls: map[string]string{"c0": "svc-009"}},
		"svc-009": {Calls: map[string]string{"c0": "svc-001"}},
		"svc-001": {Calls: map[string]string{"c0": "svc-004"}},
		"svc-004": {},
	}
}

// fcp301Counter is a window-aware http_requests_total of one service at a
// constant rate.
func fcp301Counter(service string, rps float64) func(start, end time.Time) liveworld.EpisodeMetricSeries {
	return func(start, end time.Time) liveworld.EpisodeMetricSeries {
		s := liveworld.EpisodeMetricSeries{Labels: map[string]string{
			"__name__": "http_requests_total", "service": service, "endpoint": "/work", "status": "200",
		}}
		for at := start.Add(time.Second); !at.After(end); at = at.Add(15 * time.Second) {
			s.Samples = append(s.Samples, liveworld.EpisodeMetricSample{
				Timestamp: fmt.Sprintf("%d.%03d", at.Unix(), at.Nanosecond()/1e6),
				Value:     fmt.Sprintf("%.3f", at.Sub(start).Seconds()*rps),
			})
		}

		return s
	}
}

// fcp301Session is a world whose generator drives `effective` rps into the
// front door, which really served `served` rps: half routed to the entry
// service, half to svc-001, which also receives `internal` rps from svc-009.
// The fake's own synthesized counter (svc-001 by default) is replaced by the
// distribution below.
func fcp301Session(t *testing.T, effective int, served, internal float64) *fakeSession {
	t.Helper()
	s := v7Session(t)
	s.planned, s.rps = 20, effective
	// Readiness names the world's entry service; the generator sends to the
	// front door.
	s.entries = []string{"svc-011"}
	s.ingress = []string{"svc-000"}
	s.identity.Slots = fcp301Graph()
	// The fake's default counter models svc-001: the routed half plus the
	// internal calls it receives.
	s.observedRPS = int(served/2 + internal)
	s.extraSeries = func(start, end time.Time) []liveworld.EpisodeMetricSeries {
		return []liveworld.EpisodeMetricSeries{
			fcp301Counter("svc-000", served)(start, end),
			fcp301Counter("svc-011", served/2)(start, end),
			fcp301Counter("svc-010", served/2)(start, end),
			fcp301Counter("svc-004", served/2+internal)(start, end),
		}
	}

	return s
}

func TestFCP301RealizedLoadIsTheWorkloadTheIngressServed(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		effective        int
		served, internal float64
		wantRealized     bool
	}{
		// A 20-rps world really serving ~20: both front-door destinations
		// together are the workload, and it realizes the 20-rps tier.
		"true total 20 rps realizes the tier": {effective: 20, served: 20, internal: 8, wantRealized: true},
		// A world clamped to 10 (LD-003) serves 10: never the 20-rps tier.
		"true total 10 rps of a clamped world": {effective: 10, served: 10, internal: 8, wantRealized: false},
		// A generator configured for 20 that the world only served 10 of:
		// the configured rate is never proof of realized load.
		"configured 20 but served 10": {effective: 20, served: 10, internal: 8, wantRealized: false},
		// Heavy internal traffic into a routed target never counts as
		// external workload.
		"internal flood is not external load": {effective: 10, served: 10, internal: 60, wantRealized: false},
	} {
		t.Run(name, func(t *testing.T) {
			s := fcp301Session(t, tc.effective, tc.served, tc.internal)
			env := v7BaselineEnv(t, s)

			err := env.CaptureBaseline(context.Background(), episodeharness.GateBTelemetry())
			observed := env.Traffic().ObservedBaselineRPS
			// The counter increase across the window at a 15 s step misses
			// at most about one step of arrivals (>= 0.875 of the true rate,
			// dataset.LoadRealizationPolicy); it never exceeds what was served
			// and never includes internal calls.
			if observed < 0.85*tc.served || observed > tc.served+0.5 {
				t.Fatalf("observed %.2f rps, want the ~%.0f rps the front door served (not a share, not internal calls)", observed, tc.served)
			}
			if err != nil {
				// Refused by the frozen workload floor: also never realized.
				if !errors.Is(err, ErrBaselineAdmission) || tc.wantRealized {
					t.Fatalf("baseline: %v", err)
				}

				return
			}
			if got := dataset.LoadRealized(20, tc.effective, observed); got != tc.wantRealized {
				t.Fatalf("LoadRealized(20, %d, %.2f)=%v, want %v", tc.effective, observed, got, tc.wantRealized)
			}
		})
	}
}

// The defect, pinned: the entry service readiness names sees only its routed
// share, so reading it as the workload makes a real 20-rps world fail the
// 20-rps tier; the ingress reading of the same plane realizes it.
func TestFCP301EntryServiceShareIsNotTheWorkload(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 9, 24, 12, 0, 0, 0, time.UTC)
	window := brainview.Window{Start: start, End: start.Add(2 * time.Minute)}
	var series []brainview.RawSeries
	for _, c := range []struct {
		service string
		rps     float64
	}{{"svc-000", 20}, {"svc-011", 10}, {"svc-001", 18}} {
		m := liveworld.EpisodeMetrics{Complete: true, Series: []liveworld.EpisodeMetricSeries{fcp301Counter(c.service, c.rps)(window.Start, window.End)}}
		series = append(series, m.MetricInput().Series...)
	}
	in := brainview.Input{Metrics: brainview.MetricInput{Series: series}}

	entryShare, ok := observedIngressRate(in, []string{"svc-011"}, window)
	if !ok || entryShare > 10.5 || dataset.LoadRealized(20, 20, entryShare) {
		t.Fatalf("entry share %.2f (ok=%v): the counterexample no longer shows the defect", entryShare, ok)
	}
	workload, ok := observedIngressRate(in, []string{"svc-000"}, window)
	if !ok || workload < 0.85*20 || workload > 20.5 || !dataset.LoadRealized(20, 20, workload) {
		t.Fatalf("ingress workload %.2f (ok=%v), want ~20 and the tier realized", workload, ok)
	}
}

func TestFCP301MissingOrAmbiguousWorkloadFailsClosed(t *testing.T) {
	t.Parallel()

	for name, mutate := range map[string]func(*fakeSession){
		"no ingress named": func(s *fakeSession) { s.ingress = []string{} },
		"no ingress request counter": func(s *fakeSession) {
			s.extraSeries = func(start, end time.Time) []liveworld.EpisodeMetricSeries {
				return []liveworld.EpisodeMetricSeries{fcp301Counter("svc-011", 10)(start, end)}
			}
		},
		"ingress the world graph does not map": func(s *fakeSession) { s.ingress = []string{"svc-999"} },
		"ingress that a service also calls": func(s *fakeSession) {
			g := fcp301Graph()
			g["svc-009"] = config.SlotGroundTruth{Calls: map[string]string{"c0": "svc-000"}}
			s.identity.Slots = g
		},
		"ingress that a service also routes to": func(s *fakeSession) {
			g := fcp301Graph()
			g["svc-010"] = config.SlotGroundTruth{Routes: map[string][]string{"r0": {"svc-000"}}}
			s.identity.Slots = g
		},
		"no world graph": func(s *fakeSession) { s.identity.Slots = nil },
	} {
		t.Run(name, func(t *testing.T) {
			s := fcp301Session(t, 20, 20, 8)
			mutate(s)
			env := v7BaselineEnv(t, s)

			err := env.CaptureBaseline(context.Background(), episodeharness.GateBTelemetry())
			if !errors.Is(err, ErrBaselineAdmission) {
				t.Fatalf("err=%v, want the baseline refused as an unreadable workload", err)
			}
			if got := env.Traffic().ObservedBaselineRPS; got != 0 {
				t.Fatalf("an unreadable workload reported %.2f rps", got)
			}
		})
	}
}

// The threshold, the tier and the policy are the frozen ones.
func TestFCP301LoadThresholdIsUnchanged(t *testing.T) {
	t.Parallel()

	if dataset.MinRealizedLoadFraction != 0.8 || dataset.LoadRealizationPolicy != "arena.load-realization.v1" {
		t.Fatalf("load policy changed: %v %s", dataset.MinRealizedLoadFraction, dataset.LoadRealizationPolicy)
	}
	if !dataset.LoadRealized(20, 20, 16) || dataset.LoadRealized(20, 20, 15.9) || dataset.LoadRealized(20, 19, 20) {
		t.Fatal("LoadRealized boundaries changed")
	}
	if MinObservedBaselineFraction != 0.5 {
		t.Fatalf("baseline workload floor changed: %v", MinObservedBaselineFraction)
	}
}
