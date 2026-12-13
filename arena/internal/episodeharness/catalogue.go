package episodeharness

import (
	"fmt"
	"sort"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"

	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
)

// The scenario catalogue is kept apart from the actuator registry. An
// actuator (F-SERVICE-LATENCY, F-KAFKA-CONSUMER-SLOWDOWN, ...) is a bounded
// mutation primitive with its own qualification; a catalogue scenario is an
// ML-useful episode class built from exactly one reference shape (E1/E2), at
// most one actuator, a traffic tier and the signals the class must produce.
// A scenario ID never substitutes for an actuator ID: admission still gates
// the actuator by its own ID through EPISODE_PLAN (QUALIFIED only).
//
// Everything in an entry is label-side material. The catalogue ID, the
// mechanism and the expected symptoms reach the dataset manifest and the
// operator, never the BrainView: the scenario the runner executes is the
// plain reference shape, which carries no catalogue identity.

// CatalogueID names one catalogue scenario.
type CatalogueID string

const (
	SHealthy                  CatalogueID = "S-HEALTHY"
	SHealthyUnderLoad         CatalogueID = "S-HEALTHY-UNDER-LOAD"
	SKafkaBacklogGrowth       CatalogueID = "S-KAFKA-BACKLOG-GROWTH"
	SRabbitBacklogGrowth      CatalogueID = "S-RABBIT-BACKLOG-GROWTH"
	SDependencyTimeoutCascade CatalogueID = "S-DEPENDENCY-TIMEOUT-CASCADE"
	SBadDeployUnderLoad       CatalogueID = "S-BAD-DEPLOY-UNDER-LOAD"
	SDBContentionUnderLoad    CatalogueID = "S-DB-CONTENTION-UNDER-LOAD"

	// The three parameterized families added by the final catalogue enrichment.
	// With them the reference scenario scope is permanently frozen at ten
	// top-level families (FrozenCatalogueSize).
	SIndependentCompound          CatalogueID = "S-INDEPENDENT-COMPOUND"
	SKafkaConsumerRestartRecovery CatalogueID = "S-KAFKA-CONSUMER-RESTART-RECOVERY"
	SProviderDegradationUnderLoad CatalogueID = "S-PROVIDER-DEGRADATION-UNDER-LOAD"
)

// FrozenCatalogueSize is the permanently frozen number of reference top-level
// scenario families.
const FrozenCatalogueSize = 10

// CatalogueVersion versions the catalogue content. Any change to an entry's
// shape, actuator, parameters, tier or required signals must bump it.
// Version 2 adds the three parameterized families; the seven v1 entries are
// unchanged.
const CatalogueVersion = 2

// SignalScope says which series of a required signal count.
type SignalScope string

const (
	// ScopeTarget: series emitted by the fault's target service (and its
	// slot when the binding names one).
	ScopeTarget SignalScope = "TARGET"
	// ScopeAny: series from any service (for example the callers of a
	// slowed dependency).
	ScopeAny SignalScope = "ANY"
)

// SignalRequirement is one Brain-visible metric family the scenario class
// must produce to be a useful dataset.
type SignalRequirement struct {
	Name  string
	Scope SignalScope
}

// CatalogueEntry is one catalogue scenario.
type CatalogueEntry struct {
	ID    CatalogueID
	Shape ID
	// Actuator is the one scheduled actuator ("" for a healthy control).
	Actuator string
	Traffic  trafficprofile.Profile
	// Params, when set, replace the operator binding's parameters: the
	// scenario class depends on them (for example a latency beyond the
	// callers' timeout).
	Params map[string]int64
	// RequiredSignals are checked by dataset admission on the archived
	// BrainView.
	RequiredSignals []SignalRequirement
	// Mechanism and ExpectedSymptoms are evaluator-only documentation.
	Mechanism        string
	ExpectedSymptoms []string
	// Variants make the entry a parameterized family: it is executed only
	// through one variant (BuildVariant), never through Build.
	Variants []CatalogueVariant
}

