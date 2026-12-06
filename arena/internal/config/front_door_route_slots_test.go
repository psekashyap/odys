package config

import (
	"reflect"
	"testing"
)

func TestA05FrontDoorRouteSlotsHaveSeparateTruth(t *testing.T) {
	cfg := validConfig()
	cfg.Service.Role = "front_door"
	cfg.Endpoints[0].Calls = nil
	cfg.Endpoints[0].Routing = RoutingConfig{
		Policy:  "round_robin",
		Targets: []string{"svc-a", "svc-b", "svc-c"},
	}

	slots := AssignSlots(cfg)

	slot, ok := slots.RoutingSlot(0)
	if !ok {
		t.Fatal("routing slot missing")
	}
	if slot != "r0" {
		t.Fatalf("routing slot=%q want r0", slot)
	}

	truth := slots.GroundTruth()

	if len(truth.Calls) != 0 {
		t.Fatalf("routing leaked into call truth: %#v", truth.Calls)
	}

	want := []string{"svc-a", "svc-b", "svc-c"}
	if !reflect.DeepEqual(truth.Routes["r0"], want) {
		t.Fatalf(
			"route truth=%v want %v",
			truth.Routes["r0"],
			want,
		)
	}

	// GroundTruth must return defensive copies.
	truth.Routes["r0"][0] = "mutated"

	again := slots.GroundTruth()
	if !reflect.DeepEqual(again.Routes["r0"], want) {
		t.Fatalf(
			"route truth was externally mutable: %v",
			again.Routes["r0"],
		)
	}
}
