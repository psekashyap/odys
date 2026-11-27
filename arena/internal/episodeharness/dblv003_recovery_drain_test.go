package episodeharness_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
)

// drainAfter reports not drained for the first n checks, then drained.
type drainAfter struct {
	mu        sync.Mutex
	n, calls  int
	baselines []time.Time
	err       error
}

func (d *drainAfter) check(_ context.Context, start, end, _ time.Time) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls++
	d.baselines = append(d.baselines, start, end)
	if d.err != nil {
		return false, d.err
	}

	return d.calls > d.n, nil
}

// drainScale slows the virtual clock for the drain tests. awaitCriterion
// schedules each poll from the previous check, so real stalls accumulate;
// with n=2 undrained checks the third drained check lands on E2's 60 s
// RecoveryObservation deadline by design, leaving 10 s of virtual slack
// (40 ms real at ×250; 1/20 failures under CPU load, D9-004). ×50 keeps the
// same virtual schedule with 200 ms of real slack.
const drainScale = 50

func runWithDrain(t *testing.T, d *drainAfter, id string, expectRecovered bool) episodeharness.Result {
	t.Helper()
	r := newRigAtScale(t, drainScale, f2)
	sc := e2(t, f2)
	runner := r.runner()
	runner.Drain = d.check
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := runner.Run(ctx, sc, episodeharness.RunInput{EpisodeID: id, EpisodeSeed: episodeSeed})
	if expectRecovered {
		archived(t, r, sc, res, err)
	} else if err != nil || !res.Finalized() {
		// Not recovered is a recorded scientific outcome, not a crash: the
		// run still finalizes, and Verify reports the unexpected finding.
		t.Fatalf("err=%v finalized=%v", err, res.Finalized())
	}
	if len(res.Phases.Faults) != 1 || res.Phases.Faults[0].Recovery == nil {
		t.Fatalf("fault phases %+v", res.Phases.Faults)
	}

	return res
}

// DBLV-003: the target recovering is not world recovery. While the drain
// check says the world still holds a backlog, recovery does not close; it
// closes RECOVERED only after the drain holds for the consecutive checks,
// and the drain is judged against the run's own baseline phase.
func TestDBLV003RecoveryWaitsForBacklogDrain(t *testing.T) {
	d := &drainAfter{n: 2}
	res := runWithDrain(t, d, "ep-dblv003-drains", true)
	rec := res.Phases.Faults[0].Recovery
	checkPhase(t, "recovery", rec, episodeharness.StopRecoveryEstablished)
	if rec.Criterion != string(episode.RecoveryRecovered) {
		t.Fatalf("criterion %s", rec.Criterion)
	}
	policy := episodeharness.DefaultPhasePolicy
	if d.calls < d.n+policy.RecoveryConsecutive {
		t.Fatalf("drain checked %d times; recovery closed before %d drained checks", d.calls, policy.RecoveryConsecutive)
	}
	if rec.Samples < d.n+policy.RecoveryConsecutive {
		t.Fatalf("recovery closed after %d samples with %d undrained", rec.Samples, d.n)
	}
	b := res.Phases.Baseline
	for i := 0; i < len(d.baselines); i += 2 {
		if !d.baselines[i].Equal(b.Start) || !d.baselines[i+1].Equal(b.End) {
			t.Fatalf("drain judged against %s..%s, not the baseline phase %s..%s", d.baselines[i], d.baselines[i+1], b.Start, b.End)
		}
	}
}

// DBLV-003: a world that never drains (DIAG-02: ~6600 queued when Gate-B
// said RECOVERED) is never RECOVERED; the phase times out and keeps the
// RECOVERY_NOT_OBSERVED semantics.
func TestDBLV003UndrainedBacklogIsNeverRecovered(t *testing.T) {
	res := runWithDrain(t, &drainAfter{n: 1 << 30}, "ep-dblv003-backlog", false)
	rec := res.Phases.Faults[0].Recovery
	checkPhase(t, "recovery", rec, episodeharness.StopPhaseTimeout)
	if rec.Criterion != string(episode.RecoveryNotObserved) {
		t.Fatalf("criterion %s, want %s", rec.Criterion, episode.RecoveryNotObserved)
	}
}

// DBLV-003: a drain check that cannot decide fails closed.
func TestDBLV003DrainErrorIsNotDrained(t *testing.T) {
	res := runWithDrain(t, &drainAfter{err: errors.New("prometheus unreachable")}, "ep-dblv003-error", false)
	rec := res.Phases.Faults[0].Recovery
	if rec.StopReason == episodeharness.StopRecoveryEstablished || rec.Criterion == string(episode.RecoveryRecovered) {
		t.Fatalf("an undecidable drain recovered: %+v", rec)
	}
}
