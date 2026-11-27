package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/campaign"
	"github.com/psekashyap/odys/arena/internal/factory/experimenttruth"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/production/pilotgate"
	"github.com/psekashyap/odys/arena/internal/factory/targetedcanary"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
	"github.com/psekashyap/odys/arena/internal/fsseam"
	"github.com/psekashyap/odys/arena/internal/liveworld"
	"github.com/psekashyap/odys/arena/internal/resourceusage"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// EnvFactoryV4Context names the Factory-v4 campaign context file
// (factory.CampaignContext). With it set, a Gate-B run is a Factory-v4
// healthy episode:
//
//   - a CAMPAIGN_SAMPLING context is admitted only when the campaign
//     selection freeze it pins re-derives from the sealed selector inputs
//     and the run is exactly that freeze's selected episode, built by this
//     build (internal/factory/campaign); campaign provenance is never
//     operator-typed, and there is no fallback;
//   - before anything touches a cluster, the world is generated in-process;
//     its healthy load profile's target, derived from the world's own safe
//     peak, is checked against the world's execution capacity, and an
//     ineligible or inadmissible profile is refused, never clamped;
//   - the episode's traffic plan is the world's own load profile, steady or
//     burst-shaped, executed exactly;
//   - after scientific admission has written its manifest, the
//     evaluator-private DQ sidecar is produced from the run's real evidence.
//
// Unset, a run is exactly the pre-Factory-v4 Gate-B run.
const EnvFactoryV4Context = "ARENA_FACTORY_V4_CONTEXT"

// factoryRun is one Factory-v4 run's admitted plan.
type factoryRun struct {
	context   factory.CampaignContext
	reference factory.ReferenceSet
	request   worldgen.LoadProfileRequest
	capacity  worldgen.LoadProfileCapacity
	// selectionNotes record a campaign sample's verified selection.
	selectionNotes []string
	// slot is the verified sealed production slot of a
	// D7F4_CONTINUOUS_PRODUCTION_V1 episode (nil for every v1 context).
	slot              *production.Slot
	canonicalReceipts map[string]production.ArtifactRef
	// pilotGateA is a D9 pilot CONTROLLED_FAULT slot's pending slot Gate-A
	// admission: run.go admits it against the OBSERVED cluster right after
	// ObserveEnvironment, before anything is deployed (nil otherwise).
	pilotGateA *pilotgate.Pending
	// pilotStorePath / pilotStoreBytes are the receipt-store file and the
	// exact bytes the observed-cluster admission verified; the episode
	// registry is built from these bytes, never from a second read.
	pilotStorePath  string
	pilotStoreBytes []byte
	// pilotGateAB / pilotStorePathB / pilotStoreBytesB are member B's
	// (C14-COMPOUND compound slot only; nil/empty otherwise).
	pilotGateAB      *pilotgate.Pending
	pilotStorePathB  string
	pilotStoreBytesB []byte
}

// gateRun is the identity a run was invoked with: its episode ID and seed
// arguments and the running binary's build stamp.
type gateRun struct {
	episodeID string
	seed      int64
	build     qualification.BuildIdentity
}

