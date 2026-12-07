package episodeharness_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/remediationaudit"
)

const remediationNS = "arena-ep-remediation"

// remediateAfter replaces ref's instance once its mutation has been present
// for `after` of virtual time, and first records the ODYS remediation that
// does it in the intervention audit at root (the executor writes its
// pre-intervention record before the action). It returns the action's
// recorded instant once done.
func remediateAfter(t *testing.T, r *rig, root string, after time.Duration) <-chan time.Time {
	t.Helper()
	ref := harnesstest.RefCartControl
	done := make(chan time.Time, 1)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		var seen time.Time
		for {
			if err := r.clock.SleepUntil(ctx, r.clock.Now().Add(5*time.Second)); err != nil {
				return
			}
			now := r.clock.Now()
			if seen.IsZero() && r.env.Provider.Counters(ref).Present > 0 {
				seen = now
			}
			if seen.IsZero() || now.Sub(seen) < after {
				continue
			}
			at := now.Truncate(time.Second)
			d := filepath.Join(root, "dec-restart-1")
			if err := os.Mkdir(d, 0o700); err != nil {
				panic(err)
			}
			pre, _ := json.Marshal(map[string]any{"schema": remediationaudit.PreSchema, "decision_id": "dec-restart-1",
				"op":          map[string]any{"op": "rollout_restart", "namespace": remediationNS, "kind": "deployment", "name": "svc-cart"},
				"recorded_at": at.UTC().Format(time.RFC3339)})
			if err := os.WriteFile(filepath.Join(d, remediationaudit.PreFile), pre, 0o444); err != nil {
				panic(err)
			}
			r.env.Provider.ReplaceInstance(ref)
			done <- at

			return
		}
	}()

	return done
}

func remediationRig(t *testing.T) (*rig, episodeharness.Runner, string) {
	t.Helper()
	r := newSteppedRig(t, f2)
	r.env.Provider.SetInstance(harnesstest.RefCartControl, "pod-uid-original")
	r.env.RemediationTargets = map[provider.Ref]remediationaudit.Target{
		harnesstest.RefCartControl: {Namespace: remediationNS, Workload: "svc-cart"},
	}
	root := t.TempDir()
	rn := r.runner()
	rn.Remediations = remediationaudit.Audit{Dir: root}

	return r, rn, root
}

// Item 7: an ODYS remediation (rollout restart) replaces the pod that holds
// a Factory fault after its effect was established. The episode is VALID,
// the journal attributes the replacement to the remediation and recovery is
// verified from the action on the replacement pod.
func TestReplacedByRemediationKeepsTheEpisodeValid(t *testing.T) {
	r, rn, root := remediationRig(t)
	sc := v5(t, f2)
	acted := remediateAfter(t, r, root, 150*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := rn.Run(ctx, sc, episodeharness.RunInput{EpisodeID: "ep-replaced-by-remediation", EpisodeSeed: episodeSeed})
	archived(t, r, sc, res, err)
	var at time.Time
	select {
	case at = <-acted:
	default:
		t.Fatal("the remediation never ran")
	}
	rep := res.Faults[0]
	if res.Verdict.Validity != episode.Valid || rep.Outcome.Effect != episode.EffectObserved || rep.Outcome.Recovery != episode.RecoveryRecovered {
		t.Fatalf("verdict %+v outcome %+v", res.Verdict, rep.Outcome)
	}
	m := rep.Journal.ReplacedByRemediation
	if m == nil || m.DecisionID != "dec-restart-1" || !m.At.Equal(at) || len(m.PreInterventionSHA256) != 64 || rep.Journal.ClearedByRemediation != nil {
		t.Fatalf("journal attribution %+v", rep.Journal)
	}
	if !rep.RemovedAt.Equal(at) || rep.Journal.RecoveryFailure != "" {
		t.Fatalf("removed at %s, want the remediation's %s (%+v)", rep.RemovedAt, at, rep.Journal)
	}
	// The durable journal carries the attribution too.
	var found bool
	for _, j := range r.journalRecords() {
		found = found || j.ReplacedByRemediation != nil && *j.ReplacedByRemediation == *m
	}
	if !found {
		t.Fatal("the persisted journal does not record replaced_by_remediation")
	}
	// The fault ended with the remediation, long before its backstop.
	if d := rep.RemovedAt.Sub(rep.AppliedAt); d >= episodeharness.FactoryFaultTTL {
		t.Fatalf("removed %s after application", d)
	}
}

// Without the audit (or with an audit that does not account for it) the
// same replacement stays TARGET_REPLACED: an INVALID episode, as today.
func TestReplacementWithoutRemediationEvidenceStaysInvalid(t *testing.T) {
	r, rn, _ := remediationRig(t)
	rn.Remediations = nil
	sc := v5(t, f2)
	acted := remediateAfter(t, r, t.TempDir(), 150*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := rn.Run(ctx, sc, episodeharness.RunInput{EpisodeID: "ep-replaced-unattributed", EpisodeSeed: episodeSeed})
	if err != nil {
		t.Fatal(err)
	}
	<-acted
	rep := res.Faults[0]
	if res.State != episode.EpisodeInvalid || rep.Journal.RecoveryFailure != controlstate.RecoveryFailureTargetReplaced ||
		rep.Journal.ReplacedByRemediation != nil {
		t.Fatalf("state %s journal %+v", res.State, rep.Journal)
	}
}
