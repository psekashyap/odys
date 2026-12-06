package liveworld

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

type k6BTrafficRunner struct {
	calls [][]string

	topicOutputs    [][]byte
	topicOutputCall int

	groupOutputs    [][]byte
	groupOutputCall int
}

func (r *k6BTrafficRunner) Run(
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
	case len(call) > 0 &&
		call[0] == "get":
		return kubectlResult{
			Stdout: []byte(
				`{
					"items": [{
						"metadata": {
							"name": "mq-kafka-001-pod"
						},
						"status": {
							"phase": "Running",
							"containerStatuses": [{
								"name": "kafka",
								"ready": true
							}]
						}
					}]
				}`,
			),
		}, nil

	case strings.Contains(
		joined,
		"kafka-topics.sh",
	):
		output := []byte(
			"queue-001\n",
		)

		if len(r.topicOutputs) > 0 {
			index := r.topicOutputCall

			if index >= len(r.topicOutputs) {
				index =
					len(r.topicOutputs) - 1
			}

			output =
				r.topicOutputs[index]
		}

		r.topicOutputCall++

		return kubectlResult{
			Stdout: output,
		}, nil

	case strings.Contains(
		joined,
		"kafka-consumer-groups.sh",
	):
		output :=
			k6BGroupOutput(
				0,
				0,
				0,
				"consumer-1",
			)

		if len(r.groupOutputs) > 0 {
			index := r.groupOutputCall

			if index >= len(r.groupOutputs) {
				index =
					len(r.groupOutputs) - 1
			}

			output =
				r.groupOutputs[index]
		}

		r.groupOutputCall++

		return kubectlResult{
			Stdout: output,
		}, nil
	}

	return kubectlResult{},
		fmt.Errorf(
			"unexpected K6-B kubectl call: %v",
			call,
		)
}

type k6BProber struct {
	calls  int
	failAt int
}

func (p *k6BProber) Probe(
	_ context.Context,
	_ string,
	_ string,
) error {
	p.calls++

	if p.failAt > 0 &&
		p.calls == p.failAt {
		return fmt.Errorf(
			"K6-B scripted ingress failure at call %d",
			p.calls,
		)
	}

	return nil
}

func k6BGroupOutput(
	current int64,
	logEnd int64,
	lag int64,
	consumerID string,
) []byte {
	return []byte(
		fmt.Sprintf(
			"GROUP TOPIC PARTITION CURRENT-OFFSET LOG-END-OFFSET LAG CONSUMER-ID HOST CLIENT-ID\n"+
				"svc-017 queue-001 0 %d %d %d %s /127.0.0.1 arena-worker\n",
			current,
			logEnd,
			lag,
			consumerID,
		),
	)
}

func k6BPrepared() PreparedDeployment {
	prepared :=
		day4ATrafficPreparedFixture()

	prepared.trafficIngress =
		[]string{
			"svc-000",
		}

	prepared.asyncExpectations =
		[]asyncExpectation{
			{
				Provider:        "kafka",
				Queue:           "queue-001",
				Consumer:        "svc-017",
				BackingResource: "mq-kafka-001",
			},
		}

	prepared.trafficManifestBytes =
		[]byte(
			"k6b-test-traffic",
		)

	return prepared
}

func k6BVerifier(
	runner kubectlRunner,
	prober *k6BProber,
) kubectlTrafficQualificationVerifier {
	return kubectlTrafficQualificationVerifier{
		runner:       runner,
		prober:       prober,
		sampleCount:  3,
		pollInterval: time.Millisecond,
	}
}

func TestB09K6BKafkaTrafficHealthy(
	t *testing.T,
) {
	runner :=
		&k6BTrafficRunner{
			groupOutputs: [][]byte{
				k6BGroupOutput(
					0,
					0,
					0,
					"consumer-1",
				),
				k6BGroupOutput(
					1,
					1,
					0,
					"consumer-1",
				),
				k6BGroupOutput(
					2,
					2,
					0,
					"consumer-1",
				),
				k6BGroupOutput(
					3,
					3,
					0,
					"consumer-1",
				),
			},
		}

	prober := &k6BProber{}

	err := k6BVerifier(
		runner,
		prober,
	).Verify(
		context.Background(),
		k6BPrepared(),
	)

	if err != nil {
		t.Fatalf(
			"healthy Kafka traffic rejected: %v",
			err,
		)
	}

	if prober.calls != 3 {
		t.Fatalf(
			"ingress probes=%d want=3",
			prober.calls,
		)
	}

	all := make(
		[]string,
		0,
		len(runner.calls),
	)

	for _, call := range runner.calls {
		all = append(
			all,
			strings.Join(
				call,
				"\x00",
			),
		)
	}

	joined :=
		strings.Join(
			all,
			"\n",
		)

	// D6-PCR-01: one shared describe of every group per stage replaces
	// the per-queue --group describe.
	for _, required := range []string{
		"kafka-topics.sh",
		"kafka-consumer-groups.sh",
		"--describe",
		"--all-groups",
	} {
		if !strings.Contains(
			joined,
			required,
		) {
			t.Fatalf(
				"Kafka traffic calls lack %q:\n%s",
				required,
				joined,
			)
		}
	}

	for _, forbidden := range []string{
		"\x00--group\x00",
		"redis-cli",
		"rabbitmqctl",
		"rabbitmq-diagnostics",
	} {
		if strings.Contains(
			joined,
			forbidden,
		) {
			t.Fatalf(
				"Kafka traffic invoked forbidden provider command %q:\n%s",
				forbidden,
				joined,
			)
		}
	}
}

