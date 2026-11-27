package episode

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/trafficprofile"
)

const window = 10 * time.Minute

func normal() trafficprofile.Profile {
	return trafficprofile.Profile{Kind: trafficprofile.Normal, BaseRPS: 10}
}

func healthyPlan() EpisodePlan {
	return EpisodePlan{
		ID: "ep-healthy", Arm: ArmHealthy, Variant: VariantSteady,
		Traffic: normal(), ObservationWindow: window,
	}
}

func sched(id string, off, ttl time.Duration) FaultSchedule {
	return FaultSchedule{FaultID: id, Offset: off, TTL: ttl, Expected: ExpectedRequired}
}

func faultedPlan(rel CompoundRelationship, faults ...FaultSchedule) EpisodePlan {
	return EpisodePlan{
		ID: "ep-faulted", Arm: ArmFaulted, Traffic: normal(),
		ObservationWindow: window, Faults: faults, Relationship: rel,
	}
}

func TestHealthyPlanValidatesAndTraversesCP1Path(t *testing.T) {
	p := healthyPlan()
	if err := p.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	ep, err := p.NewEpisode()
	if err != nil {
		t.Fatal(err)
	}

	verdict := runEpisode(t, ep, outcomeDriver(nil))
	assertCanonicalPath(t, ep)

	if verdict.Validity != Valid {
		t.Fatalf("verdict=%+v", verdict)
	}
}

func TestHealthyVariantsAllValidateWithTheirTraffic(t *testing.T) {
	cases := map[HealthyVariant]trafficprofile.Profile{
		VariantSteady: {Kind: trafficprofile.Low, BaseRPS: 2},
		VariantHigh:   {Kind: trafficprofile.HighSafe, BaseRPS: 60},
		VariantBursty: {Kind: trafficprofile.Burst, BaseRPS: 5, PeakRPS: 50, BurstDuration: time.Second, BurstPeriod: 10 * time.Second},
		VariantRamp:   {Kind: trafficprofile.Ramp, BaseRPS: 5, PeakRPS: 50, RampDuration: time.Minute},
	}
	for v, tp := range cases {
		p := healthyPlan()
		p.Variant, p.Traffic = v, tp
		if err := p.Validate(); err != nil {
			t.Errorf("%s: %v", v, err)
		}
	}

	p := healthyPlan()
	p.Variant = VariantHigh // NORMAL traffic does not match HIGH_LOAD
	if err := p.Validate(); !errors.Is(err, ErrMalformedPlan) {
		t.Errorf("mismatched variant/traffic err=%v", err)
	}
}

func TestOverlappingFaultsValidateStructurally(t *testing.T) {
	overlap := []FaultSchedule{
		sched("F-PG-LATENCY", time.Minute, 4*time.Minute),
		sched("F-REDIS-LATENCY", 2*time.Minute, 4*time.Minute),
	}
	for _, rel := range []CompoundRelationship{RelationshipIndependent, RelationshipCausalChain} {
		p := faultedPlan(rel, overlap...)
		if err := p.Validate(); err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
	}

	ep, err := faultedPlan(RelationshipIndependent, overlap...).NewEpisode()
	if err != nil {
		t.Fatal(err)
	}

	verdict := runEpisode(t, ep, outcomeDriver(cleanOutcomes(ep.Scheduler().Faults()...)))
	assertCanonicalPath(t, ep)
	assertFaultPaths(t, ep)

	if verdict.Validity != Valid {
		t.Fatalf("verdict=%+v", verdict)
	}
}

