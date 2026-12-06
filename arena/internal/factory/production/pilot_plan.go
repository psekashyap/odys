package production

import (
	"fmt"

	"github.com/psekashyap/odys/arena/internal/factory"
)

// D9 pilot execution support (A3-P1-1).
//
// A pilot schedule seals seeds, worlds and fault targets, never fault
// parameters: each CONTROLLED_FAULT slot's parameter is bound by that slot's
// own fresh world-bound Gate-A (A2 slotgatea). The types below make the
// "no parameter until Gate-A" state explicit:
//
//	BuildPilotSlotPlan -> PilotSlotPlan{Plan: complete (HEALTHY) | nil (FAULT), Fault: *PilotFaultPending}
//	PilotSlotPlan.BindGateA(GateAParameters) -> SlotPlan (the only way to a runnable fault plan)
//	VerifyPilotEpisode(claim, judge, PilotGateAAttestor) -> arena-gate's admission
//
// The D7 path (BuildSlotPlan, VerifyEpisode) is unchanged.

// PilotParameterSource names where a pilot fault slot's parameter comes from.
const PilotParameterSource = "PER_SLOT_WORLD_BOUND_GATE_A_RECEIPT"

// Pilot refusal reasons (in addition to the D7 Refuse* reasons).
const (
	RefuseSeedForbidden            = "SEED_FORBIDDEN"
	RefuseSeedNotDerived           = "SEED_NOT_DERIVED"
	RefuseWorldNotNovel            = "WORLD_NOT_NOVEL"
	RefuseParamsNotPredeclared     = "PARAMS_NOT_A_PREDECLARED_RUNG"
	RefuseGateAAttestationMissing  = "GATE_A_ATTESTATION_MISSING"
	RefuseGateAAttestationRejected = "GATE_A_ATTESTATION_REJECTED"
)

// PilotFaultPending is a pilot fault slot before its Gate-A: the family,
// actuator, target and world identity, and the predeclared rungs the Gate-A
// may qualify. It deliberately has no Params field.
type PilotFaultPending struct {
	Family            string `json:"fault_family"`
	ActuatorID        string `json:"actuator_id"`
	ProviderKind      string `json:"provider_kind"`
	ProviderRef       string `json:"provider_ref"`
	TargetService     string `json:"target_service"`
	TargetSlot        string `json:"target_slot,omitempty"`
	ExpectedCondition string `json:"expected_experimental_condition"`
	WorldBundleSHA256 string `json:"world_bundle_sha256"`
	// AdmissibleRungs is the family's predeclared ladder; the bound
	// parameter must equal one rung exactly.
	AdmissibleRungs []map[string]int64 `json:"admissible_rungs"`
	// TargetEligibilityRung is the rung the static target rule was
	// evaluated at when the schedule was sealed (evidence, not a parameter).
	TargetEligibilityRung map[string]int64 `json:"target_eligibility_rung"`
	ParameterSource       string           `json:"parameter_source"`
}

// GateAParameters is the per-slot Gate-A outcome a pilot fault plan needs.
type GateAParameters struct {
	// ReceiptSHA256 is the sha256 of the admitted slot Gate-A receipt
	// envelope (slotadmission.Verdict.ReceiptSHA256). It is carried in the
	// context's controlled_fault.sealed_parameters_sha256.
	ReceiptSHA256 string
	// Params are that receipt's parameters.
	Params map[string]int64
	// BadDeploy is the human-approved F-BAD-DEPLOY episode image binding
	// (NF-GATE). It is required for, and only accepted for, F-BAD-DEPLOY.
	BadDeploy *EpisodeBadDeploy
}

