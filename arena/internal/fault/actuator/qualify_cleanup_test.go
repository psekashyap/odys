package actuator

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// DB5-005 / T5 / T6. A qualification run that fails, or is cancelled, after
// its mutation landed must still remove it. V6 returned at the first failed
// step, so a failed provider qualification left an intervention active for
// its whole TTL, and a SIGTERM left a bad image on the workload
// indefinitely.

// cleanupStep returns the cleanup step of a report, if it ran.
func cleanupStep(rep QualificationReport) (Step, bool) {
	for _, s := range rep.Steps {
		if s.Name == StepCleanupRecover {
			return s, true
		}
	}

	return Step{}, false
}

func mutationsPresent(t *testing.T, env QualificationEnv) int {
	t.Helper()
	fake, ok := env.Resolver.(*provider.Fake)
	if !ok {
		t.Fatalf("test environment resolver is %T", env.Resolver)
	}
	c := fake.Counters(env.Ref)

	return c.Created - c.Reverted
}

// v7Env is the fake-world qualification environment of F6.
func v7Env(t *testing.T) QualificationEnv {
	t.Helper()

	return fakeQualEnv(t, regF6(), true)
}

func TestV7FailureAfterInjectRemovesTheMutation(t *testing.T) {
	for name, breakIt := range map[string]func(*QualificationEnv){
		"effect observation fails": func(env *QualificationEnv) {
			env.Traffic = func(_ context.Context, phase Phase) error {
				if phase == PhaseFaulted {
					return errors.New("traffic driver failed")
				}

				return nil
			}
		},
		"recovery stabilization fails": func(env *QualificationEnv) {
			env.StabilizeRecovery = func(context.Context, provider.MutationKey) (Diagnostic, error) {
				return Diagnostic{Phase: PhaseDataplaneStabilization}, errors.New("dataplane did not stabilize")
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			env := v7Env(t)
			breakIt(&env)

			rep, err := QualifyF6(context.Background(), env)
			if err == nil || rep.Passed {
				t.Fatal("a broken run passed")
			}
			step, ran := cleanupStep(rep)
			if !ran {
				t.Fatalf("no cleanup after a failure with the mutation in place: %+v", rep.Steps)
			}
			if step.Status != "OK" {
				t.Fatalf("cleanup status %q", step.Status)
			}
			if n := mutationsPresent(t, env); n != 0 {
				t.Fatalf("%d mutation(s) left on the target", n)
			}
		})
	}
}

func TestV7CancellationAfterInjectStillRemovesTheMutation(t *testing.T) {
	for name, tc := range map[string]struct {
		at Phase
		// wantCleanup is false once the run's own Recover has already
		// removed the mutation: there is then nothing left to clean up.
		wantCleanup bool
	}{
		"cancelled during effect observation":   {at: PhaseFaulted, wantCleanup: true},
		"cancelled during recovery observation": {at: PhaseRecovered},
	} {
		t.Run(name, func(t *testing.T) {
			at := tc.at
			env := v7Env(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			inner := env.Traffic
			env.Traffic = func(c context.Context, phase Phase) error {
				if phase == at {
					// The operator interrupts the run mid-observation.
					cancel()

					return c.Err()
				}

				return inner(c, phase)
			}

			rep, err := QualifyF6(ctx, env)
			if err == nil || rep.Passed {
				t.Fatal("a cancelled run passed")
			}
			if _, ran := cleanupStep(rep); ran != tc.wantCleanup {
				t.Fatalf("cleanup ran=%v want %v: %+v", ran, tc.wantCleanup, rep.Steps)
			}
			// The cleanup context is detached from the cancelled one, so
			// the mutation is actually gone.
			if n := mutationsPresent(t, env); n != 0 {
				t.Fatalf("%d mutation(s) left after cancellation", n)
			}
		})
	}
}

// TestV7CleanupFailureIsReportedBesideTheOriginalFailure: a cleanup that
// cannot remove the mutation never hides the failure that caused it, and
// never passes.
func TestV7CleanupFailureIsReportedBesideTheOriginalFailure(t *testing.T) {
	env := v7Env(t)
	env.StabilizeRecovery = func(context.Context, provider.MutationKey) (Diagnostic, error) {
		fake, _ := env.Resolver.(*provider.Fake)
		// The target becomes unreachable exactly when the run fails, so the
		// cleanup cannot remove anything either.
		fake.SetReachable(env.Ref, false)

		return Diagnostic{Phase: PhaseDataplaneStabilization}, errors.New("dataplane did not stabilize")
	}

	rep, err := QualifyF6(context.Background(), env)
	if err == nil || rep.Passed {
		t.Fatal("a broken run passed")
	}
	if !strings.Contains(err.Error(), "dataplane did not stabilize") {
		t.Fatalf("the original failure was lost: %v", err)
	}
	if !strings.Contains(err.Error(), "cleanup") {
		t.Fatalf("the cleanup failure was hidden: %v", err)
	}
	step, ran := cleanupStep(rep)
	if !ran || step.Status != "FAILED" {
		t.Fatalf("cleanup step %+v, want a reported failure", step)
	}
}

// TestV7SuccessfulRunDoesNotRunCleanupTwice: a run whose own Recover
// succeeded has nothing left to clean up.
func TestV7SuccessfulRunDoesNotRunCleanupTwice(t *testing.T) {
	env := v7Env(t)

	rep, err := QualifyF6(context.Background(), env)
	if err != nil || !rep.Passed {
		t.Fatalf("healthy qualification failed: %v (%+v)", err, rep.Steps)
	}
	if _, ran := cleanupStep(rep); ran {
		t.Fatalf("a successful run ran the failure cleanup: %+v", rep.Steps)
	}
	if got, _, _ := lastStatuses(rep); got != string(episode.RecoveryRecovered) {
		t.Fatalf("recovery outcome %q", got)
	}
}

func lastStatuses(rep QualificationReport) (string, string, string) {
	var verify, recover, effect string
	for _, s := range rep.Steps {
		switch s.Name {
		case StepVerifyRecovery:
			verify = s.Status
		case StepRecover:
			recover = s.Status
		case StepObserveEffect:
			effect = s.Status
		}
	}

	return verify, recover, effect
}
