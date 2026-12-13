package worldgen

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const (
	testNamespacePlaceholder = "__ARENA_NAMESPACE__"
)

var runtimePlaceholderPattern = regexp.MustCompile(
	`__[A-Z0-9_]+__`,
)

func generatedKubernetesBundle(
	t *testing.T,
) (GenerationInput, Bundle) {
	t.Helper()

	input := baseGenerationInput(
		10001,
		"small_sparse",
	)

	bundle, err := Generate(input)
	if err != nil {
		t.Fatalf(
			"generate Kubernetes-template world: %v",
			err,
		)
	}

	return input, bundle
}

func requireBundleFile(
	t *testing.T,
	bundle Bundle,
	path string,
) []byte {
	t.Helper()

	raw, ok := bundle.Files[path]
	if !ok {
		t.Fatalf(
			"required deterministic bundle file missing: %s",
			path,
		)
	}

	if len(raw) == 0 {
		t.Fatalf(
			"required deterministic bundle file is empty: %s",
			path,
		)
	}

	return raw
}

func parseKubernetesObject(
	t *testing.T,
	path string,
	raw []byte,
) map[string]any {
	t.Helper()

	var object map[string]any

	decoder := yaml.NewDecoder(
		bytes.NewReader(raw),
	)

	if err := decoder.Decode(&object); err != nil {
		t.Fatalf(
			"decode Kubernetes template %s: %v",
			path,
			err,
		)
	}

	if len(object) == 0 {
		t.Fatalf(
			"Kubernetes template %s decoded empty",
			path,
		)
	}

	var trailing any
	if err := decoder.Decode(&trailing); err == nil {
		t.Fatalf(
			"Kubernetes template %s contains multiple YAML documents",
			path,
		)
	}

	return object
}

func mapField(
	t *testing.T,
	parent map[string]any,
	key string,
) map[string]any {
	t.Helper()

	value, ok := parent[key]
	if !ok {
		t.Fatalf(
			"missing map field %q",
			key,
		)
	}

	result, ok := value.(map[string]any)
	if !ok {
		t.Fatalf(
			"field %q has type %T want map[string]any",
			key,
			value,
		)
	}

	return result
}

func sliceField(
	t *testing.T,
	parent map[string]any,
	key string,
) []any {
	t.Helper()

	value, ok := parent[key]
	if !ok {
		t.Fatalf(
			"missing slice field %q",
			key,
		)
	}

	result, ok := value.([]any)
	if !ok {
		t.Fatalf(
			"field %q has type %T want []any",
			key,
			value,
		)
	}

	return result
}

func stringField(
	t *testing.T,
	parent map[string]any,
	key string,
) string {
	t.Helper()

	value, ok := parent[key]
	if !ok {
		t.Fatalf(
			"missing string field %q",
			key,
		)
	}

	result, ok := value.(string)
	if !ok {
		t.Fatalf(
			"field %q has type %T want string",
			key,
			value,
		)
	}

	return result
}

func firstContainer(
	t *testing.T,
	object map[string]any,
) map[string]any {
	t.Helper()

	spec := mapField(t, object, "spec")
	template := mapField(t, spec, "template")
	podSpec := mapField(t, template, "spec")
	containers := sliceField(
		t,
		podSpec,
		"containers",
	)

	if len(containers) != 1 {
		t.Fatalf(
			"container count=%d want exactly 1",
			len(containers),
		)
	}

	container, ok := containers[0].(map[string]any)
	if !ok {
		t.Fatalf(
			"container has type %T want map[string]any",
			containers[0],
		)
	}

	return container
}

func stringSliceField(
	t *testing.T,
	parent map[string]any,
	key string,
) []string {
	t.Helper()

	values := sliceField(
		t,
		parent,
		key,
	)

	result := make(
		[]string,
		0,
		len(values),
	)

	for index, value := range values {
		item, ok := value.(string)
		if !ok {
			t.Fatalf(
				"%s[%d] has type %T want string",
				key,
				index,
				value,
			)
		}

		result = append(
			result,
			item,
		)
	}

	return result
}

func TestGate01KubernetesTemplateSetContainsCompleteWorld(
	t *testing.T,
) {
	_, bundle := generatedKubernetesBundle(t)

	requireBundleFile(
		t,
		bundle,
		"manifests/namespace.yaml",
	)

	for _, service := range bundle.World.Services {
		base := fmt.Sprintf(
			"manifests/services/%s",
			service.Name,
		)

		requireBundleFile(
			t,
			bundle,
			base+"/configmap.yaml",
		)

		requireBundleFile(
			t,
			bundle,
			base+"/deployment.yaml",
		)

		requireBundleFile(
			t,
			bundle,
			base+"/service.yaml",
		)
	}

	for _, resource := range bundle.World.Datastores {
		for _, suffix := range []string{
			"-deployment.yaml",
			"-service.yaml",
		} {
			requireBundleFile(
				t,
				bundle,
				"manifests/infra/"+resource.Name+suffix,
			)
		}
	}

	for _, path := range []string{
		"manifests/traffic/configmap.yaml",
		"manifests/traffic/deployment.yaml",
	} {
		requireBundleFile(
			t,
			bundle,
			path,
		)
	}
}

