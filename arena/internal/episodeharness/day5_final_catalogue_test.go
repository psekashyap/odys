package episodeharness_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
)

var finalFamilies = []episodeharness.CatalogueID{
	episodeharness.SBadDeployUnderLoad, episodeharness.SDBContentionUnderLoad, episodeharness.SDependencyTimeoutCascade,
	episodeharness.SHealthy, episodeharness.SHealthyUnderLoad, episodeharness.SIndependentCompound,
	episodeharness.SKafkaBacklogGrowth, episodeharness.SKafkaConsumerRestartRecovery,
	episodeharness.SProviderDegradationUnderLoad, episodeharness.SRabbitBacklogGrowth,
}

// Required tests 1, 2 and 18: exactly the ten approved families (seven
// v1 entries unchanged in shape, three parameterized families), no eleventh.
func TestFinalCatalogueIsExactlyTheFrozenTenFamilies(t *testing.T) {
	all := episodeharness.Catalogue()
	if len(all) != episodeharness.FrozenCatalogueSize || len(all) != len(finalFamilies) {
		t.Fatalf("catalogue has %d families, want exactly %d", len(all), episodeharness.FrozenCatalogueSize)
	}
	for i, e := range all {
		if e.ID != finalFamilies[i] {
			t.Fatalf("family %d is %s, want %s", i, e.ID, finalFamilies[i])
		}
	}
	families := 0
	for _, e := range all {
		if e.Family() {
			families++
		}
	}
	if families != 3 || episodeharness.CatalogueVersion != 2 {
		t.Fatalf("parameterized families=%d version=%d", families, episodeharness.CatalogueVersion)
	}
}

func variant(t *testing.T, fam episodeharness.CatalogueID, id string) (episodeharness.CatalogueEntry, episodeharness.CatalogueVariant) {
	t.Helper()
	e, ok := episodeharness.LookupCatalogue(fam)
	if !ok {
		t.Fatalf("missing %s", fam)
	}
	v, ok := e.Variant(id)
	if !ok {
		t.Fatalf("missing %s/%s", fam, id)
	}

	return e, v
}

// independentBindings are real-shaped bindings on unrelated targets.
func independentBindings(t *testing.T, v episodeharness.CatalogueVariant) []episodeharness.FaultChoice {
	t.Helper()
	out := make([]episodeharness.FaultChoice, 0, len(v.Actuators))
	for i, id := range v.Actuators {
		b := catalogueBinding(t, id)
		if i == 1 {
			b.Target.Service = "svc-independent"
			b.Target.ProviderRef = "independent/target"
		}
		out = append(out, b)
	}

	return out
}

