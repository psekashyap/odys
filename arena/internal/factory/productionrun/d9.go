package productionrun

import (
	"context"
	"errors"
	"fmt"
	"github.com/psekashyap/odys/arena/internal/factory/q01"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/custody"
	"github.com/psekashyap/odys/arena/internal/factory/externaldq"
	"github.com/psekashyap/odys/arena/internal/factory/guardbridge"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/slotbudget"
	"github.com/psekashyap/odys/arena/internal/factory/slotgatea"
)

// D9 configures the Day 9 pilot (D9_MULTISEED_PILOT_V1) seams. A nil
// Config.D9 keeps the D7 behaviour exactly. Under D9:
//
//   - fault slots run a per-slot, world-bound Gate-A sub-phase (A2
//     slotgatea) before EPISODE_START: G01 closes the slot
//     GATE_A_NOT_QUALIFIED (consumed, no retry, no substitute world), G02
//     refuses before any Gate-A world, G03 aborts (E2);
//   - the external DQ + eligibility verdict (A4 externaldq) decides
//     eligibility; ADMISSION_RECORDED is non-deciding (E3);
//   - slotbudget bounds the epoch, Gate-A and the episode (E5), guardbridge
//     owns episode safety (E4), custody seals, re-verifies and uploads
//     every slot (E6), and gated episodes are REVIEW until quiescence
//     tolerances are pre-registered (Q01).
//
// Every seam is required: a missing one refuses the run before any ledger
// record (fail closed). Live implementations are NOT_EXECUTED.
type D9 struct {
	Pilot production.PilotSealed
	// KubeContext is the cohort's kube context (part of the Gate-A binding).
	KubeContext string
	// GateA is the per-slot Gate-A qualifier; nil is slotgatea.NotExecuted.
	GateA       slotgatea.Qualifier
	GateAPolicy slotgatea.Policy
	// ExternalDQ runs the pinned external tools; Python and DQToolDir are
	// handed to it. DQAuthority must be AUTHORITATIVE (externaldq refuses a
	// PROPOSED one with X02 anyway).
	ExternalDQ  externaldq.Invoker
	DQAuthority externaldq.Authority
	Python      string
	DQToolDir   string
	// Budget is an optional operator bound set (E5). It may only be tighter
	// than the authority's human pre-registered slot_budget; the zero Budget
	// uses the pre-registered values. An authority whose slot_budget is
	// UNSET never runs (P1-A3-9).
	Budget slotbudget.Budget
	// Guard owns episode and Gate-A safety (E4).
	Guard GuardSource
	// Uploader and Reader are the independent off-VM custody path (E6).
	// UploadPrefix is the training-readable root: it is reserved for a
	// reviewed D9 model-facing export and receives no slot tree (C10
	// TRAIN-ROOT-LEAK-1: the sealed episode stage and the private tree both
	// go under the evaluator-private root).
	Uploader     custody.Uploader
	Reader       custody.Reader
	UploadPrefix string
	// EvaluatorPrivatePrefix is the evaluator-private tree's root (default
	// "evaluator-private/<UploadPrefix>"). It must share no string prefix
	// with UploadPrefix (either way), so no prefix listing of the training
	// root can see evaluator truth (A7-P2-F3). The human's off-VM
	// destination decision should also give it a separate principal/bucket.
	EvaluatorPrivatePrefix string
	// QuiescenceTolerances are the human pre-registered Q01 tolerances
	// (contract q01.ContractV1, C10, q01.ContractV2, C12, or
	// q01.ContractV3, C13; the record names it). Nil keeps the C9 behaviour: every
	// gated episode is REVIEW (Q01), never INCLUDE.
	QuiescenceTolerances *QuiescenceTolerances
	// StopAfterGateA limits the run to the first fault slot's Gate-A
	// sub-phase (first-live runbook step 1, arena-factory-production
	// d9-gatea): once GATE_A_ADMITTED is ledgered the slot closes consumed
	// with S01 and no episode starts.
	StopAfterGateA bool
	// EpisodeBadDeploy is the human-approved F-BAD-DEPLOY episode image
	// binding (NF-GATE; d9live derives it from the run configuration). Nil:
	// no F-BAD-DEPLOY episode can be planned (refused before its Gate-A).
	EpisodeBadDeploy *production.EpisodeBadDeploy
	// LocalResearch (C11) runs the pipeline in local-research mode: local,
	// not independent custody, and no canonical INCLUDE (local_research.go).
	LocalResearch *LocalResearch
	// CompoundQuiescence (C14-COMPOUND) is the pinned arena.d9.q01c.v1
	// record of a revision-4 compound authority (the run configuration's
	// quiescence_tolerances). Nil: a compound slot is REVIEW (Q01).
	CompoundQuiescence *CompoundQuiescence
	// FactoryAutoRemediation is the run configuration's optional
	// factory_auto_remediation ("true" | "false"; "" when the key is
	// absent, today's behaviour). Every episode's experiment truth must
	// record exactly this mode (EvaluateTruthWithRemediation).
	FactoryAutoRemediation string
	// q01Evaluate replaces q01.Evaluate in this package's tests only (nil:
	// q01.Evaluate); no other package can set it.
	q01Evaluate func(q01.Input) q01.Verdict
	// compoundEvaluate replaces compoundEvaluate (q01c.Evaluate when
	// linked) in this package's tests only.
	compoundEvaluate func(compoundQ01Input) compoundQ01Verdict
	// q01Queues replaces production.WorldDeclaresQueues likewise.
	q01Queues func(production.Slot) (bool, error)
}

