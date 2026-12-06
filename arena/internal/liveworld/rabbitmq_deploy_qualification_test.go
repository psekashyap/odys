package liveworld

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

type r6DBRabbitRunner struct {
	calls           [][]string
	queueOutputs    [][]byte
	queueOutputCall int
	consumerOutput  []byte
}

func (r *r6DBRabbitRunner) Run(
	_ context.Context,
	args ...string,
) (kubectlResult, error) {
	call := append(
		[]string(nil),
		args...,
	)

	r.calls = append(
		r.calls,
		call,
	)

	joined := strings.Join(
		call,
		"\x00",
	)

	switch {
	case len(call) > 0 && call[0] == "get":
		return kubectlResult{
			Stdout: []byte(`{
				"items": [{
					"metadata": {
						"name": "mq-rabbit-001-pod"
					},
					"status": {
						"phase": "Running",
						"containerStatuses": [{
							"name": "rabbitmq",
							"ready": true
						}]
					}
				}]
			}`),
		}, nil

	case strings.Contains(
		joined,
		"rabbitmq-diagnostics",
	):
		return kubectlResult{}, nil

	case strings.Contains(
		joined,
		"list_queues",
	):
		output := []byte(
			"queue-001\t1\t0\t0\n",
		)

		if len(r.queueOutputs) > 0 {
			index := r.queueOutputCall

			if index >= len(r.queueOutputs) {
				index = len(r.queueOutputs) - 1
			}

			output = r.queueOutputs[index]
		}

		r.queueOutputCall++

		return kubectlResult{
			Stdout: output,
		}, nil

	case strings.Contains(
		joined,
		"list_consumers",
	):
		output := r.consumerOutput

		if len(output) == 0 {
			output = []byte(
				"queue-001\t<rabbit@node.1.1>\tsvc-017\ttrue\t1\t[]\n",
			)
		}

		return kubectlResult{
			Stdout: output,
		}, nil
	}

	return kubectlResult{}, fmt.Errorf(
		"unexpected kubectl call: %v",
		call,
	)
}

type r6DBHealthyProber struct {
	calls int
}

func (p *r6DBHealthyProber) Probe(
	_ context.Context,
	_ string,
	_ string,
) error {
	p.calls++
	return nil
}

type r6DBMustNotProbe struct {
	calls int
}

func (p *r6DBMustNotProbe) Probe(
	_ context.Context,
	_ string,
	_ string,
) error {
	p.calls++

	return fmt.Errorf(
		"ingress must not run after RabbitMQ DLQ failure",
	)
}

func r6DBRabbitPrepared() PreparedDeployment {
	prepared := day4ATrafficPreparedFixture()

	prepared.asyncExpectations =
		[]asyncExpectation{
			{
				Provider:        "rabbitmq",
				Queue:           "queue-001",
				Consumer:        "svc-017",
				BackingResource: "mq-rabbit-001",
			},
		}

	prepared.trafficIngress =
		[]string{
			"svc-000",
		}

	prepared.trafficManifestBytes =
		[]byte(
			"r6db-test-traffic",
		)

	return prepared
}

func TestB05R6DBExpectationDerivationPreservesLegacyAndMapsRabbit(
	t *testing.T,
) {
	legacyQueue := worldgen.QueueSpec{
		Name:            "queue-001",
		Producer:        "svc-001",
		Consumer:        "svc-017",
		BackingResource: "ds-002",
	}

	legacy, err := buildAsyncExpectation(
		worldgen.WorldSpec{},
		legacyQueue,
	)
	if err != nil {
		t.Fatal(err)
	}

	if legacy.Provider != "" {
		t.Fatalf(
			"legacy provider=%q want empty",
			legacy.Provider,
		)
	}

	if legacy.BackingResource != "ds-002" {
		t.Fatalf(
			"legacy backing=%q",
			legacy.BackingResource,
		)
	}

	rabbitQueue := legacyQueue
	rabbitQueue.BackingResource = ""

	rabbitWorld := worldgen.WorldSpec{
		AsyncTransport: &worldgen.AsyncTransportRealization{
			Provider:     "rabbitmq",
			ResourceName: "mq-rabbit-001",
			Queues: []string{
				"queue-001",
			},
		},
	}

	rabbit, err := buildAsyncExpectation(
		rabbitWorld,
		rabbitQueue,
	)
	if err != nil {
		t.Fatal(err)
	}

	if rabbit.Provider != "rabbitmq" {
		t.Fatalf(
			"Rabbit provider=%q",
			rabbit.Provider,
		)
	}

	if rabbit.BackingResource != "mq-rabbit-001" {
		t.Fatalf(
			"Rabbit backing=%q",
			rabbit.BackingResource,
		)
	}
}