// prepareFactoryV4 validates the Factory-v4 context and runs the capacity
// preflight. It reads only local files and generates the world in-process:
// it has no cluster access, so a refusal here happens before any workload
// exists. It returns a nil run when no Factory-v4 context is configured.
func prepareFactoryV4(
	scenario episodeharness.Scenario,
	lbl label,
	cfg live.Config,
	d deps,
	gr gateRun,
	stdout, stderr io.Writer,
) (*factoryRun, episodeharness.Scenario, label, int) {
	path := d.getenv(EnvFactoryV4Context)
	if path == "" {
		return nil, scenario, lbl, exitOK
	}
	refuse := func(code int, reason string, format string, args ...any) (*factoryRun, episodeharness.Scenario, label, int) {
		fmt.Fprintf(stdout, "factory_v4\tREFUSED\t%s\n", reason)
		fmt.Fprintf(stderr, "arena-gate: factory-v4: "+format+"\n", args...)

		return nil, episodeharness.Scenario{}, label{}, code
	}

	ctx, err := factory.LoadCampaignContext(path,
		d.getenv(live.EnvEpisodeArchive), d.getenv(EnvDatasetDir), d.getenv(live.EnvEpisodeJournal))
	if err != nil {
		return refuse(exitUsage, "INVALID_CAMPAIGN_CONTEXT", "%v", err)
	}
	if info, err := os.Stat(ctx.DQSidecarRoot); err != nil || !info.IsDir() {
		return refuse(exitUsage, "INVALID_CAMPAIGN_CONTEXT", "dq_sidecar_root %q is not an existing directory", ctx.DQSidecarRoot)
	}
	isProduction := ctx.Schema == factory.CampaignContextSchemaV2
	isCanary := ctx.Schema == factory.CampaignContextSchemaTargetedCanary
	if !isProduction && !isCanary && (!lbl.healthy || len(scenario.Faults) != 0) {
		return refuse(exitUsage, "NOT_A_HEALTHY_SCENARIO", "Factory-v4 episodes are healthy episodes; %s is not", scenario.ID)
	}
	if cfg.Episode == nil {
		return refuse(exitUsage, "NO_EPISODE_WORLD", "%v", live.ErrNoEpisodeConfig)
	}
	var selectionNotes []string
	var slot *production.Slot
	var canonicalReceipts map[string]production.ArtifactRef
	var pilotGateA, pilotGateAB *pilotgate.Pending
	if isCanary {
		in, err := targetedcanary.Load(ctx.CanarySelection.AuthorityPath, ctx.CanarySelection.AuthoritySHA256)
		if err != nil {
			return refuse(exitUsage, "CANARY_AUTHORITY_REFUSED", "%v", err)
		}
		if err := in.VerifyConsumer(gr.build); err != nil {
			return refuse(exitUsage, "CANARY_QUALIFICATION_REFUSED", "%v", err)
		}
		claim := productionClaim(ctx, scenario, cfg, gr)
		sl, err := production.VerifyTargetedCanaryEpisode(in.Sealed, in.Authority, in.SHA256, in.Params, in.Schedules, claim, nil)
		if err != nil {
			return refuse(exitUsage, "CANARY_EPISODE_REFUSED", "%v", err)
		}
		if info, err := os.Stat(ctx.ExperimentTruthRoot); err != nil || !info.IsDir() {
			return refuse(exitUsage, "INVALID_CAMPAIGN_CONTEXT", "experiment_truth_root does not exist")
		}
		slot = &sl
		canonicalReceipts = in.Authority.QualificationReceipts
		fmt.Fprintf(stdout, "factory_v4\tTARGETED_CANARY_EPISODE_VERIFIED\tcampaign=%s\tsequence=%s\tauthority_sha256=%s\n", ctx.CampaignOrigin, sl.ProductionID, in.SHA256)
	} else if isProduction {
		// D7F4_CONTINUOUS_PRODUCTION_V1: the episode must be exactly its
		// sealed epoch-schedule slot, in its sealed episode mode, built by
		// the build the schedule was derived with. There is no fallback.
		sl, pending, pendingB, notes, reason, err := verifyProductionEpisode(ctx, scenario, cfg, gr, d.getenv)
		if err != nil {
			return refuse(exitUsage, "PRODUCTION_EPISODE_REFUSED\treason="+reason, "%v", err)
		}
		if info, err := os.Stat(ctx.ExperimentTruthRoot); err != nil || !info.IsDir() {
			return refuse(exitUsage, "INVALID_CAMPAIGN_CONTEXT", "experiment_truth_root %q is not an existing directory", ctx.ExperimentTruthRoot)
		}
		slot, pilotGateA, pilotGateAB = &sl, pending, pendingB
		fmt.Fprintf(stdout, "factory_v4\tPRODUCTION_EPISODE_VERIFIED\tcampaign=%s\tsequence=%s\tschedule_sha256=%s\n",
			ctx.CampaignOrigin, sl.ProductionID, ctx.ProductionSelection.ScheduleSHA256)
		for _, n := range notes {
			fmt.Fprintf(stdout, "factory_v4\t%s\n", n)
		}
	} else if ctx.SelectionMode == factory.SelectionCampaignSampling {
		f, err := campaign.VerifyCampaignEpisode(campaign.EpisodeClaim{
			Context: ctx, EpisodeID: gr.episodeID, RunSeed: gr.seed,
			World:         cfg.Episode.World.LoadProfileSpec(gr.episodeID),
			BuildRevision: gr.build.VCSRevision, BuildModified: gr.build.VCSModified,
		})
		if err != nil {
			reason := "CAMPAIGN_SAMPLE_REFUSED"
			var r *campaign.Refusal
			if errors.As(err, &r) {
				reason += "\treason=" + r.Reason
			}

			return refuse(exitUsage, reason, "%v", err)
		}
		selectionNotes = f.Notes
		fmt.Fprintf(stdout, "factory_v4\tCAMPAIGN_SAMPLE_VERIFIED\tcampaign=%s\tgeneration=%d\tcandidate=%s\teligible=%d/%d\tfreeze_sha256=%s\n",
			f.CampaignID, f.Generation, f.CandidateID, f.EligibleCount, f.CandidateCount, ctx.CampaignSelection.FreezeSHA256)
	}
	reference, err := ctx.LoadReference()
	if err != nil {
		return refuse(exitUsage, "INVALID_TOPOLOGY_REFERENCE_SET", "%v", err)
	}

	bundle, err := worldgen.Generate(cfg.Episode.World.GenerationInput())
	if err != nil {
		return refuse(exitFailed, "WORLD_GENERATION_FAILED", "%v", err)
	}
	capacity, err := worldgen.CheckLoadProfileCapacity(bundle.World)
	var ineligible *worldgen.IneligibleError
	switch {
	case errors.As(err, &ineligible):
		return refuse(exitFailed, fmt.Sprintf("LOAD_PROFILE_INELIGIBLE\tload_profile=%s\treason=%s\tsafe_peak_milli_rps=%d",
			ineligible.Profile, ineligible.Reason, ineligible.SafePeakMilliRPS), "%v", err)
	case errors.Is(err, worldgen.ErrLoadProfileCapacityNotAdmitted):
		return refuse(exitFailed, fmt.Sprintf("%s\tload_profile=%s\trequested_peak_milli_rps=%d\tsafe_peak_milli_rps=%d\tlimiting_cause=%s",
			worldgen.LoadProfileCapacityReason, bundle.World.LoadProfile.Profile, capacity.RequestedPeakMilliRPS, capacity.SafePeakMilliRPS, capacity.LimitingCause),
			"%v", err)
	case err != nil:
		return refuse(exitFailed, "LOAD_PROFILE_CAPACITY_UNKNOWN", "%v", err)
	}
	req := *bundle.World.LoadProfile
	plan, err := req.TrafficProfile()
	if err != nil {
		return refuse(exitFailed, "LOAD_PROFILE_HAS_NO_TRAFFIC_PLAN", "%v", err)
	}
	switch {
	case slot != nil && slot.IsCompound() && scenario.ID == episodeharness.E3:
		// V2 WP1 (revision 5, IC-1): the verified `run E3 A B` bindings
		// (verifyCompoundClaim pinned the scenario to the authority's) under
		// the world's own load-profile plan: the E3 override, scenario v7.
		if len(scenario.Faults) != 2 || pilotGateAB == nil || slot.CompoundProof == nil || slot.CompoundProof.Independent == nil {
			return refuse(exitUsage, "COMPOUND_SCENARIO_REFUSED", "an IC-1 slot runs E3 with both members admitted (%d faults)", len(scenario.Faults))
		}
		scenario, err = scenario.WithFactoryLoadTraffic(plan)
	case slot != nil && slot.IsCompound():
		// C14-COMPOUND scenario version 6 (S-DEPENDENT-COMPOUND/DC-1): the
		// verified `run E4 A B` bindings under the world's own load-profile
		// plan, the mechanism a healthy episode runs.
		if scenario.ID != episodeharness.E4 || len(scenario.Faults) != 2 || pilotGateAB == nil {
			return refuse(exitUsage, "COMPOUND_SCENARIO_REFUSED", "a compound slot runs E4 with both members admitted (%s, %d faults)", scenario.ID, len(scenario.Faults))
		}
		scenario, err = episodeharness.NewDC1Factory(scenario.Faults[0], scenario.Faults[1], plan)
	case slot != nil && slot.EpisodeMode == factory.EpisodeModeControlledFault:
		// Scenario Version 5: the fault overlay runs exactly the world's own
		// load-profile plan, the mechanism a healthy episode runs.
		scenario, err = scenario.WithFactoryLoadTraffic(plan)
	default:
		scenario, err = scenario.WithHealthyLoadTraffic(plan)
	}
	if err != nil {
		return refuse(exitFailed, "LOAD_PROFILE_PLAN_REFUSED", "%v", err)
	}
	// The load-tier claim keeps the catalogue's one rule: a plan at the
	// load tier must realize it (LOAD_NOT_REALIZED otherwise).
	lbl.requiredLoadRPS = 0
	if plan == episodeharness.LoadTraffic && len(scenario.Faults) == 0 {
		lbl.requiredLoadRPS = int(plan.BaseRPS)
	}
	fmt.Fprintf(stdout, "factory_v4\tPREFLIGHT_ADMITTED\tload_profile=%s\tderivation=%s\ttarget_milli_rps=%d\trequested_peak_milli_rps=%d\tsafe_peak_milli_rps=%d\treference_set=%s\n",
		req.Profile, req.DerivationRule, req.TargetMilliRPS, capacity.RequestedPeakMilliRPS, capacity.SafePeakMilliRPS, reference.Mode)

	return &factoryRun{context: ctx, reference: reference, request: req, capacity: capacity, selectionNotes: selectionNotes, slot: slot, canonicalReceipts: canonicalReceipts,
		pilotGateA: pilotGateA, pilotGateAB: pilotGateAB}, scenario, lbl, exitOK
}

