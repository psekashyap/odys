package episodeharness

import (
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
)

// E3 front-door rate override (COMPOUND-IC-V2, prospective; nothing selects
// it yet).
//
// A built-in E3 runs the fixed Traffic tier, a constant 10 rps front door,
// which exceeds guard v4's 3.0 rps ingress ceiling by construction. The
// override is the SAME mechanism the E2 fault overlay uses
// (WithFactoryLoadTraffic): the world's own closed Factory-v4 load-profile
// plan replaces the tier and the scenario takes a version of its own. The
// E3 shape, its schedule (a [2m,6m), b [4m,8m), overlap [4m,6m)), the
// independent relationship, DefaultTiming, the telemetry policy, the
// onset rule (MinBaselineBeforeOnset) and the bindings are unchanged; only
// the traffic plan and the version change. Every existing scenario -- every
// v4 E3 included -- keeps its version, plan ID and digest byte for byte, so
// without the override nothing changes.

// FactoryIndependentCompoundVersion is the harness scenario version of an E3
// independent compound under a Factory-v4 load-profile traffic plan.
const FactoryIndependentCompoundVersion = 7

// IndependentCompoundIngressCeilingRPS is guard v4's front-door ceiling
// (guardbridge.Ceilings["ingress_rps_max"], pinned by a test). The override
// never requests a higher rate at any instant: a steady plan's rate, or a
// burst plan's peak, must not exceed it. The planner's own margins
// (0.9 x ceiling, the completion-burst factors and P3-D10) are stricter and
// stay the traffic-budget tool's business.
const IndependentCompoundIngressCeilingRPS = 3.0

// e3Schedule is NewE3's schedule, which the override never moves.
var e3Schedule = []struct{ offset, ttl time.Duration }{
	{2 * time.Minute, 4 * time.Minute},
	{4 * time.Minute, 4 * time.Minute},
}

// planPeakRPS is the highest instantaneous arrival rate a plan requests.
func planPeakRPS(p trafficprofile.Profile) float64 { return max(p.BaseRPS, p.PeakRPS) }

// isIndependentCompoundShape reports whether s is the two-fault E3 shape
// the override applies to.
func (s Scenario) isIndependentCompoundShape() bool {
	p := s.Plan

	return s.ID == E3 && p.Arm == episode.ArmFaulted && p.Relationship == episode.RelationshipIndependent &&
		len(p.Faults) == 2 && len(s.Faults) == 2 && s.Edge == EdgeNone
}

// withIndependentCompoundLoadTraffic is WithFactoryLoadTraffic's E3 branch.
func (s Scenario) withIndependentCompoundLoadTraffic(p trafficprofile.Profile) (Scenario, error) {
	if !healthyLoadProfileTraffic(p) || knownTraffic(p) {
		return Scenario{}, invalid("traffic %+v is not a Factory-v4 load-profile plan", p)
	}
	if planPeakRPS(p) > IndependentCompoundIngressCeilingRPS {
		return Scenario{}, invalid("an E3 load-profile plan peaks at %.3f rps, above the guard's %.1f rps ingress ceiling",
			planPeakRPS(p), IndependentCompoundIngressCeilingRPS)
	}
	s.Plan.Traffic = p
	s.Version = FactoryIndependentCompoundVersion

	return build(s)
}

// checkFactoryIndependentCompound pins what a
// FactoryIndependentCompoundVersion scenario is.
func (s Scenario) checkFactoryIndependentCompound() error {
	p := s.Plan
	switch {
	case !s.isIndependentCompoundShape():
		return invalid("version %d is the two-fault independent E3 scenario", FactoryIndependentCompoundVersion)
	case !healthyLoadProfileTraffic(p.Traffic) || knownTraffic(p.Traffic):
		return invalid("version %d traffic must be a Factory-v4 load-profile plan", FactoryIndependentCompoundVersion)
	case planPeakRPS(p.Traffic) > IndependentCompoundIngressCeilingRPS:
		return invalid("version %d traffic must not exceed %.1f rps at its peak", FactoryIndependentCompoundVersion, IndependentCompoundIngressCeilingRPS)
	case s.Timing != DefaultTiming:
		return invalid("version %d timing must be the default timing", FactoryIndependentCompoundVersion)
	}
	for i, w := range e3Schedule {
		f := p.Faults[i]
		if f.Offset != w.offset || f.TTL != w.ttl || f.Expected != episode.ExpectedRequired {
			return invalid("version %d fault %d must keep NewE3's schedule, REQUIRED", FactoryIndependentCompoundVersion, i)
		}
	}
	if s.Faults[0].Target.Service == s.Faults[1].Target.Service || s.Faults[0].Target.ProviderRef == s.Faults[1].Target.ProviderRef {
		return invalid("version %d members need two different target services and provider targets", FactoryIndependentCompoundVersion)
	}

	return nil
}
