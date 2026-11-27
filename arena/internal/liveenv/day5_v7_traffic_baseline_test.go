package liveenv

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/liveworld"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
)

// DB5-003 / DB5-009 / DB5-013.
//
// Traffic: the plan's rate is what the episode REQUESTS; the world's own
// async capacity may deliver less, and that is a legitimate episode rather
// than an ineligible world. What is refused is a world that was deployed for
// a different plan, an arrival shape the plan does not describe, or a rate
// outside the policy's own output.
//
// Baseline: the baseline is admitted against the scenario's required
// telemetry policy and against the world actually serving the traffic, so a
// dead plane or a world that is not carrying its load ends the episode at
// the baseline instead of sixteen minutes later.

func v7Session(t *testing.T) *fakeSession {
	t.Helper()
	s := healthySession()
	s.planned = 10
	s.rps = 10
	s.profile = liveworld.EpisodeTrafficSteadyProfile
	// Window-aware collectors: the planes answer for whatever window they
	// are asked about, which is what a baseline capture needs.
	s.now = fastClock{}.Now

	return s
}

// v7BaselineEnv is an environment whose warm interval is a real baseline
// window, so the collected planes can cover it.
func v7BaselineEnv(t *testing.T, s *fakeSession) *Environment {
	t.Helper()
	env, err := New(Options{
		Session: s, Resolver: stubResolver{}, Clock: fastClock{},
		Warm: 2 * time.Minute, MetricStep: 15 * time.Second,
	})
	if err != nil {
		t.Fatalf("new environment: %v", err)
	}

	return env
}

func TestV7EpisodeTrafficEligibility(t *testing.T) {
	t.Parallel()

	normal := trafficprofile.Profile{Kind: trafficprofile.Normal, BaseRPS: 10}

	for name, tc := range map[string]struct {
		planned int
		rps     int
		profile string
		plan    trafficprofile.Profile
		ok      bool
	}{
		"planned rate delivered in full": {
			planned: 10, rps: 10, profile: liveworld.EpisodeTrafficSteadyProfile, plan: normal, ok: true,
		},
		"capacity-limited world is eligible": {
			// The DB5-003 case: a Kafka or RabbitMQ world whose serialized
			// consumer sustains one request per second.
			planned: 10, rps: 1, profile: liveworld.EpisodeTrafficSteadyProfile, plan: normal, ok: true,
		},
		"low-rate plan": {
			planned: 2, rps: 2, profile: liveworld.EpisodeTrafficSteadyProfile,
			plan: trafficprofile.Profile{Kind: trafficprofile.Low, BaseRPS: 2}, ok: true,
		},
		"world deployed for another plan": {
			planned: 25, rps: 25, profile: liveworld.EpisodeTrafficSteadyProfile, plan: normal,
		},
		"world runs a shape the plan does not describe": {
			// The audit's world: plan says steady 10, generator runs a ramp.
			planned: 10, rps: 10, profile: "ramp", plan: normal,
		},
		"world drives more than the plan asked for": {
			planned: 10, rps: 17, profile: liveworld.EpisodeTrafficSteadyProfile, plan: normal,
		},
		"generator below its floor": {
			planned: 10, rps: 0, profile: liveworld.EpisodeTrafficSteadyProfile, plan: normal,
		},
		"shaped plan has no live realization": {
			planned: 10, rps: 10, profile: liveworld.EpisodeTrafficSteadyProfile,
			plan: trafficprofile.Profile{
				Kind: trafficprofile.Burst, BaseRPS: 10, PeakRPS: 80,
				BurstDuration: 5 * time.Second, BurstPeriod: 30 * time.Second,
			},
		},
		"fractional plan rate": {
			planned: 10, rps: 10, profile: liveworld.EpisodeTrafficSteadyProfile,
			plan: trafficprofile.Profile{Kind: trafficprofile.Normal, BaseRPS: 10.5},
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := healthySession()
			s.planned, s.rps, s.profile = tc.planned, tc.rps, tc.profile
			env := newEnv(t, s)

			err := env.Warm(context.Background(), tc.plan)
			if tc.ok && err != nil {
				t.Fatalf("eligible world refused: %v", err)
			}
			if !tc.ok && !errors.Is(err, ErrTrafficUnrealizable) {
				t.Fatalf("err=%v want ErrTrafficUnrealizable", err)
			}
		})
	}
}

