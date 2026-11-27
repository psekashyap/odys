package episodeharness_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/fault"
)

// C13 (Q01 v3 anchored_recovery): the harness records the anchored
// confirmation read it already takes, the target's clearing instant, and an
// attribution read over [journal removal, recovery start). The sealed E3
// timeline is replayed through the real runner and controller.

// The record is bound to the recovery phase and the journaled verdict, it
// shows the 16 affected calls behind the Ready replacement inside the EFFECT
// phase and none after it, and the decision is unchanged (journal
// RECOVERY_NOT_OBSERVED, scientific RECOVERED). It never reaches the
// BrainView.
func TestC13DEF033ConfirmationIsRecorded(t *testing.T) {
	r, _ := replayRig(t, harnesstest.E3PodCrashTimeline())
	sc := e2(t, f1)
	res, err := r.run(sc, "ep-c13-def033-record")
	archived(t, r, sc, res, err)
	rep, fp := onlyFault(t, res)
	if rep.Journal.State != episode.FaultRecoveryVerified || rep.Journal.Recovery != episode.RecoveryNotObserved ||
		rep.Outcome.Recovery != episode.RecoveryRecovered || fp.Recovery.Criterion != string(episode.RecoveryRecovered) {
		t.Fatalf("decision changed: journal %s/%s outcome %s criterion %s", rep.Journal.State, rep.Journal.Recovery, rep.Outcome.Recovery, fp.Recovery.Criterion)
	}
	c := fp.RecoveryConfirmation
	if c == nil {
		t.Fatal("no recovery confirmation recorded")
	}
	if !c.Confirmed || c.Outcome != string(episode.RecoveryRecovered) || !c.NaturalEvidence || c.TargetReplaced || c.Reason != "" {
		t.Fatalf("confirmation %+v", c)
	}
	if !c.WindowStart.Equal(fp.Recovery.Start) || !c.AfterVerdictAt.Equal(rep.Journal.LastProgressAt) || c.WindowEnd.Before(c.AfterVerdictAt) ||
		c.AfterVerdictAt.Before(fp.Recovery.End) {
		t.Fatalf("confirmation window [%s, %s) after %s; recovery %+v; journal verdict %s", c.WindowStart, c.WindowEnd, c.AfterVerdictAt, fp.Recovery, rep.Journal.LastProgressAt)
	}
	if o := c.Observations; o["mutation_present"] != 0 || o["exercised_ops"] <= 0 || o["crashed_path_ops"] != 0 || len(o) != 3 {
		t.Fatalf("confirmation observations %v", o)
	}
	if !c.TargetClearedAt.Equal(fp.ClearedAt) || !c.TargetClearedAt.Equal(rep.Journal.RemovedAt) {
		t.Fatalf("target cleared %s, cleared_at %s, journal removal %s", c.TargetClearedAt, fp.ClearedAt, rep.Journal.RemovedAt)
	}
	a := c.Attribution
	if a == nil || a.Reason != "" || !a.NaturalEvidence || a.TargetReplaced || !a.WindowStart.Equal(rep.Journal.RemovedAt) || !a.WindowEnd.Equal(fp.Recovery.Start) {
		t.Fatalf("attribution %+v", a)
	}
	// The sealed timeline: 16 calls failed after the clearance, all before
	// +3.760 s, i.e. inside the EFFECT phase.
	if o := a.Observations; o["crashed_path_ops"] != 16 || o["exercised_ops"] < 16 || o["mutation_present"] != 0 || a.Outcome != string(episode.RecoveryNotObserved) {
		t.Fatalf("attribution observations %v outcome %s", o, a.Outcome)
	}
	brain, err := r.store.OpenBrain(res.EpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := brainview.Marshal(brain.BrainView())
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"recovery_confirmation", "attribution", "target_cleared_at", "after_verdict_at", "crashed_path_ops"} {
		if strings.Contains(string(raw), forbidden) {
			t.Errorf("BrainView carries %q", forbidden)
		}
	}
}