// verifyProductionEpisode is arena-gate's production admission: the run's
// identity, world, scenario and fault binding against the sealed schedule
// slot the context pins (production.VerifyEpisode).
//
// A D9_MULTISEED_PILOT_V1 context (campaign_origin) is verified against the
// pilot authority (embedded, or the external one pilotgate.LoadAuthority
// admits) and its sealed pilot schedule instead
// (production/pilotgate): seed provenance and forbidden ranges, world
// reproduction and novelty, and for a CONTROLLED_FAULT slot the slot Gate-A
// receipt envelope named by ARENA_D9_SLOT_GATE_A_RECEIPT. Every other
// context takes the unchanged D7 path.
//
// A pilot claim's notes record what it was verified under (NF-GATE): the
// authority source and digest (embedded, or the controller-named external
// authority) and, when present, the named human provider opt-in.
func verifyProductionEpisode(ctx factory.CampaignContext, scenario episodeharness.Scenario, cfg live.Config, gr gateRun, getenv func(string) string) (production.Slot, *pilotgate.Pending, *pilotgate.Pending, []string, string, error) {
	if production.IsPilotContext(ctx) {
		a, reason, err := pilotgate.VerifyAdmission(pilotgate.Input{Context: ctx, Claim: productionClaim(ctx, scenario, cfg, gr), Build: gr.build,
			KubeContext: getenv(live.EnvKubeContext), Getenv: getenv})
		if err != nil {
			return production.Slot{}, nil, nil, nil, reason, err
		}
		notes := []string{fmt.Sprintf("D9_PILOT_AUTHORITY\tsource=%s\tsha256=%s", a.AuthoritySource, a.AuthoritySHA256)}
		if a.ProviderQualifyOperator != "" {
			notes = append(notes, fmt.Sprintf("D9_PROVIDER_UNVERIFIED_OPT_IN\tprovider_qualify_operator=%q", a.ProviderQualifyOperator))
		}

		return a.Slot, a.Pending, a.PendingB, notes, "", nil
	}
	if ctx.ControlledFaultB != nil {
		return production.Slot{}, nil, nil, nil, production.RefuseCompoundMismatch, errors.New("a compound context is a D9 pilot revision-4 context only")
	}
	sealed, err := production.Load()
	if err != nil {
		return production.Slot{}, nil, nil, nil, "AUTHORITY_INVALID", err
	}
	raw, err := os.ReadFile(ctx.ProductionSelection.SchedulePath)
	if err != nil {
		return production.Slot{}, nil, nil, nil, production.RefuseScheduleInvalid, err
	}
	claim := productionClaim(ctx, scenario, cfg, gr)
	claim.ScheduleRaw = raw
	slot, _, err := production.VerifyEpisode(sealed, claim, nil)
	if err != nil {
		reason := "UNKNOWN"
		var r *production.Refusal
		if errors.As(err, &r) {
			reason = r.Reason
		}
		return production.Slot{}, nil, nil, nil, reason, err
	}
	return slot, nil, nil, nil, "", nil
}

