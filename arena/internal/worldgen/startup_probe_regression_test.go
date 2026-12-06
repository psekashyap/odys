package worldgen

import (
	"fmt"
	"testing"

	"gopkg.in/yaml.v3"
)

type day4AHTTPProbe struct {
	HTTPGet struct {
		Path string `yaml:"path"`
		Port string `yaml:"port"`
	} `yaml:"httpGet"`

	PeriodSeconds    int `yaml:"periodSeconds"`
	FailureThreshold int `yaml:"failureThreshold"`
	TimeoutSeconds   int `yaml:"timeoutSeconds"`
}

type day4AContainerProbeContract struct {
	Name           string          `yaml:"name"`
	StartupProbe   *day4AHTTPProbe `yaml:"startupProbe"`
	ReadinessProbe *day4AHTTPProbe `yaml:"readinessProbe"`
	LivenessProbe  *day4AHTTPProbe `yaml:"livenessProbe"`
}

type day4ADeploymentProbeContract struct {
	Spec struct {
		Template struct {
			Spec struct {
				Containers []day4AContainerProbeContract `yaml:"containers"`
			} `yaml:"spec"`
		} `yaml:"template"`
	} `yaml:"spec"`
}

func TestDay4AServiceDeploymentsGateLivenessWithStartupProbe(
	t *testing.T,
) {
	t.Parallel()

	input := GenerationInput{
		Seed:                    47001,
		Regime:                  "small_sparse",
		GeneratorSHA:            "day4a-startup-probe-test",
		WorldSchemaVersion:      "v1",
		GenerationConfigVersion: "v4",
		LoadProfile:             testLoadProfile,
	}

	bundle, err := Generate(input)
	if err != nil {
		t.Fatalf("generate probe regression world: %v", err)
	}

	if len(bundle.World.Services) == 0 {
		t.Fatal("generated world contains no services")
	}

	for _, service := range bundle.World.Services {
		service := service

		t.Run(service.Name, func(t *testing.T) {
			path := fmt.Sprintf(
				"manifests/services/%s/deployment.yaml",
				service.Name,
			)

			raw, ok := bundle.Files[path]
			if !ok {
				t.Fatalf(
					"generated deployment missing: %s",
					path,
				)
			}

			var deployment day4ADeploymentProbeContract

			if err := yaml.Unmarshal(
				raw,
				&deployment,
			); err != nil {
				t.Fatalf(
					"decode %s: %v",
					path,
					err,
				)
			}

			var arenaNode *day4AContainerProbeContract

			for i := range deployment.Spec.Template.Spec.Containers {
				container :=
					&deployment.Spec.Template.Spec.Containers[i]

				if container.Name == "arena-node" {
					arenaNode = container
					break
				}
			}

			if arenaNode == nil {
				t.Fatalf(
					"%s has no arena-node container",
					path,
				)
			}

			if arenaNode.StartupProbe == nil {
				t.Fatalf(
					"%s arena-node missing startupProbe",
					path,
				)
			}

			startup := arenaNode.StartupProbe

			if startup.HTTPGet.Path != "/health" {
				t.Fatalf(
					"%s startupProbe path=%q want /health",
					path,
					startup.HTTPGet.Path,
				)
			}

			if startup.HTTPGet.Port != "http" {
				t.Fatalf(
					"%s startupProbe port=%q want http",
					path,
					startup.HTTPGet.Port,
				)
			}

			if startup.PeriodSeconds <= 0 {
				t.Fatalf(
					"%s startupProbe periodSeconds=%d want >0",
					path,
					startup.PeriodSeconds,
				)
			}

			if startup.FailureThreshold <= 0 {
				t.Fatalf(
					"%s startupProbe failureThreshold=%d want >0",
					path,
					startup.FailureThreshold,
				)
			}

			windowSeconds :=
				startup.PeriodSeconds *
					startup.FailureThreshold

			if windowSeconds < 25 {
				t.Fatalf(
					"%s startup window=%ds want >=25s",
					path,
					windowSeconds,
				)
			}

			if windowSeconds > 45 {
				t.Fatalf(
					"%s startup window=%ds want <=45s",
					path,
					windowSeconds,
				)
			}

			if startup.TimeoutSeconds <= 0 {
				t.Fatalf(
					"%s startupProbe timeoutSeconds=%d want >0",
					path,
					startup.TimeoutSeconds,
				)
			}

			if arenaNode.ReadinessProbe == nil {
				t.Fatalf(
					"%s lost readinessProbe",
					path,
				)
			}

			if arenaNode.LivenessProbe == nil {
				t.Fatalf(
					"%s lost livenessProbe",
					path,
				)
			}
		})
	}
}
