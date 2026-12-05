package liveworld

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// Scale (docs/SCALE.md). Every world the four regimes generate, up to the
// 200-service large_dense bound, passes the materializer's capacity check
// with the default deployment profile on a 32-vCPU host, and each world
// profile's request envelope (ops/factory/v2/profiles) covers every one of
// those worlds. Admission (ops/factory/v2/resources.py) is a separate,
// stricter check: it adds the 25% margin to these requests, and to the
// modelled usage times the fault amplification, and admits every profile,
// large-dense included, on this host.
//
// SCALE_ENVELOPES_OUT=<file> writes the per-regime request statistics the
// envelopes are derived from.

// scaleSeeds is how many seeds of each regime are generated.
const scaleSeeds = 96

var scaleRegimeProfiles = map[string]string{
	"small_sparse": "small-sparse",
	"small_dense":  "small-dense",
	"medium_mixed": "medium-mixed",
	"large_dense":  "large-dense",
}

// host32Capacity is what a 32-vCPU host gives a world in the Factory
// topology at ops/factory/v2/local_env.py LARGE_WORLD_LIMITS (32 CPUs,
// 64 GiB, maxPods 250): node_caps leaves the control plane the cluster
// overhead (no world pod runs there) and gives each of the two workers
// 15.47 CPUs and 31,718 MiB, and each worker's kubelet admits 250 pods.
// ops/factory/v2/tests/test_v2_core.py TestScale checks node_caps gives
// these numbers.
var host32Capacity = materialize.ClusterCapacitySpec{CPUMilli: 30940, MemoryMiB: 63436, Pods: 500}

func scaleDeploymentProfile() materialize.DeploymentProfile {
	return materialize.DeploymentProfile{
		Resources:          defaultExecutionResourceProfile(),
		ClusterCapacity:    host32Capacity,
		Name:               "kind-local-32",
		ArenaNodeImage:     "ghcr.io/example-owner/arena-runtime@sha256:" + strings.Repeat("b", 64),
		TrafficImage:       "ghcr.io/example-owner/arena-runtime@sha256:" + strings.Repeat("b", 64),
		RedisImage:         currentRedisImage,
		PostgresImage:      currentPostgresImage,
		OTelCollectorImage: currentOTelCollectorImage,
	}
}

type scaleEnvelope struct {
	CPUCores    float64 `json:"cpu_cores"`
	MemoryBytes float64 `json:"memory_bytes"`
	Pods        int     `json:"pods"`
}

