package config

import "testing"

func TestA05FrontDoorRoutingCannotCoexistWithOrdinaryCalls(t *testing.T) {
	cfg := validConfig()
	cfg.Service.Role = "front_door"
	cfg.Endpoints[0].Routing = RoutingConfig{
		Policy:  "round_robin",
		Targets: []string{"svc-a", "svc-b"},
	}

	// validConfig already contains an ordinary sync call.
	if len(cfg.Endpoints[0].Calls) == 0 {
		t.Fatal("test fixture unexpectedly has no ordinary calls")
	}

	if err := cfg.Validate(); err == nil {
		t.Fatal("front_door routing with ordinary calls unexpectedly accepted")
	}
}