func TestPlanRejectionsAreTyped(t *testing.T) {
	healthyWithFaults := healthyPlan()
	healthyWithFaults.Faults = []FaultSchedule{sched("F-PG-LATENCY", 0, time.Minute)}

	cases := []struct {
		name string
		plan EpisodePlan
		want *PlanError
	}{
		{"healthy with faults", healthyWithFaults, ErrHealthyPlanWithFaults},
		{"exceeds window", faultedPlan(RelationshipNone, sched("F-PG-LATENCY", 8*time.Minute, 3*time.Minute)), ErrScheduleExceedsWindow},
		{"invalid id lowercase", faultedPlan(RelationshipNone, sched("pg-latency", 0, time.Minute)), ErrInvalidFaultID},
		{"invalid id empty", faultedPlan(RelationshipNone, sched("", 0, time.Minute)), ErrInvalidFaultID},
		{"duplicate id", faultedPlan(RelationshipIndependent, sched("F-PG-LATENCY", 0, time.Minute), sched("F-PG-LATENCY", time.Minute, time.Minute)), ErrDuplicateFaultID},
		{"multi without relationship", faultedPlan(RelationshipNone, sched("F-A", 0, time.Minute), sched("F-B", 0, time.Minute)), ErrInvalidOverlap},
		{"unknown relationship", faultedPlan("sequential", sched("F-A", 0, time.Minute), sched("F-B", 0, time.Minute)), ErrInvalidOverlap},
		{"relationship on single fault", faultedPlan(RelationshipIndependent, sched("F-A", 0, time.Minute)), ErrInvalidOverlap},
		{"causal effect not after cause", faultedPlan(RelationshipCausalChain, sched("F-A", time.Minute, 3*time.Minute), sched("F-B", time.Minute, time.Minute)), ErrInvalidOverlap},
		{"causal effect after cause ended", faultedPlan(RelationshipCausalChain, sched("F-A", 0, time.Minute), sched("F-B", 2*time.Minute, time.Minute)), ErrInvalidOverlap},
	}

	for _, c := range cases {
		err := c.plan.Validate()
		if !errors.Is(err, c.want) {
			t.Errorf("%s: err=%v want kind %s", c.name, err, c.want.Kind)
			continue
		}

		var pe *PlanError
		if !errors.As(err, &pe) || pe.Kind != c.want.Kind {
			t.Errorf("%s: not a *PlanError of kind %s", c.name, c.want.Kind)
		}

		// classes must not alias one another
		for _, other := range []*PlanError{ErrHealthyPlanWithFaults, ErrScheduleExceedsWindow, ErrInvalidFaultID, ErrDuplicateFaultID, ErrInvalidOverlap} {
			if other.Kind != c.want.Kind && errors.Is(err, other) {
				t.Errorf("%s: also matches %s", c.name, other.Kind)
			}
		}
	}
}

func TestFaultScheduleCarriesIDOffsetTTLExpectedEffect(t *testing.T) {
	f := FaultSchedule{FaultID: "F-A", Offset: time.Second, TTL: time.Minute, Expected: ExpectedPermitted}
	p := faultedPlan(RelationshipNone, f)
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}

	bad := f
	bad.Expected = ""
	if err := faultedPlan(RelationshipNone, bad).Validate(); !errors.Is(err, ErrMalformedPlan) {
		t.Errorf("missing expected effect err=%v", err)
	}

	bad = f
	bad.TTL = 0
	if err := faultedPlan(RelationshipNone, bad).Validate(); !errors.Is(err, ErrMalformedPlan) {
		t.Errorf("zero TTL err=%v", err)
	}
}

func TestPlanFaultBoundaryExactlyAtWindowIsValid(t *testing.T) {
	p := faultedPlan(RelationshipNone, sched("F-A", 9*time.Minute, time.Minute))
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestProvisionalWorldProfileValidatesAsRepositoryData(t *testing.T) {
	w, err := LoadWorldProfile()
	if err != nil {
		t.Fatal(err)
	}

	eq := func(name string, got, want []string) {
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s=%v want %v", name, got, want)
		}
	}
	eq("providers", w.Providers, []string{"PostgreSQL", "Redis", "Redis Streams"})
	eq("excluded", w.ExcludedPending, []string{"RabbitMQ", "Kafka", "MinIO"})
	eq("motifs", w.Motifs, []string{"FrontDoor", "DirectRequestChain", "CacheAside", "SharedDatastore", "AsyncWorker", "WorkerWithDependencies"})
	eq("forbidden", w.ForbiddenActions, []string{"redis-restart-or-destruction", "broker-restart"})
	eq("allowed redis", w.AllowedRedisFault, []string{"latency", "bounded-throughput-degradation", "connection-pressure-without-replacing-redis"})

	if !strings.Contains(w.RestrictionKind, "not a capability restriction") {
		t.Errorf("restriction kind not recorded: %q", w.RestrictionKind)
	}
}

func TestWorldProfileValidationRejectsBadData(t *testing.T) {
	good, _ := LoadWorldProfile()

	overlap := good
	overlap.ExcludedPending = append([]string{"Redis"}, good.ExcludedPending...)
	dup := good
	dup.Motifs = append([]string{"FrontDoor"}, good.Motifs...)
	empty := good
	empty.Providers = nil

	for name, w := range map[string]WorldProfile{"overlap": overlap, "duplicate": dup, "empty": empty} {
		if err := w.Validate(); !errors.Is(err, ErrInvalidWorldProfile) {
			t.Errorf("%s: err=%v", name, err)
		}
	}

	if _, err := ParseWorldProfile([]byte(`{"schema_version":1,"surprise":1}`)); !errors.Is(err, ErrInvalidWorldProfile) {
		t.Errorf("unknown field accepted: %v", err)
	}
}