// admitPilotGateAObserved is the D9 pilot fault slot's slot Gate-A admission
// against the OBSERVED cluster (P1-A3-7). run.go calls it immediately after
// ObserveEnvironment and before the episode registry, journal, archive or
// environment exist, so a refusal deploys and mutates nothing. The observed
// kube-system UID must equal ARENA_D9_CLUSTER_UID, slotgatea.Admit runs with
// the observed context and UID, and the receipt store's qualification
// receipt for the actuator must be the one the admitted envelope embeds.
func admitPilotGateAObserved(run *factoryRun, env qualification.EnvironmentIdentity, build qualification.BuildIdentity, storePath string, stdout, stderr io.Writer) int {
	if run == nil || run.pilotGateA == nil {
		return exitOK
	}
	p := run.pilotGateA
	stored, readErr := os.ReadFile(storePath)
	v, reason, err := p.AdmitObserved(env, build, stored, readErr)
	if err != nil {
		fmt.Fprintf(stdout, "factory_v4\tREFUSED\tPRODUCTION_EPISODE_REFUSED\treason=%s\n", reason)
		fmt.Fprintf(stderr, "arena-gate: factory-v4: d9 slot Gate-A (observed cluster %s): %v\n", env.ClusterUID, err)

		return exitUsage
	}
	run.pilotStorePath, run.pilotStoreBytes = storePath, stored
	fmt.Fprintf(stdout, "factory_v4\tD9_SLOT_GATE_A_ADMITTED\tactuator=%s\tobserved_cluster_uid=%s\treceipt_sha256=%s\tqualification_receipt_sha256=%s\n",
		p.ActuatorID(), env.ClusterUID, v.ReceiptSHA256, v.QualificationReceiptSHA256)

	return exitOK
}