// VariantStatus says whether a variant can run as a Gate-B scenario.
type VariantStatus string

const (
	VariantAvailable VariantStatus = "AVAILABLE"
	// VariantDeferredObservabilityGap: the current telemetry cannot prove
	// the variant's contract without new observability.
	VariantDeferredObservabilityGap VariantStatus = "DEFERRED_OBSERVABILITY_GAP"
)

// Relation is the truth-side relationship a variant's faults are built to
// have. It is label-side only: the plan carries the plan-level relationship
// (INDEPENDENT) and nothing of the variant.
type Relation string

const (
	RelationSingle Relation = "SINGLE"
	// RelationIndependent: two causal roots on unrelated targets.
	RelationIndependent Relation = "INDEPENDENT"
	// RelationContextualLatencyAsymmetry: two independent paths get the same
	// injected latency; whether each becomes abnormal is decided by its own
	// context and OBSERVED, never asserted (both effects are PERMITTED).
	RelationContextualLatencyAsymmetry Relation = "CONTEXTUAL_LATENCY_ASYMMETRY"
)

// Requirement is a topology/capacity precondition of a variant, checked on
// the operator's bindings and, for load, on the realized traffic.
type Requirement string

const (
	RequireKafka    Requirement = "KAFKA_TOPOLOGY"
	RequireRabbitMQ Requirement = "RABBITMQ_TOPOLOGY"
	RequireMinIO    Requirement = "MINIO_TOPOLOGY"
	// RequireRealizedLoad: the world must actually drive the variant's
	// tier. Under LD-003 a queue world is clamped to its consumer safe
	// peak; an episode whose effective rate is below the tier is not an
	// under-load episode and is refused by dataset admission.
	RequireRealizedLoad Requirement = "REALIZED_LOAD_TIER"
)

// CatalogueVariant is one configuration of a parameterized family.
type CatalogueVariant struct {
	ID     string
	Status VariantStatus
	// StatusReason says exactly why a variant is not AVAILABLE.
	StatusReason string
	// Shape is E2 (one fault) or E3 (two independent overlapping faults).
	Shape     ID
	Actuators []string
	Traffic   trafficprofile.Profile
	Relation  Relation
	// Conditions name, truthfully, what each actuator produces (for
	// example POD_CRASH_RESTART, never a CrashLoopBackOff it cannot make).
	Conditions []string
	// EqualParams must be equal across both bindings.
	EqualParams     []string
	Requires        []Requirement
	RequiredSignals []SignalRequirement
	Mechanism       string
}

