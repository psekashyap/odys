package config

import "testing"

func TestA05FrontDoorRoleIsValid(t *testing.T) {
	cfg := validConfig()
	cfg.Service.Role = "front_door"
	cfg.Endpoints[0].Calls = nil
	cfg.Endpoints[0].Routing = RoutingConfig{
		Policy:  "round_robin",
		Targets: []string{"svc-a", "svc-b"},
	}

	if err := cfg.Validate(); err != nil {
		t.Fatalf("front_door role rejected: %v", err)
	}
}