// admitPilotGateABObserved is admitPilotGateAObserved for member B of a
// C14-COMPOUND compound slot (its own envelope, its own receipt-store
// file); a no-op for every other run. Both members are admitted against
// the same observed cluster before anything is deployed.
func admitPilotGateABObserved(run *factoryRun, env qualification.EnvironmentIdentity, build qualification.BuildIdentity, storePath string, stdout, stderr io.Writer) int {
	if run == nil || run.pilotGateAB == nil {
		return exitOK
	}
	p := run.pilotGateAB
	if run.pilotGateA == nil || run.pilotStorePath == "" || filepath.Clean(storePath) == filepath.Clean(run.pilotStorePath) || p.ActuatorID() == run.pilotGateA.ActuatorID() {
		fmt.Fprintf(stdout, "factory_v4\tREFUSED\tPRODUCTION_EPISODE_REFUSED\treason=%s\n", production.RefuseCompoundMismatch)
		fmt.Fprintf(stderr, "arena-gate: factory-v4: compound member B without an admitted member A, or on A's receipt\n")

		return exitUsage
	}
	stored, readErr := os.ReadFile(storePath)
	v, reason, err := p.AdmitObserved(env, build, stored, readErr)
	if err != nil {
		fmt.Fprintf(stdout, "factory_v4\tREFUSED\tPRODUCTION_EPISODE_REFUSED\treason=%s\n", reason)
		fmt.Fprintf(stderr, "arena-gate: factory-v4: d9 slot Gate-A member B (observed cluster %s): %v\n", env.ClusterUID, err)

		return exitUsage
	}
	run.pilotStorePathB, run.pilotStoreBytesB = storePath, stored
	fmt.Fprintf(stdout, "factory_v4\tD9_SLOT_GATE_A_B_ADMITTED\tactuator=%s\tobserved_cluster_uid=%s\treceipt_sha256=%s\tqualification_receipt_sha256=%s\n",
		p.ActuatorID(), env.ClusterUID, v.ReceiptSHA256, v.QualificationReceiptSHA256)

	return exitOK
}

func productionClaim(ctx factory.CampaignContext, scenario episodeharness.Scenario, cfg live.Config, gr gateRun) production.EpisodeClaim {
	if ctx.ControlledFaultB != nil && len(scenario.Faults) == 2 {
		// C14-COMPOUND: member A is Faults[0] (the single-fault fields),
		// member B Faults[1] (FaultB), in schedule order.
		claim := productionClaim(ctx, episodeharness.Scenario{ID: scenario.ID, Faults: scenario.Faults[:1]}, cfg, gr)
		f := scenario.Faults[1]
		claim.FaultIDs = append(claim.FaultIDs, f.FaultID)
		claim.FaultB = &production.ClaimFault{Service: f.Target.Service, Slot: f.Target.Slot, Ref: string(f.Target.ProviderRef),
			Kind: string(f.Target.ProviderKind), Params: f.Params}

		return claim
	}
	claim := production.EpisodeClaim{
		Context: ctx, EpisodeID: gr.episodeID, RunSeed: gr.seed,
		World:         cfg.Episode.World.LoadProfileSpec(gr.episodeID),
		BuildRevision: gr.build.VCSRevision, BuildModified: gr.build.VCSModified,
		BuildExecutableSHA256: gr.build.ExecutableSHA256, BuildGoVersion: gr.build.GoVersion,
		ScenarioID: string(scenario.ID), FaultIDs: []string{},
	}
	for _, f := range scenario.Faults {
		claim.FaultIDs = append(claim.FaultIDs, f.FaultID)
		claim.FaultService, claim.FaultSlot = f.Target.Service, f.Target.Slot
		claim.FaultRef, claim.FaultKind = string(f.Target.ProviderRef), string(f.Target.ProviderKind)
		claim.FaultParams = f.Params
	}
	return claim
}