var catalogue = map[CatalogueID]CatalogueEntry{
	SHealthy: {
		ID: SHealthy, Shape: E1, Traffic: Traffic,
		Mechanism:        "E1 healthy control: no mutation, deterministic steady workload; the ML negative class at the normal tier",
		ExpectedSymptoms: []string{"none"},
	},
	SHealthyUnderLoad: {
		ID: SHealthyUnderLoad, Shape: E1, Traffic: LoadTraffic,
		Mechanism:        "E1 healthy control at the load tier, so elevated load alone never predicts a fault",
		ExpectedSymptoms: []string{"none"},
	},
	SKafkaBacklogGrowth: {
		ID: SKafkaBacklogGrowth, Shape: E2, Actuator: actuator.ActuatorKafkaConsumerSlowdown, Traffic: Traffic,
		Params:           map[string]int64{"partition": -1},
		RequiredSignals:  []SignalRequirement{{Name: "queue_depth", Scope: ScopeTarget}},
		Mechanism:        "Kafka consumer fetch pause (whole topic) under the steady producer workload",
		ExpectedSymptoms: []string{"consumer lag / queue_depth grows while paused", "queue_depth_known stays honest", "backlog drains after resume"},
	},
	SRabbitBacklogGrowth: {
		ID: SRabbitBacklogGrowth, Shape: E2, Actuator: actuator.ActuatorRabbitConsumerSlowdown, Traffic: Traffic,
		Params:           map[string]int64{"delay_ms": 3000},
		RequiredSignals:  []SignalRequirement{{Name: "queue_depth", Scope: ScopeTarget}},
		Mechanism:        "RabbitMQ consumer handler-path delay under the steady producer workload",
		ExpectedSymptoms: []string{"queue_depth grows", "queue_consume_duration rises", "backlog drains after the delay expires"},
	},
	SDependencyTimeoutCascade: {
		ID: SDependencyTimeoutCascade, Shape: E2, Actuator: actuator.ActuatorServiceLatency, Traffic: Traffic,
		// Beyond the generated worlds' 1000 ms call timeout, so callers
		// time out naturally and the latency propagates upstream.
		Params:           map[string]int64{"latency_ms": 1500},
		RequiredSignals:  []SignalRequirement{{Name: "downstream_calls_total", Scope: ScopeAny}},
		Mechanism:        "service latency on a called dependency beyond its callers' timeout",
		ExpectedSymptoms: []string{"caller downstream timeouts", "upstream latency/error amplification", "recovery after removal"},
	},
	SBadDeployUnderLoad: {
		ID: SBadDeployUnderLoad, Shape: E2, Actuator: actuator.ActuatorBadDeploy, Traffic: LoadTraffic,
		Mechanism:        "bad image rollout (F6) under the elevated deterministic tier",
		ExpectedSymptoms: []string{"same deploy regression as F6 at normal load", "higher absolute error volume"},
	},
	SDBContentionUnderLoad: {
		ID: SDBContentionUnderLoad, Shape: E2, Actuator: actuator.ActuatorPostgresLock, Traffic: LoadTraffic,
		Mechanism:        "PostgreSQL row-lock contention (F4) under the elevated deterministic tier",
		ExpectedSymptoms: []string{"lock waits on contention-row updates", "datastore latency", "recovery on lock release"},
	},
	SIndependentCompound: {
		ID: SIndependentCompound, Shape: E3, Traffic: Traffic,
		Mechanism: "two existing actuators on unrelated targets, overlapping in time (E3 INDEPENDENT); simultaneous symptoms " +
			"with independent causal roots, so co-occurrence never implies a shared cause",
		ExpectedSymptoms: []string{"two independent symptom sets overlapping in time", "independent recovery of each root"},
		Variants: []CatalogueVariant{
			compound("IC-1", RelationIndependent, actuator.ActuatorServiceLatency, actuator.ActuatorRedisLatency,
				"service latency on one path + Redis latency on an unrelated path", "SERVICE_LATENCY", "REDIS_LATENCY"),
			compound("IC-2", RelationIndependent, actuator.ActuatorErrorRate, actuator.ActuatorPostgresLock,
				"error rate on one service + PostgreSQL lock contention on an unrelated database path", "ERROR_RATE", "PG_LOCK_CONTENTION"),
			compound("IC-3", RelationIndependent, actuator.ActuatorPodCrash, actuator.ActuatorMinIOLatency,
				"pod crash/restart availability disturbance + MinIO storage latency", "POD_CRASH_RESTART", "MINIO_LATENCY", RequireMinIO),
			compound("IC-4", RelationIndependent, actuator.ActuatorServiceLatency, actuator.ActuatorRabbitConsumerSlowdown,
				"service latency + RabbitMQ consumer slowdown on an unrelated consumer", "SERVICE_LATENCY", "RABBIT_CONSUMER_SLOWDOWN", RequireRabbitMQ),
			func() CatalogueVariant {
				// A plan cannot schedule one actuator twice (fault identity
				// is the actuator identity: DUPLICATE_FAULT_ID), so equal
				// latency on two paths uses the two existing latency
				// primitives at one operator-bound latency_ms.
				v := compound("IC-5", RelationContextualLatencyAsymmetry, actuator.ActuatorServiceLatency, actuator.ActuatorRedisLatency,
					"equal injected latency on two paths in different topology contexts; each path's own context decides "+
						"whether it becomes abnormal, and that is observed, not asserted", "SERVICE_LATENCY", "REDIS_LATENCY")
				v.EqualParams = []string{"latency_ms"}

				return v
			}(),
			compound("IC-6", RelationIndependent, actuator.ActuatorPodCrash, actuator.ActuatorServiceLatency,
				"availability disturbance on one service (existing one-shot pod crash and replacement, NOT CrashLoopBackOff) "+
					"+ service latency on an unrelated service", "POD_CRASH_RESTART", "SERVICE_LATENCY"),
		},
	},
	SKafkaConsumerRestartRecovery: {
		ID: SKafkaConsumerRestartRecovery, Shape: E2, Traffic: Traffic,
		Mechanism:        "existing pod crash/restart of a Kafka consumer, then resumed consumption",
		ExpectedSymptoms: []string{"consumer absent", "temporary backlog", "consumption resumes", "backlog drains"},
		Variants: []CatalogueVariant{{
			ID: "KCR-1", Status: VariantDeferredObservabilityGap, Shape: E2,
			Actuators: []string{actuator.ActuatorPodCrash}, Traffic: Traffic, Relation: RelationSingle,
			Conditions: []string{"POD_CRASH_RESTART"}, Requires: []Requirement{RequireKafka},
			RequiredSignals: []SignalRequirement{{Name: "queue_depth", Scope: ScopeTarget}},
			StatusReason: "The Kafka consumer's queue_depth sampler prefers the in-process, ownership-checked read " +
				"(queue.KafkaConsumeSession.Backlog, Stable group with full assignment) and falls back to queue.KafkaGroupLagObserver, " +
				"a membership-free broker read of the group's committed offsets (log end - committed, log start when uncommitted), so " +
				"depth stays known while the consumer rebalances or has restarted but not yet rejoined (the dead member still holding " +
				"its partitions until its session expires). Remaining gap: that sampler runs inside the consumer process, so from the " +
				"crash until the replacement process starts consuming no queue_depth sample exists for the slot; whether that interval " +
				"stays within the required-signal admission (queue_depth known for >= 90% of the window) is not measured live, and " +
				"removing it needs a sampler outside the consumer process (new observability, which Day-5 excludes).",
			Mechanism: "F-POD-CRASH on the Kafka consumer service",
		}},
	},
	SProviderDegradationUnderLoad: {
		ID: SProviderDegradationUnderLoad, Shape: E2, Traffic: LoadTraffic,
		Mechanism:        "one existing provider-degradation actuator under the elevated tier the world genuinely realizes",
		ExpectedSymptoms: []string{"provider-specific degradation at elevated arrival rate", "recovery after removal"},
		Variants: []CatalogueVariant{
			providerUnderLoad("PDL-KAFKA", actuator.ActuatorKafkaConsumerSlowdown, "KAFKA_CONSUMER_SLOWDOWN", RequireKafka, "queue_depth"),
			providerUnderLoad("PDL-RABBIT", actuator.ActuatorRabbitConsumerSlowdown, "RABBIT_CONSUMER_SLOWDOWN", RequireRabbitMQ, "queue_depth"),
			providerUnderLoad("PDL-MINIO", actuator.ActuatorMinIOLatency, "MINIO_LATENCY", RequireMinIO, "datastore_duration_seconds"),
		},
	},
}

