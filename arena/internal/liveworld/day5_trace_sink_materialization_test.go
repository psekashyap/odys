package liveworld

import (
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// day5MaterializedWorld generates and materializes a world through the same
// calls deployExecutor.Prepare makes.
func day5MaterializedWorld(t *testing.T, traceSink bool) (worldgen.Bundle, materialize.Result) {
	t.Helper()

	request := gate07DeployRequest()
	request.GenerationInput.TraceSink = traceSink

	bundle, err := worldgen.Generate(request.GenerationInput)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	profile, err := effectiveDeploymentProfileForWorld(bundle.World, request.Profile)
	if err != nil {
		t.Fatalf("effective profile: %v", err)
	}
	result, err := materialize.Materialize(bundle, request.EpisodeID, profile)
	if err != nil {
		t.Fatalf("materialize: %v", err)
	}

	return bundle, result
}

// TestTraceSinkMaterializesFromTheArenaRuntimeImage proves the sink needs no
// deployment-profile field, no second digest and no second image
// preparation: it takes the already verified Arena runtime image and the
// Arena node resource request, and every placeholder is substituted.
func TestTraceSinkMaterializesFromTheArenaRuntimeImage(t *testing.T) {
	t.Parallel()

	_, withSink := day5MaterializedWorld(t, true)
	_, withoutSink := day5MaterializedWorld(t, false)

	raw, ok := withSink.Files["manifests/infra/trace-sink-deployment.yaml"]
	if !ok {
		t.Fatal("the trace sink deployment was not materialized")
	}
	text := string(raw)

	request := gate07DeployRequest()
	if !strings.Contains(text, request.Profile.ArenaNodeImage) {
		t.Errorf("the sink does not run the verified Arena runtime image:\n%s", text)
	}
	if strings.Contains(text, "__ARENA_") {
		t.Errorf("the sink manifest retained a runtime placeholder:\n%s", text)
	}
	if !strings.Contains(text, "namespace: arena-"+request.EpisodeID) {
		t.Errorf("the sink is not in the episode namespace:\n%s", text)
	}

	// The deployment profile is unchanged, so its digest and every existing
	// world's identity binding are unaffected by the trace plane.
	if withSink.DeploymentProfileSHA256 != withoutSink.DeploymentProfileSHA256 {
		t.Error("the trace plane changed the deployment profile digest")
	}
}

// TestTraceSinkJoinsTheBaselineExpectedWorkloadSet: readiness must wait for
// the sink, otherwise traffic could start before the trace plane can
// receive anything and the window would open with a silent hole.
func TestTraceSinkJoinsTheBaselineExpectedWorkloadSet(t *testing.T) {
	t.Parallel()

	bundle, result := day5MaterializedWorld(t, true)

	plan, err := buildDeployPlan(bundle, result)
	if err != nil {
		t.Fatalf("build deploy plan: %v", err)
	}

	has := func(workloads []string, name string) bool {
		for _, w := range workloads {
			if w == name {
				return true
			}
		}

		return false
	}

	if !has(plan.BaselineWorld.ExpectedWorkloads, worldgen.TraceSinkName) {
		t.Fatalf("baseline workloads %v do not include the trace sink", plan.BaselineWorld.ExpectedWorkloads)
	}
	if !has(plan.CompleteWorld.ExpectedWorkloads, worldgen.TraceSinkName) {
		t.Fatalf("complete workloads %v do not include the trace sink", plan.CompleteWorld.ExpectedWorkloads)
	}

	// The traffic phase still holds only the generator.
	if has(plan.BaselineWorld.ExpectedWorkloads, "arena-traffic") {
		t.Error("the traffic generator leaked into the baseline world")
	}

	plainBundle, plainResult := day5MaterializedWorld(t, false)
	plainPlan, err := buildDeployPlan(plainBundle, plainResult)
	if err != nil {
		t.Fatalf("build deploy plan: %v", err)
	}
	if has(plainPlan.BaselineWorld.ExpectedWorkloads, worldgen.TraceSinkName) {
		t.Error("a DAY4_FINAL world gained the trace sink workload")
	}
	if len(plan.BaselineWorld.ExpectedWorkloads) != len(plainPlan.BaselineWorld.ExpectedWorkloads)+1 {
		t.Errorf("the trace plane added %d workloads; it must add exactly one",
			len(plan.BaselineWorld.ExpectedWorkloads)-len(plainPlan.BaselineWorld.ExpectedWorkloads))
	}
}

// TestEpisodeWorldIdentityComesFromTheBundleThatWasDeployed proves the
// evaluator-class identity is derived from the generated bundle and its
// materialization, including the private slot -> target ground truth, and
// that it never needs a second generation to recover.
func TestEpisodeWorldIdentityComesFromTheBundleThatWasDeployed(t *testing.T) {
	t.Parallel()

	bundle, result := day5MaterializedWorld(t, true)

	identity, err := deriveEpisodeWorldIdentity(bundle, result)
	if err != nil {
		t.Fatalf("derive identity: %v", err)
	}
	if !identity.Valid() {
		t.Fatalf("identity is incomplete: %+v", identity)
	}
	if identity.WorldBundleSHA256 != bundle.WorldBundleSHA256 {
		t.Error("the identity does not carry the deployed bundle digest")
	}
	if identity.MaterializedBundleSHA256 != result.MaterializedBundleSHA256 {
		t.Error("the identity does not carry the materialized bundle digest")
	}
	if identity.Namespace != result.Namespace {
		t.Error("the identity does not carry the episode namespace")
	}
	if identity.Seed != bundle.World.Seed {
		t.Error("the identity does not carry the world seed")
	}
	if len(identity.Slots) != len(bundle.World.Services) {
		t.Fatalf("slot ground truth covers %d services, the world has %d",
			len(identity.Slots), len(bundle.World.Services))
	}

	truth, err := worldgen.PrivateTruthSHA256(bundle.Files)
	if err != nil {
		t.Fatalf("private truth: %v", err)
	}
	if identity.WorldTruthSHA256 != truth {
		t.Error("the identity's world truth digest is not the bundle's private truth")
	}
	if identity.WorldTruthSHA256 == identity.WorldBundleSHA256 {
		t.Error("the private truth digest and the bundle digest are interchangeable")
	}

	// The mapping is real ground truth, not a placeholder.
	mapped := 0
	for _, slots := range identity.Slots {
		mapped += len(slots.Calls) + len(slots.Datastores) + len(slots.Queues) + len(slots.Routes)
	}
	if mapped == 0 {
		t.Fatal("the slot ground truth maps nothing")
	}
}
