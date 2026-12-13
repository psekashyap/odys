package worldgen

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
)

const (
	testGeneratorSHA            = "0123456789abcdef0123456789abcdef01234567"
	testWorldSchemaVersion      = "v1"
	testGenerationConfigVersion = "v4"
	// testLoadProfile is the healthy load profile current-semantics tests
	// generate with: steady and applicable to every world.
	testLoadProfile = LoadProfileHealthyNormal
)

func baseGenerationInput(seed int64, regime string) GenerationInput {
	return GenerationInput{
		Seed:                    seed,
		Regime:                  regime,
		GeneratorSHA:            testGeneratorSHA,
		WorldSchemaVersion:      testWorldSchemaVersion,
		GenerationConfigVersion: testGenerationConfigVersion,
		LoadProfile:             testLoadProfile,
	}
}

func TestGate01TemplateDeterminismSameTupleSeparateProcesses(t *testing.T) {
	input := baseGenerationInput(41001, "small_sparse")

	first := runGeneratorProcess(t, input)
	second := runGeneratorProcess(t, input)

	if !bytes.Equal(first, second) {
		t.Fatal("same complete generation-input tuple produced different deterministic bundle bytes across processes")
	}
}

func TestGate01DifferentSeedsProduceDifferentValidWorlds(t *testing.T) {
	first, err := Generate(baseGenerationInput(41001, "small_sparse"))
	if err != nil {
		t.Fatalf("generate first world: %v", err)
	}

	second, err := Generate(baseGenerationInput(41002, "small_sparse"))
	if err != nil {
		t.Fatalf("generate second world: %v", err)
	}

	firstBytes := canonicalProcessBytes(first.Files)
	secondBytes := canonicalProcessBytes(second.Files)

	if bytes.Equal(firstBytes, secondBytes) {
		t.Fatal("different seeds produced byte-identical deterministic bundles")
	}

	assertBundleHash(t, first)
	assertBundleHash(t, second)

	assertGeneratedConfigsUseDay3Contract(t, first.Files)
	assertGeneratedConfigsUseDay3Contract(t, second.Files)

	assertTopology(t, first.World)
	assertTopology(t, second.World)
}

func TestGate01WorldBundleSHA256MatchesCanonicalBundleDefinition(t *testing.T) {
	bundle, err := Generate(baseGenerationInput(41991, "small_sparse"))
	if err != nil {
		t.Fatalf("generate world: %v", err)
	}

	assertBundleHash(t, bundle)

	if len(bundle.WorldBundleSHA256) != 64 {
		t.Fatalf(
			"world_bundle_sha256 length=%d want=64",
			len(bundle.WorldBundleSHA256),
		)
	}

	for path, raw := range bundle.Files {
		if strings.Contains(path, bundle.WorldBundleSHA256) {
			t.Fatalf(
				"bundle hash leaked into hashed relative path %q",
				path,
			)
		}
		if bytes.Contains(raw, []byte(bundle.WorldBundleSHA256)) {
			t.Fatalf(
				"bundle hash serialized inside hashed file %q",
				path,
			)
		}
	}
}

func TestGate01GenerationProvenanceIsByteAffecting(t *testing.T) {
	base := baseGenerationInput(42001, "small_sparse")

	cases := []struct {
		name   string
		mutate func(*GenerationInput)
	}{
		{
			name: "generator_sha",
			mutate: func(in *GenerationInput) {
				in.GeneratorSHA = "1123456789abcdef0123456789abcdef01234567"
			},
		},
		{
			name: "world_schema_version",
			mutate: func(in *GenerationInput) {
				in.WorldSchemaVersion = "v2"
			},
		},
		// generation_config_version admits only GenerationConfigVersion;
		// TestGenerateRequiresTheCurrentGenerationConfigVersion covers it.
	}

	original, err := Generate(base)
	if err != nil {
		t.Fatalf("generate baseline: %v", err)
	}
	originalBytes := canonicalProcessBytes(original.Files)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			changed := base
			tc.mutate(&changed)

			got, err := Generate(changed)
			if err != nil {
				t.Fatalf("generate mutated tuple: %v", err)
			}

			if bytes.Equal(
				originalBytes,
				canonicalProcessBytes(got.Files),
			) {
				t.Fatalf(
					"changing %s did not change deterministic bundle bytes",
					tc.name,
				)
			}
		})
	}
}