// No record without an established anchored recovery: lingering failures
// after the effect phase (the pod restarted, the service did not recover),
// an unestablished effect, an unreconciled crash, and every TTL fault.
func TestC13DEF033NoConfirmationWithoutAnEstablishedAnchoredRecovery(t *testing.T) {
	lingering := harnesstest.E3PodCrashTimeline()
	for i, c := range lingering.Calls {
		if c.Offset >= lingering.ClearedAfter && c.Offset < 150*time.Second {
			lingering.Calls[i].Failed = true
		}
	}
	for name, tl := range map[string]harnesstest.PodCrashTimeline{
		"lingering failures (replacement Ready, callers still failing)": lingering,
		"no effect":    harnesstest.E3PodCrashTimeline().WithoutFailures(),
		"unreconciled": harnesstest.E3PodCrashTimeline().Unreconciled(),
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := replayRig(t, tl)
			res, _ := r.run(e2(t, f1), "ep-c13-def033-none")
			rep, fp := onlyFault(t, res)
			if fp.RecoveryConfirmation != nil {
				t.Fatalf("confirmation recorded: %+v", fp.RecoveryConfirmation)
			}
			if rep.Outcome.Recovery == episode.RecoveryRecovered {
				t.Fatalf("recovery %s", rep.Outcome.Recovery)
			}
		})
	}
	for _, id := range []string{f2, f5} {
		r := newRig(t, id)
		sc := e2(t, id)
		res, err := r.run(sc, "ep-c13-ttl-"+id)
		archived(t, r, sc, res, err)
		if _, fp := onlyFault(t, res); fp.RecoveryConfirmation != nil {
			t.Fatalf("%s: confirmation recorded for a TTL fault", id)
		}
	}
}

