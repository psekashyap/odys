package episodeharness

import (
	"fmt"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/dc1"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
)

// C14-COMPOUND: the one dependent compound scenario S-DEPENDENT-COMPOUND/DC-1
// (pre-registered in proposals/COMPOUND/SCENARIO-DC1.md, a720b41e).
//
//	A = F-SERVICE-LATENCY on service X (the caller), active [3m, 7m)
//	B = F-POD-CRASH on Y, a direct synchronous callee of X, active [5m, 9m)
//
// It is reachable only as a FactoryCompoundVersion scenario built by
// NewDC1Factory from a verified pilot authority revision-4 compound slot.
// The frozen Day-5 catalogue (Catalogue, FrozenCatalogueSize, the CLI
// `run` / `scenario` forms) is untouched: DC-1 is not a catalogue map entry,
// so no existing scenario, plan ID, digest or onset changes a byte.
//
// There is deliberately no general N-fault machinery here: every rule below
// names DC-1's two members and its one schedule.

// FactoryCompoundVersion is the harness scenario version of DC-1: the
// causal_chain shape E4 with the DC-1 schedule, the world's own Factory-v4
// load-profile traffic plan (as FactoryFaultVersion), CompoundTiming, the
// deferred drain (O2), the F01 member rule and the sealed per-window reads.
const FactoryCompoundVersion = dc1.ScenarioVersion

const (
	// SDependentCompound is the C14 compound catalogue family. It is not a
	// member of the frozen Day-5 catalogue (FrozenCatalogueSize stays 10).
	SDependentCompound CatalogueID = "S-DEPENDENT-COMPOUND"
	// DependentCompoundDC1 is its only variant (Q11).
	DependentCompoundDC1 = "DC-1"
	// DependentCompoundCatalogueVersion versions the S-DEPENDENT-COMPOUND
	// entry content, independently of CatalogueVersion.
	DependentCompoundCatalogueVersion = 1
	// RelationDependentDown1: B's target is a direct synchronous callee of
	// A's target (DOWN1), not a queue consumer, no cycle.
	RelationDependentDown1 Relation = "DEPENDENT_DOWN1"
	// DependentTopologyRule names the pair rule ProveDependent proves.
	DependentTopologyRule = dc1.TopologyRule

	// DC-1 base schedule (before the onset shift): A at 2m, B at 4m, each
	// active 4m. The v6 onset rule (180 s minimum pre-injection, the
	// Factory-v4 rule) leaves exactly one shift, CompoundOnsetShift.
	CompoundAOffset    = dc1.AOffset
	CompoundBOffset    = dc1.BOffset
	CompoundTTL        = dc1.TTL
	CompoundOnsetShift = dc1.OnsetShift

	// DC1MemberA / DC1MemberB are the DC-1 actuators, in schedule order.
	DC1MemberA = dc1.MemberA
	DC1MemberB = dc1.MemberB
)

// CompoundTiming is DC-1's harness timing: the default recovery observation
// and poll, and a compound RecoveryGrace of 5 m (Q2). Under DefaultTiming A's
// RecoveryDeadline (420 s + 180 s) would fall exactly at the end of B's
// recovery observation (600 s), so the deferred drain could not finish.
var CompoundTiming = Timing{
	RecoveryObservation: dc1.RecoveryObservation,
	RecoveryGrace:       dc1.RecoveryGrace,
	PollInterval:        dc1.PollInterval,
}

// DependentCompound returns the S-DEPENDENT-COMPOUND entry: label-side
// documentation of DC-1. It is executed only through NewDC1Factory.
func DependentCompound() CatalogueEntry {
	return CatalogueEntry{
		ID: SDependentCompound, Shape: E4,
		Mechanism: "service latency on a caller X, then a one-shot pod crash and replacement of X's direct synchronous " +
			"callee Y while X's latency is still active (causal_chain timing); Y's crash errors propagate through X on top of " +
			"X's own latency",
		ExpectedSymptoms: []string{"X latency at X's callers (A only)", "X->Y call failures at the crash, propagated to X's callers (overlap)",
			"replacement of Y", "recovery of X and Y after both removals"},
		Variants: []CatalogueVariant{{
			ID: DependentCompoundDC1, Status: VariantAvailable, Shape: E4,
			Actuators: []string{DC1MemberA, DC1MemberB}, Relation: RelationDependentDown1,
			Conditions: []string{"SERVICE_LATENCY", "POD_CRASH_RESTART"},
			Mechanism:  "F02 on caller X, F01 on X's direct callee Y (DOWN1, Y consumes no queue, no cycle)",
		}},
	}
}

