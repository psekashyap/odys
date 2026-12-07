package production

import (
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/dc1"
	"github.com/psekashyap/odys/arena/internal/factory"
)

// V2 WP1 item 4 (prospective; COMPOUND-IC2 precondition X1): the E3
// INDEPENDENT compound production slot path, pilot authority revision 5.
//
// Revision 5 is revision 3 (same selector and case partition) plus one
// compound block of relationship "independent": member A and member B are
// any two distinct admitted families, the harness scenario is E3 at the
// E3 load-profile override version (episodeharness v7: NewE3's schedule
// A [2m,6m) + B [4m,8m), onset shift [0,60 s], DefaultTiming, front door the
// world's own load-profile plan <= 3.0 rps), the regime small_dense, and the
// pair is the first (A in A_targets, B in B_targets) whose downstream
// closures in the candidate world's private slot truth are disjoint (the
// harness proveIndependent graph, re-proven before injection at run time).
//
// Revision 4 (DC-1) is untouched: every DC-1-specific path outside this
// package (productionrun, d9live, DQ v4c, q01c) asks IsDependentCompound, so
// it sees a revision-5 authority as NOT a DC-1 compound and its compound
// slot as a slot its authority does not carry -- refused, never run as
// DC-1. IsCompound (V2 D2) means any compound authority.

// PilotAuthorityRevisionIndependentCompound is the revision of an E3
// independent-compound pilot authority.
const PilotAuthorityRevisionIndependentCompound = 5

// The pinned independent-compound contract.
const (
	ICContractRelease             = "V2-COMPOUND-IC"
	ICScenarioID                  = "S-INDEPENDENT-COMPOUND/IC-1"
	ICHarnessScenario             = "E3"
	ICRelationship                = "independent"
	ICTopologyRule                = "arena.ic.downstream-closures-disjoint.v1"
	ICTargetRoleA                 = "MEMBER_A"
	ICTargetRoleB                 = "MEMBER_B"
	ICRegime                      = "small_dense"
	ICCode                        = "IC-1"
	ICScenarioVersion             = 7 // episodeharness.FactoryIndependentCompoundVersion (pinned by a test)
	ICOnsetShiftMaxS              = 60
	ICMinTargetRPS                = CompoundMinTargetRPS
	VerdictNoIndependentFaultPair = "NO_INDEPENDENT_FAULT_PAIR"
)

// ICSchedule is the E3 v7 schedule in seconds: NewE3's offsets and TTL
// before the onset shift, which the harness draws in [0, ICOnsetShiftMaxS].
// OnsetShiftS is 0 (the earliest instants are AApplyS / BApplyS); the
// q01c read windows are DC-1's and absent here. The window is the common
// 1020 s one (dc1.ObservationWindow); the members keep E3's own 240 s.
func ICSchedule() CompoundSchedule {
	return CompoundSchedule{ObservationWindowS: int(dc1.ObservationWindow.Seconds()), AOffsetS: 120, BOffsetS: 240, TTLS: 240, OnsetShiftS: 0,
		AApplyS: 120, BApplyS: 240, RecoveryObservationS: 60, RecoveryGraceS: 180}
}

// IsIndependentCompound reports whether the authority is a revision-5 E3
// independent-compound one.
func (a PilotAuthority) IsIndependentCompound() bool {
	return a.AuthorityRevision == PilotAuthorityRevisionIndependentCompound && a.Compound != nil && a.Compound.Relationship == ICRelationship
}

// compoundAuthority reports whether the authority carries any compound slot
// (DC-1 revision 4, or E3 revision 5).
func (a PilotAuthority) compoundAuthority() bool {
	return a.IsDependentCompound() || a.IsIndependentCompound()
}

