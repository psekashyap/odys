package episodeharness

import (
	"context"
	"time"

	"github.com/psekashyap/odys/arena/internal/dc1"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
)

// E4 v11: the deferred-recovery causal chain (PROPOSED release candidate
// v10). It succeeds the unreleased
// E4 v9 candidate: the run-time
// rules are v9's, the record contract changed (the recorded deferral reason,
// the version-bound manifest anchor, the asserted effect-member recovery
// mode). Version 9 is retired: no constructor builds it, and Validate, the
// executor and the manifest validator refuse it.
//
// The version-4 E4 schedule (cause [2m, 8m), effect [4m, 7m)) puts the whole
// recovery read of a self-clearing F-POD-CRASH effect member inside the
// still-active cause on its caller (sealed DC-2 ep-5e0000b55e5e5e5e5e5e:
// RECOVERY_NOT_OBSERVED). Version 11 keeps that schedule byte for byte and
// applies the release's existing DC-1 rules to the effect member:
//
//   - the F01 member rule (dc1.MemberRule, C13_ADAPTIVE_EFFECT_MEMBER_V1):
//     the effect member runs the C13 adaptive EFFECT phase;
//   - the O2 deferral (dc1.DrainRule, otherMemberNotRemoved): its recovery
//     read does not open while the cause is not removed; it opens
//     CausalChainPostCauseOffset after the cause's journal removal
//     (RecoveryAnchorAfterCauseRemoval), so the full recovery observation
//     runs on post-cause traffic only;
//   - CompoundTiming (the 5 m compound recovery grace), so the deferred
//     read finishes inside the deterministic schedule.
//
// The evaluator, the controller and VerifyRecovery are unchanged: the
// controller still verifies [removed, now) and a recovery the post-cause
// read does not observe stays RECOVERY_NOT_OBSERVED. A version-4 E4 is
// untouched (its plan ID and digest are pinned by a test).

// CausalChainVersion is the harness scenario version of the deferred-recovery
// E4 causal chain.
const CausalChainVersion = 11

// RetiredCausalChainVersion is the unreleased E4 v9 candidate's version. Its
// record contract changed in CausalChainVersion, so it is never reused: no
// constructor builds it and Validate refuses it (it is not a known version).
const RetiredCausalChainVersion = 9

const (
	// RecoveryAnchorAfterCauseRemoval marks a version-11 effect member's
	// RECOVERY phase that starts CausalChainPostCauseOffset after the cause
	// member's journal removal instead of at its own clearance.
	RecoveryAnchorAfterCauseRemoval = "AFTER_CAUSE_REMOVAL"
	// CausalChainPostCauseOffset is DC-1's POST read offset (q01c
	// INTERFACE.md 4): calls in flight across the cause's removal complete
	// before the post-cause recovery read opens.
	CausalChainPostCauseOffset = dc1.PostReadOffset
	// CriterionCauseNotRemoved is the recovery deferral reason of a
	// version-11 effect member whose cause was not removed (or whose removal
	// is not dated) by its bound: no post-cause read exists, so none can
	// credit a recovery (fail closed). It is recorded as the member's
	// FaultPhases.RecoveryDeferral, which the scientific outcome never
	// overwrites (review E4V9 MINOR-2).
	CriterionCauseNotRemoved = "DEFERRED_CAUSE_NOT_REMOVED"
)

// E4 schedule (shared with NewE4 so the two can never drift).
const (
	e4CauseOffset  = 2 * time.Minute
	e4CauseTTL     = 6 * time.Minute
	e4EffectOffset = 4 * time.Minute
	e4EffectTTL    = 3 * time.Minute
)

// NewE4DeferredEffectRecovery is NewE4's causal chain at CausalChainVersion:
// the same schedule, CompoundTiming, and an F-POD-CRASH effect member whose
// recovery is read on post-cause traffic only. The cause may be any other
// provisional actuator. Admission is unchanged (EPISODE_PLAN / FACTORY gate).
func NewE4DeferredEffectRecovery(cause, effect FaultChoice) (Scenario, error) {
	if effect.FaultID != DC1MemberB || cause.FaultID == DC1MemberB {
		return Scenario{}, invalid("version %d is a cause then a %s effect member, got %s then %s", CausalChainVersion, DC1MemberB, cause.FaultID, effect.FaultID)
	}

	return build(Scenario{
		ID:      E4,
		Version: CausalChainVersion,
		Plan: faulted(episode.RelationshipCausalChain,
			schedule(cause, e4CauseOffset, e4CauseTTL),
			schedule(effect, e4EffectOffset, e4EffectTTL)),
		Faults: []FaultChoice{cause, effect},
	})
}