// PilotSlotPlan is one pilot slot's run inputs. HEALTHY: Plan is complete.
// CONTROLLED_FAULT: Plan is nil and Fault is the pending binding until
// BindGateA supplies the Gate-A parameter.
type PilotSlotPlan struct {
	Sequence          int64               `json:"sequence"`
	ProductionID      string              `json:"production_id"`
	EpisodeID         string              `json:"episode_id"`
	Seed              int64               `json:"seed"`
	EpisodeMode       factory.EpisodeMode `json:"episode_mode"`
	Regime            string              `json:"regime"`
	LoadProfile       string              `json:"load_profile"`
	WorldBundleSHA256 string              `json:"world_bundle_sha256"`
	ScheduleSHA256    string              `json:"schedule_sha256"`
	Plan              *SlotPlan           `json:"-"`
	Fault             *PilotFaultPending  `json:"fault_pending,omitempty"`
	// FaultB (C14-COMPOUND) is member B's pending binding on a compound
	// slot; it is bound only together with A by BindGateACompound.
	FaultB *PilotFaultPending `json:"fault_pending_b,omitempty"`

	view   planView
	sched  Schedule
	layout Layout
	slot   Slot
	ref    factory.ReferenceSetSelection
}

// AwaitingGateA reports whether the slot needs its Gate-A parameter.
func (p PilotSlotPlan) AwaitingGateA() bool { return p.Plan == nil && p.Fault != nil }

// pilotSlotFor returns the slot of a pilot sequence.
func pilotSlotFor(a PilotAuthority, s Schedule, sequence int64) (Slot, bool) {
	if sequence < s.FirstSequence || sequence > s.LastSequence {
		return Slot{}, false
	}
	i := int(sequence - s.FirstSequence)
	if i < 0 || i >= len(s.Slots) || s.Slots[i].Sequence != sequence {
		return Slot{}, false
	}

	return s.Slots[i], true
}

// BuildPilotSlotPlan derives one pilot slot's plan from the verified pilot
// schedule. It writes nothing.
func BuildPilotSlotPlan(s PilotSealed, schedRaw []byte, schedSHA256 string, l Layout, sequence int64, reference factory.ReferenceSetSelection) (PilotSlotPlan, error) {
	sched, err := DecodePilotSchedule(schedRaw, schedSHA256, s.Authority)
	if err != nil {
		return PilotSlotPlan{}, err
	}
	if sched.AuthoritySHA256 != s.SHA256 {
		return PilotSlotPlan{}, fmt.Errorf("%w: pilot schedule authority %s, sealed %s", ErrInvalidSelection, sched.AuthoritySHA256, s.SHA256)
	}
	slot, ok := pilotSlotFor(s.Authority, sched, sequence)
	if !ok {
		return PilotSlotPlan{}, fmt.Errorf("%w: %s not in pilot %s", ErrInvalidSelection, ProductionID(sequence), sched.EpochID)
	}
	if slot.Empty {
		return PilotSlotPlan{}, fmt.Errorf("%w: %s is EMPTY", ErrInvalidSelection, slot.ProductionID)
	}
	v := planView{authority: s.Authority.JudgeAuthority(), authoritySHA256: s.SHA256}
	p := PilotSlotPlan{Sequence: sequence, ProductionID: slot.ProductionID, EpisodeID: slot.EpisodeID, Seed: slot.Seed, EpisodeMode: slot.EpisodeMode,
		Regime: slot.Regime, LoadProfile: slot.LoadProfile, WorldBundleSHA256: slot.WorldBundleSHA256, ScheduleSHA256: schedSHA256,
		view: v, sched: sched, layout: l, slot: slot, ref: reference}
	switch slot.EpisodeMode {
	case factory.EpisodeModeHealthy:
		plan, err := assemblePlan(v, sched, schedSHA256, l, slot, nil, "", factory.QualificationNone, reference, nil)
		if err != nil {
			return PilotSlotPlan{}, err
		}
		p.Plan = &plan
	case factory.EpisodeModeControlledFault:
		f := slot.Fault
		fam, ok := s.Authority.Family(slot.FaultFamily)
		if f == nil || !ok || f.Family != fam.Family || f.ActuatorID != fam.ActuatorID || f.ParametersSealed {
			return PilotSlotPlan{}, fmt.Errorf("%w: %s fault binding is not the admitted family's", ErrInvalidSelection, slot.ProductionID)
		}
		rungs := make([]map[string]int64, 0, len(fam.Ladder))
		for _, r := range fam.Ladder {
			rungs = append(rungs, cloneParams(r))
		}
		p.Fault = &PilotFaultPending{Family: f.Family, ActuatorID: f.ActuatorID, ProviderKind: f.ProviderKind, ProviderRef: f.ProviderRef,
			TargetService: f.TargetService, TargetSlot: f.TargetSlot, ExpectedCondition: f.ExpectedCondition, WorldBundleSHA256: slot.WorldBundleSHA256,
			AdmissibleRungs: rungs, TargetEligibilityRung: cloneParams(f.Params), ParameterSource: PilotParameterSource}
		if slot.IsCompound() || slot.FaultB != nil {
			pending := compoundPending
			if s.Authority.IsIndependentCompound() {
				pending = icPending
			}
			b, err := pending(s.Authority, slot)
			if err != nil {
				return PilotSlotPlan{}, err
			}
			p.FaultB = b
		}
	default:
		return PilotSlotPlan{}, fmt.Errorf("%w: %s mode %q", ErrInvalidSelection, slot.ProductionID, slot.EpisodeMode)
	}

	return p, nil
}