// compound is one S-INDEPENDENT-COMPOUND variant.
func compound(id string, rel Relation, a, b, mechanism, condA, condB string, requires ...Requirement) CatalogueVariant {
	return CatalogueVariant{
		ID: id, Status: VariantAvailable, Shape: E3, Actuators: []string{a, b}, Traffic: Traffic,
		Relation: rel, Conditions: []string{condA, condB}, Requires: requires, Mechanism: mechanism,
	}
}

// providerUnderLoad is one S-PROVIDER-DEGRADATION-UNDER-LOAD variant: one engine
// (the E2 shape), the provider chosen only by the actuator.
func providerUnderLoad(id, act, cond string, topology Requirement, signal string) CatalogueVariant {
	return CatalogueVariant{
		ID: id, Status: VariantAvailable, Shape: E2, Actuators: []string{act}, Traffic: LoadTraffic,
		Relation: RelationSingle, Conditions: []string{cond},
		Requires:        []Requirement{topology, RequireRealizedLoad},
		RequiredSignals: []SignalRequirement{{Name: signal, Scope: ScopeTarget}},
		Mechanism:       cond + " at the load tier",
	}
}

// Catalogue returns every entry, sorted by ID.
func Catalogue() []CatalogueEntry {
	out := make([]CatalogueEntry, 0, len(catalogue))
	for _, e := range catalogue {
		out = append(out, e.clone())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })

	return out
}

