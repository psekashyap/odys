package liveworld

import (
	"reflect"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// WP1: the sealed world overrides reach the deploy request through the one
// arena-ctl argument parser; nil renders no flag.
func TestV2WorldOverridesDeployArguments(t *testing.T) {
	spec := day5EpisodeSpec()
	if strings.Contains(strings.Join(spec.Args(), " "), "world-overrides") {
		t.Fatal("a spec without overrides renders the flag")
	}
	plain, err := parseDeployRequest(spec.Args())
	if err != nil || plain.GenerationInput.Overrides != nil {
		t.Fatalf("plain: %+v %v", plain.GenerationInput.Overrides, err)
	}
	o := &worldgen.WorldOverrides{Schema: worldgen.WorldOverridesSchema,
		LockTimeouts: []worldgen.LockTimeoutOverride{{Datastore: "pg-001", LockTimeoutMs: 500}},
		TargetedLoad: []worldgen.TargetedStream{{Service: "svc-004", MilliRPS: 860}}}
	spec.WorldOverrides = o
	req, err := parseDeployRequest(spec.Args())
	if err != nil || !reflect.DeepEqual(req.GenerationInput.Overrides, o) {
		t.Fatalf("overrides %+v %v", req.GenerationInput.Overrides, err)
	}
	for name, raw := range map[string]string{
		"unknown field": `{"schema":"` + worldgen.WorldOverridesSchema + `","replicas":[{"service":"svc-001","replicas":2,"x":1}]}`,
		"schema":        `{"schema":"v0","replicas":[{"service":"svc-001","replicas":2}]}`,
		"empty":         `{"schema":"` + worldgen.WorldOverridesSchema + `"}`,
		"two objects":   `{"schema":"` + worldgen.WorldOverridesSchema + `","replicas":[{"service":"svc-001","replicas":2}]}{}`,
	} {
		args := append(day5EpisodeSpec().Args(), "-world-overrides", raw)
		if _, err := parseDeployRequest(args); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
