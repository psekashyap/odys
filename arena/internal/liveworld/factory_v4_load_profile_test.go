package liveworld

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// Factory-v4: the requested healthy load profile is an explicit, required
// deploy input that reaches generation and the private world record, and is
// never defaulted.

func withoutFlag(args []string, flag string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] == flag {
			i++

			continue
		}
		out = append(out, args[i])
	}

	return out
}

func withFlag(args []string, flag, value string) []string {
	out := withoutFlag(args, flag)

	return append(out, flag, value)
}

func TestFactoryV4DeployRequiresAnExplicitKnownLoadProfile(t *testing.T) {
	if _, err := parseDeployRequest(withoutFlag(gate07DeployCLIArgs(), "--load-profile")); err == nil ||
		!strings.Contains(err.Error(), "--load-profile is required") {
		t.Fatalf("deploy without a load profile: err=%v", err)
	}
	for _, bad := range []string{"HIGH_SAFE", "healthy_high", "HEALTHY_EXTREME"} {
		_, err := parseDeployRequest(withFlag(gate07DeployCLIArgs(), "--load-profile", bad))
		if !errors.Is(err, worldgen.ErrUnknownLoadProfile) {
			t.Errorf("load profile %q: err=%v", bad, err)
		}
	}
	for _, p := range worldgen.HealthyLoadProfiles() {
		req, err := parseDeployRequest(withFlag(gate07DeployCLIArgs(), "--load-profile", string(p)))
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if req.GenerationInput.LoadProfile != p {
			t.Fatalf("%s parsed as %q", p, req.GenerationInput.LoadProfile)
		}
	}
}

func TestFactoryV4EpisodeSpecRendersTheLoadProfile(t *testing.T) {
	spec := day5EpisodeSpec()
	spec.LoadProfile = string(worldgen.LoadProfileHealthyHigh)
	if err := spec.Validate(); err != nil {
		t.Fatal(err)
	}
	args := strings.Join(spec.Args(), " ")
	if !strings.Contains(args, "-load-profile HEALTHY_HIGH") {
		t.Fatalf("args %s", args)
	}
	req, err := parseDeployRequest(spec.Args())
	if err != nil {
		t.Fatal(err)
	}
	if req.GenerationInput.LoadProfile != worldgen.LoadProfileHealthyHigh {
		t.Fatalf("spec profile reached generation as %q", req.GenerationInput.LoadProfile)
	}

	spec.LoadProfile = ""
	if err := spec.Validate(); !errors.Is(err, ErrEpisodeSpec) {
		t.Fatalf("episode spec without a load profile validated: %v", err)
	}
}

