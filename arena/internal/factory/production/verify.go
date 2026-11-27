package production

import (
	"fmt"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/liveworld"
)

// Refusal reasons of a production episode claim.
const (
	RefuseBuildNotClean       = "BUILD_NOT_CLEAN"
	RefuseScheduleInvalid     = "SCHEDULE_INVALID"
	RefuseScheduleNotSealed   = "SCHEDULE_NOT_SEALED"
	RefuseAuthorityMismatch   = "AUTHORITY_MISMATCH"
	RefuseRuntimeMismatch     = "RUNTIME_MISMATCH"
	RefuseContextMismatch     = "CONTEXT_MISMATCH"
	RefuseSlotNotRunnable     = "SLOT_NOT_RUNNABLE"
	RefuseEpisodeMismatch     = "EPISODE_MISMATCH"
	RefuseWorldMismatch       = "WORLD_MISMATCH"
	RefuseModeMismatch        = "MODE_MISMATCH"
	RefuseFaultPlanMismatch   = "FAULT_PLAN_MISMATCH"
	RefuseWorldNotReproduced  = "WORLD_NOT_REPRODUCED"
	RefuseTargetNotReproduced = "TARGET_NOT_REPRODUCED"
)

// Refusal is a verification failure with its machine-readable reason.
type Refusal struct {
	Reason string
	Detail string
}

func (r *Refusal) Error() string { return "production: episode refused: " + r.Reason + ": " + r.Detail }

func refuse(reason, format string, args ...any) error {
	return &Refusal{Reason: reason, Detail: fmt.Sprintf(format, args...)}
}

// EpisodeClaim is what arena-gate is about to run.
type EpisodeClaim struct {
	Context factory.CampaignContext
	// ScheduleRaw are the bytes of Context.ProductionSelection.SchedulePath.
	ScheduleRaw           []byte
	EpisodeID             string
	RunSeed               int64
	World                 liveworld.EpisodeSpec
	BuildRevision         string
	BuildModified         bool
	BuildExecutableSHA256 string
	BuildGoVersion        string
	// ScenarioID and FaultIDs are the arena-gate run arguments.
	ScenarioID string
	FaultIDs   []string
	// FaultService/FaultSlot/FaultRef/FaultKind/FaultParams are the targets
	// file's episode binding of the one fault (CONTROLLED_FAULT only).
	FaultService, FaultSlot, FaultRef, FaultKind string
	FaultParams                                  map[string]int64
	// FaultB is the targets file's binding of member B (C14-COMPOUND
	// compound slot only; nil for every other claim).
	FaultB *ClaimFault
}

// ClaimFault is one fault's targets-file episode binding.
type ClaimFault struct {
	Service, Slot, Ref, Kind string
	Params                   map[string]int64
}