// Required tests 3, 4, 7, 8, 12 and 15: every variant uses only registered
// actuator identities, builds deterministically, keeps its identity out of
// the executed scenario content, and relationship-sensitive compounds keep
// their overlap (their planned intervals overlap, so adaptive early effect
// closure is disabled for them).
func TestEveryFamilyVariantIsReproducibleAndUsesExistingActuators(t *testing.T) {
	known := map[string]bool{}
	for _, r := range append(actuator.Registrations(), actuator.UnverifiedRegistrations()...) {
		known[r.Definition.ID] = true
	}
	for _, e := range episodeharness.Catalogue() {
		for _, v := range e.Variants {
			for _, a := range v.Actuators {
				if !known[a] {
					t.Errorf("%s/%s uses unregistered actuator %s", e.ID, v.ID, a)
				}
			}
			for _, c := range v.Conditions {
				if strings.Contains(strings.ToUpper(c), "CRASHLOOP") {
					t.Errorf("%s/%s claims %s, which no existing actuator produces", e.ID, v.ID, c)
				}
			}
			if v.Status != episodeharness.VariantAvailable {
				continue
			}
			bindings := independentBindings(t, v)
			if v.EqualParams != nil {
				for _, n := range v.EqualParams {
					bindings[1].Params[n] = bindings[0].Params[n]
				}
			}
			a, _, err := e.BuildVariant(v.ID, bindings)
			if err != nil {
				t.Fatalf("%s/%s: %v", e.ID, v.ID, err)
			}
			b, _, _ := e.BuildVariant(v.ID, bindings)
			ca, _ := a.Canonical()
			cb, _ := b.Canonical()
			da, _ := a.Digest()
			db, _ := b.Digest()
			if !bytes.Equal(ca, cb) || da != db || a.Plan.ID != b.Plan.ID {
				t.Errorf("%s/%s does not build deterministically", e.ID, v.ID)
			}
			for _, leak := range []string{string(e.ID), v.ID, string(v.Relation), "IC-", "PDL-", "CONTEXTUAL", "INDEPENDENT_COMPOUND"} {
				if bytes.Contains(ca, []byte(leak)) {
					t.Errorf("%s/%s: %q in the executed scenario content", e.ID, v.ID, leak)
				}
			}
			if v.Traffic != a.Plan.Traffic || a.ID != v.Shape {
				t.Errorf("%s/%s built %s at %+v", e.ID, v.ID, a.ID, a.Plan.Traffic)
			}
			if v.Shape == episodeharness.E3 {
				f, g := a.Plan.Faults[0], a.Plan.Faults[1]
				if a.Plan.Relationship != episode.RelationshipIndependent || !(g.Offset < f.Offset+f.TTL && f.Offset < g.Offset+g.TTL) {
					t.Errorf("%s/%s is not an overlapping INDEPENDENT compound", e.ID, v.ID)
				}
			}
		}
	}
}

// Required test 7: IC-5 injects equal latency on both paths and asserts no
// normal/abnormal outcome anywhere: both effects are PERMITTED (observed,
// not predicted), and unequal latency is refused.
func TestIC5ContextualAsymmetryAssertsNoOutcome(t *testing.T) {
	e, v := variant(t, episodeharness.SIndependentCompound, "IC-5")
	bindings := independentBindings(t, v)
	bindings[0].Params["latency_ms"], bindings[1].Params["latency_ms"] = 400, 900
	if _, _, err := e.BuildVariant(v.ID, bindings); !errors.Is(err, episodeharness.ErrInvalidScenario) {
		t.Fatalf("unequal latency accepted: %v", err)
	}
	bindings[1].Params["latency_ms"] = 400
	sc, _, err := e.BuildVariant(v.ID, bindings)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range sc.Plan.Faults {
		if f.Expected != episode.ExpectedPermitted {
			t.Fatalf("%s expected %s: an outcome is asserted", f.FaultID, f.Expected)
		}
	}
	c, _ := sc.Canonical()
	for _, leak := range []string{"abnormal", "tolerant", "asymmetry", "contextual"} { // "NORMAL" is the traffic tier name
		if bytes.Contains(bytes.ToLower(c), []byte(strings.ToLower(leak))) {
			t.Errorf("%q in the executed scenario", leak)
		}
	}
}

// Compound targets must be independent: the same service or provider target
// is refused, and bindings must match the variant's actuators.
func TestCompoundRefusesDependentOrMismatchedBindings(t *testing.T) {
	e, v := variant(t, episodeharness.SIndependentCompound, "IC-1")
	same := []episodeharness.FaultChoice{harnesstest.Choice(v.Actuators[0]), harnesstest.Choice(v.Actuators[1])} // both svc-cart
	if _, _, err := e.BuildVariant(v.ID, same); !errors.Is(err, episodeharness.ErrInvalidScenario) {
		t.Fatalf("dependent targets accepted: %v", err)
	}
	swapped := independentBindings(t, v)
	swapped[0], swapped[1] = swapped[1], swapped[0]
	if _, _, err := e.BuildVariant(v.ID, swapped); !errors.Is(err, episodeharness.ErrInvalidScenario) {
		t.Fatalf("mismatched bindings accepted: %v", err)
	}
}