// validateIndependentCompound checks a revision-5 authority's compound
// block and the rules it adds to the epoch and actuators.
func (a PilotAuthority) validateIndependentCompound() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: d9 pilot revision 5: %s", ErrInvalidAuthority, fmt.Sprintf(format, args...))
	}
	c := a.Compound
	if c == nil {
		return bad("a revision-5 authority carries its compound block")
	}
	switch {
	case c.Schema != CompoundContractSchema || c.Release != ICContractRelease || c.ScenarioID != ICScenarioID:
		return bad("compound %s / %s / %s; this build runs %s %s %s", c.Schema, c.Release, c.ScenarioID, CompoundContractSchema, ICContractRelease, ICScenarioID)
	case c.HarnessScenario != ICHarnessScenario || c.ScenarioVersion != ICScenarioVersion || c.Relationship != ICRelationship:
		return bad("compound harness %s v%d %s; IC-1 is %s v%d %s", c.HarnessScenario, c.ScenarioVersion, c.Relationship, ICHarnessScenario, ICScenarioVersion, ICRelationship)
	case c.TopologyRule != ICTopologyRule || c.MinTargetRPS != ICMinTargetRPS:
		return bad("topology rule %q / min target rps %v", c.TopologyRule, c.MinTargetRPS)
	case c.Schedule != ICSchedule():
		return bad("schedule %+v is not IC-1's %+v", c.Schedule, ICSchedule())
	case c.DrainRule != "" || c.F01MemberRule != "" || c.QuiescenceContract != "" || c.QuiescenceRecordSHA256 != "":
		return bad("the DC-1 drain / F01 member / q01c rules are not IC-1's")
	case len(c.Members) != 2:
		return bad("compound members %+v", c.Members)
	}
	ma, mb := c.Members[0], c.Members[1]
	if ma.Role != "A" || mb.Role != "B" || ma.TargetRole != ICTargetRoleA || mb.TargetRole != ICTargetRoleB || ma.FaultFamily == mb.FaultFamily ||
		ma.ActuatorID == mb.ActuatorID {
		return bad("members %+v / %+v: A (%s) then B (%s), two different families", ma, mb, ICTargetRoleA, ICTargetRoleB)
	}
	// Precondition X2: an F06 member is member B only.
	if ma.ActuatorID == episodeBadDeployID {
		return bad("F-BAD-DEPLOY is admitted as member B only")
	}
	for _, m := range c.Members {
		if fam, ok := a.Family(m.FaultFamily); !ok || fam.ActuatorID != m.ActuatorID {
			return bad("member %s family %s is not admitted with %s", m.Role, m.FaultFamily, m.ActuatorID)
		}
	}
	// The E3 v7 timing inside the contracts: each member active exactly
	// E3's own window (the single-fault backstop, the contract's
	// fault-active window, is not a compound member's), the window the
	// contract's, and B's latest recovery observation (after the largest
	// onset shift) inside it. The pre-injection segment is E3's own 120 s
	// baseline (MinBaselineBeforeOnset), not the v5 overlay's 180 s.
	k, s := a.Contracts, c.Schedule
	if s.TTLS != ICSchedule().TTLS || s.ObservationWindowS != k.ObservationWindowSeconds || s.AApplyS < k.HarnessBaselineSeconds ||
		s.BApplyS+ICOnsetShiftMaxS+s.TTLS+s.RecoveryObservationS > k.ObservationWindowSeconds {
		return bad("schedule %+v does not fit the contracts (active %d, window %d, baseline %d)", s, k.FaultActiveSeconds, k.ObservationWindowSeconds, k.HarnessBaselineSeconds)
	}
	p := a.Epoch
	if p.Size != 2 || len(p.Slots) != 2 || p.HealthySlots != 1 || p.ControlledFaultSlots != 1 {
		return bad("the epoch is exactly one HEALTHY slot then the compound slot")
	}
	h, f := p.Slots[0], p.Slots[1]
	if h.EpisodeMode != factory.EpisodeModeHealthy || h.CompoundFamily != "" || f.EpisodeMode != factory.EpisodeModeControlledFault ||
		f.FaultFamily != ma.FaultFamily || f.CompoundFamily != mb.FaultFamily {
		return bad("slots %+v / %+v: slot 0 HEALTHY, slot 1 CONTROLLED_FAULT %s with compound_family %s", h, f, ma.FaultFamily, mb.FaultFamily)
	}
	if h.Regime != ICRegime || f.Regime != ICRegime || h.LoadProfile != f.LoadProfile {
		return bad("both slots are %s at one load profile (%s/%s, %s/%s)", ICRegime, h.Regime, h.LoadProfile, f.Regime, f.LoadProfile)
	}
	for _, x := range a.Actuators {
		member := x.ActuatorID == ma.ActuatorID || x.ActuatorID == mb.ActuatorID
		if x.PilotAdmitted != member {
			return bad("actuator %s admitted=%t; revision 5 admits exactly %s and %s", x.ActuatorID, x.PilotAdmitted, ma.ActuatorID, mb.ActuatorID)
		}
	}

	return nil
}

// IndependentProof is the sealed IC-1 pair proof of a compound slot: the
// two members' downstream closures (service, slot) are disjoint in the
// candidate world's private slot truth.
type IndependentProof struct {
	Rule     string `json:"rule"`
	ServiceA string `json:"service_a"`
	SlotA    string `json:"slot_a,omitempty"`
	ServiceB string `json:"service_b"`
	SlotB    string `json:"slot_b,omitempty"`
	ClosureA int    `json:"closure_a"`
	ClosureB int    `json:"closure_b"`
}