// NewDC1Factory is the DC-1 scenario under the world's own Factory-v4
// load-profile traffic plan p: shape E4 (causal_chain), A then B, version
// FactoryCompoundVersion. a must bind F-SERVICE-LATENCY and b F-POD-CRASH,
// on different services and provider targets. Admission is unchanged: the
// EPISODE_PLAN gate still admits QUALIFIED actuators only.
func NewDC1Factory(a, b FaultChoice, p trafficprofile.Profile) (Scenario, error) {
	if a.FaultID != DC1MemberA || b.FaultID != DC1MemberB {
		return Scenario{}, invalid("DC-1 is %s then %s, got %s then %s", DC1MemberA, DC1MemberB, a.FaultID, b.FaultID)
	}
	if a.Target.Service == "" || a.Target.Service == b.Target.Service || a.Target.ProviderRef == b.Target.ProviderRef {
		return Scenario{}, invalid("DC-1 members need two different target services and provider targets")
	}
	if !healthyLoadProfileTraffic(p) || knownTraffic(p) {
		return Scenario{}, invalid("traffic %+v is not a Factory-v4 load-profile plan", p)
	}
	s := Scenario{
		ID:      E4,
		Version: FactoryCompoundVersion,
		Plan: faulted(episode.RelationshipCausalChain,
			schedule(a, CompoundAOffset, CompoundTTL),
			schedule(b, CompoundBOffset, CompoundTTL)),
		Faults: []FaultChoice{a, b},
	}
	s.Plan.Traffic = p

	return build(s)
}

// checkFactoryCompound pins what a FactoryCompoundVersion scenario is.
func (s Scenario) checkFactoryCompound() error {
	p := s.Plan
	want := []struct {
		id     string
		offset time.Duration
	}{{DC1MemberA, CompoundAOffset}, {DC1MemberB, CompoundBOffset}}
	switch {
	case s.ID != E4 || p.Arm != episode.ArmFaulted || p.Relationship != episode.RelationshipCausalChain || len(p.Faults) != 2 || s.Edge != EdgeNone:
		return invalid("version %d is the two-fault causal_chain DC-1 scenario E4", FactoryCompoundVersion)
	case !healthyLoadProfileTraffic(p.Traffic) || knownTraffic(p.Traffic):
		return invalid("version %d traffic must be a Factory-v4 load-profile plan", FactoryCompoundVersion)
	case s.Timing != CompoundTiming:
		return invalid("version %d timing must be the compound timing", FactoryCompoundVersion)
	}
	for i, w := range want {
		f := p.Faults[i]
		if f.FaultID != w.id || f.Offset != w.offset || f.TTL != CompoundTTL || f.Expected != episode.ExpectedRequired {
			return invalid("version %d fault %d must be %s at %s for %s, REQUIRED", FactoryCompoundVersion, i, w.id, w.offset, CompoundTTL)
		}
	}
	if len(s.Faults) != 2 || s.Faults[0].Target.Service == s.Faults[1].Target.Service || s.Faults[0].Target.ProviderRef == s.Faults[1].Target.ProviderRef {
		return invalid("version %d members need two different targets", FactoryCompoundVersion)
	}

	return nil
}

// isCompound reports whether the scenario is DC-1 (FactoryCompoundVersion).
func (s Scenario) isCompound() bool { return s.Version == FactoryCompoundVersion }

// CallerSlot, DependentProof and the entry bases are the leaf package's
// (internal/dc1), shared with the selector.
type (
	CallerSlot     = dc1.CallerSlot
	DependentProof = dc1.DependentProof
)

const (
	EntryBasisDeclared   = dc1.EntryBasisDeclared
	EntryBasisStructural = dc1.EntryBasisStructural
)

// ErrDependenceUnproven reports a DC-1 pair the materialized world's own
// dependency graph does not prove (refused before anything is deployed).
var ErrDependenceUnproven = fmt.Errorf("%w: %w", ErrRunner, dc1.ErrUnproven)

// ProveDependent is dc1.ProveDependent (the DC-1 topology rule, the
// structural inverse of proveIndependent), as a runner error.
func ProveDependent(slots map[string]config.SlotGroundTruth, x, y string, declared []string) (DependentProof, error) {
	p, err := dc1.ProveDependent(slots, x, y, declared, nil)
	if err != nil {
		return DependentProof{}, fmt.Errorf("%w: %v", ErrDependenceUnproven, err)
	}

	return p, nil
}

// proveDC1 is the run-time proof: the scenario's two bindings, A's service
// as X and B's service as Y, before anything is deployed or injected.
func proveDC1(slots map[string]config.SlotGroundTruth, faults []FaultChoice) (DependentProof, error) {
	if len(faults) != 2 || faults[0].FaultID != DC1MemberA || faults[1].FaultID != DC1MemberB || faults[1].Target.Slot != "" {
		return DependentProof{}, fmt.Errorf("%w: DC-1 binds %s then %s (no slot on the crashed service)", ErrDependenceUnproven, DC1MemberA, DC1MemberB)
	}

	return ProveDependent(slots, faults[0].Target.Service, faults[1].Target.Service, nil)
}