func TestGate09SmallSparseTopologyInvariants(t *testing.T) {
	for _, seed := range []int64{
		43001,
		43002,
		43003,
		43004,
		43005,
		43006,
		43007,
		43008,
	} {
		bundle, err := Generate(
			baseGenerationInput(seed, "small_sparse"),
		)
		if err != nil {
			t.Fatalf("seed=%d generate: %v", seed, err)
		}

		if got := len(bundle.World.Services); got < 15 || got > 25 {
			t.Fatalf(
				"seed=%d small_sparse services=%d want 15..25",
				seed,
				got,
			)
		}

		if got := len(bundle.World.Components); got != 1 {
			t.Fatalf(
				"seed=%d small_sparse components=%d want=1",
				seed,
				got,
			)
		}

		assertTopology(t, bundle.World)
	}
}

func TestGate09MediumMixedTopologyInvariants(t *testing.T) {
	// Pure generation test only. No medium/large live Kubernetes qualification.
	for _, seed := range []int64{44001, 44002, 44003} {
		bundle, err := Generate(
			baseGenerationInput(seed, "medium_mixed"),
		)
		if err != nil {
			t.Fatalf("seed=%d generate: %v", seed, err)
		}

		if got := len(bundle.World.ServiceDomains); got != 3 {
			t.Fatalf(
				"seed=%d medium_mixed service_domains=%d want=3",
				seed,
				got,
			)
		}

		if got := len(bundle.World.Components); got != 1 {
			t.Fatalf(
				"seed=%d medium_mixed heterogeneous components=%d want=1",
				seed,
				got,
			)
		}

		assertTopology(t, bundle.World)
	}
}

func TestGate09ServiceNumberingDoesNotEncodeRole(t *testing.T) {
	svc001AlwaysEntry := true
	highestAlwaysWorker := true

	for seed := int64(45000); seed < 45032; seed++ {
		bundle, err := Generate(
			baseGenerationInput(seed, "small_sparse"),
		)
		if err != nil {
			t.Fatalf("seed=%d generate: %v", seed, err)
		}

		services := append(
			[]ServiceSpec(nil),
			bundle.World.Services...,
		)

		sort.Slice(services, func(i, j int) bool {
			return services[i].Name < services[j].Name
		})

		backendServices := make(
			[]ServiceSpec,
			0,
			len(services),
		)
		for _, service := range services {
			if service.Role == "front_door" {
				continue
			}

			backendServices = append(
				backendServices,
				service,
			)
		}
		services = backendServices

		if len(services) == 0 {
			t.Fatalf("seed=%d generated no backend services", seed)
		}

		if services[0].Name != "svc-001" {
			t.Fatalf(
				"seed=%d first service=%q want svc-001",
				seed,
				services[0].Name,
			)
		}

		if services[0].Role != "entry" {
			svc001AlwaysEntry = false
		}

		if services[len(services)-1].Role != "worker" {
			highestAlwaysWorker = false
		}
	}

	if svc001AlwaysEntry {
		t.Fatal("svc-001 was entry for every tested seed; numbering appears to encode entry role")
	}

	if highestAlwaysWorker {
		t.Fatal("highest-numbered service was worker for every tested seed; numbering appears to encode worker role")
	}
}

func TestGate01HelperProcess(t *testing.T) {
	if os.Getenv("ARENA_GATE01_HELPER") != "1" {
		return
	}

	var input GenerationInput
	if err := json.Unmarshal(
		[]byte(os.Getenv("ARENA_GATE01_INPUT")),
		&input,
	); err != nil {
		fmt.Fprintln(os.Stderr, "decode helper input:", err)
		os.Exit(2)
	}

	bundle, err := Generate(input)
	if err != nil {
		fmt.Fprintln(os.Stderr, "generate helper world:", err)
		os.Exit(2)
	}

	if _, err := os.Stdout.Write(
		canonicalProcessBytes(bundle.Files),
	); err != nil {
		fmt.Fprintln(os.Stderr, "write helper bytes:", err)
		os.Exit(2)
	}

	os.Exit(0)
}

func runGeneratorProcess(
	t *testing.T,
	input GenerationInput,
) []byte {
	t.Helper()

	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("marshal helper input: %v", err)
	}

	cmd := exec.Command(
		os.Args[0],
		"-test.run=^TestGate01HelperProcess$",
	)
	cmd.Env = append(
		os.Environ(),
		"ARENA_GATE01_HELPER=1",
		"ARENA_GATE01_INPUT="+string(raw),
	)

	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			t.Fatalf(
				"helper process failed: %v\nstderr:\n%s",
				err,
				exitErr.Stderr,
			)
		}
		t.Fatalf("start helper process: %v", err)
	}

	return out
}