// QuiescenceTolerances is the pre-registered Q01 record and the sha256 of
// its pinned bytes (the run configuration's pin).
type QuiescenceTolerances struct {
	PreRegistrationSHA256 string
	Record                q01.Tolerances
}

// GuardSource is the guard v4 seam (A5 guardbridge). Live is the
// heartbeat check during a step (nil while the guard runs); Verdict reads
// the guard's evidence after the step returned.
type GuardSource interface {
	Live(seq int64, step string) error
	Verdict(seq int64, step string, notBefore, now time.Time) guardbridge.Verdict
}

// Guard steps.
const (
	GuardStepGateA   = "gate-a"
	GuardStepEpisode = "episode"
	// GuardStepGateAB is member B's Gate-A step of a C14-COMPOUND slot.
	GuardStepGateAB = "gate-a-b"
)

// PilotView is the D7-shaped view of the pilot authority that the shared
// controller code reads (contracts, cohort, deployment, execution,
// controller policy, admitted families, campaign identity). The pilot's own
// fields (epoch template, bounds, actuators) are read from D9.Pilot.
func PilotView(p production.PilotSealed) production.Sealed {
	a := p.Authority
	var fams []production.FaultFamily
	for _, x := range a.Actuators {
		if x.PilotAdmitted && x.Schedule != nil {
			fams = append(fams, *x.Schedule)
		}
	}
	view := production.Authority{Schema: a.Schema, SelectorVersion: a.SelectorVersion, Program: a.Program, CampaignID: a.CampaignID,
		Classification: a.Classification, DistributionClaim: a.DistributionClaim, Contracts: a.Contracts, Cohort: a.Cohort,
		Deployment: a.Deployment, SeedDomain: a.SeedDomain, ForbiddenSeedRanges: a.ForbiddenSeedRanges, ExcludedSeeds: a.ExcludedSeeds,
		Execution: a.Execution, FaultFamilies: fams, Controller: a.Controller,
		HistoricalRefusals: production.HistoricalRefusals{CampaignIDs: a.Refusals.CampaignIDs, AuthorizationSHA256s: a.Refusals.AuthoritySHA256s}}

	return production.Sealed{Authority: view, Raw: p.Raw, SHA256: p.SHA256, Base: p.Base}
}

// d9 reports whether the controller runs the Day 9 pilot.
func (c *Controller) d9() bool { return c.Cfg.D9 != nil }

