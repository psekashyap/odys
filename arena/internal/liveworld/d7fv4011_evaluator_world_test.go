package liveworld

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// D7-FV4-011: the deployed world reached the DQ sidecar empty.
//
// Live (repair2 episode ep-5e0001405e5e5e5e5e5e): the Factory-v4
// finalization refused with "world carries no v4 load profile". The deploy
// executor keeps the generated world spec in PreparedDeployment, but the one
// deploy sequence returns clonePreparedDeployment of it, and the clone did
// not carry that field: the session kept a zero WorldSpec and EvaluatorWorld
// handed the sidecar an empty world -- no load profile, no topology, no
// generation identity. Finalization tests injected the world directly and
// never crossed the clone.

func d7fv4011World(t *testing.T) worldgen.WorldSpec {
	t.Helper()
	_, bundle, _ := factoryV4Request(t, worldgen.LoadProfileHealthyLow, func(r worldgen.LoadProfileRequest) bool { return r.Eligible() })
	if bundle.World.LoadProfile == nil || bundle.World.GenerationConfigVersion != "v4" {
		t.Fatalf("fixture is not a v4 world: %+v", bundle.World.LoadProfile)
	}

	return bundle.World
}

// The world the executor generated survives the deploy sequence into the
// session unchanged: EvaluatorWorld is exactly that spec, with its
// requested load profile and generation identity.
func TestD7FV4011EvaluatorWorldIsTheGeneratedWorldThroughTheDeploySequence(t *testing.T) {
	world := d7fv4011World(t)
	trace := &day5Trace{}
	deps, closeServer := day5Dependencies(t, trace)
	defer closeServer()
	prepared := day5PreparedDeployment()
	prepared.generatedWorld = world
	deps.DeployBackend = &day5DeployBackend{trace: trace, prepared: prepared}

	session, err := NewEpisodeSession(deps, day5EpisodeSpec())
	if err != nil {
		t.Fatal(err)
	}
	if err := session.Materialize(context.Background()); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	got, err := session.EvaluatorWorld()
	if err != nil {
		t.Fatalf("evaluator world: %v", err)
	}
	if got.Spec.LoadProfile == nil || *got.Spec.LoadProfile != *world.LoadProfile {
		t.Fatalf("requested load profile lost: got %+v want %+v", got.Spec.LoadProfile, world.LoadProfile)
	}
	if got.Spec.GenerationConfigVersion != world.GenerationConfigVersion || got.Spec.ServiceCount != world.ServiceCount {
		t.Fatalf("generation identity lost: %q/%d", got.Spec.GenerationConfigVersion, got.Spec.ServiceCount)
	}
	gotRaw, _ := json.Marshal(got.Spec)
	wantRaw, _ := json.Marshal(world)
	if string(gotRaw) != string(wantRaw) {
		t.Fatal("the evaluator world is not the generated world")
	}

	// A deep copy: the caller cannot change what the session holds.
	got.Spec.LoadProfile.TargetMilliRPS++
	again, _ := session.EvaluatorWorld()
	if again.Spec.LoadProfile.TargetMilliRPS != world.LoadProfile.TargetMilliRPS {
		t.Fatal("EvaluatorWorld exposed the session's world")
	}
}

// A session that holds no generated world refuses to report one instead
// of handing out an empty spec.
func TestD7FV4011EvaluatorWorldRefusesAnUnretainedWorld(t *testing.T) {
	trace := &day5Trace{}
	deps, closeServer := day5Dependencies(t, trace)
	defer closeServer()

	session, err := NewEpisodeSession(deps, day5EpisodeSpec())
	if err != nil {
		t.Fatal(err)
	}
	if err := session.Materialize(context.Background()); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	if got, err := session.EvaluatorWorld(); !errors.Is(err, ErrEpisodeSession) {
		t.Fatalf("an empty generated world was reported: %+v err=%v", got.Spec.LoadProfile, err)
	}
}