// Required test 11: the Kafka consumer-restart family resolves explicitly
// to DEFERRED_OBSERVABILITY_GAP with its reason, and cannot be built.
func TestKafkaConsumerRestartIsDeferredWithReason(t *testing.T) {
	e, v := variant(t, episodeharness.SKafkaConsumerRestartRecovery, "KCR-1")
	if v.Status != episodeharness.VariantDeferredObservabilityGap || !strings.Contains(v.StatusReason, "Backlog") {
		t.Fatalf("status %s reason %q", v.Status, v.StatusReason)
	}
	if _, _, err := e.BuildVariant(v.ID, []episodeharness.FaultChoice{harnesstest.Choice(actuator.ActuatorPodCrash)}); !errors.Is(err, episodeharness.ErrInvalidScenario) {
		t.Fatalf("a deferred variant was built: %v", err)
	}
}

// Required tests 12, 13 and 14: provider degradation under load is one
// family on one engine (E2), the provider chosen only by the actuator; every
// variant demands its realized load tier (LD-003) and its provider topology.
func TestProviderDegradationIsOneParameterizedFamily(t *testing.T) {
	e, _ := episodeharness.LookupCatalogue(episodeharness.SProviderDegradationUnderLoad)
	want := map[string]string{
		"PDL-KAFKA": actuator.ActuatorKafkaConsumerSlowdown, "PDL-RABBIT": actuator.ActuatorRabbitConsumerSlowdown,
		"PDL-MINIO": actuator.ActuatorMinIOLatency,
	}
	if len(e.Variants) != len(want) {
		t.Fatalf("variants %d", len(e.Variants))
	}
	for _, v := range e.Variants {
		if want[v.ID] != v.Actuators[0] || len(v.Actuators) != 1 || v.Shape != episodeharness.E2 ||
			v.Traffic != episodeharness.LoadTraffic || !v.Has(episodeharness.RequireRealizedLoad) || len(v.RequiredSignals) != 1 {
			t.Errorf("%s: %+v", v.ID, v)
		}
		// A binding for another provider's actuator is refused.
		other := actuator.ActuatorMinIOLatency
		if v.Actuators[0] == other {
			other = actuator.ActuatorKafkaConsumerSlowdown
		}
		if _, _, err := e.BuildVariant(v.ID, []episodeharness.FaultChoice{catalogueBinding(t, other)}); !errors.Is(err, episodeharness.ErrInvalidScenario) {
			t.Errorf("%s built from a %s binding: %v", v.ID, other, err)
		}
	}
	if _, err := e.Build(episodeharness.FaultChoice{}); err == nil {
		t.Fatal("a family was built without a variant")
	}
}

// unverifiableInject lands its mutation but cannot confirm it.
type unverifiableInject struct{ fault.Actuator }

func (a unverifiableInject) Inject(ctx context.Context, h fault.FaultHandle) (episode.ActuationStatus, error) {
	if _, err := a.Actuator.Inject(ctx, h); err != nil {
		return "", err
	}

	return episode.ActuationUnverifiable, nil
}

func (a unverifiableInject) ObserveActuation(ctx context.Context, h fault.FaultHandle) (episode.ActuationStatus, fault.Evidence, error) {
	_, ev, err := a.Actuator.ObserveActuation(ctx, h)

	return episode.ActuationUnverifiable, ev, err
}