// PreflightD9 runs the path and D9 configuration checks Run performs before
// any ledger record, and nothing else: it reads only the reference-set file,
// writes nothing and runs nothing (LW-1 d9-check). A nil D9 is refused.
func (c *Controller) PreflightD9() error {
	if !c.d9() {
		return fmt.Errorf("%w: not a D9 controller", ErrD9)
	}
	if err := c.checkPaths(); err != nil {
		return err
	}

	return c.checkD9()
}

// SealedBudget is the authority's human pre-registered slot budget with the
// controller's disk floors (the bound an operator budget may only tighten).
func SealedBudget(p production.PilotAuthority, floors production.DiskFloors) (slotbudget.Budget, error) {
	return sealedBudget(p, floors)
}

// sealedBudget derives the budget from the authority's human
// pre-registered slot budget (A3 authority revision 2). An UNSET budget
// (UNSET_PENDING_HUMAN_PREREGISTRATION) is an error: no pilot runs without
// it (P1-A3-9). Disk floors are the controller policy's and the pilot's.
func sealedBudget(p production.PilotAuthority, floors production.DiskFloors) (slotbudget.Budget, error) {
	sb := p.SlotBudget
	if !sb.Set() || sb.GateAMaxSeconds == nil || sb.SlotMaxSeconds == nil || sb.InterSlotMaxSeconds == nil || sb.EpochMaxSeconds == nil {
		return slotbudget.Budget{}, fmt.Errorf("pilot slot budget is %s (%s): a human must pre-register it before any pilot slot runs (P1-A3-9)", sb.Status, sb.PendingDecision)
	}
	gib := func(v float64) int64 { return int64(v * (1 << 30)) }
	sec := func(v *int64) time.Duration { return time.Duration(*v) * time.Second }

	return slotbudget.Budget{GateAMax: sec(sb.GateAMaxSeconds), SlotMax: sec(sb.SlotMaxSeconds), InterSlotMax: sec(sb.InterSlotMaxSeconds), EpochMax: sec(sb.EpochMaxSeconds),
		Disk: slotbudget.DiskFloors{HardStopBytes: gib(floors.HardStopFreeGiB), PauseAtBoundaryBytes: gib(maxF(floors.PauseAtBoundaryFreeGiB, p.Bounds.DiskFloorFreeGiB)),
			PerSlotWorstBytes: gib(1)}}, nil
}

func maxF(a, b float64) float64 {
	if a > b {
		return a
	}

	return b
}

// budget is the effective budget: the pre-registered authority budget, or
// an operator budget that is only ever tighter than it.
func (c *Controller) budget() (slotbudget.Budget, error) {
	d := c.Cfg.D9
	sealed, err := sealedBudget(d.Pilot.Authority, c.Cfg.Sealed.Authority.Controller.Disk)
	if err != nil {
		return slotbudget.Budget{}, err
	}
	b := d.Budget
	if b == (slotbudget.Budget{}) {
		b = sealed
	}
	if err := b.Validate(); err != nil {
		return b, err
	}
	switch {
	case b.EpochMax > sealed.EpochMax, b.GateAMax > sealed.GateAMax, b.SlotMax > sealed.SlotMax, b.InterSlotMax > sealed.InterSlotMax:
		return b, fmt.Errorf("operator budget %v/%v/%v/%v (epoch/gate-a/slot/inter-slot) exceeds the pre-registered %v/%v/%v/%v",
			b.EpochMax, b.GateAMax, b.SlotMax, b.InterSlotMax, sealed.EpochMax, sealed.GateAMax, sealed.SlotMax, sealed.InterSlotMax)
	case b.Disk.PauseAtBoundaryBytes < sealed.Disk.PauseAtBoundaryBytes, b.Disk.HardStopBytes < sealed.Disk.HardStopBytes:
		return b, fmt.Errorf("operator disk floors are below the sealed floors")
	}

	return b, nil
}