func TestV7TrafficRealizationIsReportedSeparately(t *testing.T) {
	t.Parallel()

	s := v7Session(t)
	s.rps = 3
	env := v7BaselineEnv(t, s)

	if err := env.CaptureBaseline(context.Background(), episodeharness.GateBTelemetry()); err != nil {
		t.Fatalf("baseline: %v", err)
	}
	got := env.Traffic()
	if got.PlannedRPS != 10 || got.EffectiveRPS != 3 {
		t.Fatalf("planned=%d effective=%d, want 10/3", got.PlannedRPS, got.EffectiveRPS)
	}
	// The world's own counters, not the configured rate: the three must be
	// reported apart, so nothing can claim the plan's rate was delivered.
	if got.ObservedBaselineRPS < 2.5 || got.ObservedBaselineRPS > 3.5 {
		t.Fatalf("observed=%v, want the world's own ~3 rps", got.ObservedBaselineRPS)
	}
}

func TestV7BaselineRefusesADeadRequiredPlane(t *testing.T) {
	t.Parallel()

	for name, mutate := range map[string]func(*fakeSession){
		"metrics unreadable": func(s *fakeSession) { s.telemetryErr = errors.New("prometheus down") },
		"metrics empty":      func(s *fakeSession) { s.metricsEmpty = true },
		"traces unreadable":  func(s *fakeSession) { s.traceErr = errors.New("sink unreachable") },
		"kubernetes unreadable": func(s *fakeSession) {
			s.kubeErr = errors.New("kubectl failed")
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := v7Session(t)
			mutate(s)
			env := v7BaselineEnv(t, s)

			err := env.CaptureBaseline(context.Background(), episodeharness.GateBTelemetry())
			if err == nil {
				t.Fatal("a baseline with a dead required plane was admitted")
			}
			if !errors.Is(err, ErrEnvironment) {
				t.Fatalf("err=%v want an environment failure", err)
			}
			if !errors.Is(err, ErrBaselineAdmission) && !strings.Contains(err.Error(), "baseline capture") {
				t.Fatalf("err=%v does not report a baseline admission failure", err)
			}
		})
	}
}

// TestV7BaselineAdmitsWhenTheOptionalPlaneIsTheDeadOne keeps the policy's
// own semantics: only REQUIRED planes gate the baseline.
func TestV7BaselineAdmitsWhenTheOptionalPlaneIsTheDeadOne(t *testing.T) {
	t.Parallel()

	s := v7Session(t)
	s.traceErr = errors.New("sink unreachable")
	env := v7BaselineEnv(t, s)

	policy := episodeharness.TelemetryPolicy{
		Required:       []episodeharness.Plane{episodeharness.PlaneMetrics},
		EdgeTolerance:  time.Minute,
		SnapshotMaxAge: 2 * time.Minute,
	}
	if err := env.CaptureBaseline(context.Background(), policy); err != nil {
		t.Fatalf("a dead OPTIONAL plane failed the baseline: %v", err)
	}
}

// TestV7BaselineRefusesAWorldThatIsNotCarryingItsTraffic is the DB5-009 half
// of baseline admission: the generator is open-loop, so a world serving far
// less than it is offered is already degraded before any fault, and an
// incident measured against that baseline is not interpretable.
func TestV7BaselineRefusesAWorldThatIsNotCarryingItsTraffic(t *testing.T) {
	t.Parallel()

	s := v7Session(t)
	// The world's counters describe 1 rps while the generator drives 10.
	s.observedRPS = 1
	env := v7BaselineEnv(t, s)

	err := env.CaptureBaseline(context.Background(), episodeharness.GateBTelemetry())
	if !errors.Is(err, ErrBaselineAdmission) {
		t.Fatalf("err=%v want ErrBaselineAdmission", err)
	}
	if !strings.Contains(err.Error(), "rps") {
		t.Fatalf("err=%v does not report the rates", err)
	}
}

func TestV7BaselineAndFinalCapturesUseDistinctPhases(t *testing.T) {
	t.Parallel()

	s := v7Session(t)
	env := v7BaselineEnv(t, s)

	if err := env.CaptureBaseline(context.Background(), episodeharness.GateBTelemetry()); err != nil {
		t.Fatalf("baseline: %v", err)
	}
	if _, err := env.Collect(context.Background(), window()); err != nil {
		t.Fatalf("collect: %v", err)
	}
	want := []liveworld.EpisodeCapturePhase{liveworld.EpisodeCaptureBaseline, liveworld.EpisodeCaptureFinal}
	if len(s.telemetryPhases) != 2 || s.telemetryPhases[0] != want[0] || s.telemetryPhases[1] != want[1] {
		t.Fatalf("capture phases=%v want %v", s.telemetryPhases, want)
	}
}