// VerifyEpisode admits a production claim only when it is exactly its
// sealed schedule slot, built by the build the schedule was derived with,
// and its world (and fault target) reproduce from the generator. There is
// no fallback.
func VerifyEpisode(s Sealed, claim EpisodeClaim, judge Judge) (Slot, Schedule, error) {
	c := claim.Context
	sel := c.ProductionSelection
	if c.Schema != factory.CampaignContextSchemaV2 || sel == nil || c.CanarySelection != nil || c.QualificationMode != factory.QualificationNone {
		return Slot{}, Schedule{}, refuse(RefuseContextMismatch, "not a production context")
	}
	sched, err := DecodeSchedule(claim.ScheduleRaw, sel.ScheduleSHA256)
	if err != nil {
		return Slot{}, Schedule{}, refuse(RefuseScheduleInvalid, "%v", err)
	}
	if sched.Status != StatusSealed {
		return Slot{}, Schedule{}, refuse(RefuseScheduleNotSealed, "schedule %s is %s", sched.EpochID, sched.Status)
	}
	if sched.AuthoritySHA256 != s.SHA256 {
		return Slot{}, Schedule{}, refuse(RefuseAuthorityMismatch, "schedule authority %s, this build's %s", sched.AuthoritySHA256, s.SHA256)
	}
	if claim.BuildModified || claim.BuildRevision != sched.Runtime.GeneratorSHA {
		return Slot{}, Schedule{}, refuse(RefuseBuildNotClean, "build %q modified=%t; the schedule was derived with %s", claim.BuildRevision, claim.BuildModified, sched.Runtime.GeneratorSHA)
	}
	a := s.Authority
	if c.CampaignOrigin != a.CampaignID || c.CampaignAuthoritySHA256 != s.SHA256 || c.RuntimeCohortID != a.Cohort.ID || c.Program != a.Program ||
		c.SelectionMode != factory.SelectionCampaignSampling {
		return Slot{}, Schedule{}, refuse(RefuseContextMismatch, "context %s/%s/%s/%s", c.CampaignOrigin, c.CampaignAuthoritySHA256, c.RuntimeCohortID, c.SelectionMode)
	}
	slot, ok := sched.SlotFor(sel.Sequence)
	if !ok {
		return Slot{}, Schedule{}, refuse(RefuseContextMismatch, "sequence %d is not in %s", sel.Sequence, sched.EpochID)
	}
	if !slot.Runnable() {
		return Slot{}, Schedule{}, refuse(RefuseSlotNotRunnable, "%s is empty or carries unsealed parameters", slot.ProductionID)
	}
	if claim.EpisodeID != slot.EpisodeID || claim.RunSeed != slot.Seed {
		return Slot{}, Schedule{}, refuse(RefuseEpisodeMismatch, "episode %s seed %d, slot %s seed %d", claim.EpisodeID, claim.RunSeed, slot.EpisodeID, slot.Seed)
	}
	want := EpisodeSpec(a, sched.Runtime, slot.Regime, slot.Seed, slot.LoadProfile, slot.EpisodeID)
	if claim.World != want {
		return Slot{}, Schedule{}, refuse(RefuseWorldMismatch, "world %+v is not the slot's %+v", claim.World, want)
	}
	if c.EpisodeMode != slot.EpisodeMode {
		return Slot{}, Schedule{}, refuse(RefuseModeMismatch, "context mode %s, slot %s", c.EpisodeMode, slot.EpisodeMode)
	}
	switch slot.EpisodeMode {
	case factory.EpisodeModeHealthy:
		if claim.ScenarioID != a.Contracts.HealthyScenario || len(claim.FaultIDs) != 0 || c.ControlledFault != nil {
			return Slot{}, Schedule{}, refuse(RefuseModeMismatch, "a HEALTHY slot runs %s with no fault", a.Contracts.HealthyScenario)
		}
	case factory.EpisodeModeControlledFault:
		f := slot.Fault
		cf := c.ControlledFault
		if claim.ScenarioID != a.Contracts.ControlledFaultScenario || len(claim.FaultIDs) != 1 || claim.FaultIDs[0] != f.ActuatorID {
			return Slot{}, Schedule{}, refuse(RefuseFaultPlanMismatch, "a CONTROLLED_FAULT slot runs %s %s", a.Contracts.ControlledFaultScenario, f.ActuatorID)
		}
		if cf == nil || cf.Family != f.Family || cf.ActuatorID != f.ActuatorID || cf.TargetService != f.TargetService || cf.TargetSlot != f.TargetSlot ||
			cf.ProviderKind != f.ProviderKind || cf.ProviderRef != f.ProviderRef || !sameParams(cf.Params, f.Params) ||
			cf.ExpectedCondition != f.ExpectedCondition || cf.SealedParametersSHA256 != sched.SealedParametersSHA256 {
			return Slot{}, Schedule{}, refuse(RefuseFaultPlanMismatch, "context fault plan is not the slot's")
		}
		if claim.FaultService != f.TargetService || claim.FaultSlot != f.TargetSlot || claim.FaultRef != f.ProviderRef ||
			claim.FaultKind != f.ProviderKind || !sameParams(claim.FaultParams, f.Params) {
			return Slot{}, Schedule{}, refuse(RefuseFaultPlanMismatch, "targets-file fault binding is not the slot's")
		}
	}
	if judge == nil {
		judge = WorldJudge{Authority: a, Runtime: sched.Runtime}
	}
	j, err := judge.Judge(slot.Regime, slot.Seed, slot.LoadProfile, slot.EpisodeID)
	if err != nil {
		return Slot{}, Schedule{}, refuse(RefuseWorldNotReproduced, "%v", err)
	}
	if j.Verdict != VerdictEligible || j.WorldBundleSHA256 != slot.WorldBundleSHA256 || j.MaterializedBundleSHA256 != slot.MaterializedBundleSHA256 ||
		j.Fingerprint == nil || j.Fingerprint.ExactTopologyFingerprint != slot.Fingerprint.ExactTopologyFingerprint {
		return Slot{}, Schedule{}, refuse(RefuseWorldNotReproduced, "re-judged world %s (%s) is not the sealed %s", j.WorldBundleSHA256, j.Verdict, slot.WorldBundleSHA256)
	}
	if f := slot.Fault; f != nil {
		fam, _ := a.Family(f.Family)
		found := false
		for _, t := range eligibleTargets(fam, f.Params, j.Targets) {
			found = found || (t.Service == f.TargetService && t.Slot == f.TargetSlot)
		}
		if !found {
			return Slot{}, Schedule{}, refuse(RefuseTargetNotReproduced, "%s/%s is no longer an eligible %s target", f.TargetService, f.TargetSlot, f.Family)
		}
	}

	return slot, sched, nil
}