// factoryEvidenceSource is what the live environment reports about the
// episode it ran: *liveenv.Environment.
type factoryEvidenceSource interface {
	EvaluatorWorld() (liveworld.EvaluatorWorld, error)
	EpisodeTraffic() liveworld.EpisodeTraffic
	MetricStep() time.Duration
	// ResourceEvidence is the observation window's kubelet CPU/memory
	// sampler evidence, nil when none was taken.
	ResourceEvidence() *resourceusage.Evidence
}

// factoryEpisode is one finished, scientifically admitted episode.
type factoryEpisode struct {
	episodeID    string
	manifestPath string
	env          factoryEvidenceSource
	// brainView is the archived observation-window BrainView, nil when the
	// run archived none.
	brainView []byte
	// scenario/result are the run's scenario and harness result: a
	// production episode's evaluator-only fault instants come from them.
	scenario episodeharness.Scenario
	result   episodeharness.Result
}

// finalizeFactoryV4 runs after dataset admission: it reads the written
// manifest back, builds the evaluator-private DQ sidecar from the run's
// real evidence and writes it under the context's private root. It never
// writes or replaces the manifest, and proves it by re-reading its bytes.
// A Factory-v4 run without its sidecar fails.
func finalizeFactoryV4(run *factoryRun, ep factoryEpisode, stdout, stderr io.Writer) int {
	fail := func(reason string, err error) int {
		fmt.Fprintf(stdout, "factory_v4\tNO_SIDECAR\t%s\n", reason)
		fmt.Fprintf(stderr, "arena-gate: factory-v4: %v\n", err)

		return exitFailed
	}

	before, err := os.ReadFile(ep.manifestPath)
	if err != nil {
		return fail("SCIENTIFIC_MANIFEST_UNREADABLE", err)
	}
	manifest, err := dataset.Read(ep.manifestPath)
	if err != nil {
		return fail("SCIENTIFIC_MANIFEST_INVALID", err)
	}
	sum := sha256.Sum256(before)

	deployed, err := ep.env.EvaluatorWorld()
	if err != nil {
		return fail("WORLD_NOT_GENERATED", err)
	}
	world, identity := deployed.Spec, deployed.Identity
	// The requested load is the deployed world's own request, and it must
	// be exactly the one the preflight admitted: never absent, never
	// inferred from the achieved rate (D7-FV4-011).
	if world.LoadProfile == nil || *world.LoadProfile != run.request {
		return fail("LOAD_PROFILE_PROVENANCE_MISMATCH", fmt.Errorf(
			"the deployed world's load profile %+v is not the admitted request %+v", world.LoadProfile, run.request))
	}
	traffic := ep.env.EpisodeTraffic()
	var effective *factory.EffectiveLoad
	if traffic.EffectiveMilliRPS > 0 {
		effective = &factory.EffectiveLoad{
			EffectiveMilliRPS:        traffic.EffectiveMilliRPS,
			EffectivePeakMilliRPS:    traffic.EffectivePeakMilliRPS,
			EffectiveShape:           traffic.Profile,
			EffectiveBurstMultiplier: traffic.EffectiveBurstMultiplier,
		}
	}

	resources := ep.env.ResourceEvidence()
	if resources != nil {
		// The raw readings are kept beside the sidecar for audit; the
		// sidecar is built from exactly these bytes' content.
		if _, err := factory.WriteResourceEvidence(run.context.DQSidecarRoot, ep.episodeID, *resources); err != nil {
			return fail("RESOURCE_EVIDENCE_WRITE_FAILED", err)
		}
	}

	var controlled, compound *factory.ControlledFaultEvidence
	if run.slot != nil && run.slot.EpisodeMode == factory.EpisodeModeControlledFault {
		var applied time.Time
		if len(ep.result.Faults) == 1 {
			applied = ep.result.Faults[0].AppliedAt
		}
		if run.slot.IsCompound() && len(ep.result.Faults) == 2 && run.context.ControlledFaultB != nil {
			// C14-COMPOUND: both members on member A's pre-fault segment.
			applied = ep.result.Faults[0].AppliedAt
			compound = &factory.ControlledFaultEvidence{InjectionAt: applied, TargetService: run.context.ControlledFaultB.TargetService}
		}
		controlled = &factory.ControlledFaultEvidence{InjectionAt: applied, TargetService: run.context.ControlledFault.TargetService}
	}

	sidecar, err := factory.ProduceEpisodeEvidence(factory.LiveEpisodeEvidence{
		EpisodeID:       ep.episodeID,
		Campaign:        run.context.Campaign(),
		World:           world,
		ServiceSlots:    identity.Slots,
		IngressServices: traffic.IngressServices,
		Effective:       effective,
		BrainView:       ep.brainView,
		MetricStep:      ep.env.MetricStep(),
		Manifest:        manifest,
		ManifestSHA256:  hex.EncodeToString(sum[:]),
		Reference:       run.reference,
		Resources:       resources,
		SelectionNotes:  run.selectionNotes,
		ControlledFault: controlled,
		CompoundFault:   compound,
	})
	if err != nil {
		return fail("EVIDENCE_INVALID", err)
	}
	path, err := factory.WriteDQSidecar(run.context.DQSidecarRoot, sidecar)
	if err != nil {
		return fail("SIDECAR_WRITE_FAILED", err)
	}

	if run.slot != nil {
		truthPath, err := writeExperimentTruth(run, ep, manifest, hex.EncodeToString(sum[:]))
		if err != nil {
			return fail("EXPERIMENT_TRUTH_WRITE_FAILED", err)
		}
		fmt.Fprintf(stdout, "factory_v4\tEXPERIMENT_TRUTH\tsequence=%s\trecord=%s\n", run.slot.ProductionID, truthPath)
	}

	after, err := os.ReadFile(ep.manifestPath)
	if err != nil || !bytes.Equal(before, after) {
		return fail("SCIENTIFIC_MANIFEST_CHANGED", fmt.Errorf("the scientific manifest changed while the DQ sidecar was produced: %v", err))
	}

	qualified := "ABSENT"
	if sidecar.LoadProfile != nil {
		qualified = string(sidecar.LoadProfile.LoadProfileQualified)
	}
	cpu, memory := "ABSENT", "ABSENT"
	if r := sidecar.ResourceUsage; r != nil {
		cpu, memory = string(r.TotalCPUMeanCores.State), string(r.TotalMemoryMeanBytes.State)
	}
	fmt.Fprintf(stdout, "factory_v4\tSIDECAR\tscientific_verdict=%s\tdataset_fitness=%s\tload_profile_qualified=%s\tcpu=%s\tmemory=%s\treasons=%v\tsidecar=%s\n",
		sidecar.ScientificVerdict, sidecar.DatasetFitness, qualified, cpu, memory, sidecar.FitnessReasons, path)

	return exitOK
}