func TestGate01KubernetesRuntimePlaceholdersAreKnown(
	t *testing.T,
) {
	_, bundle := generatedKubernetesBundle(t)

	manifestCount := 0

	for path, raw := range bundle.Files {
		if !strings.HasPrefix(
			path,
			"manifests/",
		) {
			continue
		}

		manifestCount++

		allowed := map[string]bool{
			testNamespacePlaceholder:          true,
			logicalArenaNodeImage:             true,
			logicalTrafficImage:               true,
			logicalRedisImage:                 true,
			logicalPostgresImage:              true,
			logicalMinIOImage:                 true,
			logicalRabbitMQImage:              true,
			logicalRabbitMQCPU:                true,
			logicalRabbitMQMemory:             true,
			logicalKafkaImage:                 true,
			logicalKafkaCPU:                   true,
			logicalKafkaMemory:                true,
			logicalOTelCollectorImage:         true,
			"__ARENA_NODE_CPU__":              true,
			"__ARENA_NODE_MEMORY__":           true,
			"__ARENA_TRAFFIC_CPU__":           true,
			"__ARENA_TRAFFIC_MEMORY__":        true,
			"__ARENA_REDIS_CPU__":             true,
			"__ARENA_REDIS_MEMORY__":          true,
			"__ARENA_POSTGRES_CPU__":          true,
			"__ARENA_POSTGRES_MEMORY__":       true,
			"__ARENA_MINIO_CPU__":             true,
			"__ARENA_MINIO_MEMORY__":          true,
			"__ARENA_OTEL_COLLECTOR_CPU__":    true,
			"__ARENA_OTEL_COLLECTOR_MEMORY__": true,
		}

		for _, placeholder := range runtimePlaceholderPattern.FindAllString(
			string(raw),
			-1,
		) {
			if !allowed[placeholder] {
				t.Fatalf(
					"%s contains unknown runtime placeholder %q",
					path,
					placeholder,
				)
			}
		}

		object := parseKubernetesObject(
			t,
			path,
			raw,
		)

		kind := stringField(
			t,
			object,
			"kind",
		)

		metadata := mapField(
			t,
			object,
			"metadata",
		)

		if kind == "Namespace" {
			if got := stringField(
				t,
				metadata,
				"name",
			); got != testNamespacePlaceholder {
				t.Fatalf(
					"%s namespace name=%q want=%q",
					path,
					got,
					testNamespacePlaceholder,
				)
			}

			continue
		}

		if got := stringField(
			t,
			metadata,
			"namespace",
		); got != testNamespacePlaceholder {
			t.Fatalf(
				"%s metadata.namespace=%q want=%q",
				path,
				got,
				testNamespacePlaceholder,
			)
		}
	}

	if manifestCount == 0 {
		t.Fatal(
			"generated bundle contains no Kubernetes manifests",
		)
	}
}

func TestGate01ServiceConfigMapsEmbedExactValidatedConfigs(
	t *testing.T,
) {
	_, bundle := generatedKubernetesBundle(t)

	for _, service := range bundle.World.Services {
		configPath := fmt.Sprintf(
			"configs/%s.yaml",
			service.Name,
		)

		wantConfig := requireBundleFile(
			t,
			bundle,
			configPath,
		)

		manifestPath := fmt.Sprintf(
			"manifests/services/%s/configmap.yaml",
			service.Name,
		)

		object := parseKubernetesObject(
			t,
			manifestPath,
			requireBundleFile(
				t,
				bundle,
				manifestPath,
			),
		)

		if kind := stringField(
			t,
			object,
			"kind",
		); kind != "ConfigMap" {
			t.Fatalf(
				"%s kind=%q want ConfigMap",
				manifestPath,
				kind,
			)
		}

		data := mapField(
			t,
			object,
			"data",
		)

		got := stringField(
			t,
			data,
			"config.yaml",
		)

		if got != string(wantConfig) {
			t.Fatalf(
				"%s embedded config is not byte-equivalent to %s",
				manifestPath,
				configPath,
			)
		}
	}
}