func assertBundleHash(
	t *testing.T,
	bundle Bundle,
) {
	t.Helper()

	if len(bundle.Files) == 0 {
		t.Fatal("deterministic bundle contains no files")
	}

	paths := sortedBundlePaths(t, bundle.Files)

	h := sha256.New()
	_, _ = h.Write(
		[]byte("arena.world.bundle.v1"),
	)

	var lengthBuffer [8]byte

	binary.BigEndian.PutUint64(
		lengthBuffer[:],
		uint64(len(paths)),
	)
	_, _ = h.Write(
		lengthBuffer[:],
	)

	for _, path := range paths {
		pathBytes := []byte(path)

		binary.BigEndian.PutUint64(
			lengthBuffer[:],
			uint64(len(pathBytes)),
		)
		_, _ = h.Write(
			lengthBuffer[:],
		)
		_, _ = h.Write(
			pathBytes,
		)

		raw := bundle.Files[path]

		binary.BigEndian.PutUint64(
			lengthBuffer[:],
			uint64(len(raw)),
		)
		_, _ = h.Write(
			lengthBuffer[:],
		)
		_, _ = h.Write(
			raw,
		)
	}

	want := fmt.Sprintf(
		"%x",
		h.Sum(nil),
	)
	if bundle.WorldBundleSHA256 != want {
		t.Fatalf(
			"world_bundle_sha256=%q want=%q",
			bundle.WorldBundleSHA256,
			want,
		)
	}
}

func sortedBundlePaths(
	t *testing.T,
	files map[string][]byte,
) []string {
	t.Helper()

	paths := make([]string, 0, len(files))
	for path := range files {
		if path == "" {
			t.Fatal("bundle contains empty relative path")
		}

		if filepath.IsAbs(path) {
			t.Fatalf("bundle path %q is absolute", path)
		}

		clean := filepath.Clean(path)
		if clean != path ||
			path == "." ||
			path == ".." ||
			strings.HasPrefix(path, "../") {
			t.Fatalf(
				"bundle path %q is not canonical relative path",
				path,
			)
		}

		paths = append(paths, path)
	}

	sort.Strings(paths)
	return paths
}