// checkD9 refuses a D9 run whose seams are missing or unsafe, before any
// ledger record (fail closed). It also enforces Z12 (a non-empty novelty
// reference set) and the off-VM custody precondition.
func (c *Controller) checkD9() error {
	d := c.Cfg.D9
	var why []string
	if err := d.Pilot.Authority.Validate(); err != nil || d.Pilot.SHA256 != c.Cfg.Sealed.SHA256 || c.Cfg.Sealed.Authority.CampaignID != d.Pilot.Authority.CampaignID {
		why = append(why, fmt.Sprintf("pilot authority is not the sealed view (%v)", err))
	}
	if c.Cfg.Params != nil {
		why = append(why, "a D9 run has no sealed Gate-A parameter file: each fault slot is bound by its own Gate-A")
	}
	if d.KubeContext == "" {
		why = append(why, "no kube context for the Gate-A binding")
	}
	if d.ExternalDQ == nil || d.Python == "" || d.DQToolDir == "" {
		why = append(why, "no external DQ invoker, interpreter or tool directory (E3)")
	} else if err := d.DQAuthority.Validate(); err != nil || d.DQAuthority.Status != externaldq.StatusAuthoritative {
		why = append(why, fmt.Sprintf("external DQ authority %q is not AUTHORITATIVE (%v)", d.DQAuthority.Name, err))
	}
	if d.Guard == nil {
		why = append(why, "no guard source (E4: guard v4 owns episode safety)")
	}
	if d.Uploader == nil || d.Reader == nil || d.UploadPrefix == "" {
		// Contract pilot_bounds.off_vm_backup_verified_precondition: no slot
		// may run without an independent off-VM read-back path. Offline the
		// live uploader is NOT_EXECUTED.
		why = append(why, "no off-VM uploader/reader (E6 precondition; live uploader "+custody.LiveUploaderStatus+")")
	} else if d.Uploader.Principal() == d.Reader.Principal() {
		why = append(why, "uploader and reader principal are the same")
	} else if d.LocalResearch != nil {
		if !d.LocalResearch.valid() || d.Uploader.Principal() != LocalUploaderPrincipal || d.Reader.Principal() != LocalReaderPrincipal {
			why = append(why, "local-research mode needs its schema, its verbatim notice and the local custody principals")
		}
	} else if strings.HasPrefix(d.Uploader.Principal(), LocalPrincipalPrefix) || strings.HasPrefix(d.Reader.Principal(), LocalPrincipalPrefix) {
		why = append(why, "a canonical run may not use the local-research custody principals")
	}
	if p, q := d.UploadPrefix, privatePrefix(d); strings.HasPrefix(q, p) || strings.HasPrefix(p, q) {
		why = append(why, fmt.Sprintf("evaluator-private upload root %q is not disjoint from the training root %q (no shared string prefix allowed)", q, p))
	}
	if q := d.QuiescenceTolerances; q != nil {
		a := c.Cfg.Sealed.Authority
		switch err := q.Record.Validate(); {
		case err != nil:
			why = append(why, fmt.Sprintf("Q01 tolerances: %v", err))
		case !hex64.MatchString(q.PreRegistrationSHA256):
			why = append(why, "Q01 tolerances: no pinned sha256")
		case q.Record.CampaignID != a.CampaignID || q.Record.ClusterUID != a.Cohort.KubeSystemUID:
			why = append(why, fmt.Sprintf("Q01 tolerances bound to campaign %q / cluster %q, the authority is %q / %q",
				q.Record.CampaignID, q.Record.ClusterUID, a.CampaignID, a.Cohort.KubeSystemUID))
		}
	}
	if _, err := c.budget(); err != nil {
		why = append(why, fmt.Sprintf("budget: %v", err))
	}
	// Z12: novelty must be measured against a non-empty reference set.
	ref := c.Cfg.Reference
	if ref.Mode != factory.ReferenceSetFile || ref.Path == "" || ref.SHA256 == "" {
		why = append(why, fmt.Sprintf("novelty reference set %q is empty (Z12: novelty against nothing is vacuous)", ref.Mode))
	} else if rs, err := factory.LoadReferenceSet(ref.Path, ref.SHA256); err != nil || rs.Record().Size == 0 {
		why = append(why, fmt.Sprintf("novelty reference set %s unusable or empty: %v", ref.Path, err))
	}
	if len(why) > 0 {
		return fmt.Errorf("%w: D9 configuration refused: %v", ErrStopped, why)
	}

	return nil
}

