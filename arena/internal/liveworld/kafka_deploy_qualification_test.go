package liveworld

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func k6AKafkaPrepared() PreparedDeployment {
	prepared :=
		day4ATrafficPreparedFixture()

	prepared.asyncExpectations =
		[]asyncExpectation{
			{
				Provider:        "kafka",
				Queue:           "queue-001",
				Consumer:        "svc-017",
				Producer:        "svc-001",
				BackingResource: "mq-kafka-001",
			},
		}

	return prepared
}

func k6AKafkaReadyPodJSON() string {
	return `{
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
	}`
}

func k6AKafkaExpectation() asyncExpectation {
	return asyncExpectation{
		Provider:        "kafka",
		Queue:           "queue-001",
		Consumer:        "svc-017",
		Producer:        "svc-001",
		BackingResource: "mq-kafka-001",
	}
}

func TestB09K6AKafkaExpectationDerivation(
	t *testing.T,
) {
	queue := worldgen.QueueSpec{
		Name:     "queue-001",
		Producer: "svc-001",
		Consumer: "svc-017",
	}

	capacity :=
		worldgen.KafkaCapacitySpec{
			MaxClients:             128,
			MaxConsumerGroups:      64,
			MaxPartitions:          256,
			MaxConsumerConcurrency: 128,
			Headroom:               0.20,
		}

	world := worldgen.WorldSpec{
		AsyncTransport: &worldgen.AsyncTransportRealization{
			Provider:     "kafka",
			ResourceName: "mq-kafka-001",
			Queues: []string{
				"queue-001",
			},
			KafkaCapacity: &capacity,
		},
	}

	got, err :=
		buildAsyncExpectation(
			world,
			queue,
		)
	if err != nil {
		t.Fatalf(
			"derive Kafka expectation: %v",
			err,
		)
	}

	if got.Provider != "kafka" {
		t.Fatalf(
			"provider=%q want kafka",
			got.Provider,
		)
	}

	if got.Queue != queue.Name {
		t.Fatalf(
			"queue=%q want=%q",
			got.Queue,
			queue.Name,
		)
	}

	if got.Consumer != queue.Consumer {
		t.Fatalf(
			"consumer=%q want=%q",
			got.Consumer,
			queue.Consumer,
		)
	}

	if got.BackingResource !=
		"mq-kafka-001" {
		t.Fatalf(
			"backing=%q want mq-kafka-001",
			got.BackingResource,
		)
	}

	queue.BackingResource =
		"forbidden-datastore"

	_, err =
		buildAsyncExpectation(
			world,
			queue,
		)

	if err == nil ||
		!strings.Contains(
			err.Error(),
			"retained datastore backing",
		) {
		t.Fatalf(
			"retained-backing error=%v",
			err,
		)
	}
}

func TestB09K6AKafkaProviderNormalizationAndMixedFailClosed(
	t *testing.T,
) {
	provider, err :=
		normalizeAsyncExpectationProvider(
			k6AKafkaExpectation(),
		)
	if err != nil {
		t.Fatal(err)
	}

	if provider != "kafka" {
		t.Fatalf(
			"provider=%q want kafka",
			provider,
		)
	}

	for _, other := range []string{
		"rabbitmq",
		"redis_streams",
	} {
		_, err :=
			uniformAsyncExpectationProvider(
				[]asyncExpectation{
					k6AKafkaExpectation(),
					{
						Provider:        other,
						Queue:           "queue-002",
						Consumer:        "svc-018",
						BackingResource: "provider-002",
					},
				},
			)

		if err == nil ||
			!strings.Contains(
				err.Error(),
				"mixed async providers",
			) {
			t.Fatalf(
				"Kafka/%s mixed-provider error=%v",
				other,
				err,
			)
		}
	}
}