// writeExperimentTruth writes the production episode's evaluator-private
// experiment truth: its mode and, for CONTROLLED_FAULT, the fault family,
// target, configuration, expected condition and the run's own journaled
// injection and harness-recovery instants. It is written under the
// context's experiment_truth_root, never the archive or dataset directory.
func writeExperimentTruth(run *factoryRun, ep factoryEpisode, m dataset.Manifest, manifestSHA256 string) (string, error) {
	in := experimenttruth.Input{
		CampaignID: run.context.CampaignOrigin, Sequence: run.slot.Sequence, EpisodeID: ep.episodeID, Context: run.context,
		WindowStart: m.WindowStart, WindowEnd: m.WindowEnd, TruthSeal: m.TruthSeal, ScenarioDigest: m.ScenarioDigest,
		ScientificManifestSHA256: manifestSHA256,
	}
	if p := m.Phases; p != nil && p.Baseline != nil {
		in.BaselineStart, in.BaselineEnd = p.Baseline.Start, p.Baseline.End
	}
	// V2: the recorded FACTORY_AUTO_REMEDIATION mode selects the
	// restoration roles (experimenttruth.RestorationRoles); none: today's.
	if r := m.Remediation; r != nil {
		in.FactoryAutoRemediation = r.Mode.String()
	}
	if run.slot.EpisodeMode == factory.EpisodeModeControlledFault && run.slot.IsCompound() {
		// C14-COMPOUND: member A then member B, in schedule order.
		if len(ep.result.Faults) != 2 || len(ep.scenario.Plan.Faults) != 2 || run.context.ControlledFaultB == nil {
			return "", fmt.Errorf("a compound run reported %d fault(s)", len(ep.result.Faults))
		}
		in.Fault = faultRun(ep.result.Faults[0], ep.scenario.Plan.Faults[0].Offset, ep.result.OnsetShift, ep.scenario.Plan.Faults[0].TTL)
		in.FaultB = faultRun(ep.result.Faults[1], ep.scenario.Plan.Faults[1].Offset, ep.result.OnsetShift, ep.scenario.Plan.Faults[1].TTL)
	} else if run.slot.EpisodeMode == factory.EpisodeModeControlledFault {
		if len(ep.result.Faults) != 1 || len(ep.scenario.Plan.Faults) != 1 {
			return "", fmt.Errorf("a controlled-fault run reported %d fault(s)", len(ep.result.Faults))
		}
		in.Fault = faultRun(ep.result.Faults[0], ep.scenario.Plan.Faults[0].Offset, ep.result.OnsetShift, ep.scenario.Plan.Faults[0].TTL)
	}
	rec, err := experimenttruth.Build(in)
	if err != nil {
		return "", err
	}

	return experimenttruth.Write(run.context.ExperimentTruthRoot, rec)
}