// rungIndex returns the ladder index of params, or -1.
func rungIndex(rungs []map[string]int64, params map[string]int64) int {
	for i, r := range rungs {
		if sameParams(r, params) {
			return i
		}
	}

	return -1
}

// BindGateA turns a pending pilot fault plan into a runnable SlotPlan with
// the slot Gate-A's parameter. The parameter must be exactly a predeclared
// rung and the receipt digest must be a sha256; nothing is defaulted.
func (p PilotSlotPlan) BindGateA(g GateAParameters) (SlotPlan, error) {
	if !p.AwaitingGateA() {
		return SlotPlan{}, fmt.Errorf("%w: %s is not a pilot fault slot awaiting Gate-A", ErrInvalidSelection, p.ProductionID)
	}
	if p.FaultB != nil {
		return SlotPlan{}, fmt.Errorf("%w: %s is a compound slot: both members are bound together (BindGateACompound)", ErrInvalidSelection, p.ProductionID)
	}
	if !sha256Pattern.MatchString(g.ReceiptSHA256) {
		return SlotPlan{}, fmt.Errorf("%w: %s: Gate-A receipt sha256 %q", ErrInvalidSelection, p.ProductionID, g.ReceiptSHA256)
	}
	f := p.Fault
	i := rungIndex(f.AdmissibleRungs, g.Params)
	if i < 0 {
		return SlotPlan{}, fmt.Errorf("%w: %s: Gate-A params %v are not a predeclared %s rung", ErrInvalidSelection, p.ProductionID, g.Params, f.Family)
	}
	bound := &SlotFault{Family: f.Family, ActuatorID: f.ActuatorID, ProviderKind: f.ProviderKind, ProviderRef: f.ProviderRef,
		TargetService: f.TargetService, TargetSlot: f.TargetSlot, TargetExpectedRPS: p.slot.Fault.TargetExpectedRPS, EligibleTargets: p.slot.Fault.EligibleTargets,
		ExpectedCondition: f.ExpectedCondition, Params: cloneParams(g.Params), ParametersSealed: true, LadderIndex: i}

	return assemblePlan(p.view, p.sched, p.ScheduleSHA256, p.layout, p.slot, bound, g.ReceiptSHA256, factory.QualificationNone, p.ref, g.BadDeploy)
}

// PilotFaultBinding is what a pilot fault episode is bound to, for the
// Gate-A attestation.
type PilotFaultBinding struct {
	WorldBundleSHA256 string
	ActuatorID        string
	Family            string
	TargetKind        string
	TargetService     string
	TargetSlot        string
	Params            map[string]int64
	// ReceiptSHA256 is the pinned receipt digest (context
	// controlled_fault.sealed_parameters_sha256).
	ReceiptSHA256 string
}

// PilotGateAAttestor proves that a pilot fault episode's parameter comes
// from an admitted slot Gate-A receipt bound to exactly this binding. The
// arena-gate implementation admits the receipt envelope with A2 slotgatea.
type PilotGateAAttestor interface {
	AttestPilotGateA(b PilotFaultBinding) error
}

