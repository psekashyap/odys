package episodeharness

import (
	"github.com/psekashyap/odys/arena/internal/episode"
)

// E3 v10: the independent compound with an F01 member (PROPOSED release
// candidate v10).
//
// In a version-4 E3 the F-POD-CRASH member overlaps the other member, so it
// keeps its planned interval (runner.go: adaptive needs !overlapsAnother or
// compoundAdaptiveMember, and the member rule was DC-1 only). Its RECOVERY
// phase therefore starts at the journal removal, the replacement's Ready
// instant seconds after the kill, and every recovery read
// (actuator/base.go VerifyRecovery: !present && Exercised > 0 &&
// Affected == 0) counts the crash's own transient failed calls that callers
// complete after that instant: RECOVERY_NOT_OBSERVED by construction (sealed
// IC-2 ep-5e0001865e5e5e5e5e5e, 3 failed calls of the only caller in
// +0..13 s, clearance +3 s).
//
// Version 10 is NewE3's shape, schedule (a [2m, 6m), b [4m, 8m)), traffic
// tier, DefaultTiming, telemetry and onset rule, with one rule added: the F01
// member rule (C13_ADAPTIVE_EFFECT_MEMBER_V1, compoundAdaptiveMember) for
// member b, the self-clearing CONTROLLER_RECONCILE F-POD-CRASH. b runs the
// C13 single-family adaptive EFFECT phase with C13's unchanged criterion;
// its RECOVERY phase starts where that established phase ended (the DEF-033
// EFFECT_END anchor, recoveryStart) and an upgrade of the controller's
// RECOVERY_NOT_OBSERVED rests only on the C13 anchored confirmation
// (confirmAnchoredRecovery, scientificRecovery). The crash's transient
// failed calls stay in b's EFFECT evidence ([applied, effect end)); nothing
// is deleted or relabelled, and a recovery the anchored read does not
// observe stays RECOVERY_NOT_OBSERVED. Member a keeps its planned interval
// (an adaptive a would end the overlap). Every version-4 and version-7 E3
// keeps its plan ID and digest byte for byte (pinned by a test).

// IndependentF01MemberVersion is the harness scenario version of the E3
// independent compound whose second member is an F01 member.
const IndependentF01MemberVersion = 10

// NewE3IndependentF01Member is NewE3 at IndependentF01MemberVersion: a, then
// the F-POD-CRASH member b, on two different services and provider targets.
// Admission is unchanged (EPISODE_PLAN / FACTORY gate).
func NewE3IndependentF01Member(a, b FaultChoice) (Scenario, error) {
	if b.FaultID != DC1MemberB || a.FaultID == DC1MemberB {
		return Scenario{}, invalid("version %d is a member then a %s member, got %s then %s", IndependentF01MemberVersion, DC1MemberB, a.FaultID, b.FaultID)
	}

	return build(Scenario{
		ID:      E3,
		Version: IndependentF01MemberVersion,
		Plan: faulted(episode.RelationshipIndependent,
			schedule(a, e3Schedule[0].offset, e3Schedule[0].ttl),
			schedule(b, e3Schedule[1].offset, e3Schedule[1].ttl)),
		Faults: []FaultChoice{a, b},
	})
}

// checkIndependentF01Member pins what an IndependentF01MemberVersion
// scenario, or its FactoryIndependentF01MemberVersion load-profile overlay,
// is.
func (s Scenario) checkIndependentF01Member() error {
	p := s.Plan
	v := s.Version
	switch {
	case !s.isIndependentCompoundShape():
		return invalid("version %d is the two-fault independent E3 scenario", v)
	case s.Timing != DefaultTiming:
		return invalid("version %d timing must be the default timing", v)
	}
	// Version 10 runs a common tier, its load-profile overlay (13) the
	// world's plan (compound_load_traffic.go); neither carries options.
	if err := s.checkCompoundTraffic(IndependentF01MemberVersion); err != nil {
		return err
	}
	for i, w := range e3Schedule {
		f := p.Faults[i]
		if f.Offset != w.offset || f.TTL != w.ttl || f.Expected != episode.ExpectedRequired {
			return invalid("version %d fault %d must keep NewE3's schedule, REQUIRED", v, i)
		}
	}
	if p.Faults[0].FaultID == DC1MemberB || p.Faults[1].FaultID != DC1MemberB {
		return invalid("version %d member b is %s and member a is not", v, DC1MemberB)
	}
	if err := reconcilingMember(provisionalCatalog(), p.Faults[1].FaultID, v); err != nil {
		return err
	}
	if s.Faults[0].Target.Service == s.Faults[1].Target.Service || s.Faults[0].Target.ProviderRef == s.Faults[1].Target.ProviderRef {
		return invalid("version %d members need two different target services and provider targets", v)
	}

	return nil
}