// The evaluator-private world artifact records the requested profile with
// the rest of the generation input.
func TestFactoryV4PrivateWorldArtifactRecordsTheRequestedLoadProfile(t *testing.T) {
	req := gate07DeployRequest()
	req.GenerationInput.LoadProfile = worldgen.LoadProfileHealthyBurst
	raw, err := json.Marshal(controlPlaneWorldArtifact{GenerationInput: req.GenerationInput})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"load_profile":"HEALTHY_BURST"`) {
		t.Fatalf("private artifact does not record the requested profile: %s", raw)
	}
}

type recordingCredentialProvisioner struct{ calls int }

func (p *recordingCredentialProvisioner) Provision(context.Context, []byte, []minIOCredentialRequirement) error {
	p.calls++

	return nil
}

// factoryV4Request returns the first gate07-shaped deploy request, scanning
// seeds from 47001, whose world generates with profile, materializes under
// the gate07 deployment profile and whose recorded request accept admits.
func factoryV4Request(t *testing.T, profile worldgen.HealthyLoadProfile, accept func(worldgen.LoadProfileRequest) bool) (deployRequest, worldgen.Bundle, materialize.Result) {
	t.Helper()
	for seed := int64(47001); seed < 47201; seed++ {
		request := gate07DeployRequest()
		request.GenerationInput.Seed = seed
		request.GenerationInput.LoadProfile = profile
		request.EpisodeLoadProfileTraffic = true
		bundle, err := worldgen.Generate(request.GenerationInput)
		if err != nil || !accept(*bundle.World.LoadProfile) {
			continue
		}
		deployProfile, err := effectiveDeploymentProfileForWorld(bundle.World, request.Profile)
		if err != nil {
			continue
		}
		result, err := materialize.Materialize(bundle, request.EpisodeID, deployProfile)
		if err != nil {
			continue
		}

		return request, bundle, result
	}
	t.Fatalf("no gate07 world for %s", profile)

	return deployRequest{}, worldgen.Bundle{}, materialize.Result{}
}

func eligibleAt(minPeak int) func(worldgen.LoadProfileRequest) bool {
	return func(r worldgen.LoadProfileRequest) bool {
		return r.Eligible() && r.SafePeakMilliRPS >= int64(minPeak)*1000
	}
}

// E: a HEALTHY_BURST episode deploys a genuinely burst-shaped traffic plan:
// the generator's traffic.json is the bursty shape at 10 rps x 2, exactly
// the world's request, where a steady episode of the same world runs flat.
func TestFactoryV4BurstEpisodeDeploysABurstShapedTrafficPlan(t *testing.T) {
	_, bundle, materialized := factoryV4Request(t, worldgen.LoadProfileHealthyBurst, eligibleAt(4))
	req := *bundle.World.LoadProfile

	plan, err := buildEpisodeDeployPlanForTraffic(bundle, materialized, episodeTraffic{LoadProfile: true})
	if err != nil {
		t.Fatal(err)
	}
	d := plan.trafficDecision
	if d.EffectiveProfile != "bursty" || d.EffectiveMilliRPS != req.TargetMilliRPS || d.EffectivePeakMilliRPS != req.TargetPeakMilliRPS ||
		d.EffectiveRPS != 0 || d.EpisodePlannedRPS != 0 || d.EffectiveBurstMultiplier != req.BurstMultiplier ||
		d.EpisodePlannedMilliRPS != req.TargetMilliRPS || d.EpisodeLoadProfile != string(worldgen.LoadProfileHealthyBurst) ||
		d.EpisodeLoadRequest == nil || *d.EpisodeLoadRequest != req {
		t.Fatalf("burst episode decision %+v", d)
	}
	deployed, err := manifestTrafficConfiguration(plan.TrafficManifestBytes)
	if err != nil {
		t.Fatal(err)
	}
	if deployed.Profile != "bursty" || deployed.RequestsPerSecond != 0 || deployed.RequestsPerSecondMilli != req.TargetMilliRPS ||
		deployed.BurstPeakRequestsPerSecondMilli != req.TargetPeakMilliRPS || deployed.BurstMultiplier != req.BurstMultiplier ||
		req.TargetPeakMilliRPS <= req.TargetMilliRPS || req.TargetPeakMilliRPS > d.SafePeakMilliRPS {
		t.Fatalf("deployed traffic.json %+v is not burst-shaped", deployed)
	}
	if !reflect.DeepEqual(deployed, bundle.World.Traffic) {
		t.Fatal("the deployed traffic is not the world's requested load profile")
	}

	steady, err := buildEpisodeDeployPlanForTraffic(bundle, materialized, episodeTraffic{SteadyRPS: 1})
	if err != nil {
		t.Fatal(err)
	}
	flat, err := manifestTrafficConfiguration(steady.TrafficManifestBytes)
	if err != nil {
		t.Fatal(err)
	}
	// A steady-rate episode replaces the world's fractional rates with its
	// integer plan: exactly one representation reaches the driver.
	if flat.Profile != "steady" || flat.BurstMultiplier != 1 || flat.RequestsPerSecond != 1 || flat.Fractional() {
		t.Fatalf("steady episode traffic %+v", flat)
	}

	// The episode session reports exactly what the generator runs.
	session := &EpisodeSession{prepared: true}
	session.outcome.Prepared.trafficDecision = d
	tr := session.Traffic()
	loadPlan, target, err := tr.LoadProfilePlan()
	if err != nil || tr.LoadProfile != "HEALTHY_BURST" || tr.Profile != "bursty" || tr.EffectiveBurstMultiplier != req.BurstMultiplier ||
		tr.PlannedMilliRPS != req.TargetMilliRPS || tr.EffectivePeakMilliRPS != req.TargetPeakMilliRPS || loadPlan.Kind != "BURST" ||
		loadPlan.PeakRPS != float64(req.TargetPeakMilliRPS)/1000 || target.TargetMilliRPS != req.TargetMilliRPS || target.TargetPeakMilliRPS != req.TargetPeakMilliRPS {
		t.Fatalf("session traffic %+v %v", tr, err)
	}
}

// F: a healthy load request the world's capacity does not admit -- a
// target rewritten above the safe peak -- or an ineligible profile/world
// pair is refused by the deploy plan, before any credential is provisioned,
// any world artifact recorded or any manifest applied, and is never
// clamped: the steady policy would clamp the same rate, the load-profile
// policy refuses it, and the request is unchanged.
func TestFactoryV4UnsafeLoadProfileIsRefusedBeforeAnyWorkload(t *testing.T) {
	_, bundle, materialized := factoryV4Request(t, worldgen.LoadProfileHealthyHigh, eligibleAt(4))
	safe := bundle.World.LoadProfile.SafePeakMilliRPS

	raised := bundle
	r := *bundle.World.LoadProfile
	r.TargetMilliRPS, r.TargetPeakMilliRPS = safe+1, safe+1
	raised.World.LoadProfile = &r
	raised.World.Traffic.RequestsPerSecondMilli = safe + 1
	_, err := buildEpisodeDeployPlanForTraffic(raised, materialized, episodeTraffic{LoadProfile: true})
	if !errors.Is(err, worldgen.ErrLoadProfileCapacityNotAdmitted) || !strings.Contains(err.Error(), worldgen.LoadProfileCapacityReason) {
		t.Fatalf("unsafe profile plan: err=%v", err)
	}
	if r.TargetMilliRPS != safe+1 || raised.World.Traffic.RequestsPerSecondMilli != safe+1 {
		t.Fatal("the requested load profile was rewritten")
	}
	// The steady-rate policy would silently clamp the same rate on the
	// untampered world; the load-profile policy never does.
	steady, err := buildEpisodeDeployPlanForTraffic(bundle, materialized, episodeTraffic{SteadyRPS: int(safe/1000) + 1})
	if err != nil {
		t.Fatal(err)
	}
	if steady.trafficDecision.EffectiveMilliRPS > safe {
		t.Fatalf("setup: the steady policy did not clamp (%d)", steady.trafficDecision.EffectiveRPS)
	}

	// An ineligible pair, end to end through the executor: nothing reaches
	// the cluster.
	request, small, _ := factoryV4Request(t, worldgen.LoadProfileHealthyLow, func(r worldgen.LoadProfileRequest) bool { return !r.Eligible() })
	if small.World.LoadProfile.TargetMilliRPS != 0 {
		t.Fatal("an ineligible pair carries a target")
	}
	applier := &fakeManifestApplier{}
	recorder := &gate07WorldArtifactRecorder{}
	provisioner := &recordingCredentialProvisioner{}
	executor := deployExecutor{
		credentialProvisioner: provisioner,
		applier:               applier,
		capacityVerifier:      &fakeClusterCapacityVerifier{},
		artifactRecorder:      recorder,
	}
	if _, err := executor.Execute(context.Background(), request); !errors.Is(err, worldgen.ErrLoadProfileIneligible) {
		t.Fatalf("executor: err=%v", err)
	}
	if applier.calls != 0 || recorder.calls != 0 || provisioner.calls != 0 {
		t.Fatalf("an ineligible profile reached the cluster: apply=%d record=%d provision=%d", applier.calls, recorder.calls, provisioner.calls)
	}

	// A safe profile/world pair proceeds through the same executor.
	safeReq, _, _ := factoryV4Request(t, worldgen.LoadProfileHealthyLow, eligibleAt(4))
	applier, recorder = &fakeManifestApplier{}, &gate07WorldArtifactRecorder{}
	executor.applier, executor.artifactRecorder = applier, recorder
	if _, err := executor.Execute(context.Background(), safeReq); err != nil {
		t.Fatalf("safe profile: %v", err)
	}
	if applier.calls == 0 || recorder.calls == 0 {
		t.Fatal("a safe load profile did not deploy")
	}
}

func TestFactoryV4LoadProfileTrafficIsExclusiveWithSteadyRate(t *testing.T) {
	args := append(gate07DeployCLIArgs(), "--episode-load-profile-traffic")
	req, err := parseDeployRequest(args)
	if err != nil || !req.EpisodeLoadProfileTraffic {
		t.Fatalf("load-profile episode: %+v %v", req, err)
	}
	if _, err := parseDeployRequest(append(args, "--episode-steady-rps", "10")); err == nil {
		t.Fatal("an episode was given two traffic plans")
	}

	spec := day5EpisodeSpec()
	spec.SteadyRPS, spec.LoadProfileTraffic = 0, true
	if err := spec.Validate(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(spec.Args(), " "), "-episode-load-profile-traffic") {
		t.Fatal("spec does not render its load-profile traffic")
	}
	spec.SteadyRPS = 10
	if err := spec.Validate(); err == nil {
		t.Fatal("a spec with two traffic plans validated")
	}
}