// VerifyPilotEpisode admits a D9 pilot claim only when it is exactly its
// sealed pilot schedule slot: authority, build, seed provenance and
// forbidden ranges, world reproduction, novelty against the sealed corpus,
// mode and scenario, and (CONTROLLED_FAULT) a predeclared-rung parameter
// attested by its slot Gate-A receipt. A nil attestor refuses every fault
// slot (missing evidence is a refusal). There is no fallback.
func VerifyPilotEpisode(s PilotSealed, claim EpisodeClaim, judge Judge, att PilotGateAAttestor) (Slot, Schedule, error) {
	c := claim.Context
	sel := c.ProductionSelection
	a := s.Authority
	if c.Schema != factory.CampaignContextSchemaV2 || sel == nil || c.CanarySelection != nil || c.QualificationMode != factory.QualificationNone {
		return Slot{}, Schedule{}, refuse(RefuseContextMismatch, "not a production context")
	}
	sched, err := DecodePilotSchedule(claim.ScheduleRaw, sel.ScheduleSHA256, a)
	if err != nil {
		return Slot{}, Schedule{}, refuse(RefuseScheduleInvalid, "%v", err)
	}
	if sched.AuthoritySHA256 != s.SHA256 || c.CampaignAuthoritySHA256 != s.SHA256 {
		return Slot{}, Schedule{}, refuse(RefuseAuthorityMismatch, "schedule authority %s / context authority %s, this build's pilot authority %s", sched.AuthoritySHA256, c.CampaignAuthoritySHA256, s.SHA256)
	}
	if claim.BuildModified || claim.BuildRevision != sched.Runtime.GeneratorSHA {
		return Slot{}, Schedule{}, refuse(RefuseBuildNotClean, "build %q modified=%t; the pilot schedule was derived with %s", claim.BuildRevision, claim.BuildModified, sched.Runtime.GeneratorSHA)
	}
	if c.CampaignOrigin != a.CampaignID || c.RuntimeCohortID != a.Cohort.ID || c.Program != a.Program || c.SelectionMode != factory.SelectionCampaignSampling {
		return Slot{}, Schedule{}, refuse(RefuseContextMismatch, "context %s/%s/%s", c.CampaignOrigin, c.RuntimeCohortID, c.SelectionMode)
	}
	slot, ok := pilotSlotFor(a, sched, sel.Sequence)
	if !ok {
		return Slot{}, Schedule{}, refuse(RefuseContextMismatch, "sequence %d is not in pilot %s", sel.Sequence, sched.EpochID)
	}
	if slot.Empty {
		return Slot{}, Schedule{}, refuse(RefuseSlotNotRunnable, "%s is EMPTY", slot.ProductionID)
	}
	// Seed provenance: inside the domain, in no forbidden range, not
	// excluded, and one of the slot's selector-derived seeds.
	if d := a.CaseSeedDomain(); !d.Contains(slot.Seed) || !d.Contains(claim.RunSeed) {
		return Slot{}, Schedule{}, refuse(RefuseSeedForbidden, "seed %d / run seed %d outside the pilot domain", slot.Seed, claim.RunSeed)
	}
	for _, r := range a.ForbiddenSeedRanges {
		if (slot.Seed >= r.Start && slot.Seed < r.End) || (claim.RunSeed >= r.Start && claim.RunSeed < r.End) {
			return Slot{}, Schedule{}, refuse(RefuseSeedForbidden, "seed in forbidden range [%d,%d) (%s)", r.Start, r.End, r.Basis)
		}
	}
	for _, x := range a.ExcludedSeeds {
		if x == slot.Seed || x == claim.RunSeed {
			return Slot{}, Schedule{}, refuse(RefuseSeedForbidden, "seed %d is excluded", x)
		}
	}
	derived := false
	for i := 0; i < a.Epoch.SeedsPerSlot*seedCounterMultiplier && !derived; i++ {
		derived = PilotSeedAt(a, sched.Runtime, sched.Epoch, slot.SlotIndex, i) == slot.Seed
	}
	if !derived {
		return Slot{}, Schedule{}, refuse(RefuseSeedNotDerived, "%s seed %d is not a selector-derived seed of slot %d", slot.ProductionID, slot.Seed, slot.SlotIndex)
	}
	cid, eid, key := PilotCandidateKeys(a, sched.Runtime, slot.Sequence, slot.Regime, slot.Seed, slot.LoadProfile)
	if cid != slot.CandidateID || eid != slot.EpisodeID || key != slot.DrawKey {
		return Slot{}, Schedule{}, refuse(RefuseEpisodeMismatch, "%s candidate keys do not re-derive", slot.ProductionID)
	}
	if claim.EpisodeID != slot.EpisodeID || claim.RunSeed != slot.Seed {
		return Slot{}, Schedule{}, refuse(RefuseEpisodeMismatch, "episode %s seed %d, slot %s seed %d", claim.EpisodeID, claim.RunSeed, slot.EpisodeID, slot.Seed)
	}
	ja := a.JudgeAuthority()
	if want := EpisodeSpec(ja, sched.Runtime, slot.Regime, slot.Seed, slot.LoadProfile, slot.EpisodeID); claim.World != want {
		return Slot{}, Schedule{}, refuse(RefuseWorldMismatch, "world %+v is not the slot's %+v", claim.World, want)
	}
	if c.EpisodeMode != slot.EpisodeMode {
		return Slot{}, Schedule{}, refuse(RefuseModeMismatch, "context mode %s, slot %s", c.EpisodeMode, slot.EpisodeMode)
	}
	var fam FaultFamily
	switch slot.EpisodeMode {
	case factory.EpisodeModeHealthy:
		if claim.ScenarioID != a.Contracts.HealthyScenario || len(claim.FaultIDs) != 0 || c.ControlledFault != nil || c.ControlledFaultB != nil || claim.FaultB != nil {
			return Slot{}, Schedule{}, refuse(RefuseModeMismatch, "a HEALTHY slot runs %s with no fault", a.Contracts.HealthyScenario)
		}
	case factory.EpisodeModeControlledFault:
		f, cf := slot.Fault, c.ControlledFault
		if fam, ok = a.Family(slot.FaultFamily); !ok || f == nil {
			return Slot{}, Schedule{}, refuse(RefuseFaultPlanMismatch, "%s family %q is not admitted", slot.ProductionID, slot.FaultFamily)
		}
		if slot.IsCompound() || slot.FaultB != nil {
			// C14-COMPOUND: the claim is both members, in schedule order.
			if err := verifyCompoundClaim(a, slot, claim); err != nil {
				return Slot{}, Schedule{}, err
			}
		} else if claim.ScenarioID != a.Contracts.ControlledFaultScenario || len(claim.FaultIDs) != 1 || claim.FaultIDs[0] != f.ActuatorID ||
			claim.FaultB != nil || c.ControlledFaultB != nil {
			return Slot{}, Schedule{}, refuse(RefuseFaultPlanMismatch, "a CONTROLLED_FAULT slot runs %s %s", a.Contracts.ControlledFaultScenario, f.ActuatorID)
		}
		if cf == nil || cf.Family != f.Family || cf.ActuatorID != f.ActuatorID || cf.TargetService != f.TargetService || cf.TargetSlot != f.TargetSlot ||
			cf.ProviderKind != f.ProviderKind || cf.ProviderRef != f.ProviderRef || cf.ExpectedCondition != f.ExpectedCondition || !sha256Pattern.MatchString(cf.SealedParametersSHA256) {
			return Slot{}, Schedule{}, refuse(RefuseFaultPlanMismatch, "context fault plan is not the slot's")
		}
		if rungIndex(fam.Ladder, cf.Params) < 0 {
			return Slot{}, Schedule{}, refuse(RefuseParamsNotPredeclared, "params %v are not a predeclared %s rung", cf.Params, fam.Family)
		}
		if claim.FaultService != f.TargetService || claim.FaultSlot != f.TargetSlot || claim.FaultRef != f.ProviderRef ||
			claim.FaultKind != f.ProviderKind || !sameParams(claim.FaultParams, cf.Params) {
			return Slot{}, Schedule{}, refuse(RefuseFaultPlanMismatch, "targets-file fault binding is not the context's")
		}
	}
	// World reproduction and novelty against the sealed corpus plus every
	// earlier pilot selection.
	if judge == nil {
		judge = a.WorldJudge(sched.Runtime)
	}
	j, err := judge.Judge(slot.Regime, slot.Seed, slot.LoadProfile, slot.EpisodeID)
	if err != nil {
		return Slot{}, Schedule{}, refuse(RefuseWorldNotReproduced, "%v", err)
	}
	if j.Verdict != VerdictEligible || j.WorldBundleSHA256 != slot.WorldBundleSHA256 || j.MaterializedBundleSHA256 != slot.MaterializedBundleSHA256 ||
		j.Fingerprint == nil || slot.Fingerprint == nil || j.Fingerprint.ExactTopologyFingerprint != slot.Fingerprint.ExactTopologyFingerprint {
		return Slot{}, Schedule{}, refuse(RefuseWorldNotReproduced, "re-judged world %s (%s) is not the sealed %s", j.WorldBundleSHA256, j.Verdict, slot.WorldBundleSHA256)
	}
	corpus := append([]CorpusMember(nil), s.Base...)
	for _, e := range sched.Slots {
		if e.Sequence >= slot.Sequence {
			break
		}
		if !e.Empty && e.Fingerprint != nil {
			corpus = append(corpus, CorpusMember{WorldID: e.EpisodeID, Source: SourceProduction, Seed: e.Seed, Fingerprint: *e.Fingerprint, WorldBundleSHA256: e.WorldBundleSHA256})
		}
	}
	n := noveltyOf(a.Novelty.NearDuplicateThreshold, *j.Fingerprint, j.WorldBundleSHA256, true, slot.Seed, slot.EpisodeID, corpus)
	if n.Verdict != NoveltyNovel || slot.Novelty == nil || slot.Novelty.Verdict != NoveltyNovel {
		return Slot{}, Schedule{}, refuse(RefuseWorldNotNovel, "%s world is %s (%s)", slot.ProductionID, n.Verdict, n.Detail)
	}
	if slot.EpisodeMode == factory.EpisodeModeControlledFault {
		f, cf := slot.Fault, c.ControlledFault
		found := false
		for _, t := range eligibleTargets(fam, fam.Ladder[len(fam.Ladder)-1], j.Targets) {
			found = found || (t.Service == f.TargetService && t.Slot == f.TargetSlot)
		}
		if !found {
			return Slot{}, Schedule{}, refuse(RefuseTargetNotReproduced, "%s/%s is no longer an eligible %s target", f.TargetService, f.TargetSlot, f.Family)
		}
		if att == nil {
			return Slot{}, Schedule{}, refuse(RefuseGateAAttestationMissing, "%s: no slot Gate-A attestation; a pilot fault parameter exists only through its world-bound Gate-A", slot.ProductionID)
		}
		if slot.IsCompound() || slot.FaultB != nil {
			// C14-COMPOUND: member B re-judged, the pair proof re-derived,
			// and one attestation per member, each against its own receipt.
			if err := verifyCompoundWorld(a, slot, j, c, att); err != nil {
				return Slot{}, Schedule{}, err
			}
		}
		b := PilotFaultBinding{WorldBundleSHA256: slot.WorldBundleSHA256, ActuatorID: f.ActuatorID, Family: f.Family, TargetKind: f.ProviderKind,
			TargetService: f.TargetService, TargetSlot: f.TargetSlot, Params: cloneParams(cf.Params), ReceiptSHA256: cf.SealedParametersSHA256}
		if err := att.AttestPilotGateA(b); err != nil {
			return Slot{}, Schedule{}, refuse(RefuseGateAAttestationRejected, "%s: %v", slot.ProductionID, err)
		}
	}

	return slot, sched, nil
}

// IsPilotContext reports whether a production context names the D9 pilot.
func IsPilotContext(c factory.CampaignContext) bool { return c.CampaignOrigin == PilotCampaignID }
