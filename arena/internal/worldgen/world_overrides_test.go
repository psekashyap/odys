package worldgen

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
)

// overrideWorld finds a deterministic small_dense world that has a PostgreSQL
// datastore and a non-front-door service that consumes no queue.
func overrideWorld(t *testing.T) (GenerationInput, Bundle, string, string) {
	t.Helper()
	for seed := int64(1); seed <= 200; seed++ {
		in := baseGenerationInput(seed, "small_dense")
		b, err := Generate(in)
		if err != nil {
			continue
		}
		pg := ""
		for _, d := range b.World.Datastores {
			if d.Kind == "postgres" {
				pg = d.Name

				break
			}
		}
		consumer := map[string]bool{}
		for _, q := range b.World.Queues {
			consumer[q.Consumer] = true
		}
		svc := ""
		for _, s := range b.World.Services {
			if s.Name != frontDoorName && !consumer[s.Name] && s.Role != "entry" {
				svc = s.Name

				break
			}
		}
		if pg != "" && svc != "" {
			return in, b, pg, svc
		}
	}
	t.Fatal("no small_dense world with a postgres datastore in seeds 1..200")

	return GenerationInput{}, Bundle{}, "", ""
}

// Absent overrides are today's bytes; present ones are sealed world inputs:
// recorded in world.json, realized in the Deployment, service configs and
// traffic.json, and part of WorldBundleSHA256, while the topology is the
// same.
func TestV2WorldOverridesSealedAndRealized(t *testing.T) {
	in, base, pg, svc := overrideWorld(t)
	again, err := Generate(in)
	if err != nil || again.WorldBundleSHA256 != base.WorldBundleSHA256 {
		t.Fatalf("nil overrides are not deterministic: %v", err)
	}
	if raw, _ := json.Marshal(in); bytes.Contains(raw, []byte("overrides")) {
		t.Fatalf("a nil override appears in the generation input bytes: %s", raw)
	}
	if bytes.Contains(base.Files["world.json"], []byte(`"overrides"`)) || bytes.Contains(base.Files["traffic.json"], []byte("targeted_streams")) {
		t.Fatal("a world without overrides carries an override key")
	}

	// The stream fits the ingress ceiling with the world's own front door.
	stream := min(int64(860), IngressCeilingMilliRPS-base.World.Traffic.PeakMilliRPS())
	if stream < 1 {
		t.Skipf("front door %d milli-rps leaves no room under the ceiling", base.World.Traffic.PeakMilliRPS())
	}
	in.Overrides = &WorldOverrides{Schema: WorldOverridesSchema,
		Replicas:     []ReplicaOverride{{Service: svc, Replicas: 2}},
		LockTimeouts: []LockTimeoutOverride{{Datastore: pg, LockTimeoutMs: 500}},
		TargetedLoad: []TargetedStream{{Service: svc, MilliRPS: stream}},
	}
	got, err := Generate(in)
	if err != nil {
		t.Fatal(err)
	}
	if got.WorldBundleSHA256 == base.WorldBundleSHA256 {
		t.Fatal("overrides did not change the world bundle digest")
	}
	if !reflect.DeepEqual(got.World.Services, base.World.Services) || !reflect.DeepEqual(got.World.Edges, base.World.Edges) ||
		!reflect.DeepEqual(got.World.Datastores, base.World.Datastores) || !reflect.DeepEqual(got.World.Queues, base.World.Queues) {
		t.Fatal("overrides perturbed the generated topology")
	}
	if !bytes.Contains(got.Files["world.json"], []byte(`"overrides"`)) || !reflect.DeepEqual(got.World.Overrides, in.Overrides) {
		t.Fatal("overrides not recorded in the WorldSpec")
	}
	dep := string(got.Files["manifests/services/"+svc+"/deployment.yaml"])
	if !strings.Contains(dep, "\nspec:\n  replicas: 2\n") || strings.Contains(dep, "\nspec:\n  replicas: 1\n") {
		t.Fatalf("replica override not rendered:\n%s", dep)
	}
	var tc TrafficConfiguration
	if err := json.Unmarshal(got.Files["traffic.json"], &tc); err != nil || !reflect.DeepEqual(tc.TargetedStreams, in.Overrides.TargetedLoad) {
		t.Fatalf("traffic.json targeted streams %+v %v", tc.TargetedStreams, err)
	}
	if tc.RequestsPerSecondMilli != base.World.Traffic.RequestsPerSecondMilli {
		t.Fatal("the targeted load changed the front-door rate")
	}
	users := 0
	for path, raw := range got.Files {
		if !strings.HasPrefix(path, "configs/") {
			continue
		}
		cfg, err := config.Load(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if ds, ok := cfg.Datastores[pg]; ok {
			users++
			if ds.LockTimeoutMs != 500 {
				t.Fatalf("%s: lock_timeout_ms %d", path, ds.LockTimeoutMs)
			}
		}
		for ref, ds := range cfg.Datastores {
			if ref != pg && ds.LockTimeoutMs != 0 {
				t.Fatalf("%s: lock timeout leaked to %s", path, ref)
			}
		}
	}
	if users == 0 {
		t.Fatal("no service config uses the overridden datastore")
	}
	if err := got.World.Overrides.CheckFaultTargets(svc); err == nil {
		t.Fatal("a replica-overridden fault target is admitted")
	}
	if err := got.World.Overrides.CheckFaultTargets(frontDoorName); err != nil {
		t.Fatal(err)
	}
}

func TestV2WorldOverridesRefusals(t *testing.T) {
	in, base, pg, svc := overrideWorld(t)
	consumer := ""
	for _, q := range base.World.Queues {
		consumer = q.Consumer
	}
	cases := map[string]WorldOverrides{
		"schema":            {Schema: "x", Replicas: []ReplicaOverride{{Service: svc, Replicas: 2}}},
		"empty":             {Schema: WorldOverridesSchema},
		"replicas cap":      {Schema: WorldOverridesSchema, Replicas: []ReplicaOverride{{Service: svc, Replicas: MaxReplicaOverride + 1}}},
		"replicas one":      {Schema: WorldOverridesSchema, Replicas: []ReplicaOverride{{Service: svc, Replicas: 1}}},
		"replicas door":     {Schema: WorldOverridesSchema, Replicas: []ReplicaOverride{{Service: frontDoorName, Replicas: 2}}},
		"replicas unknown":  {Schema: WorldOverridesSchema, Replicas: []ReplicaOverride{{Service: "svc-999", Replicas: 2}}},
		"replicas dup":      {Schema: WorldOverridesSchema, Replicas: []ReplicaOverride{{Service: svc, Replicas: 2}, {Service: svc, Replicas: 3}}},
		"lock low":          {Schema: WorldOverridesSchema, LockTimeouts: []LockTimeoutOverride{{Datastore: pg, LockTimeoutMs: 250}}},
		"lock high":         {Schema: WorldOverridesSchema, LockTimeouts: []LockTimeoutOverride{{Datastore: pg, LockTimeoutMs: 1000}}},
		"lock not postgres": {Schema: WorldOverridesSchema, LockTimeouts: []LockTimeoutOverride{{Datastore: "nope", LockTimeoutMs: 500}}},
		"load cap":          {Schema: WorldOverridesSchema, TargetedLoad: []TargetedStream{{Service: svc, MilliRPS: MaxTargetedStreamMilliRPS + 1}}},
		"load zero":         {Schema: WorldOverridesSchema, TargetedLoad: []TargetedStream{{Service: svc, MilliRPS: 0}}},
		"load door":         {Schema: WorldOverridesSchema, TargetedLoad: []TargetedStream{{Service: frontDoorName, MilliRPS: 100}}},
	}
	if over := IngressCeilingMilliRPS - base.World.Traffic.PeakMilliRPS() + 1; over >= 1 && over <= MaxTargetedStreamMilliRPS {
		cases["front door + load over ceiling"] = WorldOverrides{Schema: WorldOverridesSchema, TargetedLoad: []TargetedStream{{Service: svc, MilliRPS: over}}}
	} else {
		t.Errorf("fixture front door %d milli-rps cannot exercise the ceiling", base.World.Traffic.PeakMilliRPS())
	}
	if consumer != "" {
		cases["replicas consumer"] = WorldOverrides{Schema: WorldOverridesSchema, Replicas: []ReplicaOverride{{Service: consumer, Replicas: 2}}}
	}
	for name, o := range cases {
		in.Overrides = &o
		if _, err := Generate(in); !errors.Is(err, ErrInvalidOverrides) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
