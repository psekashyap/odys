package episodeharness

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault"
)

// stepClock is virtual time that advances exactly to every sleep target.
type stepClock struct{ now time.Time }

func (c *stepClock) Now() time.Time { return c.now }
func (c *stepClock) SleepUntil(ctx context.Context, t time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if t.After(c.now) {
		c.now = t
	}

	return nil
}

var phaseT0 = time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)

// scripted returns a criterion that answers the given sequence, then the
// last answer forever, and counts its evaluations.
func scripted(answers ...bool) (criterion, *int) {
	n := 0

	return func(context.Context, time.Time) (bool, bool, error) {
		i := n
		n++
		if i >= len(answers) {
			i = len(answers) - 1
		}

		return answers[i], false, nil
	}, &n
}

func await(t *testing.T, clock Clock, min, poll time.Duration, consecutive int, timeout time.Duration, c criterion) (PhaseRecord, bool, error) {
	t.Helper()
	rec := PhaseRecord{Phase: PhaseRecovery, Start: phaseT0}
	ok, err := awaitCriterion(context.Background(), clock, &rec, min, poll, consecutive, phaseT0.Add(timeout), c, StopRecoveryEstablished)

	return rec, ok, err
}

// Required tests 1 and 2: a phase closes as soon as minimum evidence and
// the consecutive stability criterion are both met, never before minimum
// evidence even when the criterion already holds.
func TestAdaptivePhaseClosesAfterMinimumStableEvidenceNotBefore(t *testing.T) {
	clock := &stepClock{now: phaseT0}
	check, n := scripted(true)
	rec, ok, err := await(t, clock, time.Minute, 10*time.Second, 2, 10*time.Minute, check)
	if err != nil || !ok || rec.StopReason != StopRecoveryEstablished {
		t.Fatalf("ok=%v err=%v rec=%+v", ok, err, rec)
	}
	// First evaluation at start+1m, second (the 2nd consecutive) at +70s.
	if want := phaseT0.Add(70 * time.Second); !rec.End.Equal(want) || *n != 2 {
		t.Fatalf("closed at %s after %d checks, want %s after 2", rec.End, *n, want)
	}
	if rec.End.Before(phaseT0.Add(time.Minute)) || rec.DurationNS != int64(70*time.Second) {
		t.Fatalf("closed before minimum evidence: %+v", rec)
	}
}

// Required tests 3 and 6: a criterion that never holds ends at the hard
// deadline, evaluated there, with a bounded number of evaluations.
func TestAdaptivePhaseHardTimeoutIsBounded(t *testing.T) {
	clock := &stepClock{now: phaseT0}
	check, n := scripted(false)
	rec, ok, err := await(t, clock, 30*time.Second, 10*time.Second, 1, 2*time.Minute, check)
	if err != nil || ok || rec.StopReason != StopPhaseTimeout {
		t.Fatalf("ok=%v err=%v rec=%+v", ok, err, rec)
	}
	if !rec.End.Equal(phaseT0.Add(2*time.Minute)) || *n != 10 {
		t.Fatalf("timeout at %s after %d checks, want %s after 10", rec.End, *n, phaseT0.Add(2*time.Minute))
	}

	// Minimum evidence beyond the deadline is clipped to it: one check.
	clock = &stepClock{now: phaseT0}
	check, n = scripted(false)
	if rec, _, _ := await(t, clock, time.Hour, 10*time.Second, 1, time.Minute, check); *n != 1 || !rec.End.Equal(phaseT0.Add(time.Minute)) {
		t.Fatalf("clipped phase: %d checks, end %s", *n, rec.End)
	}
}

// Required test 8: one clean sample cannot close a phase that needs
// consecutive evidence; a dirty sample resets the streak.
func TestAdaptivePhaseOneCleanSampleDoesNotClose(t *testing.T) {
	clock := &stepClock{now: phaseT0}
	check, n := scripted(true, false, true, true, false, true, true, true)
	rec, ok, err := await(t, clock, 0, 10*time.Second, 3, 10*time.Minute, check)
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if *n != 8 || rec.Consecutive != 3 || !rec.End.Equal(phaseT0.Add(70*time.Second)) {
		t.Fatalf("closed after %d checks (streak %d) at %s, want the 8th check at +70s", *n, rec.Consecutive, rec.End)
	}
}