func TestB09K6AKafkaPodResolverRequiresExactlyOneReadyBroker(
	t *testing.T,
) {
	t.Run(
		"healthy",
		func(t *testing.T) {
			runner :=
				&day4AScriptedKubectlRunner{
					responses: []day4AScriptedKubectlResponse{
						{
							stdout: k6AKafkaReadyPodJSON(),
						},
					},
				}

			verifier :=
				kubectlAsyncQualificationVerifier{
					runner: runner,
				}

			pod, err :=
				verifier.resolveKafkaPod(
					context.Background(),
					"arena-k6a",
					"mq-kafka-001",
				)
			if err != nil {
				t.Fatal(err)
			}

			if pod !=
				"mq-kafka-001-pod" {
				t.Fatalf(
					"pod=%q",
					pod,
				)
			}
		},
	)

	t.Run(
		"not_ready",
		func(t *testing.T) {
			runner :=
				&day4AScriptedKubectlRunner{
					responses: []day4AScriptedKubectlResponse{
						{
							stdout: `{
									"items": [{
										"metadata": {
											"name": "mq-kafka-001-pod"
										},
										"status": {
											"phase": "Running",
											"containerStatuses": [{
												"name": "kafka",
												"ready": false
											}]
										}
									}]
								}`,
						},
					},
				}

			verifier :=
				kubectlAsyncQualificationVerifier{
					runner: runner,
				}

			_, err :=
				verifier.resolveKafkaPod(
					context.Background(),
					"arena-k6a",
					"mq-kafka-001",
				)

			if err == nil ||
				!strings.Contains(
					err.Error(),
					"0 usable Kafka pods",
				) {
				t.Fatalf(
					"not-ready error=%v",
					err,
				)
			}
		},
	)

	t.Run(
		"multiple_ready",
		func(t *testing.T) {
			runner :=
				&day4AScriptedKubectlRunner{
					responses: []day4AScriptedKubectlResponse{
						{
							stdout: `{
									"items": [
										{
											"metadata": {
												"name": "kafka-a"
											},
											"status": {
												"phase": "Running",
												"containerStatuses": [{
													"name": "kafka",
													"ready": true
												}]
											}
										},
										{
											"metadata": {
												"name": "kafka-b"
											},
											"status": {
												"phase": "Running",
												"containerStatuses": [{
													"name": "kafka",
													"ready": true
												}]
											}
										}
									]
								}`,
						},
					},
				}

			verifier :=
				kubectlAsyncQualificationVerifier{
					runner: runner,
				}

			_, err :=
				verifier.resolveKafkaPod(
					context.Background(),
					"arena-k6a",
					"mq-kafka-001",
				)

			if err == nil ||
				!strings.Contains(
					err.Error(),
					"2 usable Kafka pods",
				) {
				t.Fatalf(
					"multiple-ready error=%v",
					err,
				)
			}
		},
	)
}

func TestB09K6AKafkaAsyncQualificationHealthy(
	t *testing.T,
) {
	prepared := k6AKafkaPrepared()

	runner :=
		&day4AScriptedKubectlRunner{
			responses: []day4AScriptedKubectlResponse{
				{
					stdout: k6AKafkaReadyPodJSON(),
				},
				{
					// Broker protocol check.
					stdout: "",
				},
				{
					// Topics: primary exists,
					// DLQ does not.
					stdout: "queue-001\n",
				},
				{
					// Consumer groups.
					stdout: "svc-017\n",
				},
				{
					// Active member.
					stdout: "GROUP CONSUMER-ID HOST CLIENT-ID #PARTITIONS\n" +
						"svc-017 consumer-1 /127.0.0.1 arena-worker 1\n",
				},
				{
					// Consumer progress: published record consumed
					// and group caught up with the topic.
					stdout: "GROUP TOPIC PARTITION CURRENT-OFFSET LOG-END-OFFSET LAG CONSUMER-ID HOST CLIENT-ID\n" +
						"svc-017 queue-001 0 1 1 0 consumer-1 /127.0.0.1 arena-worker\n",
				},
			},
		}

	verifier :=
		kubectlAsyncQualificationVerifier{
			runner:       runner,
			timeout:      250 * time.Millisecond,
			pollInterval: time.Millisecond,
		}

	if err := verifier.Verify(
		context.Background(),
		prepared,
	); err != nil {
		t.Fatalf(
			"healthy Kafka qualification rejected: %v",
			err,
		)
	}

	joined := make(
		[]string,
		0,
		len(runner.calls),
	)

	for _, call := range runner.calls {
		joined = append(
			joined,
			strings.Join(
				call,
				"\x00",
			),
		)
	}

	all :=
		strings.Join(
			joined,
			"\n",
		)

	for _, required := range []string{
		"kafka-broker-api-versions.sh",
		"kafka-topics.sh",
		"kafka-consumer-groups.sh",
		"--all-groups",
	} {
		if !strings.Contains(
			all,
			required,
		) {
			t.Fatalf(
				"healthy Kafka kubectl calls lack %q:\n%s",
				required,
				all,
			)
		}
	}

	for _, forbidden := range []string{
		"redis-cli",
		"rabbitmqctl",
		"rabbitmq-diagnostics",
	} {
		if strings.Contains(
			all,
			forbidden,
		) {
			t.Fatalf(
				"Kafka qualification invoked forbidden provider command %q:\n%s",
				forbidden,
				all,
			)
		}
	}
}

func TestB09K6AKafkaDLQPresenceFailsImmediately(
	t *testing.T,
) {
	prepared := k6AKafkaPrepared()

	runner :=
		&day4AScriptedKubectlRunner{
			responses: []day4AScriptedKubectlResponse{
				{
					stdout: k6AKafkaReadyPodJSON(),
				},
				{},
				{
					stdout: "queue-001\n" +
						"queue-001.dlq\n",
				},
			},
		}

	verifier :=
		kubectlAsyncQualificationVerifier{
			runner:       runner,
			timeout:      250 * time.Millisecond,
			pollInterval: time.Millisecond,
		}

	err := verifier.Verify(
		context.Background(),
		prepared,
	)

	if err == nil ||
		!strings.Contains(
			err.Error(),
			"DLQ topic queue-001.dlq exists",
		) {
		t.Fatalf(
			"DLQ error=%v",
			err,
		)
	}

	if len(runner.calls) != 3 {
		t.Fatalf(
			"DLQ failure kubectl calls=%d want=3",
			len(runner.calls),
		)
	}
}

