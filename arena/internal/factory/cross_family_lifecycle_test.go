package factory

import (
	"math"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// D7A-CANARY-DQ-001 cross-family lifecycle review: each wave-1 family's
// realistic telemetry signature -- including label sets that only appear
// after injection, error counters that freeze after restoration, and a
// series born at the very last window step -- goes through pre-injection
// qualification, the whole-window telemetry/DQ evidence and a post-injection
// read of the fault-created series. No family name reaches the DQ code: the
// families differ only in the telemetry they produce.

// counterUntil grows at rate from `from` until `until`, then stays constant
// (a restored error counter keeps being reported, frozen).
func counterUntil(rate float64, from, until time.Time) func(int) float64 {
	return func(i int) float64 {
		at := liveStart.Add(time.Duration(i) * liveStep)
		switch {
		case at.Before(from):
			return 0
		case at.After(until):
			return rate * until.Sub(from).Seconds()
		}
		return rate * at.Sub(from).Seconds()
	}
}

type familyCase struct {
	family string
	// extra returns the fault-shaped series beyond the healthy base.
	extra func(w liveWorld, rps float64, target string, inj, rec time.Time) []brainview.RawSeries
	// faultSeries names the labels of fault-created series to read post-injection.
	faultStatus string
}

func crossFamilyCases() []familyCase {
	front := func(rps float64) brainview.RawSeries {
		return raw("http_requests_total", map[string]string{"service": "svc-000", "endpoint": "/work", "status": "200"}, counterPerSecond(rps))
	}
	tgt := func(target string, r float64) brainview.RawSeries {
		return raw("http_requests_total", map[string]string{"service": target, "endpoint": "/work", "status": "200"}, counterPerSecond(r))
	}
	return []familyCase{
		{family: "LATENCY_DEGRADATION", faultStatus: "", extra: func(w liveWorld, rps float64, target string, inj, rec time.Time) []brainview.RawSeries {
			// No new label set: the same series slow down.
			return []brainview.RawSeries{front(rps), tgt(target, 1.6)}
		}},
		{family: "SERVICE_ERROR", faultStatus: "500", extra: func(w liveWorld, rps float64, target string, inj, rec time.Time) []brainview.RawSeries {
			return []brainview.RawSeries{front(rps), tgt(target, 1.6),
				rawFrom("http_requests_total", map[string]string{"service": target, "endpoint": "/work", "status": "500"}, inj.Add(15*time.Second), counterUntil(0.6, inj, rec)),
				rawFrom("http_requests_total", map[string]string{"service": "svc-000", "endpoint": "/work", "status": "500"}, inj.Add(30*time.Second), counterUntil(0.2*rps, inj, rec))}
		}},
		{family: "DB_LOCK_CONTENTION", faultStatus: "503", extra: func(w liveWorld, rps float64, target string, inj, rec time.Time) []brainview.RawSeries {
			return []brainview.RawSeries{front(rps), tgt(target, 1.5),
				rawFrom("http_requests_total", map[string]string{"service": target, "endpoint": "/work", "status": "503"}, inj.Add(30*time.Second), counterUntil(50, inj, rec)),
				rawFrom("http_requests_total", map[string]string{"service": "svc-000", "endpoint": "/work", "status": "502"}, inj.Add(15*time.Second), counterUntil(0.1, inj, rec))}
		}},
		{family: "REDIS_SLOW", faultStatus: "504", extra: func(w liveWorld, rps float64, target string, inj, rec time.Time) []brainview.RawSeries {
			// Adversarial: a timeout series first reported at the very last
			// window step (one sample in the whole window).
			return []brainview.RawSeries{front(rps), tgt(target, 2.9),
				rawFrom("http_requests_total", map[string]string{"service": "svc-000", "endpoint": "/work", "status": "504"}, liveEnd, counterFrom(0.05, inj))}
		}},
	}
}

func TestD7ACrossFamilyControlledFaultLifecycle(t *testing.T) {
	w := newLiveWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, eligible(4))
	rps := float64(w.world.LoadProfile.TargetMilliRPS) / 1000
	target := cfTarget(w)
	inj := liveStart.Add(segInjection)
	rec := inj.Add(240 * time.Second) // fault TTL: restoration
	for _, c := range crossFamilyCases() {
		t.Run(c.family, func(t *testing.T) {
			series := append(healthyBase(w, rps), c.extra(w, rps, target, inj, rec)...)
			brain := view(t, brainview.CaptureComplete, series...)
			s := cfRun(t, w, target, series...)
			// pre-injection qualification
			cf := s.ControlledFaultLoad
			if cf == nil || cf.Version != ControlledFaultLoadQualificationVersion || cf.Verdict != LoadQualifiedYes || len(cf.Reasons) != 0 {
				t.Fatalf("pre-injection qualification: %+v", cf)
			}
			if cf.TargetObservedRPS == nil || *cf.TargetObservedRPS < ControlledFaultMinTargetRPS {
				t.Fatalf("target rate %v", cf.TargetObservedRPS)
			}
			if s.LoadProfile.LoadProfileQualified != LoadQualifiedYes || s.LoadProfile.Observed.ObservedRPS == nil || math.Abs(*s.LoadProfile.Observed.ObservedRPS-rps) > 1e-9 {
				t.Fatalf("pre-injection load %+v", s.LoadProfile)
			}
			// whole-window evidence is not relaxed and stays complete
			if s.TelemetrySummary.Missing != 0 || s.TelemetrySummary.CollectionFailed != 0 {
				t.Fatalf("whole-window telemetry %+v", s.TelemetrySummary)
			}
			for _, r := range s.FitnessReasons {
				if r == DQLoadProfileNotQualified || r == DQTelemetrySignalMissing {
					t.Fatalf("DQ %v", s.FitnessReasons)
				}
			}
			if err := s.Validate(); err != nil {
				t.Fatal(err)
			}
			// observation: fault-created series are evaluated normally in a
			// post-injection segment when they have enough samples there.
			if c.faultStatus == "" {
				return
			}
			v, err := decodeArchivedBrainView(brain)
			if err != nil {
				t.Fatal(err)
			}
			var post []brainview.MetricSeries
			for _, m := range v.Metrics {
				if m.Name != "http_requests_total" || m.Status != c.faultStatus {
					continue
				}
				p := m
				p.Samples = nil
				for _, sm := range m.Samples {
					if !sm.At.Before(inj) {
						p.Samples = append(p.Samples, sm)
					}
				}
				post = append(post, p)
			}
			r, st := segmentRate(post)
			switch c.family {
			case "REDIS_SLOW":
				// one sample in the whole window: no rate, never zero
				if st != RateInsufficientSamples {
					t.Fatalf("single-sample timeout series: %v %s", r, st)
				}
			default:
				if st != RateObserved || r <= 0 {
					t.Fatalf("post-injection fault series: %v %s", r, st)
				}
			}
		})
	}
}