// checkCausalChain pins what a CausalChainVersion scenario, or its
// FactoryCausalChainVersion load-profile overlay, is.
func (s Scenario) checkCausalChain() error {
	p := s.Plan
	v := s.Version
	switch {
	case s.ID != E4 || p.Arm != episode.ArmFaulted || p.Relationship != episode.RelationshipCausalChain || len(p.Faults) != 2 || s.Edge != EdgeNone:
		return invalid("version %d is the two-fault causal_chain scenario E4", v)
	case s.Timing != CompoundTiming:
		return invalid("version %d timing must be the compound timing", v)
	}
	// Version 11 runs a common tier, its load-profile overlay (14) the
	// world's plan (compound_load_traffic.go); neither carries options.
	if err := s.checkCompoundTraffic(CausalChainVersion); err != nil {
		return err
	}
	c, f := p.Faults[0], p.Faults[1]
	if c.FaultID == DC1MemberB || c.Offset != e4CauseOffset || c.TTL != e4CauseTTL || f.FaultID != DC1MemberB || f.Offset != e4EffectOffset ||
		f.TTL != e4EffectTTL || c.Expected != episode.ExpectedRequired || f.Expected != episode.ExpectedRequired {
		return invalid("version %d is a cause at %s for %s then %s at %s for %s, REQUIRED", v, e4CauseOffset, e4CauseTTL, DC1MemberB, e4EffectOffset, e4EffectTTL)
	}
	// review E4V9 MINOR-5: the deferral is defined for a self-clearing
	// CONTROLLER_RECONCILE effect member; the catalog must declare it so (the
	// runner re-checks the registry's declared mode, f01EffectMember).
	if err := reconcilingMember(provisionalCatalog(), f.FaultID, v); err != nil {
		return err
	}
	// The deferred read fits the window at the latest onset: cause end +
	// the largest shift + the post-cause offset + the recovery observation.
	_, high, ok := onsetBounds(s)
	if !ok {
		high = 0
	}
	if end := c.Offset + c.TTL + high + CausalChainPostCauseOffset + s.Timing.RecoveryObservation; end > p.ObservationWindow {
		return invalid("version %d post-cause recovery read ends at %s, after the window %s", v, end, p.ObservationWindow)
	}

	return nil
}

// reconcilingMember: the catalog declares id with the self-clearing
// CONTROLLER_RECONCILE recovery mode the F01 member rule and the deferral
// are defined for.
func reconcilingMember(catalog map[string]actuator.Definition, id string, version int) error {
	if def, ok := catalog[id]; !ok || def.RecoveryMode != fault.ControllerReconcile {
		return invalid("version %d member %s must be a self-clearing %s actuator", version, id, fault.ControllerReconcile)
	}

	return nil
}

// hasEffectMemberRule: the scenario applies the F01 member rule
// (C13_ADAPTIVE_EFFECT_MEMBER_V1) to its last member: DC-1 (version 6), the
// E3 F01-member variant (version 10, and its load-profile overlay 13) and
// the deferred-recovery E4 (version 11, and its load-profile overlay 14).
//
// Version 11 keeps the adaptive EFFECT phase (review E4V9 MINOR-6, decided
// from the code): F1-03 (runner.go) turns a terminal OBSERVED into
// UNVERIFIABLE only when no adaptive check held. Every adaptive window is
// [applied, now), checked from EffectMinEvidence after application; the
// terminal window is [applied, ClearedAt), so every check at or after the
// clearance (for a crash whose replacement is Ready within the minimum
// evidence: every check) contains the terminal window. The actuator's effect
// sample counts the calls inside its window (base.go ObserveEffect: OBSERVED
// iff Affected > 0), so a terminal OBSERVED implies every such check
// OBSERVED and the phase is established (the window's EffectConsecutive
// checks fit: the effect TTL is 3 m, the minimum evidence 60 s). A cause that suppresses the effect's caller completely leaves
// no affected call in any window: the effect is then honestly NOT_OBSERVED,
// never UNVERIFIABLE. The planned interval would instead read only
// [applied, ClearedAt) and drop the crash's failed calls that complete after
// the clearance from the EFFECT evidence.
func (s Scenario) hasEffectMemberRule() bool {
	return s.isCompound() || s.isIndependentF01Member() || s.isCausalChain()
}

// f01EffectMember: id is the last of exactly two members, F-POD-CRASH,
// declared self-clearing CONTROLLER_RECONCILE by the registry.
func (e *episodeRun) f01EffectMember(id string) bool {
	return len(e.plan.Faults) == 2 && id == e.plan.Faults[1].FaultID && id == DC1MemberB && e.modes[id] == fault.ControllerReconcile
}

// defersToCause: id is a version-11 (or version-14) effect member, whose
// recovery read waits for the cause's removal.
func (e *episodeRun) defersToCause(id string) bool {
	return e.sc.isCausalChain() && e.f01EffectMember(id)
}

// awaitCauseRemoval blocks a version-11 effect member's recovery until every
// other member is removed (the O2 predicate otherMemberNotRemoved), bounded
// by compoundRecoveryTimeout, and returns where its RECOVERY phase starts:
// CausalChainPostCauseOffset after the latest journal removal of the other
// members, or start when that is later. ok is false (fail closed) when a
// member is still not removed at the bound or its removal is not dated (a
// RECOVERY_FAILED or ACTUATION_FAILED cause): then no recovery read is taken.
// A cancelled context ends the wait at once with ctx.Err().
func (e *episodeRun) awaitCauseRemoval(ctx context.Context, id string, start time.Time, anchor string) (time.Time, string, bool, error) {
	clock := e.r.Clock
	bound := e.compoundRecoveryTimeout(id, start)
	for {
		if err := ctx.Err(); err != nil {
			return start, anchor, false, err
		}
		if _, active := e.otherMemberNotRemoved(ctx, id); !active {
			break
		}
		now := clock.Now()
		if !now.Before(bound) {
			return start, anchor, false, nil
		}
		next := now.Add(e.sc.Timing.PollInterval)
		if next.After(bound) {
			next = bound
		}
		if err := clock.SleepUntil(ctx, next); err != nil {
			return start, anchor, false, err
		}
	}
	var last time.Time
	for _, g := range e.plan.Faults {
		if g.FaultID == id {
			continue
		}
		rec, err := e.r.Journal.Get(ctx, controlstate.Key{EpisodeID: e.plan.ID, FaultID: g.FaultID})
		if err != nil || rec.RemovedAt.IsZero() {
			return start, anchor, false, nil
		}
		if rec.RemovedAt.After(last) {
			last = rec.RemovedAt
		}
	}
	if s := last.Add(CausalChainPostCauseOffset); s.After(start) {
		return s, RecoveryAnchorAfterCauseRemoval, true, nil
	}

	return start, anchor, true, nil
}