func readScaleEnvelope(t *testing.T, id string) scaleEnvelope {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "ops", "factory", "v2", "profiles", id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Envelope scaleEnvelope `json:"resource_envelope"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Envelope
}

type scaleStat struct {
	Min    float64 `json:"min"`
	Median float64 `json:"median"`
	P95    float64 `json:"p95"`
	Max    float64 `json:"max"`
}

func scaleStatOf(v []float64) scaleStat {
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	at := func(q float64) float64 { // linear interpolation between order statistics
		pos := q * float64(len(s)-1)
		lo := int(pos)
		if lo+1 >= len(s) {
			return s[len(s)-1]
		}
		return s[lo] + (s[lo+1]-s[lo])*(pos-float64(lo))
	}
	return scaleStat{Min: s[0], Median: at(0.5), P95: at(0.95), Max: s[len(s)-1]}
}

type scaleRegimeReport struct {
	Worlds      int       `json:"worlds"`
	Infeasible  int       `json:"infeasible_seeds"`
	Services    scaleStat `json:"services"`
	CPUCores    scaleStat `json:"cpu_cores"`
	MemoryBytes scaleStat `json:"memory_bytes"`
	Pods        scaleStat `json:"pods"`
}

func TestEveryGeneratedWorldMaterializesOnA32VCPUHost(t *testing.T) {
	if testing.Short() {
		t.Skip("generates and materializes up to 384 worlds")
	}
	report := map[string]scaleRegimeReport{}
	largest := 0
	var outside []string
	for regime, id := range scaleRegimeProfiles {
		envelope := readScaleEnvelope(t, id)
		var services, cpu, mem, pods []float64
		infeasible := 0
		for seed := int64(1); seed <= scaleSeeds; seed++ {
			bundle, err := worldgen.Generate(worldgen.GenerationInput{
				Seed: seed, Regime: regime, GeneratorSHA: strings.Repeat("a", 40), WorldSchemaVersion: "v1",
				GenerationConfigVersion: worldgen.GenerationConfigVersion, LoadProfile: worldgen.LoadProfileHealthyNormal,
				TraceSink: true,
			})
			if errors.Is(err, worldgen.ErrWorldInfeasible) {
				infeasible++
				continue
			}
			if err != nil {
				t.Fatalf("%s seed %d: %v", regime, seed, err)
			}
			profile, err := effectiveDeploymentProfileForWorld(bundle.World, scaleDeploymentProfile())
			if err != nil {
				t.Fatal(err)
			}
			result, err := materialize.Materialize(bundle, fmt.Sprintf("scale-%d", seed), profile)
			if err != nil {
				t.Fatalf("%s seed %d (%d services) does not fit a 32-vCPU host: %v", regime, seed, len(bundle.World.Services), err)
			}
			var capacity struct {
				Requested struct {
					CPUMilli  int `json:"cpu_milli"`
					MemoryMiB int `json:"memory_mib"`
					Pods      int `json:"pods"`
				} `json:"requested"`
			}
			if err := json.Unmarshal(result.Files["private/cluster_capacity.json"], &capacity); err != nil {
				t.Fatal(err)
			}
			c := float64(capacity.Requested.CPUMilli) / 1000
			m := float64(capacity.Requested.MemoryMiB) * (1 << 20)
			if c > envelope.CPUCores+1e-9 || m > envelope.MemoryBytes || capacity.Requested.Pods > envelope.Pods {
				outside = append(outside, fmt.Sprintf("%s seed %d requests %.3f cores, %.0f bytes, %d pods: above the %s envelope %+v",
					regime, seed, c, m, capacity.Requested.Pods, id, envelope))
			}
			services = append(services, float64(len(bundle.World.Services)))
			cpu, mem, pods = append(cpu, c), append(mem, m), append(pods, float64(capacity.Requested.Pods))
			if regime == "large_dense" {
				largest = max(largest, len(bundle.World.Services))
			}
		}
		if len(cpu) < scaleSeeds/2 {
			t.Fatalf("%s: only %d of %d seeds generate", regime, len(cpu), scaleSeeds)
		}
		report[regime] = scaleRegimeReport{Worlds: len(cpu), Infeasible: infeasible, Services: scaleStatOf(services),
			CPUCores: scaleStatOf(cpu), MemoryBytes: scaleStatOf(mem), Pods: scaleStatOf(pods)}
	}
	if largest < 200 {
		t.Fatalf("the largest large_dense world has %d services: the 200-service bound was not exercised", largest)
	}
	if out := os.Getenv("SCALE_ENVELOPES_OUT"); out != "" {
		raw, err := json.MarshalIndent(report, "", " ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(out, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sort.Strings(outside)
	for _, o := range outside {
		t.Error(o)
	}
	for regime, r := range report {
		t.Logf("%s: %d worlds, up to %.0f services, max %.2f cores / %.2f GiB / %.0f pods",
			regime, r.Worlds, r.Services.Max, r.CPUCores.Max, r.MemoryBytes.Max/math.Exp2(30), r.Pods.Max)
	}
}

// A service deployment carries the arena-node limits; the trace sink keeps
// its own memory limit and no CPU limit.
func TestArenaNodeDeploymentsCarryLimits(t *testing.T) {
	bundle, err := worldgen.Generate(worldgen.GenerationInput{
		Seed: 1, Regime: "small_sparse", GeneratorSHA: strings.Repeat("a", 40), WorldSchemaVersion: "v1",
		GenerationConfigVersion: worldgen.GenerationConfigVersion, LoadProfile: worldgen.LoadProfileHealthyNormal,
		TraceSink: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	profile, err := effectiveDeploymentProfileForWorld(bundle.World, scaleDeploymentProfile())
	if err != nil {
		t.Fatal(err)
	}
	result, err := materialize.Materialize(bundle, "scale-limits", profile)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("        resources:\n          requests:\n            cpu: \"%dm\"\n            memory: \"%dMi\"\n"+
		"          limits:\n            cpu: \"%dm\"\n            memory: \"%dMi\"\n",
		arenaNodeRequestCPUMilli, arenaNodeRequestMemoryMiB, arenaNodeLimitCPUMilli, arenaNodeLimitMemoryMiB)
	services := 0
	for path, body := range result.Files {
		if strings.HasPrefix(path, "manifests/services/") && strings.HasSuffix(path, "/deployment.yaml") {
			services++
			if !strings.Contains(string(body), want) {
				t.Fatalf("%s lacks the arena-node requests and limits:\n%s", path, body)
			}
		}
	}
	if services != len(bundle.World.Services) {
		t.Fatalf("%d service deployments for %d services", services, len(bundle.World.Services))
	}
	sink := string(result.Files["manifests/infra/trace-sink-deployment.yaml"])
	if sink == "" || strings.Contains(sink, fmt.Sprintf("cpu: \"%dm\"\n            memory: \"%dMi\"", arenaNodeLimitCPUMilli, arenaNodeLimitMemoryMiB)) {
		t.Fatal("the trace sink must keep its own limits")
	}
}
