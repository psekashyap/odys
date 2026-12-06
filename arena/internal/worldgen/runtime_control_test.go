package worldgen

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/intervention"
)

// TestGeneratedWorldsCarryInternalRuntimeControl (CP9 Gate-B repair,
// required test 3): every generated arena-node service enables the runtime
// control capability the qualified service-side actuators (F2, F3, F5) and
// the episode workload observation need, in every world regardless of which
// scenario will run in it. The listener stays internal: it is never a
// declared container port, never a Service port, and no other workload
// (traffic, trace sink, datastores) gets the variable.
func TestGeneratedWorldsCarryInternalRuntimeControl(t *testing.T) {
	for _, tc := range []struct {
		seed   int64
		regime string
	}{{10001, "small_sparse"}, {47001, "small_sparse"}, {161, "small_sparse"}} {
		bundle, err := Generate(baseGenerationInput(tc.seed, tc.regime))
		if err != nil {
			t.Fatalf("seed %d: generate: %v", tc.seed, err)
		}

		services := map[string]bool{}
		for _, service := range bundle.World.Services {
			services[service.Name] = true
			path := fmt.Sprintf("manifests/services/%s/deployment.yaml", service.Name)
			object := parseKubernetesObject(t, path, requireBundleFile(t, bundle, path))
			container := firstContainer(t, object)

			found := 0
			for _, raw := range sliceField(t, container, "env") {
				env := raw.(map[string]any)
				if env["name"] == intervention.EnvControl {
					found++
					if env["value"] != "enabled" {
						t.Fatalf("seed %d %s: %s=%v", tc.seed, path, intervention.EnvControl, env["value"])
					}
				}
				if env["name"] == intervention.EnvControlPort {
					t.Fatalf("seed %d %s: the control port is configured; the loopback default must be used", tc.seed, path)
				}
			}
			if found != 1 {
				t.Fatalf("seed %d %s: %s appears %d times, want exactly once", tc.seed, path, intervention.EnvControl, found)
			}
			for _, raw := range sliceField(t, container, "ports") {
				port := raw.(map[string]any)
				if port["name"] != "http" {
					t.Fatalf("seed %d %s: unexpected container port %v", tc.seed, path, port)
				}
			}
		}

		control := strconv.Itoa(intervention.DefaultPort)
		for path, raw := range bundle.Files {
			text := string(raw)
			if strings.Contains(text, control) {
				t.Fatalf("seed %d: %s names the control port %s", tc.seed, path, control)
			}
			if !strings.Contains(text, intervention.EnvControl) {
				continue
			}
			owner := strings.TrimSuffix(strings.TrimPrefix(path, "manifests/services/"), "/deployment.yaml")
			if !strings.HasPrefix(path, "manifests/services/") || !services[owner] {
				t.Fatalf("seed %d: %s carries runtime control but is not an arena-node service deployment", tc.seed, path)
			}
		}
	}
}
