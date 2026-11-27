package episode

import (
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/psekashyap/odys/arena/internal/trafficprofile"
)

// EpisodeArm distinguishes healthy episodes (empty fault set) from faulted
// ones. Both traverse the identical episode path.
type EpisodeArm string

const (
	ArmHealthy EpisodeArm = "HEALTHY"
	ArmFaulted EpisodeArm = "FAULTED"
)

// HealthyVariant names a legitimate healthy operating condition. Healthy
// variants may legitimately show elevated p95, higher CPU, nonzero queue
// depth, bounded consumer lag, occasional redelivery and varying cache hit
// ratio; none of these is automatically a fault. A variant constrains the
// traffic shape only.
type HealthyVariant string

const (
	VariantSteady HealthyVariant = "STEADY"
	VariantHigh   HealthyVariant = "HIGH_LOAD"
	VariantBursty HealthyVariant = "BURSTY"
	VariantRamp   HealthyVariant = "RAMPING"
)

var healthyVariantTraffic = map[HealthyVariant][]trafficprofile.Kind{
	VariantSteady: {trafficprofile.Low, trafficprofile.Normal},
	VariantHigh:   {trafficprofile.HighSafe},
	VariantBursty: {trafficprofile.Burst},
	VariantRamp:   {trafficprofile.Ramp},
}

// CompoundRelationship relates the faults of a multi-fault plan. For
// causal_chain the schedule order is the causal order.
type CompoundRelationship string

const (
	RelationshipCausalChain CompoundRelationship = "causal_chain"
	RelationshipIndependent CompoundRelationship = "independent"
	RelationshipNone        CompoundRelationship = ""
)

// FaultSchedule places one fault on the observation timeline.
type FaultSchedule struct {
	FaultID  string
	Offset   time.Duration // from start of OBSERVING
	TTL      time.Duration
	Expected ExpectedEffect
}

func (s FaultSchedule) end() time.Duration { return s.Offset + s.TTL }

type EpisodePlan struct {
	ID                string
	Arm               EpisodeArm
	Variant           HealthyVariant // healthy arm only
	Traffic           trafficprofile.Profile
	ObservationWindow time.Duration
	Faults            []FaultSchedule
	Relationship      CompoundRelationship // required iff len(Faults) >= 2
}

type PlanErrorKind string

const (
	PlanHealthyWithFaults     PlanErrorKind = "HEALTHY_PLAN_WITH_FAULTS"
	PlanScheduleExceedsWindow PlanErrorKind = "SCHEDULE_EXCEEDS_WINDOW"
	PlanInvalidFaultID        PlanErrorKind = "INVALID_FAULT_ID"
	PlanDuplicateFaultID      PlanErrorKind = "DUPLICATE_FAULT_ID"
	PlanInvalidOverlap        PlanErrorKind = "INVALID_OVERLAP_SEMANTICS"
	PlanMalformed             PlanErrorKind = "MALFORMED_PLAN"
)

// PlanError is the typed structural-validation error. Match a class with
// errors.Is against the Err* sentinels.
type PlanError struct {
	Kind    PlanErrorKind
	FaultID string
	Detail  string
}

var (
	ErrHealthyPlanWithFaults = &PlanError{Kind: PlanHealthyWithFaults}
	ErrScheduleExceedsWindow = &PlanError{Kind: PlanScheduleExceedsWindow}
	ErrInvalidFaultID        = &PlanError{Kind: PlanInvalidFaultID}
	ErrDuplicateFaultID      = &PlanError{Kind: PlanDuplicateFaultID}
	ErrInvalidOverlap        = &PlanError{Kind: PlanInvalidOverlap}
	ErrMalformedPlan         = &PlanError{Kind: PlanMalformed}
)

func (e *PlanError) Error() string {
	if e.FaultID != "" {
		return fmt.Sprintf("episode plan %s (fault %q): %s", e.Kind, e.FaultID, e.Detail)
	}

	return fmt.Sprintf("episode plan %s: %s", e.Kind, e.Detail)
}

func (e *PlanError) Is(target error) bool {
	var t *PlanError
	if !errors.As(target, &t) {
		return false
	}

	return t.Kind == e.Kind
}

var faultIDPattern = regexp.MustCompile(`^F-[A-Z0-9]+(-[A-Z0-9]+)*$`)