func TestB05R6DBRabbitAsyncQualificationHealthy(
	t *testing.T,
) {
	runner := &r6DBRabbitRunner{}

	err := (kubectlAsyncQualificationVerifier{
		runner:       runner,
		timeout:      50 * time.Millisecond,
		pollInterval: time.Millisecond,
	}).Verify(
		context.Background(),
		r6DBRabbitPrepared(),
	)

	if err != nil {
		t.Fatalf(
			"healthy Rabbit async qualification failed: %v",
			err,
		)
	}

	if runner.queueOutputCall != 1 {
		t.Fatalf(
			"Rabbit queue observations=%d want=1",
			runner.queueOutputCall,
		)
	}
}

func TestB05R6DBRabbitAsyncQualificationRejectsDLQ(
	t *testing.T,
) {
	runner := &r6DBRabbitRunner{
		queueOutputs: [][]byte{
			[]byte(
				"queue-001\t1\t0\t0\n" +
					"queue-001.dlq\t0\t1\t0\n",
			),
		},
	}

	err := (kubectlAsyncQualificationVerifier{
		runner:       runner,
		timeout:      50 * time.Millisecond,
		pollInterval: time.Millisecond,
	}).Verify(
		context.Background(),
		r6DBRabbitPrepared(),
	)

	if err == nil {
		t.Fatal(
			"non-zero Rabbit DLQ was accepted",
		)
	}

	if !strings.Contains(
		err.Error(),
		"RabbitMQ DLQ depth=1",
	) {
		t.Fatalf(
			"error=%q lacks Rabbit DLQ evidence",
			err,
		)
	}
}

func TestB05R6DBRabbitTrafficQualificationHealthy(
	t *testing.T,
) {
	runner := &r6DBRabbitRunner{
		queueOutputs: [][]byte{
			[]byte("queue-001\t1\t2\t0\n"),
			[]byte("queue-001\t1\t1\t0\n"),
			[]byte("queue-001\t1\t0\t0\n"),
		},
	}

	prober := &r6DBHealthyProber{}

	err := (kubectlTrafficQualificationVerifier{
		runner:       runner,
		prober:       prober,
		sampleCount:  3,
		pollInterval: time.Millisecond,
	}).Verify(
		context.Background(),
		r6DBRabbitPrepared(),
	)

	if err != nil {
		t.Fatalf(
			"healthy Rabbit traffic qualification failed: %v",
			err,
		)
	}

	if prober.calls != 3 {
		t.Fatalf(
			"ingress probes=%d want=3",
			prober.calls,
		)
	}

	if runner.queueOutputCall != 3 {
		t.Fatalf(
			"Rabbit traffic queue samples=%d want=3",
			runner.queueOutputCall,
		)
	}
}

func TestB05R6DBRabbitTrafficRejectsDLQBeforeIngress(
	t *testing.T,
) {
	runner := &r6DBRabbitRunner{
		queueOutputs: [][]byte{
			[]byte(
				"queue-001\t1\t0\t0\n" +
					"queue-001.dlq\t0\t2\t0\n",
			),
		},
	}

	prober := &r6DBMustNotProbe{}

	err := (kubectlTrafficQualificationVerifier{
		runner:       runner,
		prober:       prober,
		sampleCount:  3,
		pollInterval: time.Millisecond,
	}).Verify(
		context.Background(),
		r6DBRabbitPrepared(),
	)

	if err == nil {
		t.Fatal(
			"Rabbit traffic accepted non-zero DLQ",
		)
	}

	if !strings.Contains(
		err.Error(),
		"RabbitMQ DLQ depth=2",
	) {
		t.Fatalf(
			"error=%q lacks Rabbit DLQ evidence",
			err,
		)
	}

	if prober.calls != 0 {
		t.Fatalf(
			"ingress probes=%d want=0",
			prober.calls,
		)
	}
}

func TestB05R6DBMixedAsyncProvidersFailClosed(
	t *testing.T,
) {
	_, err := uniformAsyncExpectationProvider(
		[]asyncExpectation{
			{
				Queue:           "queue-001",
				Consumer:        "svc-001",
				BackingResource: "ds-001",
			},
			{
				Provider:        "rabbitmq",
				Queue:           "queue-002",
				Consumer:        "svc-002",
				BackingResource: "mq-rabbit-001",
			},
		},
	)

	if err == nil {
		t.Fatal(
			"mixed Redis/Rabbit async expectations accepted",
		)
	}
}