func TestB09K6BKafkaDLQBeforeIngressFailsClosed(
	t *testing.T,
) {
	runner :=
		&k6BTrafficRunner{
			topicOutputs: [][]byte{
				[]byte(
					"queue-001\n" +
						"queue-001.dlq\n",
				),
			},
		}

	prober := &k6BProber{}

	err := k6BVerifier(
		runner,
		prober,
	).Verify(
		context.Background(),
		k6BPrepared(),
	)

	if err == nil ||
		!strings.Contains(
			err.Error(),
			"DLQ topic queue-001.dlq exists",
		) {
		t.Fatalf(
			"pre-ingress DLQ error=%v",
			err,
		)
	}

	if prober.calls != 0 {
		t.Fatalf(
			"ingress executed after pre-traffic DLQ; calls=%d",
			prober.calls,
		)
	}
}

func TestB09K6BKafkaDLQCreatedAfterIngressFails(
	t *testing.T,
) {
	runner :=
		&k6BTrafficRunner{
			topicOutputs: [][]byte{
				[]byte(
					"queue-001\n",
				),
				[]byte(
					"queue-001\n",
				),
				[]byte(
					"queue-001\n" +
						"queue-001.dlq\n",
				),
			},
			groupOutputs: [][]byte{
				k6BGroupOutput(
					0,
					0,
					0,
					"consumer-1",
				),
			},
		}

	prober := &k6BProber{}

	err := k6BVerifier(
		runner,
		prober,
	).Verify(
		context.Background(),
		k6BPrepared(),
	)

	if err == nil ||
		!strings.Contains(
			err.Error(),
			"unhealthy after ingress at sample 1",
		) ||
		!strings.Contains(
			err.Error(),
			"DLQ topic queue-001.dlq exists",
		) {
		t.Fatalf(
			"post-ingress DLQ error=%v",
			err,
		)
	}

	if prober.calls != 1 {
		t.Fatalf(
			"post-ingress DLQ probes=%d want=1",
			prober.calls,
		)
	}
}

func TestB09K6BKafkaRequiresProduceProgress(
	t *testing.T,
) {
	runner :=
		&k6BTrafficRunner{
			groupOutputs: [][]byte{
				k6BGroupOutput(
					0,
					0,
					0,
					"consumer-1",
				),
				k6BGroupOutput(
					0,
					0,
					0,
					"consumer-1",
				),
				k6BGroupOutput(
					0,
					0,
					0,
					"consumer-1",
				),
				k6BGroupOutput(
					0,
					0,
					0,
					"consumer-1",
				),
			},
		}

	prober := &k6BProber{}

	err := k6BVerifier(
		runner,
		prober,
	).Verify(
		context.Background(),
		k6BPrepared(),
	)

	if err == nil ||
		!strings.Contains(
			err.Error(),
			"produced no progress",
		) {
		t.Fatalf(
			"no-produce-progress error=%v",
			err,
		)
	}

	if prober.calls != 3 {
		t.Fatalf(
			"no-produce-progress probes=%d want=3",
			prober.calls,
		)
	}
}

func TestB09K6BKafkaRequiresConsumeProgress(
	t *testing.T,
) {
	runner :=
		&k6BTrafficRunner{
			groupOutputs: [][]byte{
				k6BGroupOutput(
					0,
					0,
					0,
					"consumer-1",
				),
				k6BGroupOutput(
					0,
					1,
					1,
					"consumer-1",
				),
				k6BGroupOutput(
					0,
					2,
					2,
					"consumer-1",
				),
				k6BGroupOutput(
					0,
					3,
					3,
					"consumer-1",
				),
			},
		}

	prober := &k6BProber{}

	err := k6BVerifier(
		runner,
		prober,
	).Verify(
		context.Background(),
		k6BPrepared(),
	)

	if err == nil ||
		!strings.Contains(
			err.Error(),
			"consumed no progress",
		) {
		t.Fatalf(
			"no-consume-progress error=%v",
			err,
		)
	}
}

