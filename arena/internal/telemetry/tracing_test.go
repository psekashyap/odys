package telemetry

import (
	"context"
	"os"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func tracingTestConfig() config.Config {
	return config.Config{
		Service: config.ServiceConfig{
			Name:      "svc-014",
			Role:      "mid",
			Version:   "v17",
			DeploySHA: "deadbeef",
		},
		Telemetry: config.TelemetryConfig{
			MetricDialect: "canonical",
			LogFormat:     "json",
			SampleRatio:   1,
		},
	}
}

func TestRuntimeTracingExportsResourceMetadataAtSampleOne(
	t *testing.T,
) {
	cfg := tracingTestConfig()

	exporter := tracetest.NewInMemoryExporter()

	runtime, err := buildRuntimeTracing(
		cfg,
		exporter,
		false,
	)
	if err != nil {
		t.Fatal(err)
	}

	defer func() {
		_ = runtime.Shutdown(context.Background())
	}()

	ctx, span := runtime.Provider.Tracer(
		"runtime-tracing-test",
	).Start(
		context.Background(),
		"test span",
	)

	if !span.IsRecording() {
		t.Fatal("sample_ratio=1 root span is not recording")
	}

	_ = ctx
	span.End()

	spans := exporter.GetSpans()
	if len(spans) != 1 {
		t.Fatalf(
			"exported spans=%d, want 1",
			len(spans),
		)
	}

	attrs := map[string]string{}

	for _, attr := range spans[0].Resource.Attributes() {
		attrs[string(attr.Key)] = attr.Value.AsString()
	}

	expected := map[string]string{
		"service.name":       "svc-014",
		"service.version":    "v17",
		"service.deploy.sha": "deadbeef",
	}

	for key, want := range expected {
		if got := attrs[key]; got != want {
			t.Fatalf(
				"resource %s=%q, want %q",
				key,
				got,
				want,
			)
		}
	}
}

func TestRuntimeTracingSampleZeroDropsRootSpan(
	t *testing.T,
) {
	cfg := tracingTestConfig()
	cfg.Telemetry.SampleRatio = 0

	exporter := tracetest.NewInMemoryExporter()

	runtime, err := buildRuntimeTracing(
		cfg,
		exporter,
		false,
	)
	if err != nil {
		t.Fatal(err)
	}

	defer func() {
		_ = runtime.Shutdown(context.Background())
	}()

	_, span := runtime.Provider.Tracer(
		"runtime-tracing-test",
	).Start(
		context.Background(),
		"dropped root",
	)

	if span.IsRecording() {
		t.Fatal("sample_ratio=0 root span unexpectedly records")
	}

	span.End()

	if got := len(exporter.GetSpans()); got != 0 {
		t.Fatalf(
			"exported spans=%d, want 0",
			got,
		)
	}
}

func TestResolveOTLPEndpointUsesConfiguredEnvironmentVariable(
	t *testing.T,
) {
	cfg := tracingTestConfig()
	cfg.Telemetry.OTelEndpointEnv = "ARENA_TEST_OTLP_ENDPOINT"

	t.Setenv(
		"ARENA_TEST_OTLP_ENDPOINT",
		"http://127.0.0.1:4317",
	)

	endpoint, enabled, err := resolveOTLPEndpoint(cfg)
	if err != nil {
		t.Fatal(err)
	}

	if !enabled {
		t.Fatal("configured OTLP endpoint is not enabled")
	}

	if endpoint != "http://127.0.0.1:4317" {
		t.Fatalf(
			"endpoint=%q, want http://127.0.0.1:4317",
			endpoint,
		)
	}
}

func TestResolveOTLPEndpointRejectsMissingConfiguredValue(
	t *testing.T,
) {
	cfg := tracingTestConfig()
	cfg.Telemetry.OTelEndpointEnv = "ARENA_TEST_MISSING_OTLP"

	_ = os.Unsetenv(
		"ARENA_TEST_MISSING_OTLP",
	)

	_, _, err := resolveOTLPEndpoint(cfg)
	if err == nil {
		t.Fatal(
			"missing configured OTLP env unexpectedly accepted",
		)
	}
}

func TestResolveOTLPEndpointAllowsExplicitExporterDisable(
	t *testing.T,
) {
	cfg := tracingTestConfig()
	cfg.Telemetry.OTelEndpointEnv = ""

	endpoint, enabled, err := resolveOTLPEndpoint(cfg)
	if err != nil {
		t.Fatal(err)
	}

	if enabled {
		t.Fatal("empty OTLP env name unexpectedly enabled exporter")
	}

	if endpoint != "" {
		t.Fatalf(
			"disabled endpoint=%q, want empty",
			endpoint,
		)
	}
}
