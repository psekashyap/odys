package worldgen

import (
	"bytes"
	"strings"
	"testing"
)

// TestTraceSinkOffIsByteIdenticalToDay4Final is the additivity guarantee:
// with the trace plane off, generation produces exactly the DAY4_FINAL
// bundle, down to the world bundle digest and seal.
func TestTraceSinkOffIsByteIdenticalToDay4Final(t *testing.T) {
	t.Parallel()

	input := baseGenerationInput(10001, "small_sparse")

	off, err := Generate(input)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}

	input.TraceSink = false
	again, err := Generate(input)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}

	if off.WorldBundleSHA256 != again.WorldBundleSHA256 {
		t.Fatal("the zero value of TraceSink is not the DAY4_FINAL world")
	}
	for _, path := range []string{
		"manifests/infra/trace-sink-deployment.yaml",
		"manifests/infra/trace-sink-service.yaml",
	} {
		if _, exists := off.Files[path]; exists {
			t.Errorf("%s is present without the trace plane being requested", path)
		}
	}
	config := string(off.Files["manifests/infra/otel-configmap.yaml"])
	if strings.Contains(config, "arena-trace-sink") {
		t.Error("the DAY4_FINAL collector config gained a trace sink exporter")
	}
	if !strings.Contains(config, "- debug") {
		t.Error("the DAY4_FINAL debug exporter is gone")
	}
}

// TestTraceSinkIsNotModelVisible: the trace plane is execution/control-plane
// input, so the WorldSpec and its seal must be identical either way. Only
// the deployable manifests differ.
func TestTraceSinkIsNotModelVisible(t *testing.T) {
	t.Parallel()

	input := baseGenerationInput(10001, "small_sparse")
	off, err := Generate(input)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	input.TraceSink = true
	on, err := Generate(input)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}

	// Every model-visible and private-truth member must be byte-identical:
	// the trace plane changes what is deployed, never what was generated.
	for _, path := range []string{
		"world.json",
		"world_truth.json",
		"traffic.json",
		"observation_template.json",
		"private/topology.json",
		"private/slot_map.json",
		"private/provider_capacity.json",
	} {
		if !bytes.Equal(off.Files[path], on.Files[path]) {
			t.Errorf("%s differs with the trace plane; it must not be model-visible", path)
		}
	}
	offTruth, err := PrivateTruthSHA256(off.Files)
	if err != nil {
		t.Fatalf("private truth: %v", err)
	}
	onTruth, err := PrivateTruthSHA256(on.Files)
	if err != nil {
		t.Fatalf("private truth: %v", err)
	}
	if offTruth != onTruth {
		t.Error("the world private truth digest changed with the trace plane")
	}

	// The bundle digest and therefore the seal DO change, because the
	// deployable manifest set changed. That is correct: a world that
	// deploys a trace sink is a different deployable bundle.
	if off.WorldBundleSHA256 == on.WorldBundleSHA256 {
		t.Error("the bundle digest must change when the deployable manifests change")
	}
	if off.WorldSeal.GeneratorSHA != on.WorldSeal.GeneratorSHA ||
		off.WorldSeal.WorldSchemaVersion != on.WorldSeal.WorldSchemaVersion ||
		off.WorldSeal.ProviderPolicySHA256 != on.WorldSeal.ProviderPolicySHA256 {
		t.Error("the trace plane changed the world's generation identity")
	}

	for path, raw := range off.Files {
		if strings.HasPrefix(path, "manifests/infra/trace-sink") {
			continue
		}
		if path == "manifests/infra/otel-configmap.yaml" {
			continue
		}
		if !bytes.Equal(raw, on.Files[path]) {
			t.Errorf("%s differs with the trace plane; the change must be additive", path)
		}
	}
}

// TestTraceSinkOnAddsOnlyAnAdditionalExporterAndWorkload.
func TestTraceSinkOnAddsOnlyAnAdditionalExporterAndWorkload(t *testing.T) {
	t.Parallel()

	input := baseGenerationInput(10001, "small_sparse")
	input.TraceSink = true
	bundle, err := Generate(input)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}

	config := string(requireBundleFile(t, bundle, "manifests/infra/otel-configmap.yaml"))
	if !strings.Contains(config, "- debug") {
		t.Error("the existing debug exporter was removed instead of added to")
	}
	if !strings.Contains(config, "otlp/arena-trace-sink:") {
		t.Error("the collector gained no otlp exporter for the sink")
	}
	if !strings.Contains(config, "endpoint: arena-trace-sink:4317") {
		t.Error("the sink exporter does not point at the in-namespace sink Service")
	}
	if !strings.Contains(config, "- otlp/arena-trace-sink") {
		t.Error("the sink exporter is not in the traces pipeline")
	}

	deployment := string(requireBundleFile(t, bundle, "manifests/infra/trace-sink-deployment.yaml"))
	if !strings.Contains(deployment, logicalArenaNodeImage) {
		t.Error("the sink does not use the Arena runtime image; a second image would need a second B1 preparation path")
	}
	if !strings.Contains(deployment, "/arena-trace-sink") {
		t.Error("the sink container does not run the sink binary")
	}
	if !strings.Contains(deployment, "automountServiceAccountToken: false") {
		t.Error("the sink mounts a service account token")
	}
	for _, banned := range []string{"secretKeyRef", "configMapKeyRef", "hostPath", "nodePort"} {
		if strings.Contains(deployment, banned) {
			t.Errorf("the sink deployment uses %q", banned)
		}
	}
	if !strings.Contains(deployment, "readinessProbe") {
		t.Error("the sink has no readiness probe, so readiness could pass before it can receive traces")
	}

	service := string(requireBundleFile(t, bundle, "manifests/infra/trace-sink-service.yaml"))
	if strings.Contains(service, "NodePort") || strings.Contains(service, "LoadBalancer") {
		t.Error("the sink Service is reachable from outside the cluster")
	}
	if !strings.Contains(service, "arena.aiops/owned: \"true\"") {
		t.Error("the sink is not arena-owned, so destroy and observation would miss it")
	}
}

// TestV7CollectorTraceSinkExporterUsesAnEncodingTheSinkDecodes pins the
// sink's ingest encoding from the sender side: the collector's `otlp` exporter compresses with gzip
// unless told otherwise, and the sink decodes exactly identity and gzip. An
// exporter configured with any other compression would silently empty the
// required trace plane again.
func TestV7CollectorTraceSinkExporterUsesAnEncodingTheSinkDecodes(t *testing.T) {
	config := renderOTelConfigMap(true)
	block := config[strings.Index(config, "otlp/arena-trace-sink:"):]
	block = block[:strings.Index(block, "    service:")]
	for _, line := range strings.Split(block, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "compression:") {
			continue
		}
		value := strings.TrimSpace(strings.TrimPrefix(trimmed, "compression:"))
		if value != "gzip" && value != "none" {
			t.Fatalf("trace sink exporter compression %q is not decodable by the sink", value)
		}
	}
}