// C13 review MINOR-7: the read-error and UNVERIFIABLE recording path of the
// anchored confirmation (runner.go confirmAnchoredRecovery), driven through
// the real runner and controller. A confirmation read that errors records
// VERIFY_ERROR, is not confirmed and takes no attribution read; an
// UNVERIFIABLE confirmation (the live actuator's caller-unreachable answer:
// only target_reachable = 0) is recorded as read, is not confirmed, and the
// scientific recovery is not RECOVERED in either case. An attribution read
// that errors or is UNVERIFIABLE is recorded as such and decides nothing
// (Q01 v3 C12 then refuses the anchored exception). Every record passes the
// dataset's own validation (archived).
func TestC13DEF033ConfirmationReadErrorsAreRecorded(t *testing.T) {
	unreachable := func(w fault.ObservationWindow, ev fault.Evidence) fault.Evidence {
		ev.Observations = []fault.Observation{{Signal: "target_reachable", Value: 0, Unit: fault.UnitBool}}
		return ev
	}
	type tc struct {
		read      int // 1 confirmation, 2 attribution
		err       bool
		confirmed bool
		check     func(t *testing.T, c *episodeharness.RecoveryConfirmation, fp episodeharness.FaultPhases)
	}
	for name, c := range map[string]tc{
		"confirmation read error": {read: 1, err: true, check: func(t *testing.T, c *episodeharness.RecoveryConfirmation, fp episodeharness.FaultPhases) {
			if c.Reason != episodeharness.ConfirmationVerifyError || c.Outcome != "" || c.Observations != nil || c.Attribution != nil || !c.TargetClearedAt.IsZero() {
				t.Fatalf("record %+v", c)
			}
			if !c.WindowStart.Equal(fp.Recovery.Start) || c.WindowEnd.Before(c.AfterVerdictAt) {
				t.Fatalf("window [%s, %s) after %s", c.WindowStart, c.WindowEnd, c.AfterVerdictAt)
			}
		}},
		"confirmation UNVERIFIABLE (callers unreachable)": {read: 1, check: func(t *testing.T, c *episodeharness.RecoveryConfirmation, fp episodeharness.FaultPhases) {
			if c.Reason != "" || c.Outcome != string(episode.RecoveryUnverifiable) || len(c.Observations) != 1 || c.Observations["target_reachable"] != 0 {
				t.Fatalf("record %+v", c)
			}
			if _, ok := c.Observations["crashed_path_ops"]; ok {
				t.Fatalf("observations %v", c.Observations)
			}
		}},
		"attribution read error": {read: 2, err: true, confirmed: true, check: func(t *testing.T, c *episodeharness.RecoveryConfirmation, fp episodeharness.FaultPhases) {
			a := c.Attribution
			if a == nil || a.Reason != episodeharness.ConfirmationVerifyError || a.Outcome != "" || a.Observations != nil ||
				!a.WindowStart.Equal(fp.ClearedAt) || !a.WindowEnd.Equal(fp.Recovery.Start) {
				t.Fatalf("attribution %+v", a)
			}
		}},
		"attribution UNVERIFIABLE": {read: 2, confirmed: true, check: func(t *testing.T, c *episodeharness.RecoveryConfirmation, fp episodeharness.FaultPhases) {
			a := c.Attribution
			if a == nil || a.Reason != "" || a.Outcome != string(episode.RecoveryUnverifiable) || len(a.Observations) != 1 || a.Observations["target_reachable"] != 0 {
				t.Fatalf("attribution %+v", a)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r, replay := replayRig(t, harnesstest.E3PodCrashTimeline())
			var seen []int
			replay.VerifyHook = func(after int, w fault.ObservationWindow, ev fault.Evidence) (episode.RecoveryOutcome, fault.Evidence, error, bool) {
				seen = append(seen, after)
				if after != c.read {
					return "", ev, nil, false
				}
				if c.err {
					return "", fault.Evidence{}, errors.New("caller pod unreachable"), true
				}
				return episode.RecoveryUnverifiable, unreachable(w, ev), nil, true
			}
			sc := e2(t, f1)
			res, err := r.run(sc, "ep-c13-def033-readerr")
			if c.confirmed {
				archived(t, r, sc, res, err)
			} else if err != nil || res.State != episode.EpisodeArchived || !res.Finalized() {
				// The E2 expectation (RECOVERED) does not hold by design: the
				// run must still archive and finalize.
				t.Fatalf("run: %v (state %s finalized=%v)", err, res.State, res.Finalized())
			}
			rep, fp := onlyFault(t, res)
			if rep.Journal.State != episode.FaultRecoveryVerified || rep.Journal.Recovery != episode.RecoveryNotObserved {
				t.Fatalf("journal %s/%s", rep.Journal.State, rep.Journal.Recovery)
			}
			if len(seen) == 0 || seen[0] != 1 {
				t.Fatalf("the hook saw reads %v after the controller's verification", seen)
			}
			cr := fp.RecoveryConfirmation
			if cr == nil {
				t.Fatal("no recovery confirmation recorded")
			}
			if cr.Confirmed != c.confirmed {
				t.Fatalf("confirmed %t (want %t): %+v", cr.Confirmed, c.confirmed, cr)
			}
			// The decision follows the confirmation exactly: RECOVERED only
			// when confirmed.
			recovered := rep.Outcome.Recovery == episode.RecoveryRecovered && fp.Recovery.Criterion == string(episode.RecoveryRecovered)
			if recovered != c.confirmed {
				t.Fatalf("scientific recovery %s / %s with confirmed %t", rep.Outcome.Recovery, fp.Recovery.Criterion, cr.Confirmed)
			}
			if !cr.AfterVerdictAt.Equal(rep.Journal.LastProgressAt) {
				t.Fatalf("after verdict %s, journal %s", cr.AfterVerdictAt, rep.Journal.LastProgressAt)
			}
			c.check(t, cr, fp)
		})
	}
}
