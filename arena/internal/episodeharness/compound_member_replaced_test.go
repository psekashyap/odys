package episodeharness_test

import (
	"context"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/remediationaudit"
)

// compoundRemediationRig is remediationRig for an E4 causal chain: the cause
// F-SERVICE-LATENCY on svc-cart (its instance identity known, as a runtime
// intervention in one pod), the effect F-POD-CRASH on svc-orders.
func compoundRemediationRig(t *testing.T) (*rig, episodeharness.Runner, string) {
	t.Helper()
	r := newSteppedRig(t, f2, f1)
	r.env.Provider.SetInstance(harnesstest.RefCartControl, "pod-uid-original")
	r.env.RemediationTargets = map[provider.Ref]remediationaudit.Target{
		harnesstest.RefCartControl: {Namespace: remediationNS, Workload: "svc-cart"},
	}
	root := t.TempDir()
	rn := r.runner()
	rn.Remediations = remediationaudit.Audit{Dir: root}

	return r, rn, root
}

func memberReport(t *testing.T, res episodeharness.Result, id string) episodeharness.FaultReport {
	t.Helper()
	for _, f := range res.Faults {
		if f.FaultID == id {
			return f
		}
	}
	t.Fatalf("no %s report: %+v", id, res.Faults)

	return episodeharness.FaultReport{}
}

// 2026-12-08 live rerun (chained-errors-pod-crash, errors-plus-pod-crash,
// chained-kafka-lag-pod-crash INVALID): ODYS correctly restarted the first
// fault's service while that fault kept its planned (overlapping) interval.
// The member is read on the original instance up to the restart: its effect
// is that read, the journal attributes the replacement to the remediation,
// recovery is read from the action, and the episode stays VALID.
func TestOverlappingMemberRestartedByODYSKeepsItsEffectOnTheOriginalPod(t *testing.T) {
	r, rn, root := compoundRemediationRig(t)
	sc := e4(t, f2, f1)
	acted := remediateAfter(t, r, root, 150*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := rn.Run(ctx, sc, episodeharness.RunInput{EpisodeID: "ep-compound-member-restarted", EpisodeSeed: episodeSeed})
	if err != nil {
		t.Fatalf("run: %v (state %s)", err, res.State)
	}
	var at time.Time
	select {
	case at = <-acted:
	default:
		t.Fatal("the remediation never ran")
	}
	cause := memberReport(t, res, f2)
	// Recovery is a genuine outcome here (the effect member is still active on
	// the chain while the cause's recovery is read), never UNVERIFIABLE.
	if res.Verdict.Validity != episode.Valid || cause.Outcome.Effect != episode.EffectObserved ||
		(cause.Outcome.Recovery != episode.RecoveryRecovered && cause.Outcome.Recovery != episode.RecoveryNotObserved) {
		t.Fatalf("verdict %+v cause outcome %+v", res.Verdict, cause.Outcome)
	}
	if cause.Effect == nil || cause.Effect.StopReason != episodeharness.StopEffectEstablished || cause.Effect.End.After(at.Add(time.Second)) {
		t.Fatalf("effect phase %+v, want %s at a read before the restart %s", cause.Effect, episodeharness.StopEffectEstablished, at)
	}
	// The record must hold the dataset manifest's rule for an established
	// effect (dataset.PhaseRecord.validate): criterion OBSERVED and at least
	// EffectConsecutive consecutive OBSERVED reads, no more than the samples.
	// The live rerun of 2026-12-08 16:19Z sealed INVALID on exactly this
	// ("F-ERROR-RATE effect established effect is inconsistent").
	if e := cause.Effect; e.Criterion != string(episode.EffectObserved) ||
		e.Consecutive < episodeharness.DefaultPhasePolicy.EffectConsecutive || e.Consecutive > e.Samples ||
		e.End.Before(e.Start.Add(episodeharness.DefaultPhasePolicy.EffectMinEvidence)) {
		t.Fatalf("effect phase %+v breaks the manifest rule for an established effect", e)
	}
	for _, s := range cause.Steps {
		if s.Name == actuator.StepObserveEffect && (s.Status != string(episode.EffectObserved) || s.Evidence == nil ||
			s.Evidence.TargetIdentity != "pod-uid-original") {
			t.Fatalf("effect step %s %+v, want OBSERVED on the original instance", s.Status, s.Evidence)
		}
	}
	// The replacement ends the cause's read at once: its recovery is read from
	// the replacement, promptly (row 24 of the 2026-12-08 rerun entered it
	// 235 s late, at the planned deadline, and timed out after one sample).
	if r := cause.Recovery; r == nil || r.Criterion != string(episode.RecoveryRecovered) ||
		r.StopReason != episodeharness.StopRecoveryEstablished || r.RecoveryEntryLagS > 30 {
		t.Fatalf("cause recovery phase %+v, want RECOVERED, established, entered within 30 s of the replacement", r)
	}
	if m := cause.Journal.ReplacedByRemediation; m == nil || m.DecisionID != "dec-restart-1" {
		t.Fatalf("journal attribution %+v", cause.Journal)
	}
	if e := memberReport(t, res, f1); e.Outcome.Effect != episode.EffectObserved {
		t.Fatalf("effect member outcome %+v", e.Outcome)
	}
}

// The same restart with no remediation evidence stays TARGET_REPLACED: the
// episode is INVALID, as before.
func TestOverlappingMemberReplacedWithoutRemediationEvidenceStaysInvalid(t *testing.T) {
	r, rn, root := compoundRemediationRig(t)
	rn.Remediations = nil
	sc := e4(t, f2, f1)
	remediateAfter(t, r, root, 150*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := rn.Run(ctx, sc, episodeharness.RunInput{EpisodeID: "ep-compound-member-replaced", EpisodeSeed: episodeSeed})
	if err != nil {
		t.Fatalf("run: %v (state %s)", err, res.State)
	}
	if res.State != episode.EpisodeInvalid {
		t.Fatalf("state %s, want %s (cause %+v)", res.State, episode.EpisodeInvalid, memberReport(t, res, f2).Outcome)
	}
}

// A restart before the effect criterion held on the original instance (here
// inside EffectMinEvidence) leaves no established effect: the member stays
// TARGET_REPLACED and the episode INVALID, as before.
func TestOverlappingMemberRestartedBeforeTheCriterionHeldStaysInvalid(t *testing.T) {
	r, rn, root := compoundRemediationRig(t)
	sc := e4(t, f2, f1)
	remediateAfter(t, r, root, 30*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := rn.Run(ctx, sc, episodeharness.RunInput{EpisodeID: "ep-compound-member-early", EpisodeSeed: episodeSeed})
	if err != nil {
		t.Fatalf("run: %v (state %s)", err, res.State)
	}
	cause := memberReport(t, res, f2)
	if res.State != episode.EpisodeInvalid || cause.Effect == nil || cause.Effect.StopReason != episodeharness.StopTargetReplaced {
		t.Fatalf("state %s cause effect %+v, want %s and %s", res.State, cause.Effect, episode.EpisodeInvalid, episodeharness.StopTargetReplaced)
	}
}
