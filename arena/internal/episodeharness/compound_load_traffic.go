package episodeharness

import (
	"fmt"

	"github.com/psekashyap/odys/arena/internal/trafficprofile"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// Compound load-profile overlays (COMPOUND-LP).
//
// The E3 F01-member compound (IndependentF01MemberVersion, 10) and the
// deferred-recovery E4 causal chain (CausalChainVersion, 11) run the fixed
// Traffic tier: a 10 rps steady plan the executor deploys at the world's
// safe peak (liveworld's episode traffic clamp), above the world's own
// healthy load-profile rate. Every single-fault Factory episode instead runs
// its world's own load-profile plan (FactoryFaultVersion, the E2 backstop
// overlay), so its traffic stays at the profile's (sub-) rps rate and inside
// the guard's ceilings with room to spare.
//
// The overlay is the SAME mechanism (WithFactoryLoadTraffic): the world's
// own closed Factory-v4 load-profile plan replaces the tier, bounded to the
// guard's front-door ceiling at every instant (as the E3 overlay, version
// 7), and the scenario takes a version of its own:
//
//   - FactoryIndependentF01MemberVersion (13) is version 10 under the plan;
//   - FactoryCausalChainVersion (14) is version 11 under the plan.
//
// Each keeps its base version's shape, schedule, timing (DefaultTiming /
// CompoundTiming), telemetry policy, onset rule and run-time rules (the F01
// member rule; for 14 also the O2 deferral and its records) byte for byte;
// only the traffic plan and the version change. Every version-10 and
// version-11 scenario keeps its plan ID and digest.

const (
	// FactoryIndependentF01MemberVersion is the harness scenario version of
	// the E3 F01-member compound (IndependentF01MemberVersion) under its
	// world's Factory-v4 load-profile traffic plan.
	FactoryIndependentF01MemberVersion = 13
	// FactoryCausalChainVersion is the harness scenario version of the
	// deferred-recovery E4 causal chain (CausalChainVersion) under its
	// world's Factory-v4 load-profile traffic plan.
	FactoryCausalChainVersion = 14
)

// isIndependentF01Member: s is the E3 F01-member compound, at its tier
// (version 10) or under its world's load-profile plan (version 13).
func (s Scenario) isIndependentF01Member() bool {
	return s.Version == IndependentF01MemberVersion || s.Version == FactoryIndependentF01MemberVersion
}

// isCausalChain: s is the deferred-recovery E4 causal chain, at its tier
// (version 11) or under its world's load-profile plan (version 14).
func (s Scenario) isCausalChain() bool {
	return s.Version == CausalChainVersion || s.Version == FactoryCausalChainVersion
}

// DrivesWorldLoadProfile reports whether s's traffic is, by construction,
// its episode world's own load-profile plan: the E2 backstop overlay
// (FactoryFaultVersion), the E3 overlay (FactoryIndependentCompoundVersion)
// the compound overlays (FactoryIndependentF01MemberVersion,
// FactoryCausalChainVersion) and the healthy controls (FactoryHealthyVersion,
// FactoryHarmlessDeployVersion, FactoryTrafficSurgeVersion). Such an episode deploys the world's
// load-profile spec, never a steady plan rate.
func (s Scenario) DrivesWorldLoadProfile() bool {
	switch s.Version {
	case FactoryFaultVersion, FactoryIndependentCompoundVersion, FactoryIndependentF01MemberVersion, FactoryCausalChainVersion,
		FactoryHealthyVersion, FactoryHarmlessDeployVersion, FactoryTrafficSurgeVersion:
		return true
	}

	return false
}

// compoundLoadTrafficProblem is nil when p is a closed Factory-v4
// load-profile plan a compound overlay may run: never a common tier, and
// never above the guard's front-door ceiling at any instant (a steady plan's
// rate, a burst plan's peak).
func compoundLoadTrafficProblem(p trafficprofile.Profile) error {
	if !healthyLoadProfileTraffic(p) || knownTraffic(p) {
		return invalid("traffic %+v is not a Factory-v4 load-profile plan", p)
	}
	if planPeakRPS(p) > IndependentCompoundIngressCeilingRPS {
		return invalid("a compound load-profile plan peaks at %.3f rps, above the guard's %.1f rps ingress ceiling",
			planPeakRPS(p), IndependentCompoundIngressCeilingRPS)
	}

	return nil
}

// CompoundLoadTraffic is the traffic plan a compound overlay of world runs
// (WithFactoryLoadTraffic on an E3 version 4 or 10 or an E4 version 11): the
// world's own load-profile plan, or why no overlay of it can run (no load
// profile, an ineligible one, or a plan above the ingress ceiling). arena-gate
// factory-run overlays with it; factory-plan reports it, so the planner judges
// exactly the plan the executor drives.
func CompoundLoadTraffic(world worldgen.WorldSpec) (trafficprofile.Profile, error) {
	if world.LoadProfile == nil {
		return trafficprofile.Profile{}, fmt.Errorf("the episode world has no load profile")
	}
	p, err := world.LoadProfile.TrafficProfile()
	if err != nil {
		return trafficprofile.Profile{}, fmt.Errorf("episode world load profile has no traffic plan: %w", err)
	}
	if err := compoundLoadTrafficProblem(p); err != nil {
		return trafficprofile.Profile{}, err
	}

	return p, nil
}

// withCompoundLoadTraffic is WithFactoryLoadTraffic's branch for the
// versioned compounds: version 10 becomes 13, version 11 becomes 14.
func (s Scenario) withCompoundLoadTraffic(p trafficprofile.Profile, version int) (Scenario, error) {
	if err := compoundLoadTrafficProblem(p); err != nil {
		return Scenario{}, err
	}
	s.Plan.Traffic = p
	s.Version = version

	return build(s)
}

// checkCompoundTraffic: a version-10 or version-11 scenario runs a common
// tier; its overlay (13, 14) runs a load-profile plan within the ingress
// ceiling. Neither carries experiment options.
func (s Scenario) checkCompoundTraffic(tierVersion int) error {
	switch {
	case s.Experiment != nil:
		return invalid("version %d carries no experiment options", s.Version)
	case s.Version == tierVersion && !knownTraffic(s.Plan.Traffic):
		return invalid("version %d runs a common traffic tier", s.Version)
	case s.Version != tierVersion:
		return compoundLoadTrafficProblem(s.Plan.Traffic)
	}

	return nil
}
