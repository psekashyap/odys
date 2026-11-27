package production

import (
	"fmt"
	"reflect"
	"strconv"

	"github.com/psekashyap/odys/arena/internal/dc1"
	"github.com/psekashyap/odys/arena/internal/factory"
)

// C14-COMPOUND compound slot plans and admission (docs/day9/compound/AUTHORITY-REV4.md
// sections 7-8). The single-fault path is untouched: every function here is
// reached only for a slot whose CompoundFamily / FaultB is set, which only a
// revision-4 schedule can carry (DecodePilotSchedule).

// RefuseCompoundMismatch is the refusal of a compound claim that is not
// exactly its sealed compound slot.
const RefuseCompoundMismatch = "COMPOUND_PLAN_MISMATCH"

// compoundPending is member B's pending binding of a sealed compound slot.
func compoundPending(a PilotAuthority, slot Slot) (*PilotFaultPending, error) {
	f := slot.FaultB
	famB, ok := a.Family(slot.CompoundFamily)
	if !a.IsDependentCompound() || slot.CompoundFamily != CompoundFamilyB || slot.FaultFamily != CompoundFamilyA || f == nil || slot.CompoundProof == nil ||
		!ok || f.Family != famB.Family || f.ActuatorID != famB.ActuatorID || f.ParametersSealed || f.ProviderRef != CompoundProviderRefFor(slot.Sequence) ||
		slot.Fault == nil || slot.Fault.TargetService != slot.CompoundProof.CallerX || f.TargetService != slot.CompoundProof.CalleeY {
		return nil, fmt.Errorf("%w: %s compound binding is not the revision-4 authority's DC-1 pair", ErrInvalidSelection, slot.ProductionID)
	}
	rungs := make([]map[string]int64, 0, len(famB.Ladder))
	for _, r := range famB.Ladder {
		rungs = append(rungs, cloneParams(r))
	}

	return &PilotFaultPending{Family: f.Family, ActuatorID: f.ActuatorID, ProviderKind: f.ProviderKind, ProviderRef: f.ProviderRef,
		TargetService: f.TargetService, TargetSlot: f.TargetSlot, ExpectedCondition: f.ExpectedCondition, WorldBundleSHA256: slot.WorldBundleSHA256,
		AdmissibleRungs: rungs, TargetEligibilityRung: cloneParams(f.Params), ParameterSource: PilotParameterSource}, nil
}

// IsCompound reports whether the pending plan is a compound slot's.
func (p PilotSlotPlan) IsCompound() bool { return p.FaultB != nil }

