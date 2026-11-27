package episodeharness_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/remediation"
)

// replacingExec is a remediation.Executor that does what `kubectl rollout
// restart` does to a replicas-1 target: the pod holding the fault is
// replaced by a new one with a new identity and none of its mutations
// (REVIEW-RESTART-WORKLOAD-REMEDIATION-M3-r1 §1).
type replacingExec struct {
	remExec
	fake *provider.Fake
	ref  provider.Ref
}

func (f *replacingExec) Run(ctx context.Context, a remediation.Action, ns, d string) error {
	if a == remediation.ActionRestartWorkload {
		f.fake.ReplaceInstance(f.ref)
	}

	return f.remExec.Run(ctx, a, ns, d)
}

func runReplacing(t *testing.T, catalogue string, episodeID string) (episodeharness.Result, *replacingExec) {
	t.Helper()
	id := f2 // F-SERVICE-LATENCY on svc-cart, a workload-control runtime intervention
	r := newRigAtScale(t, adaptiveScale, id)
	r.env.Provider.SetInstance(harnesstest.RefCartControl, "pod-uid-original")
	exec := &replacingExec{remExec: remExec{now: r.clock.Now}, fake: r.env.Provider, ref: harnesstest.RefCartControl}
	c, err := remediation.NewControllerWithCatalogue(true, exec, catalogue)
	if err != nil {
		t.Fatal(err)
	}
	runner := r.runner()
	runner.Remediation = c
	sc := e2(t, id)
	if catalogue != remediation.CatalogueVersion {
		if sc, err = sc.WithRemediationCatalogue(catalogue); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := runner.Run(ctx, sc, episodeharness.RunInput{EpisodeID: episodeID, EpisodeSeed: episodeSeed})
	if err != nil {
		t.Fatal(err)
	}

	return res, exec
}

// Under catalogue v1 a restart that replaces the target identity is the
// review's failure mode: the controller fails the fault as TARGET_REPLACED,
// recovery is UNVERIFIABLE and the episode INVALID (nothing archived).
func TestRemediationV1RestartReplacingTargetIsInvalid(t *testing.T) {
	res, exec := runReplacing(t, remediation.CatalogueVersion, "ep-rem-v1-replaced")
	if calls := exec.all(); len(calls) != 1 || calls[0].action != remediation.ActionRestartWorkload {
		t.Fatalf("v1 calls %+v", calls)
	}
	if res.State != episode.EpisodeInvalid || res.Finalized() || len(res.Faults) != 1 {
		t.Fatalf("v1 replacement: state %s finalized %t faults %+v", res.State, res.Finalized(), res.Faults)
	}
	rep := res.Faults[0]
	if rep.Outcome.Recovery != episode.RecoveryUnverifiable || rep.Journal.State != episode.FaultRecoveryFailed {
		t.Fatalf("v1 replacement outcome %+v journal %s", rep.Outcome, rep.Journal.State)
	}
	if rep.Journal.RecoveryFailure != controlstate.RecoveryFailureTargetReplaced {
		t.Fatalf("journal recovery failure %q, want TARGET_REPLACED (DB5-010): %+v", rep.Journal.RecoveryFailure, rep.Steps)
	}
	if r := res.Remediation; r == nil || r.CatalogueVersion != remediation.CatalogueVersion || r.CatalogueDigest != remediation.CatalogueDigest() {
		t.Fatalf("v1 report %+v", r)
	}
}

// Under catalogue v2 the same setup records the decision (restart_workload,
// execute=false, OBSERVE_ONLY_EVIDENCE_PRESERVING), executes nothing, and
// the episode stays VALID and archived with the fault fully recovered.
func TestRemediationV2ObserveOnlyKeepsTargetAndEpisodeValid(t *testing.T) {
	res, exec := runReplacing(t, remediation.CatalogueVersionV2, "ep-rem-v2-observe")
	if calls := exec.all(); len(calls) != 0 {
		t.Fatalf("v2 executed %+v", calls)
	}
	if res.State != episode.EpisodeArchived || !res.Finalized() || res.Verdict.Validity != episode.Valid || len(res.Faults) != 1 {
		t.Fatalf("v2: state %s finalized %t verdict %+v", res.State, res.Finalized(), res.Verdict)
	}
	fr := res.Faults[0].Remediation
	if fr == nil || fr.Decision.Action != remediation.ActionRestartWorkload || fr.Decision.Execute ||
		fr.Decision.Reason != remediation.ReasonObserveOnly || fr.Record != nil || fr.Outcome != remediation.OutcomeNoAction || len(fr.Events) != 0 {
		t.Fatalf("v2 remediation %+v", fr)
	}
	r := res.Remediation
	if r == nil || r.CatalogueVersion != remediation.CatalogueVersionV2 || r.CatalogueDigest != remediation.CatalogueDigestFor(remediation.CatalogueVersionV2) ||
		r.CatalogueDigest == remediation.CatalogueDigest() {
		t.Fatalf("v2 report %+v", r)
	}
}

// The controller must decide by the catalogue the scenario seals: a v2
// controller on a scenario that names none (v1), or a v1 controller on a
// v2 scenario, is refused before admission.
func TestRemediationCatalogueMustMatchScenario(t *testing.T) {
	r := newRig(t, f2)
	sc := e2(t, f2)
	v2sc, err := sc.WithRemediationCatalogue(remediation.CatalogueVersionV2)
	if err != nil {
		t.Fatal(err)
	}
	if d1, _ := sc.Digest(); func() bool { d2, _ := v2sc.Digest(); return d1 == d2 }() || sc.Plan.ID == v2sc.Plan.ID {
		t.Fatal("the catalogue selection is not sealed in the digest / plan id")
	}
	if _, err := sc.WithRemediationCatalogue("arena.remediation-catalogue.v9"); !errors.Is(err, episodeharness.ErrInvalidScenario) {
		t.Fatalf("unknown catalogue: %v", err)
	}
	for _, tc := range []struct {
		catalogue string
		sc        episodeharness.Scenario
	}{{remediation.CatalogueVersionV2, sc}, {remediation.CatalogueVersion, v2sc}} {
		c, err := remediation.NewControllerWithCatalogue(true, &remExec{now: r.clock.Now}, tc.catalogue)
		if err != nil {
			t.Fatal(err)
		}
		runner := r.runner()
		runner.Remediation = c
		if _, err := runner.Run(context.Background(), tc.sc, episodeharness.RunInput{EpisodeID: "ep-rem-mismatch", EpisodeSeed: episodeSeed}); !errors.Is(err, episodeharness.ErrRunner) {
			t.Fatalf("%s controller on a %q scenario: %v", tc.catalogue, tc.sc.RemediationCatalogue, err)
		}
	}
	if len(r.journalRecords()) != 0 {
		t.Fatal("a refused pairing touched the journal")
	}
}
