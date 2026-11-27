package actuator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// CP9 F6 recovery stabilization, harness side. The harness owns the order
// Recover -> StabilizeRecovery -> formal window -> VerifyRecovery and the
// fact that stabilization is neither a retry nor a recovery verdict. What
// "stabilized" means for a live image swap is owned and tested in the live
// package.

// recoveredDegradation wraps the fake provider so that operations inside the
// formal recovery window can be reported as affected even though the
// mutation is cleared: the fake alone can only express a clean recovery.
type recoveredDegradation struct {
	provider.Resolver
	affectedAfter time.Time // ops at or after this instant count as affected
	set           bool
}

func (r *recoveredDegradation) Resolve(ctx context.Context, ref provider.Ref) (provider.Handle, error) {
	h, err := r.Resolver.Resolve(ctx, ref)
	if err != nil {
		return nil, err
	}

	return degradingHandle{Handle: h, r: r}, nil
}

type degradingHandle struct {
	provider.Handle
	r *recoveredDegradation
}

func (h degradingHandle) Sample(ctx context.Context, key provider.MutationKey, from, to time.Time) (provider.Sample, error) {
	s, err := h.Handle.Sample(ctx, key, from, to)
	if err == nil && h.r.set && !from.Before(h.r.affectedAfter) {
		s.Affected++
	}

	return s, err
}

// f6Env is the fake F6 environment with an event log of the phases.
func f6Env(t *testing.T) (QualificationEnv, fakeWorld, *[]string) {
	t.Helper()

	r := regF6()
	w := newFakeHandle(t, r)
	reg := fault.NewRegistry()
	if err := RegisterAll(reg, Env{Resolver: w.f, Now: w.now}); err != nil {
		t.Fatal(err)
	}
	var events []string

	env := QualificationEnv{
		Registry: reg, Resolver: w.f, Ref: w.h.Ref(), Now: w.now,
		Traffic: func(_ context.Context, p Phase) error {
			events = append(events, "traffic:"+string(p))
			w.f.Exercise(w.h.Ref(), 5)
			w.clock.add(time.Second)

			return nil
		},
	}

	return env, w, &events
}

func stepNames(rep QualificationReport) string {
	var out []string
	for _, s := range rep.Steps {
		out = append(out, s.Name+"="+s.Status)
	}

	return strings.Join(out, ",")
}

// Stabilization runs exactly once, after Recover (the mutation is already
// cleared when it starts), before the formal window, and with the fault's own
// key. A passing run still carries exactly the six contract steps, so the
// receipt trail is unchanged.
func TestD5CP9F6StabilizationRunsOnceBetweenRecoverAndFormalWindow(t *testing.T) {
	env, w, events := f6Env(t)
	calls := 0
	env.StabilizeRecovery = func(ctx context.Context, key provider.MutationKey) (Diagnostic, error) {
		calls++
		*events = append(*events, "stabilize")
		if key != fault.IdempotencyKeyFor("ep-qualify", ActuatorBadDeploy) {
			t.Errorf("stabilization got key %q", key)
		}
		in, err := w.h.Inspect(ctx, key)
		if err != nil || in.Presence != provider.Absent || in.Cause != provider.ClearedByRevert {
			t.Errorf("stabilization started before recovery reconciled: %+v %v", in, err)
		}
		d := Diagnostic{Phase: PhaseDataplaneStabilization}
		d.Add("outcome", "STABILIZED")

		return d, nil
	}

	rep, err := QualifyF6(context.Background(), env)
	if err != nil || !rep.Passed {
		t.Fatalf("qualify: %v %s", err, stepNames(rep))
	}
	if calls != 1 {
		t.Fatalf("stabilization ran %d times, want exactly once", calls)
	}
	if got := strings.Join(*events, ","); got != "traffic:FAULTED,stabilize,traffic:RECOVERED" {
		t.Fatalf("phase order %s", got)
	}
	want := "prepare=OK,inject=APPLIED,observe_actuation=APPLIED,observe_effect=OBSERVED,recover=OK,verify_recovery=RECOVERED"
	if got := stepNames(rep); got != want {
		t.Fatalf("steps %s, want %s", got, want)
	}
	att, ok := rep.Attestation()
	if !ok || len(att.Steps()) != 6 {
		t.Fatalf("attestation must carry exactly the six contract steps: %v %d", ok, len(att.Steps()))
	}
	if len(rep.Diagnostics) != 1 || rep.Diagnostics[0].Phase != PhaseDataplaneStabilization {
		t.Fatalf("diagnostics %+v", rep.Diagnostics)
	}
}

// A stabilization failure fails the single attempt closed: no formal window,
// no VerifyRecovery, no attestation, no second attempt, and the diagnostic is
// both on the report and in the error.
func TestD5CP9F6StabilizationFailureFailsClosedWithoutRetry(t *testing.T) {
	env, _, events := f6Env(t)
	calls := 0
	env.StabilizeRecovery = func(context.Context, provider.MutationKey) (Diagnostic, error) {
		calls++
		d := Diagnostic{Phase: PhaseDataplaneStabilization}
		d.Add("outcome", "TIMEOUT")
		d.Add("probes_degraded", 120)

		return d, errors.New("dataplane did not stabilize within 30s")
	}

	rep, err := QualifyF6(context.Background(), env)
	if err == nil || rep.Passed {
		t.Fatal("qualification passed although the dataplane never stabilized")
	}
	if calls != 1 {
		t.Fatalf("stabilization ran %d times: the qualification must not retry", calls)
	}
	if !strings.Contains(err.Error(), "step recover") || !strings.Contains(err.Error(), "probes_degraded=120") {
		t.Fatalf("error lacks step or diagnostics: %v", err)
	}
	// The run failed with its mutation in place, so it removes it and says
	// so as its last step (DB5-005).
	want := "prepare=OK,inject=APPLIED,observe_actuation=APPLIED,observe_effect=OBSERVED,recover=" +
		StatusDataplaneNotStabilized + "," + StepCleanupRecover + "=OK"
	if got := stepNames(rep); got != want {
		t.Fatalf("steps %s, want %s", got, want)
	}
	if got := strings.Join(*events, ","); got != "traffic:FAULTED" {
		t.Fatalf("the formal window opened after a failed stabilization: %s", got)
	}
	if _, ok := rep.Attestation(); ok {
		t.Fatal("a failed run carries an attestation")
	}
	if len(rep.Diagnostics) != 1 || !strings.Contains(rep.Diagnostics[0].String(), "outcome=TIMEOUT") {
		t.Fatalf("diagnostics %+v", rep.Diagnostics)
	}
}