// Validate owns structural correctness only. It does not consult any
// registry or qualification state; admission is a later checkpoint.
func (p EpisodePlan) Validate() error {
	fail := func(kind PlanErrorKind, id, format string, args ...any) error {
		return &PlanError{Kind: kind, FaultID: id, Detail: fmt.Sprintf(format, args...)}
	}

	if p.ID == "" {
		return fail(PlanMalformed, "", "empty plan ID")
	}
	if p.ObservationWindow <= 0 {
		return fail(PlanMalformed, "", "observation window must be positive")
	}
	if err := p.Traffic.Validate(); err != nil {
		return fail(PlanMalformed, "", "%v", err)
	}

	switch p.Arm {
	case ArmHealthy:
		if len(p.Faults) != 0 {
			return fail(PlanHealthyWithFaults, "", "healthy plan carries %d fault(s)", len(p.Faults))
		}
		if p.Relationship != RelationshipNone {
			return fail(PlanMalformed, "", "healthy plan carries a relationship")
		}
		kinds, ok := healthyVariantTraffic[p.Variant]
		if !ok {
			return fail(PlanMalformed, "", "unknown healthy variant %q", p.Variant)
		}
		for _, k := range kinds {
			if k == p.Traffic.Kind {
				return nil
			}
		}

		return fail(PlanMalformed, "", "variant %s does not admit traffic %s", p.Variant, p.Traffic.Kind)
	case ArmFaulted:
		if p.Variant != "" {
			return fail(PlanMalformed, "", "faulted plan carries healthy variant %q", p.Variant)
		}
		if len(p.Faults) == 0 {
			return fail(PlanMalformed, "", "faulted plan has no faults")
		}
	default:
		return fail(PlanMalformed, "", "unknown arm %q", p.Arm)
	}

	seen := map[string]bool{}
	for _, f := range p.Faults {
		if !faultIDPattern.MatchString(f.FaultID) {
			return fail(PlanInvalidFaultID, f.FaultID, "does not match %s", faultIDPattern)
		}
		if seen[f.FaultID] {
			return fail(PlanDuplicateFaultID, f.FaultID, "scheduled more than once")
		}
		seen[f.FaultID] = true

		if !f.Expected.Valid() {
			return fail(PlanMalformed, f.FaultID, "invalid expected effect %q", f.Expected)
		}
		if f.Offset < 0 || f.TTL <= 0 {
			return fail(PlanMalformed, f.FaultID, "offset must be >= 0 and TTL > 0")
		}
		if f.end() > p.ObservationWindow {
			return fail(PlanScheduleExceedsWindow, f.FaultID,
				"ends at %s beyond observation window %s", f.end(), p.ObservationWindow)
		}
	}

	return p.validateOverlap(fail)
}

func (p EpisodePlan) validateOverlap(
	fail func(PlanErrorKind, string, string, ...any) error,
) error {
	if len(p.Faults) < 2 {
		if p.Relationship != RelationshipNone {
			return fail(PlanInvalidOverlap, "", "relationship %q on a plan with %d fault(s)", p.Relationship, len(p.Faults))
		}

		return nil
	}

	switch p.Relationship {
	case RelationshipIndependent:
		return nil // any timing, overlapping or not, is structurally legal
	case RelationshipCausalChain:
		// Schedule order is causal order: each fault must start strictly
		// after its cause and while the cause is still active.
		for i := 1; i < len(p.Faults); i++ {
			prev, cur := p.Faults[i-1], p.Faults[i]
			if cur.Offset <= prev.Offset {
				return fail(PlanInvalidOverlap, cur.FaultID, "causal effect does not start after its cause %s", prev.FaultID)
			}
			if cur.Offset >= prev.end() {
				return fail(PlanInvalidOverlap, cur.FaultID, "causal effect starts after cause %s has ended", prev.FaultID)
			}
		}

		return nil
	default:
		return fail(PlanInvalidOverlap, "", "multi-fault plan needs relationship causal_chain or independent, got %q", p.Relationship)
	}
}

// NewEpisode builds a CP1 Episode whose scheduler carries one lifecycle per
// scheduled fault. The plan must validate.
func (p EpisodePlan) NewEpisode() (*Episode, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}

	faults := make([]*FaultLifecycle, 0, len(p.Faults))
	for _, f := range p.Faults {
		lc, err := NewFaultLifecycle(f.FaultID, f.Expected)
		if err != nil {
			return nil, err
		}
		faults = append(faults, lc)
	}

	scheduler, err := NewInterventionScheduler(faults...)
	if err != nil {
		return nil, err
	}

	return NewEpisode(p.ID, scheduler)
}