// blockingClock never advances: only cancellation ends a sleep.
type blockingClock struct{}

func (blockingClock) Now() time.Time { return phaseT0 }
func (blockingClock) SleepUntil(ctx context.Context, t time.Time) error {
	if !t.After(phaseT0) {
		return ctx.Err()
	}
	<-ctx.Done()

	return ctx.Err()
}

// Required test 10: cancellation interrupts an adaptive wait promptly
// rather than holding until its (here one-hour) timeout.
func TestAdaptivePhaseCancellationIsPrompt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan PhaseRecord, 1)
	go func() {
		rec := PhaseRecord{Phase: PhaseEffect, Start: phaseT0}
		check, _ := scripted(false)
		_, _ = awaitCriterion(ctx, blockingClock{}, &rec, 0, time.Minute, 1, phaseT0.Add(time.Hour), check, StopEffectEstablished)
		done <- rec
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case rec := <-done:
		if rec.StopReason != StopCancelled {
			t.Fatalf("stop reason %s want %s", rec.StopReason, StopCancelled)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation did not interrupt the adaptive wait")
	}
}

// A criterion error ends the phase with EVIDENCE_INCOMPLETE.
func TestAdaptivePhaseCriterionErrorFailsClosed(t *testing.T) {
	clock := &stepClock{now: phaseT0}
	boom := errors.New("boom")
	rec, ok, err := await(t, clock, 0, time.Second, 1, time.Minute, func(context.Context, time.Time) (bool, bool, error) {
		return false, false, boom
	})
	if ok || !errors.Is(err, boom) || rec.StopReason != StopEvidenceIncomplete {
		t.Fatalf("ok=%v err=%v rec=%+v", ok, err, rec)
	}
}

// Required test 5: evidence that is not of the asked kind, or that
// describes another window (a qualification probe, the actuator's own
// Drive traffic, a stale read), is not natural-workload evidence and
// cannot close a phase.
func TestAdaptivePhaseRequiresNaturalWorkloadEvidence(t *testing.T) {
	w := fault.ObservationWindow{Start: phaseT0, End: phaseT0.Add(time.Minute)}
	if !naturalEvidence(fault.Evidence{Kind: fault.EvidenceEffect, Window: w}, fault.EvidenceEffect, w) {
		t.Fatal("matching evidence rejected")
	}
	probe := fault.ObservationWindow{Start: phaseT0.Add(-10 * time.Minute), End: phaseT0.Add(-9 * time.Minute)}
	for name, ev := range map[string]fault.Evidence{
		"probe window":   {Kind: fault.EvidenceEffect, Window: probe},
		"partial window": {Kind: fault.EvidenceEffect, Window: fault.ObservationWindow{Start: w.Start, End: w.End.Add(-time.Second)}},
		"wrong kind":     {Kind: fault.EvidenceRecovery, Window: w},
		"no window":      {Kind: fault.EvidenceActuation},
	} {
		if naturalEvidence(ev, fault.EvidenceEffect, w) {
			t.Errorf("%s accepted as natural-workload evidence", name)
		}
	}
}

// Required test 14 (policy half): the policy identity is deterministic and
// moves with any threshold, so a manifest names exactly the contract used.
func TestPhasePolicyDigestIsDeterministic(t *testing.T) {
	a, b := DefaultPhasePolicy, DefaultPhasePolicy
	if a.Digest() != b.Digest() || len(a.Digest()) != 64 {
		t.Fatal("equal policies have different digests")
	}
	b.RecoveryConsecutive++
	if a.Digest() == b.Digest() {
		t.Fatal("a threshold change did not change the policy digest")
	}
	if err := DefaultPhasePolicy.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := DefaultPhasePolicy
	bad.EffectPoll = 0
	if bad.Validate() == nil {
		t.Fatal("a policy with no poll interval was accepted")
	}
}