// faultRun copies the harness fault report's journaled instants.
func faultRun(rep episodeharness.FaultReport, offset, shift, ttl time.Duration) *experimenttruth.FaultRun {
	f := &experimenttruth.FaultRun{
		RecoveryMode: string(rep.RecoveryMode), AppliedAt: rep.AppliedAt, RecoveryRequestedAt: rep.RecoveryRequestedAt, RemovedAt: rep.RemovedAt,
		Outcome:         fmt.Sprintf("%s/%s/%s", rep.Outcome.Actuation, rep.Outcome.Effect, rep.Outcome.Recovery),
		RecoveryOutcome: string(rep.Outcome.Recovery), PlannedOffset: offset, OnsetShift: shift, TTL: ttl,
	}
	for _, st := range rep.Steps {
		switch st.Name {
		case actuator.StepInject:
			f.InjectStartedAt = st.At
		case actuator.StepObserveActuation:
			f.ActuationConfirmedAt, f.ActuationApplied = st.At, st.Status == "APPLIED"
		case actuator.StepObserveEffect:
			f.EffectRecordedAt = st.At
		}
	}
	if rep.Effect != nil {
		f.EffectEnd = rep.Effect.End
	}
	if rep.Recovery != nil {
		f.RecoveryEnd = rep.Recovery.End
	}

	return f
}

// pinnedReceiptFS serves the receipt store with the admitted receipt file
// pinned to the exact bytes the observed-cluster admission verified
// (A7-P3-F2): qualification.NewEpisodeRegistry reads that file through this
// filesystem, so the store is never read a second time for it and a swap
// after admission cannot reach the registry. Every other path is the OS.
type pinnedReceiptFS struct {
	fsseam.OS
	path string
	raw  []byte
	// pathB / rawB pin member B's receipt file (C14-COMPOUND only).
	pathB string
	rawB  []byte
}

func (p pinnedReceiptFS) ReadFile(path string) ([]byte, error) {
	if filepath.Clean(path) == p.path {
		return append([]byte(nil), p.raw...), nil
	}
	if p.pathB != "" && filepath.Clean(path) == p.pathB {
		return append([]byte(nil), p.rawB...), nil
	}

	return p.OS.ReadFile(path)
}

// pilotRegistryStore is the receipt store the episode registry is built
// from: for an admitted D9 pilot fault slot, the store with its receipt
// pinned to the verified bytes; otherwise store unchanged.
func pilotRegistryStore(run *factoryRun, store *qualification.Store) (*qualification.Store, error) {
	if run == nil || run.pilotGateA == nil {
		return store, nil
	}
	if run.pilotStorePath == "" || run.pilotStoreBytes == nil {
		return nil, errors.New("d9 pilot fault slot reached the episode registry without an admitted receipt")
	}
	path := filepath.Clean(run.pilotStorePath)
	pinned := pinnedReceiptFS{path: path, raw: run.pilotStoreBytes}
	if run.pilotGateAB != nil {
		if run.pilotStorePathB == "" || run.pilotStoreBytesB == nil || filepath.Dir(filepath.Clean(run.pilotStorePathB)) != filepath.Dir(path) {
			return nil, errors.New("d9 compound slot reached the episode registry without member B's admitted receipt")
		}
		pinned.pathB, pinned.rawB = filepath.Clean(run.pilotStorePathB), run.pilotStoreBytesB
	}

	return qualification.OpenStore(filepath.Dir(path), pinned)
}
