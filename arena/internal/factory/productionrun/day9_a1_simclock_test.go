package productionrun

import (
	"strings"
	"testing"
	"time"
)

// Day 9 A1, H24 simulated-clock race (audit C.4, matrix #2).
//
// The offline harness drives the controller's EPISODE_RUNNING loop with a
// fake clock whose After(d) advances logical time immediately. The runner
// goroutine meanwhile does real filesystem work. If that work takes longer
// in real time than ~240 observer iterations, logical time passes the
// 3600 s episode limit and H24 RUNAWAY_EPISODE fires at 1h0m15s although
// the simulated episode did nothing wrong. A slow runner (simulating a
// loaded host or slow fsync) must therefore not change any simulated
// outcome.
func TestDay9A1SimClockToleratesASlowRunner(t *testing.T) {
	h := fullHarness(t)
	for seq := int64(1); seq <= 3; seq++ {
		h.sim.Outcomes[seq] = SimOutcome{OnRun: func() { time.Sleep(1500 * time.Millisecond) }}
	}
	res, err := h.run(3, nil)
	if err != nil {
		t.Fatalf("a slow (real-time) runner changed the simulated outcome: %v", err)
	}
	if len(res.Closed) != 3 {
		t.Fatalf("closed %v", res.Closed)
	}
	st := h.state()
	for seq := int64(1); seq <= 3; seq++ {
		if g := st.Gen(seq); g == nil || g.Closing == nil || g.Closing.Outcome != OutcomeAccepted {
			t.Fatalf("P%06d not accepted: %+v", seq, g)
		}
	}
}

// The simulated episode's logical length no longer depends on real-time
// scheduling: an unscripted episode takes no logical time at all, however
// long its real work takes.
func TestDay9A1SimEpisodeDurationIsDeterministic(t *testing.T) {
	h := fullHarness(t)
	h.sim.Outcomes[2] = SimOutcome{OnRun: func() { time.Sleep(300 * time.Millisecond) }}
	if _, err := h.run(6, nil); err != nil {
		t.Fatal(err)
	}
	_, l, err := Status(h.root, ModeDryRun)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range l.Entries() {
		if e.Kind != KindEpisodeReturned {
			continue
		}
		var r ReturnedRecord
		if err := e.Decode(&r); err != nil {
			t.Fatal(err)
		}
		if r.DurationSeconds != 0 {
			t.Fatalf("P%06d returned after %.0f s of logical time, want 0", e.Sequence, r.DurationSeconds)
		}
		n++
	}
	if n == 0 {
		t.Fatal("no executed slot")
	}
}

// Positive control: the fix must not mask a genuine runaway. A simulated
// episode scripted to outlast the sealed limit is stopped by H24
// RUNAWAY_EPISODE at the first poll past the limit, cancelled, and its slot
// is consumed (closed STOPPED, never re-run).
func TestDay9A1GenuineRunawayEpisodeStillStopsH24(t *testing.T) {
	h := fullHarness(t)
	max := time.Duration(h.s.Authority.Controller.MaxEpisodeDurationSeconds) * time.Second
	for seq := int64(1); seq <= 24; seq++ {
		h.sim.Outcomes[seq] = SimOutcome{LogicalDuration: max + 10*time.Minute}
	}
	_, err := h.run(3, nil)
	st := h.state()
	s := lastStop(st)
	if err == nil || s.Rule != "H24" || s.Phase != "EPISODE_RUNNING" || !strings.Contains(s.Detail, "RUNAWAY_EPISODE: episode running 1h0m15s > 1h0m0s") {
		t.Fatalf("runaway not stopped by H24: %v %+v", err, s)
	}
	g := st.Gen(s.Sequence)
	if g == nil || g.Closing == nil || g.Closing.Outcome != OutcomeStopped || g.Closing.StopRule != "H24" || h.sim.Runs[s.Sequence] != 1 {
		t.Fatalf("runaway slot not consumed exactly once: %+v runs=%d", g, h.sim.Runs[s.Sequence])
	}
}