// ICEligibilityDerivation are the lines a revision-5 schedule appends to
// the revision-3 derivation.
var ICEligibilityDerivation = []string{
	"COMPOUND (revision 5, " + ICScenarioID + "): the compound slot's targets are a pair: A_targets = the member-A family's static target rule at its most severe predeclared rung with expected_rps >= 1.15, in target-key order of that family; B_targets likewise for member B; " +
		"the pair is the first (A in A_targets, then B in B_targets) with different services, neither an entry service, whose downstream closures (" + ICTopologyRule + ": the harness proveIndependent graph from the service and its slot's resource) share no node in the candidate world's private slot truth",
	"COMPOUND: no pair: the candidate is rejected " + VerdictNoIndependentFaultPair + " and the next candidate in draw order is tried; member A is sealed as controlled_fault (target/p<P>), member B as controlled_fault_b (target/p<P>-b), the proof as compound_proof.independent; both parameters are bound by the slot's two fresh Gate-A stages",
}

// closureOf is the proveIndependent closure of one fault target: the
// service's downstream and the resource its service-local slot names.
func closureOf(slots map[string]config.SlotGroundTruth, service, slot string) (map[string]bool, error) {
	s, ok := slots[service]
	if !ok {
		return nil, fmt.Errorf("the world does not map %s", service)
	}
	out := dc1.Downstream(slots, service)
	if slot == "" {
		return out, nil
	}
	add := func(m map[string]bool) {
		for n := range m {
			out[n] = true
		}
	}
	switch slot[0] {
	case 'c':
		target, ok := s.Calls[slot]
		if !ok {
			return nil, fmt.Errorf("%s has no call slot %s", service, slot)
		}
		if q, isQueue := strings.CutPrefix(target, "queue:"); isQueue {
			out["queue:"+q] = true
			// The queue reaches its consumers: services holding it in a
			// queue slot they do not publish to (the harness graph).
			for svc, st := range slots {
				publishes := false
				for _, t := range st.Calls {
					publishes = publishes || t == "queue:"+q
				}
				for _, qq := range st.Queues {
					if qq == q && !publishes {
						add(dc1.Downstream(slots, svc))
					}
				}
			}
		} else {
			add(dc1.Downstream(slots, target))
		}
	case 'd':
		ds, ok := s.Datastores[slot]
		if !ok {
			return nil, fmt.Errorf("%s has no datastore slot %s", service, slot)
		}
		out["datastore:"+ds] = true
	case 'q':
		q, ok := s.Queues[slot]
		if !ok {
			return nil, fmt.Errorf("%s has no queue slot %s", service, slot)
		}
		out["queue:"+q] = true
	default:
		return nil, fmt.Errorf("%s slot %q", service, slot)
	}

	return out, nil
}

// ProveIndependentPair is the IC-1 topology rule over a world's private
// slot truth.
func ProveIndependentPair(slots map[string]config.SlotGroundTruth, a, b TargetFact, entry []string) (IndependentProof, error) {
	if a.Service == b.Service {
		return IndependentProof{}, fmt.Errorf("one service %s", a.Service)
	}
	for _, e := range entry {
		if e == a.Service || e == b.Service {
			return IndependentProof{}, fmt.Errorf("%s is an entry service", e)
		}
	}
	ca, err := closureOf(slots, a.Service, a.Slot)
	if err != nil {
		return IndependentProof{}, err
	}
	cb, err := closureOf(slots, b.Service, b.Slot)
	if err != nil {
		return IndependentProof{}, err
	}
	var shared []string
	for n := range ca {
		if cb[n] {
			shared = append(shared, n)
		}
	}
	if len(shared) > 0 {
		sort.Strings(shared)

		return IndependentProof{}, fmt.Errorf("both reach %s", strings.Join(shared, ", "))
	}

	return IndependentProof{Rule: ICTopologyRule, ServiceA: a.Service, SlotA: a.Slot, ServiceB: b.Service, SlotB: b.Slot, ClosureA: len(ca), ClosureB: len(cb)}, nil
}