// LookupCatalogue returns one entry by exact ID.
func LookupCatalogue(id CatalogueID) (CatalogueEntry, bool) {
	e, ok := catalogue[id]

	return e.clone(), ok
}

func (e CatalogueEntry) clone() CatalogueEntry {
	if e.Params != nil {
		p := make(map[string]int64, len(e.Params))
		for k, v := range e.Params {
			p[k] = v
		}
		e.Params = p
	}
	e.RequiredSignals = append([]SignalRequirement(nil), e.RequiredSignals...)
	e.ExpectedSymptoms = append([]string(nil), e.ExpectedSymptoms...)
	variants := make([]CatalogueVariant, 0, len(e.Variants))
	for _, v := range e.Variants {
		v.Actuators = append([]string(nil), v.Actuators...)
		v.Conditions = append([]string(nil), v.Conditions...)
		v.EqualParams = append([]string(nil), v.EqualParams...)
		v.Requires = append([]Requirement(nil), v.Requires...)
		v.RequiredSignals = append([]SignalRequirement(nil), v.RequiredSignals...)
		variants = append(variants, v)
	}
	if e.Variants != nil {
		e.Variants = variants
	}

	return e
}

// RequiredLoadRPS is the arrival rate an entry that claims the load tier
// must actually realize, 0 for an entry that claims no load condition. The
// claim is the tier itself: every entry at LoadTraffic is an "under load"
// experimental condition, and under LD-003 a world can be clamped below it.
func (e CatalogueEntry) RequiredLoadRPS() int { return requiredLoad(e.Traffic) }

// RequiredLoadRPS is the variant's realized-load requirement (see the
// entry method); a variant that declares REALIZED_LOAD_TIER must be at the
// load tier.
func (v CatalogueVariant) RequiredLoadRPS() int {
	if v.Has(RequireRealizedLoad) && v.Traffic != LoadTraffic {
		return int(v.Traffic.BaseRPS)
	}

	return requiredLoad(v.Traffic)
}

func requiredLoad(p trafficprofile.Profile) int {
	if p == LoadTraffic {
		return int(p.BaseRPS)
	}

	return 0
}

// Family reports whether the entry is a parameterized family.
func (e CatalogueEntry) Family() bool { return len(e.Variants) > 0 }

// Healthy reports whether the entry is a healthy control.
func (e CatalogueEntry) Healthy() bool { return e.Actuator == "" && !e.Family() }

// Variant returns one variant of a family by exact ID.
func (e CatalogueEntry) Variant(id string) (CatalogueVariant, bool) {
	for _, v := range e.clone().Variants {
		if v.ID == id {
			return v, true
		}
	}

	return CatalogueVariant{}, false
}

// Has reports whether the variant has a requirement.
func (v CatalogueVariant) Has(r Requirement) bool {
	for _, x := range v.Requires {
		if x == r {
			return true
		}
	}

	return false
}