func canonicalProcessBytes(
	files map[string][]byte,
) []byte {
	paths := make([]string, 0, len(files))
	for path := range files {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	var out bytes.Buffer
	for _, path := range paths {
		fmt.Fprintf(
			&out,
			"%08d:%s%016d:",
			len(path),
			path,
			len(files[path]),
		)
		out.Write(files[path])
	}

	return out.Bytes()
}

func assertGeneratedConfigsUseDay3Contract(
	t *testing.T,
	files map[string][]byte,
) {
	t.Helper()

	configCount := 0

	for path, raw := range files {
		if !strings.HasPrefix(path, "configs/") ||
			!strings.HasSuffix(path, ".yaml") {
			continue
		}

		configCount++

		cfg, err := config.Load(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf(
				"generated config %q rejected by Day 3 config.Load: %v",
				path,
				err,
			)
		}

		if cfg.Service.Name == "" {
			t.Fatalf(
				"generated config %q has empty service identity",
				path,
			)
		}
	}

	if configCount == 0 {
		t.Fatal("deterministic bundle contains no configs/*.yaml service configs")
	}
}

func assertTopology(
	t *testing.T,
	world WorldSpec,
) {
	t.Helper()

	if len(world.Services) == 0 {
		t.Fatal("world contains no services")
	}

	serviceNamePattern := regexp.MustCompile(`^svc-[0-9]{3}$`)

	services := make(map[string]ServiceSpec, len(world.Services))
	componentServices := make(map[string]int)

	for _, service := range world.Services {
		if !serviceNamePattern.MatchString(service.Name) {
			t.Fatalf(
				"non-generic service name %q",
				service.Name,
			)
		}

		if _, exists := services[service.Name]; exists {
			t.Fatalf(
				"duplicate service identity %q",
				service.Name,
			)
		}

		if service.Component == "" {
			t.Fatalf(
				"service %q has empty computed component",
				service.Name,
			)
		}
		componentServices[service.Component]++

		if service.Role == "front_door" {
			if service.Domain != "domain-ingress" {
				t.Fatalf(
					"front door %q domain=%q want domain-ingress",
					service.Name,
					service.Domain,
				)
			}
		} else {
			if service.Domain == "" {
				t.Fatalf(
					"backend service %q has empty domain",
					service.Name,
				)
			}
			if service.Domain == "domain-ingress" {
				t.Fatalf(
					"backend service %q leaked into ingress domain",
					service.Name,
				)
			}
		}

		if service.Layer < 0 {
			t.Fatalf(
				"service %q has negative layer %d",
				service.Name,
				service.Layer,
			)
		}

		services[service.Name] = service
	}

	components := make(map[string]struct{}, len(world.Components))
	for _, component := range world.Components {
		if component.ID == "" {
			t.Fatal("world contains component with empty ID")
		}

		if _, exists := components[component.ID]; exists {
			t.Fatalf(
				"duplicate component ID %q",
				component.ID,
			)
		}

		components[component.ID] = struct{}{}
	}

	if len(components) == 0 {
		t.Fatal("world contains no components")
	}

	for component := range componentServices {
		if _, exists := components[component]; !exists {
			t.Fatalf(
				"service references undeclared component %q",
				component,
			)
		}
	}

	entries := make(map[string]struct{}, len(world.EntryServices))
	entriesByComponent := make(map[string]int)

	for _, entry := range world.EntryServices {
		service, exists := services[entry]
		if !exists {
			t.Fatalf(
				"entry %q does not resolve to a service",
				entry,
			)
		}

		if service.Role != "entry" {
			t.Fatalf(
				"entry %q has role %q want entry",
				entry,
				service.Role,
			)
		}

		if _, duplicate := entries[entry]; duplicate {
			t.Fatalf(
				"duplicate entry service %q",
				entry,
			)
		}

		entries[entry] = struct{}{}
		entriesByComponent[service.Component]++
	}

	for component := range components {
		if entriesByComponent[component] == 0 {
			t.Fatalf(
				"component %q has no entry service",
				component,
			)
		}
	}

	adjacency := make(map[string][]string, len(world.Services))
	seenEdges := make(map[string]struct{}, len(world.Edges))

	for _, edge := range world.Edges {
		from, fromExists := services[edge.From]
		to, toExists := services[edge.To]

		if !fromExists {
			t.Fatalf(
				"edge source %q does not exist",
				edge.From,
			)
		}

		if !toExists {
			t.Fatalf(
				"edge target %q does not exist",
				edge.To,
			)
		}

		if edge.From == edge.To {
			t.Fatalf(
				"self-edge %q -> %q",
				edge.From,
				edge.To,
			)
		}

		if from.Component != to.Component {
			t.Fatalf(
				"cross-component edge %q(%s) -> %q(%s)",
				edge.From,
				from.Component,
				edge.To,
				to.Component,
			)
		}

		if from.Layer >= to.Layer {
			t.Fatalf(
				"non-forward edge %q(layer=%d) -> %q(layer=%d)",
				edge.From,
				from.Layer,
				edge.To,
				to.Layer,
			)
		}

		switch edge.Kind {
		case "sync":
			if edge.Queue != "" {
				t.Fatalf(
					"sync edge %q -> %q unexpectedly names queue %q",
					edge.From,
					edge.To,
					edge.Queue,
				)
			}
		case "async":
			if edge.Queue == "" {
				t.Fatalf(
					"async edge %q -> %q has empty queue",
					edge.From,
					edge.To,
				)
			}
		default:
			t.Fatalf(
				"edge %q -> %q has invalid kind %q",
				edge.From,
				edge.To,
				edge.Kind,
			)
		}

		key := edge.From + "\x00" + edge.To + "\x00" + edge.Kind
		if _, exists := seenEdges[key]; exists {
			t.Fatalf(
				"duplicate logical edge %q -> %q kind=%q",
				edge.From,
				edge.To,
				edge.Kind,
			)
		}
		seenEdges[key] = struct{}{}

		adjacency[edge.From] = append(
			adjacency[edge.From],
			edge.To,
		)
	}

	// Operational reachability is broader than the backend DAG:
	// external traffic enters through FrontDoor routing, then follows
	// ordinary backend edges.
	for _, service := range world.Services {
		if service.Role != "front_door" {
			continue
		}

		for _, route := range service.Slots.Routes {
			for _, target := range route.Targets {
				adjacency[service.Name] = append(
					adjacency[service.Name],
					target,
				)
			}
		}
	}

	reachable := make(map[string]struct{}, len(world.Services))
	queue := make([]string, 0, len(world.Services))

	for _, entry := range world.Traffic.EntryServices {
		if _, exists := services[entry]; !exists {
			t.Fatalf(
				"traffic entry %q does not resolve to a service",
				entry,
			)
		}

		if _, duplicate := reachable[entry]; duplicate {
			continue
		}

		reachable[entry] = struct{}{}
		queue = append(queue, entry)
	}

	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]

		for _, next := range adjacency[current] {
			if _, seen := reachable[next]; seen {
				continue
			}

			reachable[next] = struct{}{}
			queue = append(queue, next)
		}
	}

	if len(reachable) != len(world.Services) {
		var dark []string
		for name := range services {
			if _, ok := reachable[name]; !ok {
				dark = append(dark, name)
			}
		}
		sort.Strings(dark)

		t.Fatalf(
			"dark/unreachable services: %v",
			dark,
		)
	}
}
