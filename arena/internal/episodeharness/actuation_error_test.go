package episodeharness_test

import (
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// EP-ERR-LOST-1: when the provider refuses the mutation, the fault report
// carries the provider's own text instead of only NOT_APPLIED. The Day 9
// F06 E2 episode lost "bad_variant is not a registered bad image" this way.
func TestEPERR1ProviderRefusalIsReported(t *testing.T) {
	r := newRig(t, f2)
	target := harnesstest.Choice(f2).Target.ProviderRef
	r.env.Provider.RefuseApply(target, &provider.Error{Kind: provider.ErrorInvalidMutation, Ref: target, Detail: "bad_variant is not a registered bad image"})
	res, _ := r.run(e2(t, f2), "ep-eperr1-refused")
	if len(res.Faults) != 1 {
		t.Fatalf("faults %+v", res.Faults)
	}
	rep := res.Faults[0]
	if rep.Outcome.Actuation != episode.ActuationNotApplied || rep.Journal.State != episode.FaultActuationFailed {
		t.Fatalf("refused fault: actuation %s journal %s", rep.Outcome.Actuation, rep.Journal.State)
	}
	if !strings.Contains(rep.ActuationError, "bad_variant is not a registered bad image") {
		t.Fatalf("actuation error %q does not carry the provider refusal; report %+v", rep.ActuationError, rep)
	}
	if c := r.env.Provider.Counters(target); c.Created != 0 {
		t.Fatalf("refused target was mutated: %+v", c)
	}
}

// A fault that lands has no actuation error.
func TestEPERR1AppliedFaultHasNoError(t *testing.T) {
	r := newRig(t, f2)
	res, err := r.run(e2(t, f2), "ep-eperr1-applied")
	archived(t, r, e2(t, f2), res, err)
	if len(res.Faults) != 1 || res.Faults[0].ActuationError != "" {
		t.Fatalf("faults %+v", res.Faults)
	}
}