// BuildVariant turns one family variant into the reference-shape Scenario
// the runner executes, from the operator's bindings in the variant's
// actuator order. The executed scenario is a plain E2/E3: it carries no
// family, variant, relation or condition, so none can reach the plan, the
// truth's scenario content or the BrainView. A deferred variant, a binding
// mismatch, targets that are not independent, or unequal EqualParams are
// refused before anything runs.
func (e CatalogueEntry) BuildVariant(id string, bindings []FaultChoice) (Scenario, CatalogueVariant, error) {
	v, ok := e.Variant(id)
	if !ok {
		return Scenario{}, CatalogueVariant{}, invalid("catalogue %s: unknown variant %q", e.ID, id)
	}
	if v.Status != VariantAvailable {
		return Scenario{}, v, invalid("catalogue %s/%s is %s: %s", e.ID, v.ID, v.Status, v.StatusReason)
	}
	if len(bindings) != len(v.Actuators) {
		return Scenario{}, v, invalid("catalogue %s/%s needs %d binding(s)", e.ID, v.ID, len(v.Actuators))
	}
	for i, b := range bindings {
		if b.FaultID != v.Actuators[i] {
			return Scenario{}, v, invalid("catalogue %s/%s: binding %d names %q, variant %q", e.ID, v.ID, i, b.FaultID, v.Actuators[i])
		}
	}
	var (
		sc  Scenario
		err error
	)
	switch v.Shape {
	case E2:
		sc, err = NewE2(bindings[0])
	case E3:
		a, b := bindings[0], bindings[1]
		// Independent roots need unrelated targets: never the same service
		// or the same provider target.
		if a.Target.Service == b.Target.Service || a.Target.ProviderRef == b.Target.ProviderRef {
			return Scenario{}, v, invalid("catalogue %s/%s: compound targets are not independent", e.ID, v.ID)
		}
		for _, name := range v.EqualParams {
			av, aok := a.Params[name]
			bv, bok := b.Params[name]
			if !aok || !bok || av != bv {
				return Scenario{}, v, invalid("catalogue %s/%s: %s must be bound equally on both paths", e.ID, v.ID, name)
			}
		}
		sc, err = newCompound(v, a, b)
	default:
		return Scenario{}, v, invalid("catalogue %s/%s: unsupported shape %s", e.ID, v.ID, v.Shape)
	}
	if err != nil {
		return Scenario{}, v, err
	}
	if v.Traffic != sc.Plan.Traffic {
		sc, err = sc.WithTraffic(v.Traffic)
	}

	return sc, v, err
}

// newCompound builds the E3 independent overlap. Under a contextual
// asymmetry neither effect is asserted: both are PERMITTED and the observed
// effects are the outcome (dataset admission still requires at least one).
func newCompound(v CatalogueVariant, a, b FaultChoice) (Scenario, error) {
	if v.Relation != RelationContextualLatencyAsymmetry {
		return NewE3(a, b)
	}
	sc := Scenario{
		ID: E3,
		Plan: faulted(episode.RelationshipIndependent,
			permitted(schedule(a, 2*time.Minute, 4*time.Minute)),
			permitted(schedule(b, 4*time.Minute, 4*time.Minute))),
		Faults: []FaultChoice{a, b},
	}

	return build(sc)
}

func permitted(f episode.FaultSchedule) episode.FaultSchedule {
	f.Expected = episode.ExpectedPermitted

	return f
}

// Build turns the entry into the reference-shape Scenario the runner
// executes. binding is the operator's real target for the entry's actuator
// (ignored for a healthy control); the entry's own Params replace the
// binding's when set.
func (e CatalogueEntry) Build(binding FaultChoice) (Scenario, error) {
	var (
		sc  Scenario
		err error
	)
	switch e.Shape {
	case E1:
		if !e.Healthy() {
			return Scenario{}, invalid("catalogue %s: E1 takes no actuator", e.ID)
		}
		sc, err = NewE1()
	case E2:
		if e.Healthy() || binding.FaultID != e.Actuator {
			return Scenario{}, invalid("catalogue %s: binding names %q, entry %q", e.ID, binding.FaultID, e.Actuator)
		}
		if e.Params != nil {
			binding.Params = e.clone().Params
		}
		sc, err = NewE2(binding)
	default:
		return Scenario{}, fmt.Errorf("%w: catalogue %s: unsupported shape %s", ErrInvalidScenario, e.ID, e.Shape)
	}
	if err != nil {
		return Scenario{}, err
	}
	if e.Traffic != sc.Plan.Traffic {
		return sc.WithTraffic(e.Traffic)
	}

	return sc, nil
}
