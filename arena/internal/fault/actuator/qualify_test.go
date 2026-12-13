package actuator

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault"
)

type qualRun func(context.Context, QualificationEnv) (QualificationReport, error)

var harnesses = map[string]qualRun{
	ActuatorPodCrash:       QualifyF1,
	ActuatorServiceLatency: QualifyF2,
	ActuatorErrorRate:      QualifyF3,
	ActuatorPostgresLock:   QualifyF4,
	ActuatorRedisLatency:   QualifyF5,
	ActuatorBadDeploy:      QualifyF6,
}

func fakeQualEnv(t *testing.T, r Registration, register bool) QualificationEnv {
	t.Helper()

	w := newFakeHandle(t, r)
	reg := fault.NewRegistry()
	if register {
		if err := RegisterAll(reg, Env{Resolver: w.f, Now: w.now}); err != nil {
			t.Fatal(err)
		}
	}

	return QualificationEnv{
		Registry: reg, Resolver: w.f, Ref: w.h.Ref(), Now: w.now,
		Traffic: func(_ context.Context, _ Phase) error {
			w.f.Exercise(w.h.Ref(), 5)
			w.clock.add(time.Second)

			return nil
		},
	}
}

// TestExactIDHarnessPerActuator runs each harness against the fake world.
// This proves the harness only; it is not live qualification.
func TestExactIDHarnessPerActuator(t *testing.T) {
	for _, r := range Registrations() {
		r := r
		t.Run(r.Definition.ID, func(t *testing.T) {
			run, ok := harnesses[r.Definition.ID]
			if !ok {
				t.Fatal("no exact-ID harness")
			}
			rep, err := run(context.Background(), fakeQualEnv(t, r, true))
			if err != nil || !rep.Passed {
				t.Fatalf("harness: %v %+v", err, rep)
			}

			got := []string{}
			for _, s := range rep.Steps {
				got = append(got, s.Name)
			}
			want := []string{StepPrepare, StepInject, StepObserveActuation, StepObserveEffect, StepRecover, StepVerifyRecovery}
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Errorf("steps %v, want %v", got, want)
			}
		})
	}
	if len(harnesses) != 6 {
		t.Fatalf("%d harnesses, want 6", len(harnesses))
	}
}

// TestHarnessDoesNotBypassGating: an unregistered actuator cannot be run, and
// a harness never resolves any ID but its own.
func TestHarnessDoesNotBypassGating(t *testing.T) {
	for _, r := range Registrations() {
		_, err := harnesses[r.Definition.ID](context.Background(), fakeQualEnv(t, r, false))
		if err == nil {
			t.Errorf("%s: ran without registry registration", r.Definition.ID)
		}
	}

	if _, err := Qualify(context.Background(), "F-KAFKA-CONSUMER-SLOWDOWN", fakeQualEnv(t, Registrations()[0], true)); err == nil {
		t.Error("harness accepted an ID outside F1-F6")
	}
}

// TestHarnessFailsWhenEffectAbsent: the harness must not pass on actuation alone.
func TestHarnessFailsWhenEffectAbsent(t *testing.T) {
	r := Registrations()[0]
	env := fakeQualEnv(t, r, true)
	env.Traffic = func(context.Context, Phase) error { return nil } // no time passes, no traffic
	if _, err := QualifyF1(context.Background(), env); err == nil {
		t.Fatal("harness passed without an observation window")
	}
}

// TestNoPlaceholderLiveSkips: the live entry points must skip only on missing
// operator configuration, never because wiring is missing.
func TestNoPlaceholderLiveSkips(t *testing.T) {
	b, err := os.ReadFile("qualify_live_test.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, banned := range []string{"not wired", "TODO", "placeholder", "Gate A wiring"} {
		if strings.Contains(s, banned) {
			t.Errorf("live entry points contain %q", banned)
		}
	}
	if !strings.Contains(s, "live.NewResolverFromEnv") || !strings.Contains(s, "live.RunQualification") || !strings.Contains(s, "live.ErrNotConfigured") {
		t.Error("live entry points must use the real resolver and skip only on ErrNotConfigured")
	}
	if strings.Count(s, "t.Skip") != 1 {
		t.Error("exactly one skip (missing configuration) is allowed")
	}
	for _, f := range []string{"F1", "F2", "F3", "F4", "F5", "F6"} {
		if !strings.Contains(s, "TestLiveQualify"+f) {
			t.Errorf("missing live entry point %s", f)
		}
	}
}