// selectIndependentPair is the revision-5 pair rule over one eligible,
// novel candidate world (selectCompoundPair's independent counterpart).
func selectIndependentPair(p slotSelector, t TemplateSlot, j Judgment, famA, famB FaultFamily, paramsA, paramsB map[string]int64) (x, y TargetFact, proof CompoundProof, ok bool, detail string) {
	order := func(fam FaultFamily, params map[string]int64) []TargetFact {
		var out []TargetFact
		for _, tf := range eligibleTargets(fam, params, j.Targets) {
			if tf.ExpectedRPS >= ICMinTargetRPS {
				out = append(out, tf)
			}
		}
		sort.Slice(out, func(i, k int) bool {
			return p.keys.targetKey(p.runtime.GeneratorSHA, t.Sequence, fam.Family, out[i].Service, out[i].Slot) <
				p.keys.targetKey(p.runtime.GeneratorSHA, t.Sequence, fam.Family, out[k].Service, out[k].Slot)
		})

		return out
	}
	as, bs := order(famA, paramsA), order(famB, paramsB)
	if len(as) == 0 || len(bs) == 0 || len(j.Slots) == 0 {
		return x, y, proof, false, fmt.Sprintf("%d %s / %d %s targets at >= %v rps; slot truth %t", len(as), famA.Family, len(bs), famB.Family, ICMinTargetRPS, len(j.Slots) > 0)
	}
	n := 0
	for _, a := range as {
		for _, b := range bs {
			n++
			pr, err := ProveIndependentPair(j.Slots, a, b, j.EntryServices)
			if err != nil {
				continue
			}

			return a, b, CompoundProof{Independent: &pr, PairsEvaluated: n}, true, ""
		}
	}

	return x, y, proof, false, fmt.Sprintf("none of %d %s x %s pairs proves %s", n, famA.Family, famB.Family, ICTopologyRule)
}

// icPending is member B's pending binding of a sealed revision-5 compound
// slot.
func icPending(a PilotAuthority, slot Slot) (*PilotFaultPending, error) {
	f, pr := slot.FaultB, slot.CompoundProof
	famB, ok := a.Family(slot.CompoundFamily)
	if !a.IsIndependentCompound() || f == nil || pr == nil || pr.Independent == nil || !ok || slot.Fault == nil ||
		slot.FaultFamily != a.Compound.Members[0].FaultFamily || slot.CompoundFamily != a.Compound.Members[1].FaultFamily ||
		f.Family != famB.Family || f.ActuatorID != famB.ActuatorID || f.ParametersSealed || f.ProviderRef != CompoundProviderRefFor(slot.Sequence) ||
		slot.Fault.TargetService != pr.Independent.ServiceA || slot.Fault.TargetSlot != pr.Independent.SlotA ||
		f.TargetService != pr.Independent.ServiceB || f.TargetSlot != pr.Independent.SlotB {
		return nil, fmt.Errorf("%w: %s compound binding is not the revision-5 authority's IC-1 pair", ErrInvalidSelection, slot.ProductionID)
	}
	rungs := make([]map[string]int64, 0, len(famB.Ladder))
	for _, r := range famB.Ladder {
		rungs = append(rungs, cloneParams(r))
	}

	return &PilotFaultPending{Family: f.Family, ActuatorID: f.ActuatorID, ProviderKind: f.ProviderKind, ProviderRef: f.ProviderRef,
		TargetService: f.TargetService, TargetSlot: f.TargetSlot, ExpectedCondition: f.ExpectedCondition, WorldBundleSHA256: slot.WorldBundleSHA256,
		AdmissibleRungs: rungs, TargetEligibilityRung: cloneParams(f.Params), ParameterSource: PilotParameterSource}, nil
}

// verifyICWorld re-judges member B's target on the re-judged world and
// re-derives the IC-1 proof (it must equal the sealed one).
func verifyICWorld(a PilotAuthority, slot Slot, j Judgment, famB FaultFamily) error {
	fb := slot.FaultB
	var tb TargetFact
	found := false
	for _, t := range eligibleTargets(famB, famB.Ladder[len(famB.Ladder)-1], j.Targets) {
		if t.Service == fb.TargetService && t.Slot == fb.TargetSlot && t.ExpectedRPS >= ICMinTargetRPS {
			tb, found = t, true
		}
	}
	if !found {
		return refuse(RefuseTargetNotReproduced, "%s/%s is no longer an eligible %s member-B target", fb.TargetService, fb.TargetSlot, fb.Family)
	}
	ta := TargetFact{Service: slot.Fault.TargetService, Slot: slot.Fault.TargetSlot}
	pr, err := ProveIndependentPair(j.Slots, ta, tb, j.EntryServices)
	if err != nil || slot.CompoundProof.Independent == nil || !reflect.DeepEqual(pr, *slot.CompoundProof.Independent) {
		return refuse(RefuseCompoundMismatch, "%s: the re-judged world does not re-derive the sealed IC-1 proof (%v)", slot.ProductionID, err)
	}

	return nil
}
