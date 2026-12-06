package liveworld

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/traffic"
	"github.com/psekashyap/odys/arena/internal/worldgen"
	"gopkg.in/yaml.v3"
)

// DB5-003 / DB5-009 / T3. Gate B required the deployed world's EFFECTIVE
// rate to equal the plan's 10 rps exactly. Because a generated world asks
// for 10..25 rps in one of four arrival shapes and its serialized async
// consumers then clamp that rate, only 4 of 5000 generated small_sparse
// worlds qualified, none of them backed by RabbitMQ, and the shape was never
// checked at all: the audit's qualifying world ran a ramp while its plan
// declared steady traffic.
//
// An episode's traffic is now the plan's: the world is deployed for a steady
// arrival process at the planned rate, the world's own capacity clamps it,
// and planned / effective / the world's own generated traffic are recorded
// separately.

func v7TrafficConfigFrom(t *testing.T, manifest []byte) traffic.Config {
	t.Helper()
	decoder := yaml.NewDecoder(strings.NewReader(string(manifest)))
	for {
		var document yaml.Node
		if err := decoder.Decode(&document); err != nil {
			break
		}
		root := yamlDocumentRoot(&document)
		if root == nil || yamlMappingScalar(root, "kind") != "ConfigMap" {
			continue
		}
		metadata := yamlMappingValue(root, "metadata")
		if metadata == nil || yamlMappingScalar(metadata, "name") != "arena-traffic-config" {
			continue
		}
		data := yamlMappingValue(root, "data")
		node := yamlMappingValue(data, "traffic.json")
		if node == nil {
			break
		}
		var cfg traffic.Config
		if err := json.Unmarshal([]byte(node.Value), &cfg); err != nil {
			t.Fatalf("decode traffic.json: %v", err)
		}

		return cfg
	}
	t.Fatal("no arena-traffic-config in the rendered traffic manifest")

	return traffic.Config{}
}

func v7ExactlyOneRPSKafkaWorld() worldgen.WorldSpec {
	world := k6CHeavyAsyncTrafficWorld()
	// Keep the entry->producer edge and the producer's queue edge; drop
	// only the consumer's synchronous continuations.
	world.Edges = world.Edges[:2]

	for i := range world.Services {
		if world.Services[i].Name == "svc-017" {
			// Kafka record overhead 5 + consumer work 300 = 305 ms:
			// floor(1000 * 0.35 / 305) == 1.
			world.Services[i].Work.CPUMilliseconds = 300
		}
	}

	return world
}

func TestV7EpisodeTrafficDeploysThePlansSteadyRateNotTheWorldsShape(t *testing.T) {
	world := v7ExactlyOneRPSKafkaWorld()
	raw := k6CExecutionTrafficFixture()

	manifest, decision, err := applyTrafficPolicyToManifest(world, raw, 10)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}

	if decision.EpisodePlannedRPS != 10 {
		t.Errorf("planned=%d want 10", decision.EpisodePlannedRPS)
	}
	if decision.WorldRequestedRPS != 25 || decision.WorldProfile != "ramp" {
		t.Errorf(
			"the world's own traffic was not recorded: %d rps %q",
			decision.WorldRequestedRPS,
			decision.WorldProfile,
		)
	}
	if decision.EffectiveProfile != EpisodeTrafficSteadyProfile {
		t.Errorf("effective profile=%q want steady", decision.EffectiveProfile)
	}
	if decision.EffectiveRPS != 1 || decision.SafePeakRPS != 1 {
		t.Fatalf(
			"effective=%d safe_peak=%d want exactly 1",
			decision.EffectiveRPS,
			decision.SafePeakRPS,
		)
	}
	if decision.rawSafePeakRPS != 1 {
		t.Fatalf("raw safe peak=%d want exactly 1", decision.rawSafePeakRPS)
	}

	cfg := v7TrafficConfigFrom(t, manifest)

	if cfg.Profile != "steady" {
		t.Errorf("deployed profile=%q; want steady", cfg.Profile)
	}
	if cfg.RequestsPerSecond != 1 {
		t.Errorf("deployed rate=%d want sustainable rate 1", cfg.RequestsPerSecond)
	}
	if err := cfg.Validate(); err != nil {
		t.Errorf("deployed traffic config is not executable: %v", err)
	}
	if len(cfg.EntryServices) != 1 || cfg.EntryServices[0] != "svc-000" {
		t.Errorf("entry services changed: %v", cfg.EntryServices)
	}
}

func TestV7ArenaCtlDeploymentsKeepTheWorldsOwnTraffic(t *testing.T) {
	world := k6CHeavyAsyncTrafficWorld()

	_, decision, err := applyTrafficPolicyToManifest(world, k6CExecutionTrafficFixture(), 0)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if decision.EpisodePlannedRPS != 0 || decision.EffectiveProfile != "" {
		t.Fatalf("an arena-ctl deploy became an episode deploy: %+v", decision)
	}
	if decision.RequestedRPS != 25 {
		t.Errorf("requested=%d want the world's own 25", decision.RequestedRPS)
	}
}

// Generated worlds have two truthful episode outcomes: an executable
// steady qualification rate, or an explicit rejection when serialized async
// capacity is below arena-traffic's minimum executable 1 RPS.

// v7WorldTrafficFixture renders arena-traffic-config from the exact generated
// WorldTemplate being qualified. Generated worlds may differ from the fixed
// Day4B fixture in profile, entry service set, requested rate and burst shape.
func v7WorldTrafficFixture(
	t *testing.T,
	world worldgen.WorldSpec,
) []byte {
	t.Helper()

	raw, err := json.Marshal(world.Traffic)
	if err != nil {
		t.Fatalf(
			"marshal generated world traffic: %v",
			err,
		)
	}

	return []byte(
		fmt.Sprintf(
			`apiVersion: v1
kind: ConfigMap
metadata:
  name: arena-traffic-config
  namespace: arena-v7-generated-test
data:
  traffic.json: |
    %s
`,
			string(raw),
		),
	)
}

