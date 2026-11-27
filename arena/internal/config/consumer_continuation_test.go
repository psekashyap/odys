package config

import (
	"strings"
	"testing"
)

func continuationTestConfig() Config {
	return Config{
		Service: ServiceConfig{
			Name:      "svc-010",
			Role:      "worker",
			Version:   "v1",
			DeploySHA: "test-sha",
		},
		Server: ServerConfig{
			Port:          8080,
			MaxConcurrent: 16,
		},
		Endpoints: []EndpointConfig{
			{
				Path:   "/work",
				Weight: 100,
				Work: WorkConfig{
					CPUMs: Dist{
						Kind:  "fixed",
						Value: 0,
					},
					AllocKB: Dist{
						Kind:  "fixed",
						Value: 0,
					},
				},
				Calls:     []CallConfig{},
				Datastore: []DatastoreOp{},
			},
		},
		Consumers: []ConsumerConfig{
			{
				Queue:        "queue-001",
				Concurrency:  1,
				ContinuePath: "/work",
				Work: WorkConfig{
					CPUMs: Dist{
						Kind:  "fixed",
						Value: 0,
					},
					AllocKB: Dist{
						Kind:  "fixed",
						Value: 0,
					},
				},
				OnError: OnErrConfig{
					Retry: 0,
					DLQ:   true,
				},
			},
		},
		Datastores: map[string]DatastoreConfig{},
		Telemetry: TelemetryConfig{
			OTelEndpointEnv: "OTEL_EXPORTER_OTLP_ENDPOINT",
			MetricDialect:   "canonical",
			LogFormat:       "json",
			SampleRatio:     1,
		},
		Behaviour: BehaviourConfig{
			QueueDepthMetric: true,
			ShedLoadAbove:    0.85,
			GracefulDegrade:  true,
		},
	}
}

func TestConsumerContinuePathMustResolveToEndpoint(t *testing.T) {
	cfg := continuationTestConfig()

	if err := cfg.Validate(); err != nil {
		t.Fatalf(
			"valid continuation path rejected: %v",
			err,
		)
	}

	cfg.Consumers[0].ContinuePath = "/does-not-exist"

	err := cfg.Validate()
	if err == nil {
		t.Fatal(
			"consumer continuation to unknown endpoint unexpectedly accepted",
		)
	}

	if !strings.Contains(err.Error(), "continue_path") {
		t.Fatalf(
			"error=%q want continue_path context",
			err,
		)
	}
}

func TestEmptyConsumerContinuePathPreservesLegacyContract(t *testing.T) {
	cfg := continuationTestConfig()
	cfg.Consumers[0].ContinuePath = ""

	if err := cfg.Validate(); err != nil {
		t.Fatalf(
			"legacy empty continue_path rejected: %v",
			err,
		)
	}
}