// authorizeEpochBudget is the E5 authorization check: the worst case of
// every slot this authorization admits must fit the epoch cap.
func (c *Controller) authorizeEpochBudget(auth Authorization) error {
	b, err := c.budget()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrAuthorization, err)
	}
	rec := AuthorizedRecord{EpisodeModes: auth.EpisodeModes, FaultFamilies: auth.FaultFamilies, CompoundPairs: auth.CompoundPairs}
	template, err := c.Cfg.D9.Pilot.Authority.Template(1)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrAuthorization, err)
	}
	plan := slotbudget.EpochPlan{}
	for _, t := range template {
		admitted := rec.admitsSlot(t.EpisodeMode, t.FaultFamily, t.CompoundFamily)
		plan.Slots = append(plan.Slots, slotbudget.SlotSpec{ID: production.ProductionID(t.Sequence), Runnable: admitted,
			GateA: admitted && t.EpisodeMode == factory.EpisodeModeControlledFault})
	}
	free, derr := c.Cfg.Disk()
	if derr != nil {
		return fmt.Errorf("%w: disk probe: %v", ErrAuthorization, derr)
	}
	plan.FreeBytes = int64(free * (1 << 30))
	if v := b.AuthorizeEpoch(plan); !v.OK() {
		rule := v.RuleID
		if rule == "" {
			rule = v.DiskRuleID
		}

		return fmt.Errorf("%w: %s: epoch worst case %v (runnable %d, gated %d) against the cap %v: %v", ErrAuthorization, rule,
			v.WorstCase, v.Runnable, v.Gated, v.EpochMax, v.Reasons)
	}

	return nil
}

// gateABinding is the fault slot's full Gate-A binding from A3's pending
// pilot plan; no field is defaulted. Gate-A qualifies the sealed
// target-eligibility rung (authority epoch.target_eligibility_rung =
// MOST_SEVERE_PREDECLARED_RUNG), one of the admissible rungs.
func (c *Controller) gateABinding(pp production.PilotSlotPlan) slotgatea.Binding {
	return c.gateABindingOf(pp.Fault)
}

// gateABindingOf is gateABinding for one pending root (member A's
// pp.Fault, or member B's pp.FaultB of a compound slot).
func (c *Controller) gateABindingOf(f *production.PilotFaultPending) slotgatea.Binding {
	b := c.Cfg.GateBuild

	return slotgatea.Binding{BuildSHA256: b.ExecutableSHA256, GoVersion: b.GoVersion, Revision: b.VCSRevision, VCSModified: b.VCSModified,
		KubeContext: c.Cfg.D9.KubeContext, ClusterUID: c.Cfg.Sealed.Authority.Cohort.KubeSystemUID, WorldBundleSHA256: f.WorldBundleSHA256,
		ActuatorID: f.ActuatorID, Family: f.Family, Target: slotgatea.Target{Kind: f.ProviderKind, Service: f.TargetService, Slot: f.TargetSlot},
		Params: cloneInt64(f.TargetEligibilityRung)}
}

// pilotPlan builds A3's pilot slot plan from the sealed schedule file.
func (c *Controller) pilotPlan(seq, epoch int64, schedSHA256 string) (production.PilotSlotPlan, error) {
	raw, err := os.ReadFile(c.layout().SchedulePath(epoch))
	if err != nil {
		return production.PilotSlotPlan{}, err
	}

	return production.BuildPilotSlotPlan(c.Cfg.D9.Pilot, raw, schedSHA256, c.layout(), seq, c.Cfg.Reference)
}

// episodeBadDeploy is the approved F-BAD-DEPLOY binding for an F-BAD-DEPLOY
// slot (nil for every other family, which never carries one).
func (c *Controller) episodeBadDeploy(pp production.PilotSlotPlan) *production.EpisodeBadDeploy {
	if pp.Fault == nil || pp.Fault.ActuatorID != "F-BAD-DEPLOY" {
		return nil
	}

	return c.Cfg.D9.EpisodeBadDeploy
}