// Stabilization success is not recovery: degradation inside the formal
// window still fails VerifyRecovery, and the failure carries the formal
// diagnostics.
func TestD5CP9F6StabilizationSuccessIsNotRecovery(t *testing.T) {
	env, w, _ := f6Env(t)
	deg := &recoveredDegradation{Resolver: w.f}
	env.Resolver = deg
	reg := fault.NewRegistry()
	if err := RegisterAll(reg, Env{Resolver: deg, Now: w.now}); err != nil {
		t.Fatal(err)
	}
	env.Registry = reg
	env.StabilizeRecovery = func(context.Context, provider.MutationKey) (Diagnostic, error) {
		deg.affectedAfter, deg.set = w.now(), true // everything after this is the formal window

		return Diagnostic{Phase: PhaseDataplaneStabilization}, nil
	}
	described := false
	env.DescribeRecoveryWindow = func(_ context.Context, _ provider.MutationKey, win fault.ObservationWindow) Diagnostic {
		described = true
		d := Diagnostic{Phase: "ignored"}
		d.Add("probes_degraded", 1)

		return d
	}

	rep, err := QualifyF6(context.Background(), env)
	if err == nil || rep.Passed {
		t.Fatal("degradation inside the formal recovery window was accepted")
	}
	last := rep.Steps[len(rep.Steps)-1]
	if last.Name != StepVerifyRecovery || last.Status != string(episode.RecoveryNotObserved) {
		t.Fatalf("last step %+v", last)
	}
	if !described || len(rep.Diagnostics) != 2 {
		t.Fatalf("formal failure not described: %+v", rep.Diagnostics)
	}
	fd := rep.Diagnostics[1].String()
	for _, want := range []string{PhaseFormalRecovery + " ", "probes_degraded=1", "window_ms=", "verdict_mutation_present=0", "verdict_exercised_ops=5", "verdict_bad_image_ops=1"} {
		if !strings.Contains(fd, want) {
			t.Errorf("formal diagnostic %q lacks %q", fd, want)
		}
	}
	if !strings.Contains(err.Error(), "verdict_bad_image_ops=1") {
		t.Errorf("error lacks formal diagnostics: %v", err)
	}
}

// The formal window still needs at least one real operation: a stabilized
// dataplane with no formal traffic is not a recovery.
func TestD5CP9F6FormalRecoveryStillRequiresAProbe(t *testing.T) {
	env, w, _ := f6Env(t)
	env.StabilizeRecovery = func(context.Context, provider.MutationKey) (Diagnostic, error) {
		return Diagnostic{Phase: PhaseDataplaneStabilization}, nil
	}
	env.Traffic = func(_ context.Context, p Phase) error {
		if p == PhaseFaulted {
			w.f.Exercise(w.h.Ref(), 5)
		}
		w.clock.add(time.Second) // a window, but no formal operations

		return nil
	}

	rep, err := QualifyF6(context.Background(), env)
	if err == nil || rep.Passed {
		t.Fatal("recovery accepted with zero formal operations")
	}
	if !strings.Contains(err.Error(), "verdict_exercised_ops=0") {
		t.Fatalf("error %v", err)
	}
}

// Parent cancellation during stabilization ends the run with the
// cancellation, before any formal window.
func TestD5CP9F6StabilizationHonoursParentCancellation(t *testing.T) {
	env, _, events := f6Env(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.StabilizeRecovery = func(sctx context.Context, _ provider.MutationKey) (Diagnostic, error) {
		cancel()

		return Diagnostic{Phase: PhaseDataplaneStabilization}, sctx.Err()
	}

	rep, err := QualifyF6(ctx, env)
	if !errors.Is(err, context.Canceled) && !strings.Contains(err.Error(), context.Canceled.Error()) {
		t.Fatalf("err %v", err)
	}
	if rep.Passed || strings.Join(*events, ",") != "traffic:FAULTED" {
		t.Fatalf("run continued after cancellation: %v %v", rep.Passed, *events)
	}
}

// Without the hook the sequence is exactly the pre-existing one (F1-F5): no
// diagnostics on success, identical steps.
func TestD5CP9F6NoHookLeavesSequenceUnchanged(t *testing.T) {
	for _, r := range Registrations() {
		rep, err := harnesses[r.Definition.ID](context.Background(), fakeQualEnv(t, r, true))
		if err != nil || !rep.Passed {
			t.Fatalf("%s: %v", r.Definition.ID, err)
		}
		if len(rep.Diagnostics) != 0 {
			t.Fatalf("%s: diagnostics without a hook: %+v", r.Definition.ID, rep.Diagnostics)
		}
	}
}
