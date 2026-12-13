package server

import (
	"context"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/downstream"
)

type continuationDownstream struct {
	called bool
}

func (d *continuationDownstream) Execute(
	_ context.Context,
	calls []downstream.PlannedCall,
) downstream.BatchResult {
	d.called = true

	results := make(
		[]downstream.Result,
		0,
		len(calls),
	)

	for _, call := range calls {
		results = append(
			results,
			downstream.Result{
				Slot:     call.Slot,
				Required: call.Config.Required,
				Outcome:  downstream.OutcomeOK,
				Reason:   downstream.ReasonOK,
				Duration: time.Millisecond,
			},
		)
	}

	return downstream.BatchResult{
		Results: results,
	}
}

func continuationServerConfig() config.Config {
	return config.Config{
		Service: config.ServiceConfig{
			Name:      "svc-010",
			Role:      "worker",
			Version:   "v1",
			DeploySHA: "test-sha",
		},
		Server: config.ServerConfig{
			Port:          8080,
			MaxConcurrent: 16,
		},
		Endpoints: []config.EndpointConfig{
			{
				Path:   "/work",
				Weight: 100,
				Work: config.WorkConfig{
					CPUMs: config.Dist{
						Kind:  "fixed",
						Value: 0,
					},
					AllocKB: config.Dist{
						Kind:  "fixed",
						Value: 0,
					},
				},
				Calls: []config.CallConfig{
					{
						Target:    "svc-011",
						Path:      "/work",
						Kind:      "sync",
						TimeoutMs: 100,
						Required:  true,
					},
				},
				Datastore: []config.DatastoreOp{},
			},
		},
		Consumers:  []config.ConsumerConfig{},
		Datastores: map[string]config.DatastoreConfig{},
		Telemetry: config.TelemetryConfig{
			OTelEndpointEnv: "OTEL_EXPORTER_OTLP_ENDPOINT",
			MetricDialect:   "canonical",
			LogFormat:       "json",
			SampleRatio:     1,
		},
		Behaviour: config.BehaviourConfig{
			QueueDepthMetric: true,
			ShedLoadAbove:    0.85,
			GracefulDegrade:  true,
		},
	}
}

func TestContinueExecutesEndpointDependenciesWithoutHTTPAdmission(t *testing.T) {
	cfg := continuationServerConfig()
	downstreamRecorder := &continuationDownstream{}

	srv, err := New(
		cfg,
		config.NewSampler(9901),
		Dependencies{
			Downstream: downstreamRecorder,
			Work:       noWork,
		},
	)
	if err != nil {
		t.Fatalf("create server: %v", err)
	}

	if err := srv.Continue(
		context.Background(),
		"/work",
	); err != nil {
		t.Fatalf(
			"continue endpoint pipeline: %v",
			err,
		)
	}

	if !downstreamRecorder.called {
		t.Fatal(
			"continuation did not execute configured downstream calls",
		)
	}
}

func TestContinueRejectsUnknownPath(t *testing.T) {
	cfg := continuationServerConfig()

	srv, err := New(
		cfg,
		config.NewSampler(9902),
		Dependencies{
			Downstream: &continuationDownstream{},
			Work:       noWork,
		},
	)
	if err != nil {
		t.Fatalf("create server: %v", err)
	}

	if err := srv.Continue(
		context.Background(),
		"/missing",
	); err == nil {
		t.Fatal(
			"unknown continuation endpoint unexpectedly accepted",
		)
	}
}
