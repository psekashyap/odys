package productionrun

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
)

// A7-P3-F1: a cleanup failure (leaked world → H09) after a mid-episode stop
// must never downgrade the stop. For every ABORT-class (and REVIEW-class)
// rule the interrupting rule stays the recorded stop with H09 recorded with
// it; at equal class (PAUSE) the cleanup stop is the recorded one.
func TestDay9A1P4CleanupFailureNeverDowngradesTheStop(t *testing.T) {
	h := fullHarness(t)
	c := h.controller(nil)
	h.sim.mu.Lock()
	h.sim.leaked["arena-leaked-world"] = true
	h.sim.mu.Unlock()
	n := 0
	for _, r := range Rules {
		if r.Class != ClassAbort && r.Class != ClassReview {
			continue
		}
		n++
		out := c.afterStopCleanup(context.Background(), 1, c.limits(), h.sim.Clock.Now(), []Stop{NewStop(r.ID, 1, "EPISODE_RUNNING", "interrupting")})
		w := Worst(out)
		has09 := false
		for _, s := range out {
			has09 = has09 || s.Rule == "H09"
		}
		if w.Rule != r.ID || w.Class != r.Class || !has09 {
			t.Fatalf("%s (%s) with a leaked world recorded as %s (%s), stops %v", r.ID, r.Class, w.Rule, w.Class, out)
		}
	}
	if n == 0 {
		t.Fatal("no ABORT/REVIEW rule tested")
	}
	out := c.afterStopCleanup(context.Background(), 1, c.limits(), h.sim.Clock.Now(), []Stop{NewStop("B01", 1, "EPISODE_RUNNING", "overrun")})
	if w := Worst(out); w.Rule != "H09" || !strings.Contains(w.Detail, "episode stopped by B01") {
		t.Fatalf("equal-class cleanup failure: %+v", out)
	}
}

// driftObserver reports a source-authority drift while the episode runs.
type driftObserver struct{ *Sim }

func (o driftObserver) Observe(ctx context.Context, phase, floors string, withRoots bool) campaignrun.Observation {
	obs := o.Sim.Observe(ctx, phase, floors, withRoots)
	if phase == canary.PhaseEpisode {
		obs.Canary.ArenaGateSHA256 = strings.Repeat("9", 64)
	}

	return obs
}

// End to end (the A7 C8h shape): a mid-episode H22 with the world left
// behind ABORTs the production and records the H09 with it; resolving
// cannot resume it.
func TestDay9A1P4MidEpisodeAbortWithLeakedWorldStaysAborted(t *testing.T) {
	h := fullHarness(t)
	if _, err := h.run(2, nil); err != nil {
		t.Fatal(err)
	}
	seq := h.state().NextSequence()
	h.sim.Outcomes[seq] = SimOutcome{LeakWorld: true}
	c := h.controller(func(cfg *Config) { cfg.StopAfter = 1 })
	c.Observer = driftObserver{h.sim}
	_, err := c.Run(context.Background(), h.auth, h.sha)
	st := h.state()
	s := lastStop(st)
	if !errors.Is(err, ErrStopped) || !st.Aborted || s.Rule != "H22" || s.Class != ClassAbort {
		t.Fatalf("mid-episode H22 with a leaked world: %v aborted=%t %+v", err, st.Aborted, s)
	}
	_, l, _ := Status(h.root, ModeDryRun)
	es := l.Entries()
	var rec StopRecord
	for i := len(es) - 1; i >= 0; i-- {
		if es[i].Kind == KindStop {
			if err := es[i].Decode(&rec); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	rules := map[RuleID]bool{}
	for _, x := range rec.All {
		rules[x.Rule] = true
	}
	if !rules["H22"] || !rules["H09"] {
		t.Fatalf("stop record does not carry both H22 and H09: %+v", rec.All)
	}
	// Both are ledger stops in their own right (replayed State.Stops), the
	// ABORT last.
	got := []RuleID{}
	for _, x := range st.Stops {
		got = append(got, x.Rule)
	}
	if len(got) < 2 || got[len(got)-1] != "H22" || got[len(got)-2] != "H09" {
		t.Fatalf("replayed stops %v, want ... H09, H22", got)
	}
	if g := st.Gen(seq); g == nil || g.Closing == nil || g.Closing.StopRule != "H22" {
		t.Fatalf("slot closing %+v", g)
	}
}