// BindGateACompound turns a pending compound slot into its runnable plan
// with both members' own admitted Gate-A receipts: A's on controlled_fault,
// B's on controlled_fault_b; the run arguments are the compound harness
// scenario and [A, B]. Each parameter must be exactly one of its family's
// predeclared rungs; the two receipts are distinct; nothing is defaulted.
func (p PilotSlotPlan) BindGateACompound(a, b GateAParameters) (SlotPlan, error) {
	if !p.AwaitingGateA() || p.FaultB == nil {
		return SlotPlan{}, fmt.Errorf("%w: %s is not a compound slot awaiting its two Gate-A stages", ErrInvalidSelection, p.ProductionID)
	}
	if !sha256Pattern.MatchString(a.ReceiptSHA256) || !sha256Pattern.MatchString(b.ReceiptSHA256) || a.ReceiptSHA256 == b.ReceiptSHA256 {
		return SlotPlan{}, fmt.Errorf("%w: %s: two distinct Gate-A receipt digests (%q, %q)", ErrInvalidSelection, p.ProductionID, a.ReceiptSHA256, b.ReceiptSHA256)
	}
	// V2 WP1 (COMPOUND-IC2 X2): member A never carries a bad-deploy
	// binding; member B may, under exactly the single-fault F06 checks
	// (episodeTargetFields: Validate, the pinned good image, the generator
	// source revision, the sealed-world allowance target, the approved
	// bad_variant) plus its single predeclared rung (CheckEpisodeTargetB).
	if a.BadDeploy != nil {
		return SlotPlan{}, fmt.Errorf("%w: %s: no bad-deploy binding for compound member A", ErrInvalidSelection, p.ProductionID)
	}
	if b.BadDeploy != nil {
		if err := p.CheckEpisodeTargetB(b.BadDeploy); err != nil {
			return SlotPlan{}, err
		}
	} else if p.FaultB.ActuatorID == episodeBadDeployID {
		return SlotPlan{}, fmt.Errorf("%w: %s: member B F-BAD-DEPLOY needs the human-approved bad-deploy binding", ErrInvalidSelection, p.ProductionID)
	}
	bind := func(f *PilotFaultPending, sf *SlotFault, g GateAParameters) (*SlotFault, error) {
		i := rungIndex(f.AdmissibleRungs, g.Params)
		if i < 0 {
			return nil, fmt.Errorf("%w: %s: Gate-A params %v are not a predeclared %s rung", ErrInvalidSelection, p.ProductionID, g.Params, f.Family)
		}

		return &SlotFault{Family: f.Family, ActuatorID: f.ActuatorID, ProviderKind: f.ProviderKind, ProviderRef: f.ProviderRef,
			TargetService: f.TargetService, TargetSlot: f.TargetSlot, TargetExpectedRPS: sf.TargetExpectedRPS, EligibleTargets: sf.EligibleTargets,
			ExpectedCondition: f.ExpectedCondition, Params: cloneParams(g.Params), ParametersSealed: true, LadderIndex: i}, nil
	}
	fa, err := bind(p.Fault, p.slot.Fault, a)
	if err != nil {
		return SlotPlan{}, err
	}
	fb, err := bind(p.FaultB, p.slot.FaultB, b)
	if err != nil {
		return SlotPlan{}, err
	}

	// The harness scenario is the sealed slot's: an IC-1 slot (its proof
	// is the independent one) runs E3, a DC-1 slot E4.
	scenario := CompoundHarnessScenario
	if p.slot.CompoundProof != nil && p.slot.CompoundProof.Independent != nil {
		scenario = ICHarnessScenario
	}

	return assemblePlanMembers(p.view, p.sched, p.ScheduleSHA256, p.layout, p.slot, fa, a.ReceiptSHA256, factory.QualificationNone, p.ref, nil,
		&compoundMember{fault: fb, receiptSHA256: b.ReceiptSHA256, scenario: scenario, badDeploy: b.BadDeploy})
}

// CheckEpisodeTargetB is CheckEpisodeTarget for a compound slot's member B:
// the F-BAD-DEPLOY binding checks of a single-fault F06 slot, against
// member B's pending binding.
func (p PilotSlotPlan) CheckEpisodeTargetB(bd *EpisodeBadDeploy) error {
	if !p.AwaitingGateA() || p.FaultB == nil {
		return fmt.Errorf("%w: %s is not a compound slot awaiting Gate-A", ErrInvalidSelection, p.ProductionID)
	}
	f := p.FaultB
	pending := &SlotFault{Family: f.Family, ActuatorID: f.ActuatorID, ProviderKind: f.ProviderKind, ProviderRef: f.ProviderRef,
		TargetService: f.TargetService, TargetSlot: f.TargetSlot}
	if _, err := episodeTargetFields(p.view.authority, p.sched.Runtime, p.slot, pending, bd); err != nil {
		return err
	}
	if f.ActuatorID == episodeBadDeployID {
		if len(f.AdmissibleRungs) != 1 {
			return fmt.Errorf("%w: %s: member B F-BAD-DEPLOY needs exactly one predeclared rung, the authority ladder has %d", ErrInvalidSelection, p.ProductionID, len(f.AdmissibleRungs))
		}
		if v, ok := f.AdmissibleRungs[0]["bad_variant"]; !ok || strconv.FormatInt(v, 10) != bd.Number {
			return fmt.Errorf("%w: %s: member B's bad_variant rung %v is not the approved variant %s", ErrInvalidSelection, p.ProductionID, f.AdmissibleRungs[0], bd.Number)
		}
	}

	return nil
}

