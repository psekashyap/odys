package config

import "testing"

func TestA05FrontDoorRoutingValidation(t *testing.T) {
	t.Run("front door requires routing", func(t *testing.T) {
		cfg := validConfig()
		cfg.Service.Role = "front_door"

		if err := cfg.Validate(); err == nil {
			t.Fatal("front_door without routing unexpectedly accepted")
		}
	})

	t.Run("only round robin policy is allowed", func(t *testing.T) {
		cfg := validConfig()
		cfg.Service.Role = "front_door"
		cfg.Endpoints[0].Routing = RoutingConfig{
			Policy:  "random",
			Targets: []string{"svc-a", "svc-b"},
		}

		if err := cfg.Validate(); err == nil {
			t.Fatal("unsupported routing policy unexpectedly accepted")
		}
	})

	t.Run("routing requires at least two targets", func(t *testing.T) {
		cfg := validConfig()
		cfg.Service.Role = "front_door"
		cfg.Endpoints[0].Routing = RoutingConfig{
			Policy:  "round_robin",
			Targets: []string{"svc-a"},
		}

		if err := cfg.Validate(); err == nil {
			t.Fatal("single-target round robin unexpectedly accepted")
		}
	})

	t.Run("routing targets must be distinct", func(t *testing.T) {
		cfg := validConfig()
		cfg.Service.Role = "front_door"
		cfg.Endpoints[0].Routing = RoutingConfig{
			Policy:  "round_robin",
			Targets: []string{"svc-a", "svc-a"},
		}

		if err := cfg.Validate(); err == nil {
			t.Fatal("duplicate routing targets unexpectedly accepted")
		}
	})

	t.Run("ordinary roles cannot route", func(t *testing.T) {
		cfg := validConfig()
		cfg.Service.Role = "entry"
		cfg.Endpoints[0].Routing = RoutingConfig{
			Policy:  "round_robin",
			Targets: []string{"svc-a", "svc-b"},
		}

		if err := cfg.Validate(); err == nil {
			t.Fatal("non-front-door routing unexpectedly accepted")
		}
	})

	t.Run("valid front door routing", func(t *testing.T) {
		cfg := validConfig()
		cfg.Service.Role = "front_door"
		cfg.Endpoints[0].Calls = nil
		cfg.Endpoints[0].Routing = RoutingConfig{
			Policy:  "round_robin",
			Targets: []string{"svc-a", "svc-b"},
		}

		if err := cfg.Validate(); err != nil {
			t.Fatalf("valid front door routing rejected: %v", err)
		}
	})
}