// Required tests 9 and 10: when the earlier compound member's ownership is
// ambiguous (UNVERIFIABLE actuation), the later member is never injected;
// the earlier one is still recovered by its own controller lifecycle.
func TestCompoundLaterMutationWaitsForEarlierOwnership(t *testing.T) {
	clk := harnesstest.NewScaledClock(scale)
	env := harnesstest.NewEnvironment(clk)
	reg := fault.NewRegistry()
	for _, registration := range actuator.Registrations() {
		id := registration.Descriptor().ID
		if id != f1 && id != f2 {
			continue
		}
		desc := registration.Descriptor()
		desc.Qualification = fault.Qualified
		var act fault.Actuator = registration.New(actuator.Env{Resolver: env.Resolver(), Now: clk.Now})
		if id == f1 {
			act = unverifiableInject{act}
		}
		if err := reg.Register(desc, act); err != nil {
			t.Fatal(err)
		}
	}
	r := newRigWith(t, clk, env, reg)
	// IC-6: svc-orders and svc-cart are provably independent in the fake
	// world's graph (F1-10), so the compound reaches its injections.
	e, v := variant(t, episodeharness.SIndependentCompound, "IC-6")
	sc, _, err := e.BuildVariant(v.ID, []episodeharness.FaultChoice{harnesstest.Choice(f1), harnesstest.Choice(f2)})
	if err != nil {
		t.Fatal(err)
	}
	res, _ := r.run(sc, "ep-ic6-ownership")
	if len(res.Faults) != 2 {
		t.Fatalf("faults %+v", res.Faults)
	}
	later := res.Faults[1]
	if later.FaultID != f2 || !later.AppliedAt.IsZero() || later.Journal.EpisodeID != "" {
		t.Fatalf("the later mutation ran despite ambiguous earlier ownership: %+v", later)
	}
	refused := false
	for _, s := range later.Steps {
		refused = refused || strings.HasPrefix(s.Status, "EARLIER_OWNERSHIP_AMBIGUOUS")
	}
	if !refused {
		t.Fatalf("steps %+v", later.Steps)
	}
	if earlier := res.Faults[0]; earlier.Journal.State != episode.FaultRecoveryVerified && earlier.Journal.State != episode.FaultRecoveryFailed {
		t.Fatalf("the earlier fault was not driven to a terminal state by its controller: %s", earlier.Journal.State)
	}
}

// Required tests 5, 6, 15 and 16: a real independent compound runs through
// the adaptive lifecycle (both members overlap, each has its own effect and
// recovery phases), its INDEPENDENT relationship is sealed evaluator-side
// only, and neither the variant nor the relation reaches the BrainView.
func TestIndependentCompoundRunsAdaptivelyWithTruthOnlyRelationship(t *testing.T) {
	r := newRig(t, f1, f2)
	e, v := variant(t, episodeharness.SIndependentCompound, "IC-6")
	sc, _, err := e.BuildVariant(v.ID, []episodeharness.FaultChoice{harnesstest.Choice(f1), harnesstest.Choice(f2)})
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.run(sc, "ep-ic6-adaptive")
	archived(t, r, sc, res, err)
	a, b := res.Faults[0], res.Faults[1]
	if !(a.AppliedAt.Before(b.RemovedAt) && b.AppliedAt.Before(a.RemovedAt)) {
		t.Fatal("adaptive closure broke the compound overlap")
	}
	for _, fp := range res.Phases.Faults {
		if fp.Effect == nil || fp.Recovery == nil || fp.Effect.StopReason == episodeharness.StopEffectEstablished {
			t.Fatalf("%s phases %+v %+v (overlapping members keep their planned effect interval)", fp.FaultID, fp.Effect, fp.Recovery)
		}
	}
	brain, err := r.store.OpenBrain(res.EpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := brainview.Marshal(brain.BrainView())
	for _, leak := range []string{"IC-6", string(episodeharness.SIndependentCompound), "INDEPENDENT", string(v.Relation),
		f1, f2, "POD_CRASH", "SERVICE_LATENCY", "compound"} {
		if bytes.Contains(raw, []byte(leak)) {
			t.Errorf("BrainView carries %q", leak)
		}
	}
	ev, err := r.store.OpenEvaluator(res.EpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	if got := ev.Truth().Truth().Relationship; got != episode.RelationshipIndependent {
		t.Fatalf("evaluator truth relationship %s", got)
	}
}
