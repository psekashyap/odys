package episodeharness

import (
	"context"
	"errors"
	"time"

	"github.com/psekashyap/odys/arena/internal/dc1"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// Run-time rules of the C14 DC-1 compound (FactoryCompoundVersion only).
// None of them is reachable from a version 4 or 5 scenario: every hook in
// runner.go is guarded by Scenario.isCompound.

// Machine names recorded in the manifest.
const (
	// CompoundDrainRule is the O2 deferred drain (Q2).
	CompoundDrainRule = dc1.DrainRule
	// CompoundMemberRule is the F01 member semantics.
	CompoundMemberRule = dc1.MemberRule
	// CriterionDrainDeferred is a member's recovery criterion while the
	// other member is not yet removed: the namespace drain is not credited.
	CriterionDrainDeferred = "DRAIN_DEFERRED_OTHER_FAULT_ACTIVE"

	// Compound read windows (the q01c read windows, compound-lane-contract
	// docs/day9/compound/q01c/INTERFACE.md section 4), on sealed instants.
	WindowAOnly   = "A_ONLY"
	WindowBEffect = "B_EFFECT"
	WindowOverlap = "OVERLAP"
	WindowPost    = "POST"

	// Read reasons.
	CompoundNotApplied        = "NOT_APPLIED"
	CompoundReaderUnavailable = "READER_UNAVAILABLE"
)

// DC-1 read-window parameters, pinned by the revision-4 authority's
// compound schedule (b_effect_read_s, post_read_offset_s) and equal to the
// q01c record's member_b.effect_window end (60 s) and
// recovery_observation.start_offset_seconds (20 s).
const (
	DC1BEffectRead    = dc1.BEffectRead
	DC1PostReadOffset = dc1.PostReadOffset
)

// DrainCheckRecord is one evaluation of a DC-1 member's drain term while its
// own recovery criterion held: deferred (another member was not yet
// removed, or its journal was unreadable: fail closed), or the unchanged
// namespace drain probe's answer.
type DrainCheckRecord struct {
	At         time.Time `json:"at"`
	Deferred   bool      `json:"deferred"`
	OtherFault string    `json:"other_fault,omitempty"`
	Drained    bool      `json:"drained"`
	Error      bool      `json:"error,omitempty"`
}

// CompoundWindow is one DC-1 window on sealed instants. Reason is set when
// its instants do not form a non-empty window (nothing is read then).
type CompoundWindow struct {
	Name   string    `json:"name"`
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
	Active []string  `json:"active"`
	Reason string    `json:"reason,omitempty"`
}

// CompoundRead is one member's sealed read of one window: its own
// ObserveEffect over the window (exercised_ops and the affected signal) and
// its own VerifyRecovery over the same window (mutation_present at the read
// instant, after both members are terminal). These are the per-fault
// caller-counter reads (design finding 3) that are otherwise live-only.
type CompoundRead struct {
	Window          string           `json:"window"`
	Start           time.Time        `json:"start"`
	End             time.Time        `json:"end"`
	EffectOutcome   string           `json:"effect_outcome,omitempty"`
	RecoveryOutcome string           `json:"recovery_outcome,omitempty"`
	NaturalEvidence bool             `json:"natural_evidence"`
	TargetReplaced  bool             `json:"target_replaced"`
	Observations    map[string]int64 `json:"observations,omitempty"`
	Reason          string           `json:"reason,omitempty"`
}

// EdgeRead is one window's call-slot counters at the DC-1 observation
// points (X's callers, the X->Y edge, Y's callers), read from the callers'
// own in-pod counters (phases.compound_edges).
type EdgeRead struct {
	Window string                   `json:"window"`
	Start  time.Time                `json:"start"`
	End    time.Time                `json:"end"`
	Counts []provider.CallSlotCount `json:"counts,omitempty"`
	Reason string                   `json:"reason,omitempty"`
}

// CompoundRecord is the episode-level DC-1 record (label side only).
type CompoundRecord struct {
	ScenarioID   string           `json:"scenario_id"`
	Proof        DependentProof   `json:"proof"`
	OnsetShiftNS int64            `json:"onset_shift_ns"`
	DrainRule    string           `json:"drain_rule"`
	MemberRule   string           `json:"member_rule"`
	Windows      []CompoundWindow `json:"windows"`
}

// compoundAdaptiveMember is the F01 member rule (C13_ADAPTIVE_EFFECT_MEMBER_V1):
// DC-1's member B, the self-clearing CONTROLLER_RECONCILE F-POD-CRASH, runs
// the C13 single-family adaptive EFFECT phase although it overlaps A, so it
// gets exactly C13's effect criterion, its recovery request at the effect's
// establishment (after its own removal by the workload controller) and the
// DEF-033 EFFECT_END anchor with the C13 anchored confirmation. A keeps its
// planned interval: an adaptive A would end the overlap. The same rule
// applies to a version-10 E3 F01 member and a version-11 E4 effect member
// (hasEffectMemberRule).
func (e *episodeRun) compoundAdaptiveMember(id string) bool {
	return e.sc.hasEffectMemberRule() && e.f01EffectMember(id)
}

// otherMemberNotRemoved is the O2 deferral predicate: another member of the
// episode is not yet removed (its journal state is not REMOVED,
// RECOVERY_VERIFIED, RECOVERY_FAILED or ACTUATION_FAILED), not journaled
// yet, or its journal is unreadable (fail closed).
func (e *episodeRun) otherMemberNotRemoved(ctx context.Context, id string) (string, bool) {
	for _, g := range e.plan.Faults {
		if g.FaultID == id {
			continue
		}
		rec, err := e.r.Journal.Get(ctx, controlstate.Key{EpisodeID: e.plan.ID, FaultID: g.FaultID})
		if err != nil {
			return g.FaultID, true
		}
		switch rec.State {
		case episode.FaultRemoved, episode.FaultRecoveryVerified, episode.FaultRecoveryFailed, episode.FaultActuationFailed:
			continue
		}

		return g.FaultID, true
	}

	return "", false
}

// compoundRecoveryTimeout is a DC-1 member's adaptive recovery hard timeout:
// max(its recovery start, every other member's planned removal) plus the
// recovery observation, so a drain that cannot be credited while the other
// member is active still gets its full observation after that removal.
func (e *episodeRun) compoundRecoveryTimeout(id string, start time.Time) time.Time {
	hard := start.Add(e.sc.Timing.RecoveryObservation)
	for _, g := range e.plan.Faults {
		if g.FaultID == id {
			continue
		}
		if end := e.t0.Add(g.Offset + g.TTL).Add(e.sc.Timing.RecoveryObservation); end.After(hard) {
			hard = end
		}
	}

	return hard
}

// compoundWindows are DC-1's four read windows on the run's sealed
// instants (a_X / r_X: the journal application and removal instants; r_B is
// Y's replacement Ready): A_ONLY [a_A, a_B), B_EFFECT [a_B, a_B + 60 s),
// OVERLAP [a_B, r_A), POST [max(r_A, r_B) + 20 s, observation end): the
// scientific observation's end (the phases.observation record), not the
// Brain-visible capture window's.
func (e *episodeRun) compoundWindows(window fault.ObservationWindow) []CompoundWindow {
	a, b := e.plan.Faults[0], e.plan.Faults[1]
	ra, rb := e.reports[a.FaultID], e.reports[b.FaultID]
	last := ra.RemovedAt
	if rb.RemovedAt.After(last) {
		last = rb.RemovedAt
	}
	bEffectEnd := time.Time{}
	if !rb.AppliedAt.IsZero() {
		bEffectEnd = rb.AppliedAt.Add(DC1BEffectRead)
	}
	observationEnd := time.Time{}
	if o := e.res.Phases.Observation; o != nil {
		observationEnd = o.End
	}
	_ = window
	postStart := time.Time{}
	if !ra.RemovedAt.IsZero() && !rb.RemovedAt.IsZero() {
		postStart = last.Add(DC1PostReadOffset)
	}
	out := []CompoundWindow{
		{Name: WindowAOnly, Start: ra.AppliedAt, End: rb.AppliedAt, Active: []string{a.FaultID}},
		{Name: WindowBEffect, Start: rb.AppliedAt, End: bEffectEnd, Active: []string{a.FaultID, b.FaultID}},
		{Name: WindowOverlap, Start: rb.AppliedAt, End: ra.RemovedAt, Active: []string{a.FaultID, b.FaultID}},
		{Name: WindowPost, Start: postStart, End: observationEnd, Active: []string{}},
	}
	for i := range out {
		w := &out[i]
		if w.Start.IsZero() || w.End.IsZero() || !w.End.After(w.Start) {
			w.Reason = ConfirmationInvalidWindow
		}
		w.Start, w.End = w.Start.UTC(), w.End.UTC()
	}

	return out
}

// compoundReads takes DC-1's sealed per-window reads once both members are
// terminal and traffic has run to the capture end, before collection and
// teardown: one read per member per window (its own effect read plus its
// own recovery read's mutation_present), and the observation points'
// call-slot counters. A read that cannot be taken is recorded with its
// reason, never as a smaller count; nothing here changes a verdict.
func (e *episodeRun) compoundReads(ctx context.Context, window fault.ObservationWindow) {
	c := e.res.Phases.Compound
	if c == nil {
		return
	}
	c.Windows = e.compoundWindows(window)
	for fi, f := range e.plan.Faults {
		rep := e.reports[f.FaultID]
		resolved, ok := e.admitted.Actuator(f.FaultID)
		reads := make([]CompoundRead, 0, len(c.Windows))
		for _, w := range c.Windows {
			r := CompoundRead{Window: w.Name, Start: w.Start, End: w.End}
			switch {
			case w.Reason != "":
				r.Reason = w.Reason
			case !ok || rep.Journal.EpisodeID == "" || rep.AppliedAt.IsZero():
				r.Reason = CompoundNotApplied
			default:
				ow := fault.ObservationWindow{Start: w.Start, End: w.End}
				h := fault.HandleFromRecord(rep.Journal)
				es, eev, err := resolved.Actuator().ObserveEffect(ctx, h, ow)
				if err != nil {
					r.Reason = ConfirmationVerifyError

					break
				}
				ro, rev, err := resolved.Actuator().VerifyRecovery(ctx, h, ow)
				if err != nil {
					r.Reason = ConfirmationVerifyError

					break
				}
				r.EffectOutcome, r.RecoveryOutcome = string(es), string(ro)
				r.NaturalEvidence = naturalEvidence(eev, fault.EvidenceEffect, ow) && naturalEvidence(rev, fault.EvidenceRecovery, ow)
				r.TargetReplaced = replaced(rep.Journal, eev) || replaced(rep.Journal, rev)
				r.Observations = map[string]int64{}
				for _, o := range eev.Observations {
					r.Observations[o.Signal] = o.Value
				}
				for _, o := range rev.Observations {
					if o.Signal == "mutation_present" {
						r.Observations[o.Signal] = o.Value
					}
				}
			}
			reads = append(reads, r)
		}
		e.res.Phases.Faults[fi].CompoundReads = reads
	}
	e.res.Phases.CompoundEdges = e.edgeReads(ctx, c)
}

// edgeReads reads the call-slot counters of X's callers and of Y's callers
// (which include the X->Y edge slots) over every window.
func (e *episodeRun) edgeReads(ctx context.Context, c *CompoundRecord) []EdgeRead {
	var slots []provider.CallSlotRef
	seen := map[provider.CallSlotRef]bool{}
	for _, cs := range append(append([]CallerSlot(nil), c.Proof.XCallers...), c.Proof.YCallers...) {
		ref := provider.CallSlotRef{Service: cs.Service, Slot: cs.Slot}
		if !seen[ref] {
			seen[ref] = true
			slots = append(slots, ref)
		}
	}
	counter, ok := e.r.Env.Resolver().(provider.CallSlotCounter)
	via := e.sc.Faults[1].Target.ProviderRef
	out := make([]EdgeRead, 0, len(c.Windows))
	for _, w := range c.Windows {
		r := EdgeRead{Window: w.Name, Start: w.Start, End: w.End}
		switch {
		case w.Reason != "":
			r.Reason = w.Reason
		case !ok:
			r.Reason = CompoundReaderUnavailable
		default:
			counts, err := counter.ObserveCallSlots(ctx, via, slots, w.Start, w.End)
			if err != nil {
				r.Reason = ConfirmationVerifyError
			} else {
				r.Counts = counts
			}
		}
		out = append(out, r)
	}

	return out
}

// errCompoundOnset reports a DC-1 run whose onset is not the one fixed shift.
var errCompoundOnset = errors.New("the DC-1 onset is fixed at 60 s")