// verifyCompoundClaim checks a compound claim's run arguments, member B's
// context plan and its targets-file binding against the sealed slot.
func verifyCompoundClaim(a PilotAuthority, slot Slot, claim EpisodeClaim) error {
	c := claim.Context
	f, fb, cb := slot.Fault, slot.FaultB, c.ControlledFaultB
	if !a.compoundAuthority() || !slot.IsCompound() || fb == nil || slot.CompoundProof == nil {
		return refuse(RefuseCompoundMismatch, "%s: compound fields outside a revision-4/5 compound slot", slot.ProductionID)
	}
	if claim.ScenarioID != a.Compound.HarnessScenario || len(claim.FaultIDs) != 2 || claim.FaultIDs[0] != f.ActuatorID || claim.FaultIDs[1] != fb.ActuatorID {
		return refuse(RefuseFaultPlanMismatch, "a compound slot runs %s %s %s, not %s %v", a.Compound.HarnessScenario, f.ActuatorID, fb.ActuatorID, claim.ScenarioID, claim.FaultIDs)
	}
	famB, ok := a.Family(slot.CompoundFamily)
	if !ok {
		return refuse(RefuseFaultPlanMismatch, "%s compound family %q is not admitted", slot.ProductionID, slot.CompoundFamily)
	}
	if cb == nil || cb.Family != fb.Family || cb.ActuatorID != fb.ActuatorID || cb.TargetService != fb.TargetService || cb.TargetSlot != fb.TargetSlot ||
		cb.ProviderKind != fb.ProviderKind || cb.ProviderRef != fb.ProviderRef || cb.ExpectedCondition != fb.ExpectedCondition || !sha256Pattern.MatchString(cb.SealedParametersSHA256) ||
		c.ControlledFault == nil || cb.SealedParametersSHA256 == c.ControlledFault.SealedParametersSHA256 {
		return refuse(RefuseFaultPlanMismatch, "context member B plan is not the slot's")
	}
	if rungIndex(famB.Ladder, cb.Params) < 0 {
		return refuse(RefuseParamsNotPredeclared, "member B params %v are not a predeclared %s rung", cb.Params, famB.Family)
	}
	b := claim.FaultB
	if b == nil || b.Service != fb.TargetService || b.Slot != fb.TargetSlot || b.Ref != fb.ProviderRef || b.Kind != fb.ProviderKind || !sameParams(b.Params, cb.Params) {
		return refuse(RefuseFaultPlanMismatch, "targets-file member B binding is not the context's")
	}

	return nil
}

// verifyCompoundWorld re-judges member B's target on the re-judged world,
// re-derives the DC-1 pair proof from that world's own slot truth (it must
// equal the sealed one) and attests member B's Gate-A receipt (A's is
// attested by the unchanged single path).
func verifyCompoundWorld(a PilotAuthority, slot Slot, j Judgment, c factory.CampaignContext, att PilotGateAAttestor) error {
	fb, cb := slot.FaultB, c.ControlledFaultB
	famB, ok := a.Family(slot.CompoundFamily)
	if !ok || fb == nil || cb == nil || slot.CompoundProof == nil {
		return refuse(RefuseCompoundMismatch, "%s: no member B", slot.ProductionID)
	}
	if a.IsIndependentCompound() {
		if err := verifyICWorld(a, slot, j, famB); err != nil {
			return err
		}
	} else {
		found := false
		for _, t := range eligibleTargets(famB, famB.Ladder[len(famB.Ladder)-1], j.Targets) {
			found = found || (t.Service == fb.TargetService && t.Slot == fb.TargetSlot && t.ExpectedRPS >= CompoundMinTargetRPS)
		}
		if !found {
			return refuse(RefuseTargetNotReproduced, "%s/%s is no longer an eligible %s member-B target", fb.TargetService, fb.TargetSlot, fb.Family)
		}
		pr, err := dc1.ProveDependent(j.Slots, slot.Fault.TargetService, fb.TargetService, j.EntryServices, requiredOrEmpty(j))
		if err != nil || !reflect.DeepEqual(pr, slot.CompoundProof.DependentProof) || slot.CompoundProof.Independent != nil {
			return refuse(RefuseCompoundMismatch, "%s: the re-judged world does not re-derive the sealed DC-1 proof (%v)", slot.ProductionID, err)
		}
	}
	b := PilotFaultBinding{WorldBundleSHA256: slot.WorldBundleSHA256, ActuatorID: fb.ActuatorID, Family: fb.Family, TargetKind: fb.ProviderKind,
		TargetService: fb.TargetService, TargetSlot: fb.TargetSlot, Params: cloneParams(cb.Params), ReceiptSHA256: cb.SealedParametersSHA256}
	if err := att.AttestPilotGateA(b); err != nil {
		return refuse(RefuseGateAAttestationRejected, "%s member B: %v", slot.ProductionID, err)
	}

	return nil
}