func TestGate01ServiceDeploymentsUseImmutableArenaRuntime(
	t *testing.T,
) {
	_, bundle := generatedKubernetesBundle(t)

	wantImage := logicalArenaNodeImage

	for _, service := range bundle.World.Services {
		path := fmt.Sprintf(
			"manifests/services/%s/deployment.yaml",
			service.Name,
		)

		object := parseKubernetesObject(
			t,
			path,
			requireBundleFile(
				t,
				bundle,
				path,
			),
		)

		if kind := stringField(
			t,
			object,
			"kind",
		); kind != "Deployment" {
			t.Fatalf(
				"%s kind=%q want Deployment",
				path,
				kind,
			)
		}

		container := firstContainer(
			t,
			object,
		)

		if got := stringField(
			t,
			container,
			"image",
		); got != wantImage {
			t.Fatalf(
				"%s image=%q want=%q",
				path,
				got,
				wantImage,
			)
		}

		args := stringSliceField(
			t,
			container,
			"args",
		)

		wantArgs := []string{
			"-config",
			"/etc/arena/config.yaml",
		}

		if fmt.Sprint(args) !=
			fmt.Sprint(wantArgs) {
			t.Fatalf(
				"%s args=%v want=%v",
				path,
				args,
				wantArgs,
			)
		}
	}
}

func TestGate01InfrastructureImagesAreFrozenByDigest(
	t *testing.T,
) {
	_, bundle := generatedKubernetesBundle(t)

	tests := make(
		[]struct {
			path      string
			wantImage string
		},
		0,
		len(bundle.World.Datastores),
	)

	for _, resource := range bundle.World.Datastores {
		wantImage := ""

		switch resource.Kind {
		case "redis":
			wantImage = logicalRedisImage

		case "postgres":
			wantImage = logicalPostgresImage

		case "minio":
			wantImage = logicalMinIOImage

		default:
			t.Fatalf(
				"unsupported physical datastore %q kind=%q",
				resource.Name,
				resource.Kind,
			)
		}

		tests = append(
			tests,
			struct {
				path      string
				wantImage string
			}{
				path: "manifests/infra/" +
					resource.Name +
					"-deployment.yaml",
				wantImage: wantImage,
			},
		)
	}

	for _, tc := range tests {
		object := parseKubernetesObject(
			t,
			tc.path,
			requireBundleFile(
				t,
				bundle,
				tc.path,
			),
		)

		container := firstContainer(
			t,
			object,
		)

		image := stringField(
			t,
			container,
			"image",
		)

		if image != tc.wantImage {
			t.Fatalf(
				"%s image=%q want frozen %q",
				tc.path,
				image,
				tc.wantImage,
			)
		}

	}
}

func TestGate01TrafficTemplateUsesActualArenaTrafficBinary(
	t *testing.T,
) {
	_, bundle := generatedKubernetesBundle(t)

	configObject := parseKubernetesObject(
		t,
		"manifests/traffic/configmap.yaml",
		requireBundleFile(
			t,
			bundle,
			"manifests/traffic/configmap.yaml",
		),
	)

	data := mapField(
		t,
		configObject,
		"data",
	)

	gotTrafficConfig := stringField(
		t,
		data,
		"traffic.json",
	)

	wantTrafficConfig := requireBundleFile(
		t,
		bundle,
		"traffic.json",
	)

	if gotTrafficConfig != string(wantTrafficConfig) {
		t.Fatal(
			"traffic ConfigMap does not embed exact deterministic traffic.json",
		)
	}

	deployment := parseKubernetesObject(
		t,
		"manifests/traffic/deployment.yaml",
		requireBundleFile(
			t,
			bundle,
			"manifests/traffic/deployment.yaml",
		),
	)

	container := firstContainer(
		t,
		deployment,
	)

	wantImage := logicalTrafficImage

	if got := stringField(
		t,
		container,
		"image",
	); got != wantImage {
		t.Fatalf(
			"traffic image=%q want=%q",
			got,
			wantImage,
		)
	}

	command := stringSliceField(
		t,
		container,
		"command",
	)

	if len(command) != 1 ||
		command[0] != "/arena-traffic" {
		t.Fatalf(
			"traffic command=%v want [/arena-traffic]",
			command,
		)
	}

	args := stringSliceField(
		t,
		container,
		"args",
	)

	wantArgs := []string{
		"-config",
		"/etc/arena/traffic.json",
	}

	if fmt.Sprint(args) !=
		fmt.Sprint(wantArgs) {
		t.Fatalf(
			"traffic args=%v want=%v",
			args,
			wantArgs,
		)
	}
}

func TestGate01Stage1ManifestsContainNoRuntimeIdentity(
	t *testing.T,
) {
	_, bundle := generatedKubernetesBundle(t)

	for path, raw := range bundle.Files {
		if !strings.HasPrefix(
			path,
			"manifests/",
		) {
			continue
		}

		lower := strings.ToLower(
			string(raw),
		)

		for _, forbidden := range []string{
			"episode_id",
			"world_id",
			"world_fingerprint",
			"world_bundle_sha256",
		} {
			if strings.Contains(
				lower,
				forbidden,
			) {
				t.Fatalf(
					"%s leaks Stage-2/runtime identity %q",
					path,
					forbidden,
				)
			}
		}
	}
}