func TestB09K6AKafkaObservationDistinguishesRetryableStates(
	t *testing.T,
) {
	expectation :=
		k6AKafkaExpectation()

	t.Run(
		"missing_topic",
		func(t *testing.T) {
			runner :=
				&day4AScriptedKubectlRunner{
					responses: []day4AScriptedKubectlResponse{
						{
							stdout: "",
						},
					},
				}

			verifier :=
				kubectlAsyncQualificationVerifier{
					runner: runner,
				}

			settled, reason, err :=
				cp9ObserveSingleKafkaQueue(
					verifier,
					context.Background(),
					"arena-k6a",
					"mq-kafka-001-pod",
					expectation,
				)

			if err != nil {
				t.Fatalf(
					"missing topic became fatal: %v",
					err,
				)
			}

			if settled {
				t.Fatal(
					"missing topic reported settled",
				)
			}

			if !strings.Contains(
				reason,
				"topic queue-001 is not present",
			) {
				t.Fatalf(
					"reason=%q",
					reason,
				)
			}
		},
	)

	t.Run(
		"missing_consumer_group",
		func(t *testing.T) {
			runner :=
				&day4AScriptedKubectlRunner{
					responses: []day4AScriptedKubectlResponse{
						{
							stdout: "queue-001\n",
						},
						{
							stdout: "",
						},
					},
				}

			verifier :=
				kubectlAsyncQualificationVerifier{
					runner: runner,
				}

			settled, reason, err :=
				cp9ObserveSingleKafkaQueue(
					verifier,
					context.Background(),
					"arena-k6a",
					"mq-kafka-001-pod",
					expectation,
				)

			if err != nil {
				t.Fatalf(
					"missing group became fatal: %v",
					err,
				)
			}

			if settled {
				t.Fatal(
					"missing group reported settled",
				)
			}

			if !strings.Contains(
				reason,
				"consumer group svc-017 is not present",
			) {
				t.Fatalf(
					"reason=%q",
					reason,
				)
			}
		},
	)

	t.Run(
		"no_active_member",
		func(t *testing.T) {
			runner :=
				&day4AScriptedKubectlRunner{
					responses: []day4AScriptedKubectlResponse{
						{
							stdout: "queue-001\n",
						},
						{
							stdout: "svc-017\n",
						},
						{
							stdout: "Consumer group 'svc-017' has no active members.\n",
						},
					},
				}

			verifier :=
				kubectlAsyncQualificationVerifier{
					runner: runner,
				}

			settled, reason, err :=
				cp9ObserveSingleKafkaQueue(
					verifier,
					context.Background(),
					"arena-k6a",
					"mq-kafka-001-pod",
					expectation,
				)

			if err != nil {
				t.Fatalf(
					"inactive group became fatal: %v",
					err,
				)
			}

			if settled {
				t.Fatal(
					"inactive group reported settled",
				)
			}

			if !strings.Contains(
				reason,
				"has no active member",
			) {
				t.Fatalf(
					"reason=%q",
					reason,
				)
			}
		},
	)
}

func TestB09K6AKafkaParsersRejectMalformedObservations(
	t *testing.T,
) {
	t.Run(
		"duplicate_topic",
		func(t *testing.T) {
			_, err :=
				parseKafkaNameList(
					[]byte(
						"queue-001\nqueue-001\n",
					),
				)

			if err == nil ||
				!strings.Contains(
					err.Error(),
					"duplicate",
				) {
				t.Fatalf(
					"duplicate error=%v",
					err,
				)
			}
		},
	)

	t.Run(
		"whitespace_name",
		func(t *testing.T) {
			_, err :=
				parseKafkaNameList(
					[]byte(
						"invalid name\n",
					),
				)

			if err == nil ||
				!strings.Contains(
					err.Error(),
					"contains whitespace",
				) {
				t.Fatalf(
					"whitespace error=%v",
					err,
				)
			}
		},
	)

	t.Run(
		"wrong_group_row",
		func(t *testing.T) {
			_, err :=
				kafkaGroupHasActiveMember(
					[]byte(
						"GROUP CONSUMER-ID HOST CLIENT-ID #PARTITIONS\n"+
							"other-group consumer-1 /host client 1\n",
					),
					"svc-017",
				)

			if err == nil ||
				!strings.Contains(
					err.Error(),
					"want=\"svc-017\"",
				) {
				t.Fatalf(
					"group-row error=%v",
					err,
				)
			}
		},
	)
}