func TestV7GeneratedWorldsAreExecutableOrTruthfullyRejected(t *testing.T) {
	const planned = 10

	seen := map[string]int{}
	executable := map[string]int{}
	subminimum := map[string]int{}
	failClosed := 0

	for _, regime := range []string{"small_sparse", "medium_mixed"} {
		for seed := int64(1); seed <= 20; seed++ {
			bundle, err := worldgen.Generate(worldgen.GenerationInput{
				Seed:                    seed,
				Regime:                  regime,
				GeneratorSHA:            "day5-v7-test",
				WorldSchemaVersion:      "v1",
				GenerationConfigVersion: worldgen.GenerationConfigVersion,
				LoadProfile:             worldgen.LoadProfileHealthyNormal,
				TraceSink:               true,
			})
			// Since generation config v3 the third truthful outcome is an
			// explicit refusal at generation of a world that cannot execute
			// its own traffic (D6-RC-02).
			if errors.Is(err, worldgen.ErrWorldInfeasible) {
				failClosed++
				continue
			}
			if err != nil {
				t.Fatalf("generate %s/%d: %v", regime, seed, err)
			}

			provider := "none"
			if bundle.World.AsyncTransport != nil {
				provider = bundle.World.AsyncTransport.Provider
			}
			seen[provider]++

			_, decision, err := applyTrafficPolicyToManifest(
				bundle.World,
				v7WorldTrafficFixture(t, bundle.World),
				planned,
			)

			if err != nil {
				if !strings.Contains(
					err.Error(),
					"below minimum executable qualification traffic 1 rps",
				) {
					t.Fatalf(
						"%s/%d provider=%s unexpected eligibility error: %v",
						regime,
						seed,
						provider,
						err,
					)
				}

				subminimum[provider]++
				continue
			}

			if decision.EffectiveRPS < 1 ||
				decision.EffectiveRPS > planned {
				t.Fatalf(
					"%s/%d provider=%s executable rate=%d outside [1,%d]",
					regime,
					seed,
					provider,
					decision.EffectiveRPS,
					planned,
				)
			}

			executable[provider]++
		}
	}

	for _, provider := range []string{"kafka", "rabbitmq"} {
		if seen[provider] == 0 {
			t.Fatalf("no %s world was generated in scanned seeds", provider)
		}

		classified := executable[provider] + subminimum[provider]

		if classified != seen[provider] {
			t.Fatalf(
				"%s classified=%d seen=%d executable=%d subminimum=%d",
				provider,
				classified,
				seen[provider],
				executable[provider],
				subminimum[provider],
			)
		}
	}

	t.Logf(
		"executable %v subminimum %v seen %v fail_closed_at_generation %d",
		executable,
		subminimum,
		seen,
		failClosed,
	)
}

// TestV7EpisodeTrafficNeverExceedsTheGeneratorsHardCeiling keeps the local
// arena's safety bound: a plan may not ask a world for more than the
// generator will execute.
func TestV7EpisodeTrafficNeverExceedsTheGeneratorsHardCeiling(t *testing.T) {
	world := k6CHeavyAsyncTrafficWorld()
	world.Queues = nil
	world.AsyncTransport = nil
	// A queue-free world: keep only the entry's own call, so neither a
	// dangling queue edge nor the removed consumer's continuations remain.
	world.Edges = world.Edges[:1]

	manifest, decision, err := applyTrafficPolicyToManifest(world, k6CExecutionTrafficFixture(), traffic.MaxRequestsPerSecond)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if decision.EffectiveRPS != traffic.MaxRequestsPerSecond {
		t.Fatalf("effective=%d want %d", decision.EffectiveRPS, traffic.MaxRequestsPerSecond)
	}
	if err := v7TrafficConfigFrom(t, manifest).Validate(); err != nil {
		t.Fatalf("the deployed traffic config is not executable at the ceiling: %v", err)
	}
}

func TestV7EpisodeSessionRequiresAPlannedRate(t *testing.T) {
	trace := &day5Trace{}
	deps, closeServer := day5Dependencies(t, trace)
	defer closeServer()

	spec := day5EpisodeSpec()
	spec.SteadyRPS = 0

	if _, err := NewEpisodeSession(deps, spec); err == nil {
		t.Fatal("an episode session was created with no planned traffic rate")
	}
}

func TestV7EpisodeSpecRendersThePlannedRate(t *testing.T) {
	spec := day5EpisodeSpec()
	spec.SteadyRPS = 7

	args := strings.Join(spec.Args(), " ")
	if !strings.Contains(args, "-episode-steady-rps 7") {
		t.Fatalf("args %q do not carry the planned rate", args)
	}
	if err := spec.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}

	request, err := parseDeployRequest(spec.Args())
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if request.EpisodeSteadyRPS != 7 {
		t.Fatalf("parsed rate=%d want 7", request.EpisodeSteadyRPS)
	}
}

func TestV7DeployRejectsAnUnexecutableSteadyRate(t *testing.T) {
	spec := day5EpisodeSpec()
	for _, rate := range []int{-1, traffic.MaxRequestsPerSecond + 1} {
		args := append(spec.Args(), "-episode-steady-rps", fmt.Sprintf("%d", rate))
		if _, err := parseDeployRequest(args); err == nil {
			t.Errorf("rate %d was accepted", rate)
		}
	}
}