// GateAEnvelopePath is where the admitted slot Gate-A receipt envelope is
// written for arena-gate (ARENA_D9_SLOT_GATE_A_RECEIPT).
func GateAEnvelopePath(runDir string) string {
	return filepath.Join(filepath.Dir(runDir), "gate-a-receipt-envelope.json")
}

func cloneInt64(m map[string]int64) map[string]int64 {
	out := make(map[string]int64, len(m))
	for k, v := range m {
		out[k] = v
	}

	return out
}

// EpisodeStageDir is a D9 slot's episode stage directory: the slot's
// episode directory, whose run/ is the arena-gate run tree (LW-2).
func EpisodeStageDir(runDir string) string { return filepath.Dir(runDir) }

// GateAEvidenceDir is the per-slot Gate-A stage directory.
func GateAEvidenceDir(runDir string) string { return filepath.Join(filepath.Dir(runDir), "gate-a") }

// externalDQ runs the external tools for one sealed stage and evaluates.
func (c *Controller) externalDQ(ctx context.Context, slot production.Slot, plan production.SlotPlan, stageSeal, internal string) externaldq.Verdict {
	d := c.Cfg.D9
	priv := filepath.Dir(plan.ExperimentTruthRoot)
	dqDir := filepath.Join(priv, "external-dq")
	_ = os.MkdirAll(dqDir, 0o700)
	sealFile := filepath.Join(dqDir, "STAGE-SEAL.sha256")
	_ = writeOnce(sealFile, []byte(stageSeal+"\n"))
	kind, actuator, actuatorB := "healthy", "", ""
	if slot.Fault != nil {
		kind, actuator = "fault", slot.Fault.ActuatorID
	}
	var compound string
	var pair [2]string
	if slot.FaultB != nil {
		actuatorB = slot.FaultB.ActuatorID
		// C14-COMPOUND (DQ v4c, CompoundBound): the compound episode's DC-1
		// requirements, bound to the sealed pair.
		if slot.CompoundProof != nil {
			compound, pair = production.CompoundCode, [2]string{slot.CompoundProof.CallerX, slot.CompoundProof.CalleeY}
		}
	}
	inv := externaldq.Invocation{Python: d.Python, ToolDir: d.DQToolDir, Authority: d.DQAuthority, Stage: slot.EpisodeID, StageDir: EpisodeStageDir(plan.RunDir),
		Kind: kind, SealFile: sealFile, ExpectActuator: actuator, ExpectActuatorB: actuatorB, ExpectCompound: compound, ExpectPair: pair, OutDir: filepath.Join(dqDir, "out"),
		Expect: externaldq.Expectation{EpisodeID: slot.EpisodeID, WorldBundleSHA256: slot.WorldBundleSHA256, SourceRevision: c.Cfg.GateBuild.VCSRevision,
			GateSHA256: c.Cfg.Binaries.ArenaGateSHA256, ImageDigest: c.Cfg.Runtime.ArenaImageDigest, ClusterUID: c.Cfg.Sealed.Authority.Cohort.KubeSystemUID,
			StageSealSHA256: stageSeal, Scenario: plan.ScenarioID}}
	out, runErr := d.ExternalDQ.Run(ctx, inv)
	if runErr != nil || out.DQOutputPath == "" {
		// An invoker failure is not a verdict: Evaluate reads the planned
		// output paths and refuses (X01) when they are absent.
		if planned, perr := externaldq.Plan(inv); perr == nil {
			out = planned
		}
	}

	return externaldq.Evaluate(externaldq.InputFrom(inv, out, internal))
}

// ErrD9 marks a D9-only refusal.
var ErrD9 = errors.New("productionrun: D9 refusal")

// privatePrefix is the evaluator-private upload root.
func privatePrefix(d *D9) string {
	if d.EvaluatorPrivatePrefix != "" {
		return d.EvaluatorPrivatePrefix
	}

	return "evaluator-private/" + d.UploadPrefix
}