func TestB09K6BKafkaRejectsAcceleratingLag(
	t *testing.T,
) {
	runner :=
		&k6BTrafficRunner{
			groupOutputs: [][]byte{
				k6BGroupOutput(
					0,
					0,
					0,
					"consumer-1",
				),
				k6BGroupOutput(
					1,
					2,
					1,
					"consumer-1",
				),
				k6BGroupOutput(
					2,
					5,
					3,
					"consumer-1",
				),
				k6BGroupOutput(
					3,
					9,
					6,
					"consumer-1",
				),
			},
		}

	prober := &k6BProber{}

	err := k6BVerifier(
		runner,
		prober,
	).Verify(
		context.Background(),
		k6BPrepared(),
	)

	if err == nil ||
		!strings.Contains(
			err.Error(),
			"Kafka backlog sustained divergence: backlog=1->3->6",
		) {
		t.Fatalf(
			"diverging-lag error=%v",
			err,
		)
	}
}

func TestB09K6BKafkaRejectsInactiveConsumerDuringTraffic(
	t *testing.T,
) {
	runner :=
		&k6BTrafficRunner{
			groupOutputs: [][]byte{
				k6BGroupOutput(
					0,
					0,
					0,
					"consumer-1",
				),
				k6BGroupOutput(
					1,
					1,
					0,
					"-",
				),
			},
		}

	prober := &k6BProber{}

	err := k6BVerifier(
		runner,
		prober,
	).Verify(
		context.Background(),
		k6BPrepared(),
	)

	if err == nil ||
		!strings.Contains(
			err.Error(),
			"has no active consumer",
		) {
		t.Fatalf(
			"inactive-consumer error=%v",
			err,
		)
	}

	if prober.calls != 1 {
		t.Fatalf(
			"inactive-consumer probes=%d want=1",
			prober.calls,
		)
	}
}

func TestB09K6BKafkaTrafficParserFailsClosed(
	t *testing.T,
) {
	t.Run(
		"malformed_current_offset",
		func(t *testing.T) {
			_, err :=
				parseKafkaTrafficObservation(
					[]byte(
						"GROUP TOPIC PARTITION CURRENT-OFFSET LOG-END-OFFSET LAG CONSUMER-ID HOST CLIENT-ID\n"+
							"svc-017 queue-001 0 nope 10 10 consumer-1 /host client\n",
					),
					"svc-017",
					"queue-001",
				)

			if err == nil ||
				!strings.Contains(
					err.Error(),
					"current offset",
				) {
				t.Fatalf(
					"malformed-current error=%v",
					err,
				)
			}
		},
	)

	t.Run(
		"inconsistent_lag",
		func(t *testing.T) {
			_, err :=
				parseKafkaTrafficObservation(
					[]byte(
						"GROUP TOPIC PARTITION CURRENT-OFFSET LOG-END-OFFSET LAG CONSUMER-ID HOST CLIENT-ID\n"+
							"svc-017 queue-001 0 5 10 9 consumer-1 /host client\n",
					),
					"svc-017",
					"queue-001",
				)

			if err == nil ||
				!strings.Contains(
					err.Error(),
					"inconsistent",
				) {
				t.Fatalf(
					"inconsistent-lag error=%v",
					err,
				)
			}
		},
	)

	t.Run(
		"duplicate_partition",
		func(t *testing.T) {
			_, err :=
				parseKafkaTrafficObservation(
					[]byte(
						"GROUP TOPIC PARTITION CURRENT-OFFSET LOG-END-OFFSET LAG CONSUMER-ID HOST CLIENT-ID\n"+
							"svc-017 queue-001 0 5 10 5 consumer-1 /host client\n"+
							"svc-017 queue-001 0 5 10 5 consumer-2 /host client\n",
					),
					"svc-017",
					"queue-001",
				)

			if err == nil ||
				!strings.Contains(
					err.Error(),
					"duplicated partition 0",
				) {
				t.Fatalf(
					"duplicate-partition error=%v",
					err,
				)
			}
		},
	)

	t.Run(
		"current_exceeds_log_end",
		func(t *testing.T) {
			_, err :=
				parseKafkaTrafficObservation(
					[]byte(
						"GROUP TOPIC PARTITION CURRENT-OFFSET LOG-END-OFFSET LAG CONSUMER-ID HOST CLIENT-ID\n"+
							"svc-017 queue-001 0 11 10 0 consumer-1 /host client\n",
					),
					"svc-017",
					"queue-001",
				)

			if err == nil ||
				!strings.Contains(
					err.Error(),
					"exceeds log-end",
				) {
				t.Fatalf(
					"offset-order error=%v",
					err,
				)
			}
		},
	)
}
